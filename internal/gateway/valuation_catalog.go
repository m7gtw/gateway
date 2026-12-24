package gateway

import (
	"encoding/json"
	"strconv"

	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// catalogTierKey is a cost-map price above a context threshold, such as
// input_cost_per_token_above_200k_tokens; the one-hour cache write has its
// own spelling (cache_creation_input_token_cost_above_1hr_above_200k_tokens).
var catalogTierKey = lazyregexp.New(`^(input_cost_per_token|output_cost_per_token|cache_read_input_token_cost|cache_creation_input_token_cost|cache_creation_input_token_cost_above_1hr)_above_([0-9]{1,5})k_tokens$`)

// catalogContextKey is a models.dev tier object, such as context_over_200k.
var catalogContextKey = lazyregexp.New(`^context_over_([0-9]{1,5})k$`)

// catalogTokenPrices copies onto the rate snapshot the prompt-cache prices
// and the long-context tier a catalog publishes beside the text prices, in
// each source's own shape and unit. It reports whether it resolved the
// threshold, even if a missing price leaves the tier unpriced.
func catalogTokenPrices(source string, raw json.RawMessage, rate *store.RateSnapshot) bool {
	var prices map[string]json.RawMessage
	if json.Unmarshal(raw, &prices) != nil {
		return false
	}
	price := func(field string, multiplier int64) string {
		if value, ok := normalizedRate(prices[field], multiplier); ok {
			return value
		}
		return ""
	}
	switch source {
	case "cost_map":
		// USD per token.
		rate.CacheReadPerMillion = price("cache_read_input_token_cost", 1_000_000)
		rate.CacheWritePerMillion = price("cache_creation_input_token_cost", 1_000_000)
		rate.CacheWrite1hPerMillion = price("cache_creation_input_token_cost_above_1hr", 1_000_000)
		// Per-token media prices, for the media tokens a Gemini
		// answer reports by modality; a modality without one stays unknown.
		// A zero media price is no price, as an uncorroborated zero text
		// price is not one.
		media := func(field string) string {
			if value := price(field, 1_000_000); value != "" && !isZero(value) {
				return value
			}
			return ""
		}
		rate.AudioInputPerMillion = media("input_cost_per_audio_token")
		rate.ImageInputPerMillion = media("input_cost_per_image_token")
		rate.VideoInputPerMillion = media("input_cost_per_video_token")
		rate.ImageOutputPerMillion = media("output_cost_per_image_token")
		rate.AudioOutputPerMillion = media("output_cost_per_audio_token")
		return costMapLongContext(prices, rate)
	case "openrouter":
		// USD per token.
		rate.CacheReadPerMillion = price("input_cache_read", 1_000_000)
		rate.CacheWritePerMillion = price("input_cache_write", 1_000_000)
		return false
	case "modelsdev":
		// Already USD per million tokens.
		rate.CacheReadPerMillion = price("cache_read", 1)
		rate.CacheWritePerMillion = price("cache_write", 1)
		found := 0
		for key := range prices {
			if catalogContextKey.MatchString(key) {
				found++
			}
		}
		if found > 1 {
			// Two tiers; one snapshot prices one, and map order must not
			// choose which.
			return false
		}
		for key, value := range prices {
			match := catalogContextKey.FindStringSubmatch(key)
			if match == nil {
				continue
			}
			var over map[string]json.RawMessage
			if json.Unmarshal(value, &over) != nil {
				return false
			}
			threshold, _ := strconv.ParseInt(match[1], 10, 64)
			tier := &store.RateSnapshotLongTier{ThresholdTokens: threshold * 1000}
			for field, target := range map[string]*string{"input": &tier.InputPerMillion, "output": &tier.OutputPerMillion, "cache_read": &tier.CacheReadPerMillion, "cache_write": &tier.CacheWritePerMillion} {
				if raw, exists := over[field]; exists {
					normalized, ok := normalizedRate(raw, 1)
					if !ok {
						return false
					}
					*target = normalized
				}
			}
			return setLongTier(rate, tier)
		}
	}
	return false
}

func costMapLongContext(prices map[string]json.RawMessage, rate *store.RateSnapshot) bool {
	tier := &store.RateSnapshotLongTier{}
	for key, value := range prices {
		match := catalogTierKey.FindStringSubmatch(key)
		if match == nil {
			continue
		}
		threshold, _ := strconv.ParseInt(match[2], 10, 64)
		if tier.ThresholdTokens != 0 && tier.ThresholdTokens != threshold*1000 {
			// Two thresholds are two tiers; one snapshot prices one.
			return false
		}
		tier.ThresholdTokens = threshold * 1000
		normalized, ok := normalizedRate(value, 1_000_000)
		if !ok {
			return false
		}
		switch match[1] {
		case "input_cost_per_token":
			tier.InputPerMillion = normalized
		case "output_cost_per_token":
			tier.OutputPerMillion = normalized
		case "cache_read_input_token_cost":
			tier.CacheReadPerMillion = normalized
		case "cache_creation_input_token_cost":
			tier.CacheWritePerMillion = normalized
		default:
			tier.CacheWrite1hPerMillion = normalized
		}
	}
	return setLongTier(rate, tier)
}

// setLongTier preserves a recognized threshold even when a price is missing.
func setLongTier(rate *store.RateSnapshot, tier *store.RateSnapshotLongTier) bool {
	if tier.ThresholdTokens == 0 {
		return false
	}
	rate.LongContext = tier
	return true
}

// catalogTextPrices reads the catalog's billing fields. An unfamiliar
// tier cannot be assumed to have the base price.
func catalogTextPrices(source string, raw json.RawMessage, rate *store.RateSnapshot) string {
	if !catalogTokenPrices(source, raw, rate) && valuationTieredPrice(raw) {
		return "tiered_rate_unresolved"
	}
	return ""
}

func (p resolvedPrice) textPriceEvidence() json.RawMessage {
	if p.Manual {
		return nil
	}
	if len(p.ratePricing) != 0 && (p.Source == "cost_map" || p.Source == "modelsdev" || p.Source == "openrouter" || p.Source == "deepinfra") {
		return p.ratePricing
	}
	return p.PublishedPricing
}

// applyTextPriceEvidence keeps the highest published price per cache and
// context field. Context prices are comparable at the same threshold. An
// unmatched threshold can bound use of the base rate.
func (p resolvedPrice) applyTextPriceEvidence(rate *store.RateSnapshot) string {
	if p.Source == "catalog_review" {
		// The archive holds only the approved base text rates.
		return ""
	}
	raw := p.textPriceEvidence()
	rate.CacheReadCounterRequired, rate.CacheWriteCounterRequired = valuationCacheRequirements(raw)
	if len(p.alternateRatePricing) == 0 {
		return catalogTextPrices(p.Source, raw, rate)
	}
	reason := disagreementTextPrices(p.Source, raw, rate)
	for _, model := range p.alternateRatePricing {
		var other store.RateSnapshot
		otherReason := disagreementTextPrices(model.Source, model.Pricing, &other)
		if reason == "" {
			reason = otherReason
		}
		read, write := valuationCacheRequirements(model.Pricing)
		rate.CacheReadCounterRequired = rate.CacheReadCounterRequired || read || other.CacheReadCounterRequired
		rate.CacheWriteCounterRequired = rate.CacheWriteCounterRequired || write || other.CacheWriteCounterRequired
		rate.CacheReadPerMillion = higherPublishedRate(rate.CacheReadPerMillion, other.CacheReadPerMillion)
		rate.CacheWritePerMillion = higherPublishedRate(rate.CacheWritePerMillion, other.CacheWritePerMillion)
		rate.CacheWrite1hPerMillion = higherPublishedRate(rate.CacheWrite1hPerMillion, other.CacheWrite1hPerMillion)
		rate.ImageInputPerMillion = higherPublishedRate(rate.ImageInputPerMillion, other.ImageInputPerMillion)
		rate.ImageOutputPerMillion = higherPublishedRate(rate.ImageOutputPerMillion, other.ImageOutputPerMillion)
		rate.AudioInputPerMillion = higherPublishedRate(rate.AudioInputPerMillion, other.AudioInputPerMillion)
		rate.AudioOutputPerMillion = higherPublishedRate(rate.AudioOutputPerMillion, other.AudioOutputPerMillion)
		rate.VideoInputPerMillion = higherPublishedRate(rate.VideoInputPerMillion, other.VideoInputPerMillion)
		rate.LongContext = higherLongContext(rate.LongContext, other.LongContext)
	}
	return reason
}

// models.dev also publishes context rates in cost.tiers. Read that shape
// for the disagreement rule without changing older snapshot identities.
func disagreementTextPrices(source string, raw json.RawMessage, rate *store.RateSnapshot) string {
	reason := catalogTextPrices(source, raw, rate)
	if source != "modelsdev" {
		return reason
	}
	var cost struct {
		Tiers []struct {
			Tier struct {
				Type string `json:"type"`
				Size int64  `json:"size"`
			} `json:"tier"`
			Input      json.RawMessage `json:"input"`
			Output     json.RawMessage `json:"output"`
			CacheRead  json.RawMessage `json:"cache_read"`
			CacheWrite json.RawMessage `json:"cache_write"`
		} `json:"tiers"`
	}
	if json.Unmarshal(raw, &cost) != nil || len(cost.Tiers) == 0 {
		return reason
	}
	earliest := cost.Tiers[0].Tier.Size
	for _, band := range cost.Tiers {
		if band.Tier.Type != "context" || band.Tier.Size <= 0 {
			return "tiered_rate_unresolved"
		}
		earliest = min(earliest, band.Tier.Size)
	}
	if len(cost.Tiers) > 1 {
		unknown := &store.RateSnapshotLongTier{ThresholdTokens: earliest}
		rate.LongContext = higherLongContext(rate.LongContext, unknown)
		return ""
	}
	published := cost.Tiers[0]
	tier := &store.RateSnapshotLongTier{ThresholdTokens: published.Tier.Size}
	for _, field := range []struct {
		value  json.RawMessage
		target *string
	}{
		{published.Input, &tier.InputPerMillion},
		{published.Output, &tier.OutputPerMillion},
		{published.CacheRead, &tier.CacheReadPerMillion},
		{published.CacheWrite, &tier.CacheWritePerMillion},
	} {
		if len(field.value) == 0 {
			continue
		}
		normalized, ok := normalizedRate(field.value, 1)
		if !ok {
			return "tiered_rate_unresolved"
		}
		*field.target = normalized
	}
	if rate.LongContext != nil && *rate.LongContext != *tier {
		return "tiered_rate_unresolved"
	}
	rate.LongContext = tier
	rate.CacheReadCounterRequired = rate.CacheReadCounterRequired || tier.CacheReadPerMillion != ""
	rate.CacheWriteCounterRequired = rate.CacheWriteCounterRequired || tier.CacheWritePerMillion != "" && !isZero(tier.CacheWritePerMillion)
	return ""
}

func higherLongContext(chosen, other *store.RateSnapshotLongTier) *store.RateSnapshotLongTier {
	switch {
	case other == nil:
		return chosen
	case chosen == nil:
		copy := *other
		return &copy
	case chosen.ThresholdTokens != other.ThresholdTokens:
		return &store.RateSnapshotLongTier{ThresholdTokens: min(chosen.ThresholdTokens, other.ThresholdTokens)}
	}
	chosen.InputPerMillion = higherPublishedRate(chosen.InputPerMillion, other.InputPerMillion)
	chosen.OutputPerMillion = higherPublishedRate(chosen.OutputPerMillion, other.OutputPerMillion)
	chosen.CacheReadPerMillion = higherPublishedRate(chosen.CacheReadPerMillion, other.CacheReadPerMillion)
	chosen.CacheWritePerMillion = higherPublishedRate(chosen.CacheWritePerMillion, other.CacheWritePerMillion)
	chosen.CacheWrite1hPerMillion = higherPublishedRate(chosen.CacheWrite1hPerMillion, other.CacheWrite1hPerMillion)
	return chosen
}
