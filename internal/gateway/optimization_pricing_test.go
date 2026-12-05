package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"testing"
)

func optimizationRatesFixture() map[string]config.QuotaRate {
	return map[string]config.QuotaRate{
		"m": {InputUSDPerMillion: "1", OutputUSDPerMillion: "2", CacheReadUSDPerMillion: "0.1", CacheWriteUSDPerMillion: "1.25", CacheWrite1hUSDPerMillion: "2",
			LongContext:  &config.QuotaLongContext{ThresholdTokens: 1000, InputUSDPerMillion: "3", OutputUSDPerMillion: "5", CacheReadUSDPerMillion: "0.3", CacheWriteUSDPerMillion: "3.75", CacheWrite1hUSDPerMillion: "6"},
			ServiceTiers: map[string]config.QuotaTierRate{"priority": {InputUSDPerMillion: "2", OutputUSDPerMillion: "4", CacheReadUSDPerMillion: "0.2"}}, Revision: "r1"},
		"plain": optRate("1", "2", "0.1"),
		"big":   {InputUSDPerMillion: "10", OutputUSDPerMillion: "20", LongContext: &config.QuotaLongContext{ThresholdTokens: 500, InputUSDPerMillion: "30", OutputUSDPerMillion: "60"}, Revision: "r1"},
	}
}

func effectOf(t *testing.T, rows []store.OptimizationRow, name string) optimizationEffect {
	t.Helper()
	for _, e := range optimizationEffects(rows, optimizationPricer{rates: optimizationRatesFixture()}, "test") {
		if e.Effect == name {
			return e
		}
	}
	t.Fatal("no effect", name)
	return optimizationEffect{}
}

// Effects are priced as request valuation prices one request: the reported
// tier (an unapproved one is unpriced, never standard), the long-context
// tier for the whole request, and cache writes at their own five-minute
// and one-hour prices, net of the read savings.
func TestOptimizationEffectsTiersLongContextAndWrites(t *testing.T) {
	for _, c := range []struct {
		name                string
		row                 store.OptimizationRow
		usd, gross, premium string
		unpriced, unknownW  int64
	}{
		{"priority priced at its own prices", store.OptimizationRow{Model: "m", ServiceTier: "priority", Requests: 1, InputTokens: 1_000_000, CachedInput: 1_000_000}, "1.8", "1.8", "0", 0, 0},
		{"unapproved tier unpriced", store.OptimizationRow{Model: "m", ServiceTier: "flex", Requests: 1, InputTokens: 1_000_000, CachedInput: 1_000_000}, "0", "0", "0", 1, 0},
		{"below the threshold", store.OptimizationRow{Model: "m", Requests: 1, InputTokens: 2_000_000, CachedInput: 1_000_000}, "0.9", "0.9", "0", 0, 0},
		{"above the threshold the long tier prices the reads", store.OptimizationRow{Model: "m", LongContext: true, Requests: 1, InputTokens: 2_000_000, CachedInput: 1_000_000}, "2.7", "2.7", "0", 0, 0},
		{"five-minute writes", store.OptimizationRow{Model: "m", Requests: 1, InputTokens: 1_000_000, CacheWrite: 1_000_000}, "-0.25", "0", "0.25", 0, 0},
		{"one-hour writes", store.OptimizationRow{Model: "m", Requests: 1, InputTokens: 1_000_000, CacheWrite1h: 1_000_000}, "-1", "0", "1", 0, 0},
		{"long-context writes", store.OptimizationRow{Model: "m", LongContext: true, Requests: 1, InputTokens: 2_000_000, CacheWrite1h: 1_000_000}, "-3", "0", "3", 0, 0},
		{"writes outweigh reads: the net effect is negative", store.OptimizationRow{Model: "m", Requests: 1, InputTokens: 1_100_000, CachedInput: 100_000, CacheWrite: 1_000_000}, "-0.16", "0.09", "0.25", 0, 0},
		{"unknown writes at a rate that prices writes", store.OptimizationRow{Model: "m", Requests: 1, InputTokens: 1_000_000, CachedInput: 500_000, CacheWriteUnknown: 1}, "0", "0", "0", 0, 1},
		{"unknown writes at a rate without write prices", store.OptimizationRow{Model: "plain", Requests: 1, InputTokens: 1_000_000, CachedInput: 500_000, CacheWriteUnknown: 1}, "0.45", "0.45", "0", 0, 0},
		{"a write without a write price is unpriced, not input", store.OptimizationRow{Model: "plain", Requests: 1, InputTokens: 1_000_000, CacheWrite: 10}, "0", "0", "0", 1, 0},
		{"priority above the threshold has no approved price", store.OptimizationRow{Model: "m", ServiceTier: "priority", LongContext: true, Requests: 1, InputTokens: 2_000_000, CachedInput: 1}, "0", "0", "0", 1, 0},
		{"a tier asked for and not reported is unpriced", store.OptimizationRow{Model: "plain", ServiceTier: store.UnreportedServiceTier, Requests: 1, InputTokens: 1_000_000, CachedInput: 500_000}, "0", "0", "0", 1, 0},
		{"an unproven side of the threshold is unpriced", store.OptimizationRow{Model: "m", LongContextUnknown: true, Requests: 1, InputTokens: 900, CachedInput: 200, CacheWriteUnknown: 1}, "0", "0", "0", 1, 0},
	} {
		e := effectOf(t, []store.OptimizationRow{c.row}, "provider_prompt_cache")
		if e.EstimatedUSD != c.usd || *e.GrossSavingsUSD != c.gross || *e.WritePremiumUSD != c.premium || e.UnpricedRows != c.unpriced || *e.CacheWriteUnknown != c.unknownW {
			t.Fatalf("%s: %+v gross %s premium %s unknown %d", c.name, e, *e.GrossSavingsUSD, *e.WritePremiumUSD, *e.CacheWriteUnknown)
		}
	}
	// Routing: each model in its own long-context tier. Served below its
	// threshold, 600×$1 + 100×$2; the candidate above its own, 600×$30 + 100×$60.
	routed := effectOf(t, []store.OptimizationRow{{Model: "m", AutoRoute: "auto", RouteBaseline: "big", RouteBaselineLongContext: true, Requests: 1, InputTokens: 600, OutputTokens: 100}}, "auto_routing")
	if routed.EstimatedUSD != "0.0232" || routed.UnpricedRows != 0 {
		t.Fatal(routed)
	}
	// The candidate's side of its threshold is unproven: unpriced.
	if e := effectOf(t, []store.OptimizationRow{{Model: "m", AutoRoute: "auto", RouteBaseline: "big", RouteBaselineLongContextUnknown: true, Requests: 1, InputTokens: 400, OutputTokens: 100}}, "auto_routing"); e.UnpricedRows != 1 || e.EstimatedUSD != "0" {
		t.Fatal(e)
	}
	// The candidate has no priority price: the routed request is unpriced.
	if e := effectOf(t, []store.OptimizationRow{{Model: "m", ServiceTier: "priority", AutoRoute: "auto", RouteBaseline: "big", Requests: 1, InputTokens: 600, OutputTokens: 100}}, "auto_routing"); e.UnpricedRows != 1 || e.EstimatedUSD != "0" {
		t.Fatal(e)
	}
	// Gateway cache: the stored answer's tokens in the reported tier, and
	// in the long-context tier above the threshold.
	if e := effectOf(t, []store.OptimizationRow{{Model: "m", CacheKind: "exact", ServiceTier: "priority", Requests: 1, AvoidedInput: 1_000_000, AvoidedOutput: 1_000_000}}, "gateway_cache"); e.EstimatedUSD != "6" {
		t.Fatal(e)
	}
	if e := effectOf(t, []store.OptimizationRow{{Model: "m", CacheKind: "exact", LongContext: true, Requests: 1, AvoidedInput: 1_000_000, AvoidedOutput: 1_000_000}}, "gateway_cache"); e.EstimatedUSD != "8" {
		t.Fatal(e)
	}
}

