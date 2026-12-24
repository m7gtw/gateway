package usagerepo

import (
	"math/big"
	"strings"
)

// Pricing coverage (pricing_coverage): whether the cost of one
// answered model call could be computed, read from its valuation. It never
// changes the valuation: a coverage status describes the reported cost, it
// does not replace it.
const (
	// PricingComplete is a known cost, a valid zero (a cache hit)
	// included.
	PricingComplete  = "complete"
	PricingEstimated = "estimated"
	// PricingPartial is a cost that could not be completed because the
	// final usage or the price of cached tokens is missing.
	PricingPartial = "partial"
	// PricingInconsistent is a measurement whose components do not add up
	// to its total, or are negative.
	PricingInconsistent = "inconsistent"
	// PricingUnavailable is a call no price applies to.
	PricingUnavailable = "unavailable"
	// PricingCovered is a call a person's own provider plan paid for
	// (subscription_passthrough): there is no price to apply, and
	// that is known.
	PricingCovered = "covered"
)

// Valuation of a request a person's own provider plan paid for:
// the state and its one reason. It carries tokens and no amount; it is
// neither a known zero nor an unknown cost, and no dollar total includes it.
const (
	ValuationCovered            = "covered"
	ReasonCoveredBySubscription = "covered_by_subscription"
)

// PricingStatuses are the statuses in display order.
var PricingStatuses = []string{PricingComplete, PricingEstimated, PricingPartial, PricingInconsistent, PricingUnavailable, PricingCovered}

// PricingPartialReasons are the valuation reasons that leave a call
// partially priced: the provider's final usage did not arrive whole, or a
// cached-token category has no published price.
var PricingPartialReasons = []string{"partial_counters", "usage_unreported", "cache_usage_unreported", "cache_price_unavailable", "image_output_split_unreported", "service_tier_unreported"}

// PricingInconsistentReasons are the valuation reasons of a measurement
// that does not add up: a negative counter, or a split whose parts exceed
// its total (cached tokens above the input).
var PricingInconsistentReasons = []string{"invalid_counters"}

// PricingCoverage is the coverage status of one valuation. A known
// valuation whose amounts are negative, or whose parts do not add up to
// the total before any discount or margin, is inconsistent: the cost it
// reports stays what it is.
func PricingCoverage(v UsageValuation) string {
	switch v.State {
	case "known":
		if !knownAmountsConsistent(v) {
			return PricingInconsistent
		}
		return PricingComplete
	case ValuationEstimated:
		return PricingEstimated
	case "partial":
		return PricingPartial
	case ValuationCovered:
		return PricingCovered
	}
	for _, r := range PricingInconsistentReasons {
		if v.Reason == r {
			return PricingInconsistent
		}
	}
	for _, r := range PricingPartialReasons {
		if v.Reason == r {
			return PricingPartial
		}
	}
	return PricingUnavailable
}

// knownAmountsConsistent checks a known valuation's amounts: none
// negative, and input plus output equal to the base amount (the total
// before discount and margin), when both parts are present. A media or
// line-priced valuation that carries no parts is consistent by its total.
func knownAmountsConsistent(v UsageValuation) bool {
	rat := func(s *string) (*big.Rat, bool) {
		if s == nil {
			return nil, true
		}
		r, ok := new(big.Rat).SetString(strings.TrimSpace(*s))
		if !ok || r.Sign() < 0 {
			return nil, false
		}
		return r, true
	}
	total, ok := rat(v.AmountUSD)
	if !ok || total == nil {
		return false
	}
	in, ok := rat(v.InputAmountUSD)
	if !ok {
		return false
	}
	out, ok := rat(v.OutputAmountUSD)
	if !ok {
		return false
	}
	base, ok := rat(v.BaseAmountUSD)
	if !ok {
		return false
	}
	if in == nil || out == nil || len(v.Lines) > 0 {
		return true
	}
	if base == nil {
		base = total
	}
	return new(big.Rat).Add(in, out).Cmp(base) == 0
}
