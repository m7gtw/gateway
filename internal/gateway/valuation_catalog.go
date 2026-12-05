package gateway

import (
	"encoding/json"
	"strconv"
	"strings"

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
// tier, so a tier it cannot read keeps the event unknown instead of
// valuing it at the base price.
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

// setLongTier keeps a tier only with both its input and output prices.
func setLongTier(rate *store.RateSnapshot, tier *store.RateSnapshotLongTier) bool {
	if tier.ThresholdTokens == 0 || strings.TrimSpace(tier.InputPerMillion) == "" || tier.OutputPerMillion == "" {
		return false
	}
	rate.LongContext = tier
	return true
}
