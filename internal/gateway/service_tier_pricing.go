package gateway

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// Service-tier prices. The community cost map publishes, beside a
// model's standard token prices, the prices of the priority and flex
// tiers and of the Batch API, as the same field names with a suffix
// (input_cost_per_token_priority, cache_read_input_token_cost_flex,
// output_cost_per_token_batches). The manual price book carries the same
// tiers per entry. The tier the provider reports in its answer picks one
// (usagerepo.RateSnapshot.ForServiceTier); a tier no source prices stays
// unknown.

// costMapTierSuffixes maps the cost map's field suffix to the tier name.
var costMapTierSuffixes = map[string]string{"_priority": "priority", "_flex": "flex", "_batches": "batch"}

// costMapTierLongKey is a tier's price above a context threshold, such as
// input_cost_per_token_above_272k_tokens_priority.
var costMapTierLongKey = lazyregexp.New(`^(input_cost_per_token|output_cost_per_token|cache_read_input_token_cost|cache_creation_input_token_cost|cache_creation_input_token_cost_above_1hr)_above_([0-9]{1,5})k_tokens$`)

// serviceTierKey reports a cost map field that prices a service tier,
// with the field's base name and the tier.
func serviceTierKey(key string) (base, tier string, ok bool) {
	for suffix, name := range costMapTierSuffixes {
		if trimmed, found := strings.CutSuffix(key, suffix); found && trimmed != "" {
			return trimmed, name, true
		}
	}
	return "", "", false
}

// resolvedServiceTier is one tier's price in the pricing API: the price
// set with its source, and the source's freshness.
type resolvedServiceTier struct {
	store.RateSnapshotServiceTier
	Stale bool `json:"stale,omitempty"`
}

// costMapServiceTiers reads the token prices of each service tier a cost
// map entry publishes, in USD per million tokens. A tier needs both its
// input and output prices; a tier field the reader does not understand (a
// second context threshold, a cache duration other than one hour) drops
// that tier, so its answers stay unknown instead of being valued with a
// partial price set. Such a tier is returned in unreadable: it is
// published, so no manual price fills it. A tier priced zero for both
// input and output is dropped too, as an uncorroborated zero standard
// price is. Modality fields (audio, image) are left out like the standard
// price's: those answers leave the text profile on their own.
func costMapServiceTiers(raw json.RawMessage) (map[string]store.RateSnapshotServiceTier, map[string]bool) {
	return readCostMapServiceTiers(raw, false)
}

func readCostMapServiceTiers(raw json.RawMessage, partial bool) (map[string]store.RateSnapshotServiceTier, map[string]bool) {
	var prices map[string]json.RawMessage
	if json.Unmarshal(raw, &prices) != nil {
		return nil, nil
	}
	type draft struct {
		tier   store.RateSnapshotServiceTier
		long   store.RateSnapshotLongTier
		broken bool
	}
	drafts := map[string]*draft{}
	for key, value := range prices {
		base, name, ok := serviceTierKey(key)
		if !ok {
			continue
		}
		d := drafts[name]
		if d == nil {
			d = &draft{}
			drafts[name] = d
		}
		lower := strings.ToLower(base)
		if strings.Contains(lower, "audio") || strings.Contains(lower, "image") || strings.Contains(lower, "video") || !strings.Contains(lower, "token") {
			continue
		}
		normalized, valid := normalizedRate(value, 1_000_000)
		var target *string
		switch base {
		case "input_cost_per_token":
			target = &d.tier.InputPerMillion
		case "output_cost_per_token":
			target = &d.tier.OutputPerMillion
		case "cache_read_input_token_cost":
			target = &d.tier.CacheReadPerMillion
		case "cache_creation_input_token_cost":
			target = &d.tier.CacheWritePerMillion
		case "cache_creation_input_token_cost_above_1hr":
			target = &d.tier.CacheWrite1hPerMillion
		default:
			match := costMapTierLongKey.FindStringSubmatch(base)
			if match == nil {
				// A price this reader cannot place.
				d.broken = true
				continue
			}
			threshold, _ := strconv.ParseInt(match[2], 10, 64)
			if d.long.ThresholdTokens != 0 && d.long.ThresholdTokens != threshold*1000 {
				d.broken = true
				continue
			}
			d.long.ThresholdTokens = threshold * 1000
			switch match[1] {
			case "input_cost_per_token":
				target = &d.long.InputPerMillion
			case "output_cost_per_token":
				target = &d.long.OutputPerMillion
			case "cache_read_input_token_cost":
				target = &d.long.CacheReadPerMillion
			case "cache_creation_input_token_cost":
				target = &d.long.CacheWritePerMillion
			default:
				target = &d.long.CacheWrite1hPerMillion
			}
		}
		if !valid {
			d.broken = true
			continue
		}
		*target = normalized
	}
	out := map[string]store.RateSnapshotServiceTier{}
	unreadable := map[string]bool{}
	for name, d := range drafts {
		if !partial && (d.broken || d.tier.InputPerMillion == "" || d.tier.OutputPerMillion == "") {
			unreadable[name] = true
			continue
		}
		if isZero(d.tier.InputPerMillion) && isZero(d.tier.OutputPerMillion) {
			continue
		}
		if d.long.ThresholdTokens != 0 {
			long := d.long
			if d.broken {
				long = store.RateSnapshotLongTier{ThresholdTokens: long.ThresholdTokens}
			}
			d.tier.LongContext = &long
		}
		out[name] = d.tier
	}
	if len(out) == 0 {
		out = nil
	}
	return out, unreadable
}

