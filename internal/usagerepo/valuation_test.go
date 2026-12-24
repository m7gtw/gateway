package usagerepo

import (
	"math/big"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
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

// Exact request valuations agree with aggregate pricing and quota settlement.
// When evidence needs a fallback, request reporting carries an estimate and
// settlement still needs approved prices for the measured usage.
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
	estimates := map[int]struct{ amount, basis string }{
		5: {"0.000996500000000000000000", "priority cache_write from standard cache_write: 1.25 USD/1M"},
		6: {"0.010004000000000000000000", "long_context input from base input: 2 USD/1M"},
		7: {"0.000502000000000000000000", "flex input from standard input: 1 USD/1M"},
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
			if v.AmountUSD == nil {
				t.Fatalf("case %d: exact valuation has no amount", i)
			}
			amount, _ := new(big.Rat).SetString(*v.AmountUSD)
			if amount == nil || amount.Cmp(got) != 0 {
				t.Fatalf("case %d: %s != %s", i, *v.AmountUSD, got.FloatString(12))
			}
		} else {
			want := estimates[i]
			if want.amount == "" || v.State != ValuationEstimated || v.Reason != "nearest_field_estimate" ||
				v.AmountUSD == nil || *v.AmountUSD != want.amount ||
				!strings.Contains(strings.Join(v.Basis, "\n"), want.basis) {
				t.Fatalf("case %d: expected estimate %s based on %q for %s, got %+v", i, want.amount, want.basis, reason, v)
			}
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

func TestLongContextTotalsMatchSplitValuation(t *testing.T) {
	for _, tc := range []struct {
		name, longInput, longOutput string
		input                       int64
		amount, reason              string
	}{
		{"below", "0.50", "2.50", 99_999, "0.010049900000000000000000", "text_token_estimate"},
		{"at", "0.50", "2.50", 100_000, "0.010050000000000000000000", "text_token_estimate"},
		{"above", "0.50", "2.50", 100_001, "0.050250500000000000000000", "text_token_estimate"},
		{"missing input price", "", "2.50", 100_001, "0.010250100000000000000000", "nearest_field_estimate"},
		{"missing output price", "0.50", "", 100_001, "0.050050500000000000000000", "nearest_field_estimate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rate := &RateSnapshot{Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "0.10", OutputPerMillion: "0.50",
				LongContext: &RateSnapshotLongTier{ThresholdTokens: 100_000, InputPerMillion: tc.longInput, OutputPerMillion: tc.longOutput}}
			output := int64(100)
			for _, split := range []bool{false, true} {
				event := UsageEvent{Status: 200, InputTokens: &tc.input, OutputTokens: &output}
				if split {
					event.Tokens = &config.QuotaTokens{Input: tc.input, Output: output}
				}
				v := EvaluateUsage(event, rate, "")
				if v.Reason != tc.reason || (v.State == "known" && v.Rate != rate) {
					t.Fatalf("split=%t valuation %+v", split, v)
				}
				expectedState := "known"
				if tc.reason == "nearest_field_estimate" {
					expectedState = ValuationEstimated
				}
				if v.State != expectedState || v.AmountUSD == nil || *v.AmountUSD != tc.amount {
					t.Fatalf("split=%t want %s, got %+v", split, tc.amount, v)
				}
			}
		})
	}
	output := int64(100)
	v := EvaluateUsage(UsageEvent{Status: 200, OutputTokens: &output}, ApprovedRateSnapshot(approvedFixture()), "")
	if v.State != ValuationEstimated || v.Reason != "token_count_estimate" || v.OutputAmountUSD == nil {
		t.Fatalf("cannot select an output price without input: %+v", v)
	}
}

