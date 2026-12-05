package usagerepo

import (
	"github.com/m7gtw/gateway/internal/config"
	"math/big"
	"testing"
)

func approvedFixture() config.QuotaRate {
	return config.QuotaRate{
		InputUSDPerMillion: "1", OutputUSDPerMillion: "2", CacheReadUSDPerMillion: "0.1", CacheWriteUSDPerMillion: "1.25", CacheWrite1hUSDPerMillion: "2",
		LongContext:  &config.QuotaLongContext{ThresholdTokens: 1000, InputUSDPerMillion: "3", OutputUSDPerMillion: "5", CacheReadUSDPerMillion: "0.3", CacheWriteUSDPerMillion: "3.75", CacheWrite1hUSDPerMillion: "6"},
		ServiceTiers: map[string]config.QuotaTierRate{"priority": {InputUSDPerMillion: "2", OutputUSDPerMillion: "4", CacheReadUSDPerMillion: "0.2"}},
		Revision:     "r1",
	}
}

func valued(t *testing.T, rate *RateSnapshot, tier string, c TokenCounts) (*big.Rat, string) {
	t.Helper()
	prices, reason := SelectTokenPrices(rate, tier, rate.AboveLongContext(c.Input))
	if reason != "" {
		return nil, reason
	}
	return prices.Value(c)
}

// The aggregate pricing and the per-request valuation are one function:
// EvaluateUsage of a measured event equals SelectTokenPrices + Value of the
// same counts, and approved rates agree with quota settlement
// (config.QuotaTokenCost) on every case, priced or not.
func TestSharedTokenPricingMatchesRequestValuationAndSettlement(t *testing.T) {
	rate := approvedFixture()
	snapshot := ApprovedRateSnapshot(rate)
	cases := []config.QuotaTokens{
		{Input: 1000, Output: 10}, // at the threshold: base tier
		{Input: 1001, Output: 10}, // just above: long tier, whole request
		{Input: 900, Output: 10, CacheRead: 500, CacheWrite: 100, CacheWrite1h: 200},
		{Input: 5000, Output: 10, CacheRead: 4000, CacheWrite1h: 1000}, // long tier for reads and writes too
		{Input: 500, Output: 1, CacheRead: 400, ServiceTier: "priority"},
		{Input: 500, Output: 1, CacheWrite: 10, ServiceTier: "priority"}, // the tier prices no writes
		{Input: 5000, Output: 1, ServiceTier: "priority"},                // the tier has no long-context price
		{Input: 500, Output: 1, ServiceTier: "flex"},                     // unapproved tier
		{Input: 500, Output: 1, ServiceTier: "default"},                  // explicit standard
	}
	for i, c := range cases {
		counts := TokenCounts{Input: c.Input, Output: c.Output, CacheRead: c.CacheRead, CacheWrite: c.CacheWrite, CacheWrite1h: c.CacheWrite1h}
		got, reason := valued(t, snapshot, c.ServiceTier, counts)
		units, err := config.QuotaTokenCost(rate, c)
		if (reason == "") != (err == nil) {
			t.Fatalf("case %d: shared pricing %q, settlement %v", i, reason, err)
		}
		if err == nil && got.Cmp(new(big.Rat).SetFrac64(units, 1_000_000_000_000)) != 0 {
			t.Fatalf("case %d: %s against settlement %d", i, got.FloatString(12), units)
		}
		tokens := c
		v := EvaluateUsage(UsageEvent{Status: 200, Tokens: &tokens, ServiceTier: c.ServiceTier}, snapshot, "")
		if (v.State == "known") != (reason == "") {
			t.Fatalf("case %d: request valuation %s/%s, shared %q", i, v.State, v.Reason, reason)
		}
		if reason == "" {
			amount, _ := new(big.Rat).SetString(*v.AmountUSD)
			if amount.Cmp(got) != 0 {
				t.Fatalf("case %d: %s != %s", i, *v.AmountUSD, got.FloatString(12))
			}
		} else if v.Reason != reason {
			t.Fatalf("case %d: reasons differ: %s, %s", i, v.Reason, reason)
		}
	}
}

// The long-context tier applies strictly above the threshold, and to the
// whole request; a tier without its own long-context price stays unpriced
// above it, while a snapshot tier that publishes one is priced there.
func TestLongContextThresholdIsExclusiveAndTierAware(t *testing.T) {
	s := ApprovedRateSnapshot(approvedFixture())
	if s.AboveLongContext(1000) || !s.AboveLongContext(1001) {
		t.Fatal("the threshold is exclusive")
	}
	at, _ := valued(t, s, "", TokenCounts{Input: 1000, Output: 1000})
	above, _ := valued(t, s, "", TokenCounts{Input: 1001, Output: 1000})
	// 1000×$1 + 1000×$2 per million, then 1001×$3 + 1000×$5.
	if at.FloatString(9) != "0.003000000" || above.FloatString(9) != "0.008003000" {
		t.Fatal(at.FloatString(9), above.FloatString(9))
	}
	if _, reason := SelectTokenPrices(s, "priority", true); reason != "service_tier_long_context_unpriced" {
		t.Fatal(reason)
	}
	catalog := *s
	catalog.ServiceTiers = map[string]RateSnapshotServiceTier{"priority": {InputPerMillion: "2", OutputPerMillion: "4", LongContext: &RateSnapshotLongTier{ThresholdTokens: 1000, InputPerMillion: "6", OutputPerMillion: "10"}}}
	prices, reason := SelectTokenPrices(&catalog, "priority", true)
	if reason != "" || prices.Input != "6" || prices.Output != "10" {
		t.Fatal(prices, reason)
	}
	if _, reason = SelectTokenPrices(s, "flex", false); reason != "service_tier_unpriced" {
		t.Fatal("an unpriced tier is never valued at the standard price", reason)
	}
	// A cache write with no write price is unknown, not plain input.
	plain := ApprovedRateSnapshot(config.QuotaRate{InputUSDPerMillion: "1", OutputUSDPerMillion: "2"})
	if _, reason = valued(t, plain, "", TokenCounts{Input: 10, CacheWrite: 5}); reason != "cache_price_unavailable" {
		t.Fatal(reason)
	}
	// Sums of requests may exceed one request's bound; inconsistent sums are refused.
	if _, reason = valued(t, plain, "", TokenCounts{Input: 1_000_000_000, Output: 1}); reason != "" {
		t.Fatal(reason)
	}
	if _, reason = valued(t, plain, "", TokenCounts{Input: 10, CacheRead: 11}); reason != "invalid_counters" {
		t.Fatal(reason)
	}
}