// catalogServiceTiers is the tier prices of a target whose standard price
// came from the cost map: the same entry's tier fields, from the same
// snapshot.
func catalogServiceTiers(model catalogModel, feed pricingFeed) map[string]resolvedServiceTier {
	tiers, _ := costMapServiceTiers(model.Pricing)
	if len(tiers) == 0 {
		return nil
	}
	fetched := feed.snapshot.FetchedAt
	out := map[string]resolvedServiceTier{}
	for name, tier := range tiers {
		tier.Source, tier.SourceURL, tier.FetchedAt = "cost_map", feed.snapshot.SourceURL, &fetched
		out[name] = resolvedServiceTier{RateSnapshotServiceTier: tier, Stale: feed.stale}
	}
	return out
}

// modelsDevServiceTiers reads explicit prices for modes that name an exact
// service tier in the upstream request. A mode without a price does not
// supply a rate, and two modes naming one tier leave it ambiguous.
func modelsDevServiceTiers(raw json.RawMessage, partial bool) map[string]store.RateSnapshotServiceTier {
	var entry struct {
		Modes map[string]struct {
			Cost     json.RawMessage `json:"cost"`
			Provider struct {
				Body struct {
					ServiceTier string `json:"service_tier"`
				} `json:"body"`
			} `json:"provider"`
		} `json:"modes"`
	}
	if json.Unmarshal(raw, &entry) != nil {
		return nil
	}
	out := map[string]store.RateSnapshotServiceTier{}
	seen := map[string]bool{}
	for _, mode := range entry.Modes {
		tier := config.RequestedPriceTier(mode.Provider.Body.ServiceTier)
		if !config.PricedServiceTier(tier) {
			continue
		}
		if seen[tier] {
			delete(out, tier)
			continue
		}
		seen[tier] = true
		input, output, ok := textTokenRates(catalogModel{Source: "modelsdev", OutputModalities: []string{"text"}, Pricing: mode.Cost})
		if !partial && !ok || isZero(input) && isZero(output) {
			continue
		}
		var rate store.RateSnapshot
		rate.CacheReadCounterRequired, rate.CacheWriteCounterRequired = valuationCacheRequirements(mode.Cost)
		if reason := disagreementTextPrices("modelsdev", mode.Cost, &rate); reason != "" && !partial {
			continue
		}
		out[tier] = store.RateSnapshotServiceTier{InputPerMillion: input, OutputPerMillion: output, CacheReadPerMillion: rate.CacheReadPerMillion, CacheWritePerMillion: rate.CacheWritePerMillion, LongContext: rate.LongContext, CacheReadCounterRequired: rate.CacheReadCounterRequired, CacheWriteCounterRequired: rate.CacheWriteCounterRequired}
	}
	return out
}