func TestConservativeValuation(t *testing.T) {
	base := RateSnapshot{Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "5"}
	sameModel := &EstimateScope{Text: TokenPrices{Input: "2", Output: "8"}}
	family := &EstimateScope{Text: TokenPrices{Input: "3", Output: "10"}}
	provider := &EstimateScope{Text: TokenPrices{Input: "4", Output: "12"}}
	ev := EstimateEvidence{SameModel: []*EstimateScope{sameModel}, Family: []*EstimateScope{family}, Provider: []*EstimateScope{provider}}
	for _, tc := range []struct {
		name, reason, amount string
		rate                 *RateSnapshot
		tokens               config.QuotaTokens
		evidence             EstimateEvidence
	}{
		{"same model first", "same_model_price_estimate", "0.000010", nil, config.QuotaTokens{Input: 1, Output: 1}, ev},
		{"same family second", "same_family_price_estimate", "0.000013", nil, config.QuotaTokens{Input: 1, Output: 1}, EstimateEvidence{Family: ev.Family, Provider: ev.Provider}},
		{"same provider third", "same_provider_price_estimate", "0.000016", nil, config.QuotaTokens{Input: 1, Output: 1}, EstimateEvidence{Provider: ev.Provider}},
		{"service tier uses standard", "nearest_field_estimate", "0.000006", &base, config.QuotaTokens{Input: 1, Output: 1, ServiceTier: "priority"}, ev},
		{"cache read uses input", "nearest_field_estimate", "0.000006", &base, config.QuotaTokens{Input: 1, Output: 1, CacheRead: 1}, ev},
		{"5m cache write uses input", "nearest_field_estimate", "0.000006", &base, config.QuotaTokens{Input: 1, Output: 1, CacheWrite: 1}, ev},
		{"1h cache write uses input", "nearest_field_estimate", "0.000006", &base, config.QuotaTokens{Input: 1, Output: 1, CacheWrite1h: 1}, ev},
		{"media uses text direction", "nearest_field_estimate", "0.000006", &base, config.QuotaTokens{Input: 1, Output: 1, Media: config.QuotaMediaTokens{InputImage: 1, OutputAudio: 1}}, ev},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateUsageWithEvidence(UsageEvent{Status: 200, Tokens: &tc.tokens}, tc.rate, "", tc.evidence)
			if got.State != ValuationEstimated || got.Reason != tc.reason || got.AmountUSD == nil ||
				*got.AmountUSD != tc.amount+"000000000000000000" || len(got.Basis) == 0 {
				t.Fatalf("valuation = %+v", got)
			}
		})
	}
}

func TestApprovedMediaRatesValueMeasuredUsage(t *testing.T) {
	for _, unit := range []string{"image", "audio_second", "video_second"} {
		t.Run(unit, func(t *testing.T) {
			quantity := "2"
			rate := ApprovedRateSnapshot(config.QuotaRate{Unit: unit, UnitUSD: "0.12"})
			got := EvaluateUsage(UsageEvent{Status: 200, MediaUnits: &quantity}, rate, "")
			if rate.Unit != "per_"+unit || got.State != "known" || got.AmountUSD == nil || *got.AmountUSD != "0.240000000000000000000000" {
				t.Fatalf("approved %s rate: %+v", unit, got)
			}
		})
	}
	rate := ApprovedRateSnapshot(config.QuotaRate{InputUSDPerMillion: "5", OutputUSDPerMillion: "30",
		ImageInputUSDPerMillion: "8", ImageOutputUSDPerMillion: "30"})
	event := UsageEvent{Status: 200, ImageTokens: &ImageTokens{TextInput: 2, ImageInput: 1, ImageOutput: 2, OutputSplit: true}}
	got := EvaluateUsage(event, rate, "")
	if rate.Unit != ImageTokenUnit || got.State != "known" || got.AmountUSD == nil || *got.AmountUSD != "0.000078000000000000000000" {
		t.Fatalf("approved image token rate: %+v", got)
	}
}

func TestImageEstimateUsesNearestRateForInvalidCategoryPrice(t *testing.T) {
	rate := &RateSnapshot{Currency: "USD", Unit: ImageTokenUnit, InputPerMillion: "5", OutputPerMillion: "30",
		ImageInputPerMillion: "invalid", ImageOutputPerMillion: "30"}
	event := UsageEvent{Status: 200, ImageTokens: &ImageTokens{TextInput: 2, ImageInput: 1, ImageOutput: 2, OutputSplit: true}}
	got := EvaluateUsage(event, rate, "")
	if got.State != ValuationEstimated || got.Reason != "nearest_field_estimate" || got.AmountUSD == nil || *got.AmountUSD != "0.000075000000000000000000" {
		t.Fatalf("image token estimate: %+v", got)
	}
}

func TestUnpriceableAndManualPrice(t *testing.T) {
	event := UsageEvent{Status: 200, EstimatedInput: 9, EstimatedOutput: 12}
	got := EvaluateUsage(event, nil, "")
	if got.State != "unknown" || got.AmountUSD != nil || got.Reason != "rate_unavailable" {
		t.Fatalf("unpriceable valuation = %+v", got)
	}
	manual := &RateSnapshot{Manual: true, Source: "manual", Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "2"}
	got = EvaluateUsage(event, manual, "")
	if got.State != ValuationEstimated || got.Reason != "token_count_estimate" || got.AmountUSD == nil || *got.AmountUSD != "0.000033000000000000000000" {
		t.Fatalf("manual rate with estimated counts = %+v", got)
	}
	in, out := int64(9), int64(12)
	event.InputTokens, event.OutputTokens = &in, &out
	got = EvaluateUsage(event, manual, "")
	if got.State != "known" || got.Rate != manual || len(got.Basis) != 0 || got.AmountUSD == nil || *got.AmountUSD != "0.000033000000000000000000" {
		t.Fatalf("exact manual rate changed = %+v", got)
	}
}
