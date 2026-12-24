package gateway

import (
	"context"
	"encoding/json"
	"math"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestCachedInputTokensReadsEveryProviderShape(t *testing.T) {
	for raw, want := range map[string]int64{
		`{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens":64}}`: 64,
		`{"input_tokens":100,"input_tokens_details":{"cached_tokens":32}}`:   32,
		`{"input_tokens":10,"cache_read_input_tokens":900}`:                  900,
		`{"promptTokenCount":50,"cachedContentTokenCount":40}`:               40,
		`{"prompt_tokens_details":{"cached_tokens":0}}`:                      0,
	} {
		got := cachedInputTokens(json.RawMessage(raw))
		if got == nil || *got != want {
			t.Fatalf("%s: %v", raw, got)
		}
	}
	for _, raw := range []string{``, `{"prompt_tokens":5}`, `{"cache_read_input_tokens":-3}`, `not json`} {
		if got := cachedInputTokens(json.RawMessage(raw)); got != nil {
			t.Fatalf("%q reported %d cached tokens", raw, *got)
		}
	}
	in, out := usageTokens([]byte(`{"usage":{"prompt_tokens":12,"completion_tokens":3}}`))
	if in == nil || out == nil || *in != 12 || *out != 3 {
		t.Fatal("stored answer tokens", in, out)
	}
	if in, out := usageTokens([]byte(`{"usage":{"input_tokens":7,"output_tokens":-1}}`)); *in != 7 || out != nil {
		t.Fatal("negative counter kept", in, out)
	}
}

func TestStreamUsageCarriesProviderCacheReads(t *testing.T) {
	sse := "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":120,\"completion_tokens\":4,\"prompt_tokens_details\":{\"cached_tokens\":96}}}\n\n" +
		"data: [DONE]\n\n"
	result := copyStreamWithUsage(t.Context(), httptest.NewRecorder(), strings.NewReader(sse), "chat", nil)
	if result.Status != "reported" || result.CachedInputTokens == nil || *result.CachedInputTokens != 96 {
		t.Fatalf("%+v", result)
	}
	anthropic := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"usage\":{\"input_tokens\":5,\"output_tokens\":1,\"cache_read_input_tokens\":2048}}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":9}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	result = copyStreamWithUsage(t.Context(), httptest.NewRecorder(), strings.NewReader(anthropic), "messages", nil)
	if result.Status != "reported" || result.CachedInputTokens == nil || *result.CachedInputTokens != 2048 {
		t.Fatalf("%+v", result)
	}
}

func TestCacheReadPriceInEveryCatalogShape(t *testing.T) {
	for raw, want := range map[string]float64{
		`{"prompt":"0.0000025","input_cache_read":"0.00000125"}`:           1.25,
		`{"input_cost_per_token":3e-6,"cache_read_input_token_cost":3e-7}`: 0.3,
		`{"input":0.15,"output":0.6,"cache_read":0.075}`:                   0.075,
	} {
		got := cacheReadPerMillion(json.RawMessage(raw))
		if got == nil || math.Abs(*got-want) > 1e-9 {
			t.Fatalf("%s: %v", raw, got)
		}
	}
	if cacheReadPerMillion(json.RawMessage(`{"prompt":"0.000001"}`)) != nil {
		t.Fatal("cache read price invented")
	}
}