func disagreeingServiceTiers(chosen catalogModel, feed pricingFeed, tiers map[string]resolvedServiceTier, others []catalogModel, feeds map[string]pricingFeed) map[string]resolvedServiceTier {
	if chosen.Source == "modelsdev" {
		tiers = map[string]resolvedServiceTier{}
		for name, tier := range modelsDevServiceTiers(chosen.priceModes, false) {
			tier.Source, tier.SourceURL, tier.FetchedAt = chosen.Source, feed.snapshot.SourceURL, &feed.snapshot.FetchedAt
			tiers[name] = resolvedServiceTier{RateSnapshotServiceTier: tier, Stale: feed.stale}
		}
	}
	if tiers == nil {
		tiers = map[string]resolvedServiceTier{}
	}
	// Each tier keeps the highest comparable published field. A tier
	// supplied by only one feed keeps that feed's provenance.
	for _, model := range others {
		var other map[string]store.RateSnapshotServiceTier
		switch model.Source {
		case "cost_map":
			other, _ = readCostMapServiceTiers(model.Pricing, true)
		case "modelsdev":
			other = modelsDevServiceTiers(model.priceModes, true)
		}
		for name, compared := range other {
			tier, ok := tiers[name]
			if !ok {
				source := feeds[model.Source]
				compared.Source, compared.SourceURL, compared.FetchedAt = model.Source, source.snapshot.SourceURL, &source.snapshot.FetchedAt
				tiers[name] = resolvedServiceTier{RateSnapshotServiceTier: compared, Stale: source.stale}
				continue
			}
			tier.InputPerMillion = higherPublishedRate(tier.InputPerMillion, compared.InputPerMillion)
			tier.OutputPerMillion = higherPublishedRate(tier.OutputPerMillion, compared.OutputPerMillion)
			tier.CacheReadPerMillion = higherPublishedRate(tier.CacheReadPerMillion, compared.CacheReadPerMillion)
			tier.CacheWritePerMillion = higherPublishedRate(tier.CacheWritePerMillion, compared.CacheWritePerMillion)
			tier.CacheWrite1hPerMillion = higherPublishedRate(tier.CacheWrite1hPerMillion, compared.CacheWrite1hPerMillion)
			tier.LongContext = higherLongContext(tier.LongContext, compared.LongContext)
			tier.CacheReadCounterRequired = tier.CacheReadCounterRequired || compared.CacheReadCounterRequired
			tier.CacheWriteCounterRequired = tier.CacheWriteCounterRequired || compared.CacheWriteCounterRequired
			tiers[name] = tier
		}
	}
	for name, tier := range tiers {
		tier.Confidence = higherOfDisagreeing
		tiers[name] = tier
	}
	return tiers
}

// manualServiceTiers applies the tiers of the effective manual entry: a
// manual tier price wins over the catalog's for that tier,
// including a tier the catalog publishes in a shape the reader
// cannot price; a tier the entry leaves out keeps the catalog's price.
func manualServiceTiers(item *resolvedPrice, c *config.Config, providerID, modelID string, now time.Time) {
	manual, ok := effectiveManualPrice(c, providerID, modelID, "", now)
	if !ok {
		return
	}
	for name, tier := range manual.ServiceTiers {
		_, published := item.ServiceTiers[name]
		if item.ServiceTiers == nil {
			item.ServiceTiers = map[string]resolvedServiceTier{}
		}
		item.ServiceTiers[name] = resolvedServiceTier{RateSnapshotServiceTier: store.RateSnapshotServiceTier{InputPerMillion: tier.InputPerMillion, OutputPerMillion: tier.OutputPerMillion, CacheReadPerMillion: tier.CacheReadPerMillion, CacheWritePerMillion: tier.CacheWritePerMillion, Source: "manual", SourceURL: manual.SourceURL, EffectiveFrom: manual.EffectiveFrom, Manual: true, Override: published || item.unreadableTiers[name]}}
	}
}

// snapshotServiceTiers copies the fresh tier prices onto a rate snapshot.
func snapshotServiceTiers(tiers map[string]resolvedServiceTier) map[string]store.RateSnapshotServiceTier {
	out := map[string]store.RateSnapshotServiceTier{}
	for name, tier := range tiers {
		if tier.Stale {
			continue
		}
		copy := tier.RateSnapshotServiceTier
		if copy.LongContext != nil {
			long := *copy.LongContext
			copy.LongContext = &long
		}
		out[name] = copy
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// reportedServiceTier reads the tier an OpenAI-dialect answer names at its
// top level (chat completion, chunk or Responses object): present says the
// field is there, ok that it is a bounded tier name. null is no tier, as
// when the field is omitted.
func reportedServiceTier(object map[string]any) (tier string, present, ok bool) {
	value, exists := object["service_tier"]
	if !exists || value == nil {
		return "", false, true
	}
	tier, isString := value.(string)
	// provisioned is Gemini's provisioned throughput, valued at
	// the standard price when unpriced; an OpenAI-dialect answer naming it
	// proves no such capacity.
	if !isString || tier == "" || !config.ValidServiceTier(tier) || tier == config.ProvisionedServiceTier {
		return "", true, false
	}
	return tier, true, true
}

// requestedServiceTier reads the tier a request asks for, for the
// reservation and for an answer that reports none.
func requestedServiceTier(body map[string]any) (string, bool) {
	tier, _, ok := reportedServiceTier(body)
	return tier, ok
}
