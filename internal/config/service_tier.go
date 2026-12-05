package config

import (
	"fmt"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Service tiers. OpenAI bills one request at the price of the tier
// that served it (`service_tier` in the answer: default, flex, priority,
// scale), and a request may ask for one. The tier the provider reports is
// part of the measurement: it selects the price set, and a tier without a
// known price leaves the cost unknown instead of falling back to the
// standard rate.

// PricedServiceTiers are the non-standard tiers a price set may carry.
// batch is the price the Batch API bills, which public catalogs publish
// beside the other tiers. provisioned is Gemini provisioned throughput,
// prepaid capacity no catalog prices per token: an operator
// approves the rate it should be valued at (zero, or the committed rate).
var PricedServiceTiers = []string{"priority", "flex", "batch", "provisioned"}

// ProvisionedServiceTier is the tier of an answer served from Gemini
// provisioned throughput. Without an approved price of its own it is
// valued and settled at the standard price, marked as an estimate.
const ProvisionedServiceTier = "provisioned"

// BatchServiceTier is the tier of an answer served by a provider's batch
// API: the gateway knows it from the API it used, whatever the
// answer itself reports.
const BatchServiceTier = "batch"

var serviceTierToken = lazyregexp.New(`^[a-z][a-z0-9_-]{0,31}$`)

// StandardServiceTier reports whether a tier bills at the standard rate:
// no tier at all, the default tier, or auto (the provider then reports the
// tier it used; a request that asks for auto names no price of its own).
func StandardServiceTier(tier string) bool {
	return tier == "" || tier == "default" || tier == "auto"
}

// RequestedPriceTier is the price tier a request's service_tier asks for.
// OpenAI renamed priority processing "Fast mode" on 2026-07-30 (API pricing
// page); a request with service_tier "fast" is answered, and reported, as
// "priority" (measured 2026-11-08 against the Chat Completions API), so it
// reserves at the priority price. Every other name is its own tier.
func RequestedPriceTier(tier string) string {
	if tier == "fast" {
		return "priority"
	}
	return tier
}

// ValidServiceTier bounds a tier name read from an answer or a request.
func ValidServiceTier(tier string) bool {
	return tier == "" || serviceTierToken.MatchString(tier)
}

// PricedServiceTier reports whether a price set may carry this tier.
func PricedServiceTier(tier string) bool {
	for _, t := range PricedServiceTiers {
		if t == tier {
			return true
		}
	}
	return false
}

// ManualTierPrice is a manual price book entry's price for one service
// tier, in USD per million text tokens. Input and output are required; the
// cache prices are optional and apply only to this tier.
type ManualTierPrice struct {
	InputPerMillion      string `yaml:"input_per_million" json:"input_per_million"`
	OutputPerMillion     string `yaml:"output_per_million" json:"output_per_million"`
	CacheReadPerMillion  string `yaml:"cache_read_per_million,omitempty" json:"cache_read_per_million,omitempty"`
	CacheWritePerMillion string `yaml:"cache_write_per_million,omitempty" json:"cache_write_per_million,omitempty"`
}

func validateManualTiers(tiers map[string]ManualTierPrice) error {
	if len(tiers) > len(PricedServiceTiers) {
		return fmt.Errorf("service_tiers accepts only %v", PricedServiceTiers)
	}
	for name, tier := range tiers {
		if !PricedServiceTier(name) {
			return fmt.Errorf("service_tiers accepts only %v, not %q", PricedServiceTiers, name)
		}
		if !priceDecimal.MatchString(tier.InputPerMillion) || !priceDecimal.MatchString(tier.OutputPerMillion) {
			return fmt.Errorf("service_tiers.%s requires nonnegative decimal input_per_million and output_per_million", name)
		}
		for _, optional := range []string{tier.CacheReadPerMillion, tier.CacheWritePerMillion} {
			if optional != "" && !priceDecimal.MatchString(optional) {
				return fmt.Errorf("service_tiers.%s cache prices must be nonnegative decimal USD per million", name)
			}
		}
	}
	return nil
}

// QuotaTierRate is an approved quota rate's price set for one service
// tier, with the same units and bounds as the base prices. A tier the rate
// does not approve leaves an answer served in it unsettled (held), and a
// request that asks for it is refused before the provider is called.
type QuotaTierRate struct {
	InputUSDPerMillion        string `yaml:"input_usd_per_million" json:"input_usd_per_million"`
	OutputUSDPerMillion       string `yaml:"output_usd_per_million" json:"output_usd_per_million"`
	CacheReadUSDPerMillion    string `yaml:"cache_read_usd_per_million,omitempty" json:"cache_read_usd_per_million,omitempty"`
	CacheWriteUSDPerMillion   string `yaml:"cache_write_usd_per_million,omitempty" json:"cache_write_usd_per_million,omitempty"`
	CacheWrite1hUSDPerMillion string `yaml:"cache_write_1h_usd_per_million,omitempty" json:"cache_write_1h_usd_per_million,omitempty"`
}

func validateQuotaTiers(r QuotaRate) error {
	if len(r.ServiceTiers) == 0 {
		return nil
	}
	if r.Unit != "" || r.AudioInputUSDPerMillion != "" {
		return fmt.Errorf("service_tiers prices text token rates only")
	}
	for name, tier := range r.ServiceTiers {
		if !PricedServiceTier(name) {
			return fmt.Errorf("service_tiers accepts only %v, not %q", PricedServiceTiers, name)
		}
		for i, s := range []string{tier.InputUSDPerMillion, tier.OutputUSDPerMillion, tier.CacheReadUSDPerMillion, tier.CacheWriteUSDPerMillion, tier.CacheWrite1hUSDPerMillion} {
			if s == "" && i >= 2 {
				continue
			}
			if v, e := QuotaDecimalUnits(s); e != nil || v > 10_000_000_000_000_000 {
				return fmt.Errorf("service_tiers.%s requires bounded decimal USD per million input and output prices (max 10000)", name)
			}
		}
	}
	return nil
}

// serviceTierPrices is the price set of the tier a measurement reports.
// A non-standard tier the rate does not approve is an error, so the
// caller keeps the reservation instead of charging the standard price.
func (r QuotaRate) serviceTierPrices(tier string, input int64) (quotaTier, error) {
	if StandardServiceTier(tier) {
		return r.tierFor(input), nil
	}
	priced, ok := r.ServiceTiers[tier]
	if !ok && tier == ProvisionedServiceTier {
		// Provisioned throughput without an approved price settles at the
		// standard price: an estimate, never left held.
		return r.tierFor(input), nil
	}
	if !ok || !ValidServiceTier(tier) {
		return quotaTier{}, fmt.Errorf("service tier has no approved price")
	}
	if r.LongContext != nil && input > r.LongContext.ThresholdTokens {
		// The approved tier carries no long-context price of its own.
		return quotaTier{}, fmt.Errorf("service tier has no approved long-context price")
	}
	return quotaTier{priced.InputUSDPerMillion, priced.OutputUSDPerMillion, priced.CacheReadUSDPerMillion, priced.CacheWriteUSDPerMillion, priced.CacheWrite1hUSDPerMillion}, nil
}

// QuotaServiceTierApproved reports whether a request asking for this tier
// can be reserved under the rate: a standard tier always, another only
// with its approved prices.
func QuotaServiceTierApproved(rate QuotaRate, tier string) bool {
	if StandardServiceTier(tier) {
		return true
	}
	_, ok := rate.ServiceTiers[tier]
	return ok && ValidServiceTier(tier)
}

// QuotaServiceTierReservable is QuotaServiceTierApproved for a request
// whose input estimate is known: a non-standard tier asked for above the
// rate's long-context threshold has no approved price there, so it could
// never settle and is refused before the provider is called.
func QuotaServiceTierReservable(rate QuotaRate, tier string, input int64) bool {
	if !QuotaServiceTierApproved(rate, tier) {
		return false
	}
	return StandardServiceTier(tier) || rate.LongContext == nil || input <= rate.LongContext.ThresholdTokens
}