// Two priced models and one without a price: cheap costs 1/2 per million
// (input/output), premium 10/30.
func savingsFixture() (*Server, *config.Config) {
	c := &config.Config{
		Features:  map[string]bool{"manual_price_catalog": true},
		Providers: []config.Provider{{ID: "p", Protocol: "openai", BaseURL: "https://example.test/v1"}},
		Models: []config.Model{
			{ID: "cheap", Targets: []config.Target{{Provider: "p", Model: "cheap-m"}}},
			{ID: "premium", Targets: []config.Target{{Provider: "p", Model: "premium-m"}}},
			{ID: "unpriced", Targets: []config.Target{{Provider: "p", Model: "unpriced-m"}}},
		},
		PriceBook: []config.ManualPrice{
			{ProviderID: "p", ModelID: "cheap-m", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z"},
			{ProviderID: "p", ModelID: "premium-m", InputPerMillion: "10", OutputPerMillion: "30", EffectiveFrom: "2026-01-01T00:00:00Z"},
		},
	}
	return &Server{}, c
}

func TestSavingsSplitsTheThreeDrivers(t *testing.T) {
	s, c := savingsFixture()
	day := time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)
	rows := []store.SavingsRow{
		// Cache hit on premium: 1M input + 1M output avoided = 40.
		{Day: day, Model: "premium", CacheKind: "semantic", Requests: 2, AvoidedInputTokens: 1_000_000, AvoidedOutputTokens: 1_000_000},
		// Routed to cheap instead of premium: 2M in, 1M out: 50 - 4 = 46.
		{Day: day, Model: "cheap", AutoRoute: "auto", Baseline: "premium", Requests: 3, InputTokens: 2_000_000, OutputTokens: 1_000_000},
		// Prompt caching without a published cache-read price: tokens only.
		{Day: day.AddDate(0, 0, 1), Model: "cheap", Requests: 1, CachedInputTokens: 500},
		// A routed request to a model without a price stays out of the dollars.
		{Day: day.AddDate(0, 0, 1), Model: "unpriced", AutoRoute: "auto", Baseline: "premium", Requests: 4, InputTokens: 10, OutputTokens: 10},
	}
	got := s.buildSavings(c, s.reportPrices(t.Context(), c), "k1", day, day.AddDate(0, 0, 2), rows)
	if got.GatewayCache.SavedUSD != 40 || got.GatewayCache.Requests != 2 || got.GatewayCache.Tokens != 2_000_000 {
		t.Fatalf("gateway cache %+v", got.GatewayCache)
	}
	if got.AutoRouter.SavedUSD != 46 || got.AutoRouter.Requests != 7 || got.AutoRouter.UnpricedRows != 4 {
		t.Fatalf("auto router %+v", got.AutoRouter)
	}
	if got.PromptCaching.SavedUSD != 0 || got.PromptCaching.Tokens != 500 || got.PromptCaching.UnpricedRows != 1 {
		t.Fatalf("prompt caching %+v", got.PromptCaching)
	}
	if got.TotalUSD != 86 || len(got.Days) != 2 || got.Days[0].Day != "2026-10-26" || got.Days[0].AutoRouter.SavedUSD != 46 {
		t.Fatalf("totals %+v", got)
	}
}

func TestSavingsKeepsTieredGroupsUnpricedAndPricesIndividualTurns(t *testing.T) {
	s, c := savingsFixture()
	items := s.reportPrices(t.Context(), c)
	m, _ := c.ResolveModel("premium")
	key := priceKey(m.Targets[0].Provider, m.Targets[0].Model)
	p := items[key]
	p.Source, p.Manual = "cost_map", false
	p.PublishedPricing = json.RawMessage(`{"input_cost_per_token_above_100k_tokens":0.00002,"output_cost_per_token_above_100k_tokens":0.00006}`)
	items[key] = p
	at := time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)
	savings := s.buildSavings(c, items, "k1", at, at.AddDate(0, 0, 1), []store.SavingsRow{
		{Day: at, Model: "premium", CacheKind: "exact", Requests: 2, AvoidedInputTokens: 150_000},
	})
	if savings.GatewayCache.UnpricedRows != 2 || savings.GatewayCache.SavedUSD != 0 {
		t.Fatalf("tiered group %+v", savings.GatewayCache)
	}
	turns := s.buildRouterUsage(c, items, []store.RoutedTurn{
		{At: at, Model: "premium", AutoRoute: "auto", Baseline: "premium", InputTokens: 200_000, OutputTokens: 50_000},
	})
	if len(turns) != 1 || turns[0].PricedTurns != 1 || turns[0].ActualUSD != 7 || turns[0].BaselineUSD != 7 {
		t.Fatalf("long-context turn %+v", turns)
	}
}