// Per-model totals use the same prices; unknown writes make the model
// incomplete, and rows of a baseline captured before body version 2 are
// valued only at a rate that prices no tier, long-context or write.
func TestOptimizationTotalsUnknownWritesAndLegacyRows(t *testing.T) {
	rates := optimizationRatesFixture()
	rows := []store.OptimizationRow{{Model: "m", Requests: 2, InputTokens: 2000, OutputTokens: 100, CachedInput: 500, CacheWrite: 100, CacheWrite1h: 100}}
	got := totalsByModel(rows, optimizationPricer{rates: rates})["m"]
	// 1300×$1 + 500×$0.1 + 100×$1.25 + 100×$2 + 100×$2 per million.
	if got.unpriced || got.unknown != 0 || got.cost.FloatString(6) != "0.001875" {
		t.Fatal(got.unpriced, got.unknown, got.cost.FloatString(6))
	}
	got = totalsByModel([]store.OptimizationRow{{Model: "m", Requests: 2, InputTokens: 2000, OutputTokens: 100, CacheWriteUnknown: 2}}, optimizationPricer{rates: rates})["m"]
	if got.unknown != 2 || got.cost.Sign() != 0 {
		t.Fatal("unknown writes are never zero", got.unknown)
	}
	legacy := optimizationPricer{rates: rates, legacy: true}
	if got = totalsByModel([]store.OptimizationRow{{Model: "m", Requests: 1, InputTokens: 10, OutputTokens: 1}}, legacy)["m"]; !got.unpriced {
		t.Fatal("a legacy row cannot prove the tier or side of a rate that prices them")
	}
	if got = totalsByModel([]store.OptimizationRow{{Model: "plain", Requests: 1, InputTokens: 1_000_000, CachedInput: 1_000_000}}, legacy)["plain"]; got.unpriced || got.cost.FloatString(2) != "0.10" {
		t.Fatal("a legacy row at a rate without tiers is valued as before", got.unpriced, got.cost.FloatString(2))
	}
}