func TestRouterUsageBucketsFollowTheSession(t *testing.T) {
	s, c := savingsFixture()
	at := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	n := func(v int64) *int64 { return &v }
	turn := func(sec int, session, model string, cached *int64) store.RoutedTurn {
		return store.RoutedTurn{At: at.Add(time.Duration(sec) * time.Second), SessionID: session, AutoRoute: "auto", Baseline: "premium", Model: model, InputTokens: 1_000_000, OutputTokens: 0, CachedInputTokens: cached}
	}
	turns := []store.RoutedTurn{
		turn(0, "s1", "cheap", n(0)),      // first visit, miss
		turn(10, "s1", "cheap", n(900)),   // same model, hit
		turn(20, "s1", "premium", n(0)),   // first visit, miss
		turn(30, "s1", "cheap", n(800)),   // return, hit
		turn(40, "", "cheap", nil),        // its own session, no counters
		turn(50, "s2", "premium", n(100)), // first visit, hit
	}
	got := s.buildRouterUsage(c, s.reportPrices(t.Context(), c), turns)
	if len(got) != 1 {
		t.Fatal(got)
	}
	u := got[0]
	if u.Turns != 6 || u.Sessions != 3 || u.AvgTurns != 2 || u.AvgSessionSecs != 10 {
		t.Fatalf("sessions %+v", u)
	}
	if u.FirstVisit.Turns != 3 || u.FirstVisit.Hits != 1 || u.SameModel.Turns != 1 || u.SameModel.HitRate != 1 || u.ReturnVisit.Turns != 1 || u.ReturnVisit.Hits != 1 {
		t.Fatalf("buckets %+v %+v %+v", u.FirstVisit, u.SameModel, u.ReturnVisit)
	}
	if u.CacheTurns != 5 || u.CacheHitRate != 0.6 {
		t.Fatalf("hit rate %d %v", u.CacheTurns, u.CacheHitRate)
	}
	// Six turns of 1M input at baseline 10 = 60; actual 4 cheap + 2 premium = 24.
	if u.BaselineUSD != 60 || u.ActualUSD != 24 || u.SavedUSD != 36 || u.SavedPerSession != 12 {
		t.Fatalf("cost %+v", u)
	}
	if len(u.Targets) != 2 || u.Targets[0].Model != "cheap" || u.Targets[0].Turns != 4 {
		t.Fatalf("targets %+v", u.Targets)
	}
}

func TestAutoRouteBaselineIsTheDearestPermittedCandidate(t *testing.T) {
	s, c := savingsFixture()
	a := &config.AutoRoute{Strategy: "complexity", Default: "cheap", Tiers: map[string]string{"simple": "cheap", "complex": "premium", "reasoning": "unpriced"}}
	k := &config.Key{AllowedModels: []string{"cheap", "premium", "unpriced"}}
	if got := s.autoRouteBaseline(c, k, a); got != "premium" {
		t.Fatal(got)
	}
	// A candidate the key may not call is never the baseline.
	k.AllowedModels = []string{"cheap", "unpriced"}
	if got := s.autoRouteBaseline(c, k, a); got != "cheap" {
		t.Fatal(got)
	}
	k.AllowedModels = []string{"unpriced"}
	if got := s.autoRouteBaseline(c, k, a); got != "" {
		t.Fatal("baseline without a price", got)
	}
}

func TestCachedRoutedAnswerCountsOnceAsCache(t *testing.T) {
	s, c := savingsFixture()
	day := time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)
	got := s.buildSavings(c, s.reportPrices(t.Context(), c), "k1", day, day.AddDate(0, 0, 1), []store.SavingsRow{
		{Day: day, Model: "cheap", CacheKind: "exact", AutoRoute: "auto", Baseline: "premium", Requests: 1, AvoidedInputTokens: 1_000_000},
	})
	if got.GatewayCache.Requests != 1 || got.AutoRouter.Requests != 0 || got.TotalUSD != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestExactCacheHitRecordsTheTokensItAvoided(t *testing.T) {
	s := &Server{}
	u := &usageState{}
	r := httptest.NewRequest("POST", "/v1/embeddings", nil)
	r = r.WithContext(context.WithValue(r.Context(), usageContextKey{}, u))
	w := httptest.NewRecorder()
	s.serveExactCacheHit(w, r, &exactCacheSession{hit: &exactCacheEntry{body: []byte(`{"data":[],"usage":{"prompt_tokens":42,"total_tokens":42}}`), contentType: "application/json", provider: "a"}})
	if u.cacheKind != "exact" || u.avoidedInput == nil || *u.avoidedInput != 42 || u.avoidedOutput != nil || u.inputTokens != nil {
		t.Fatalf("%+v", u)
	}
}
