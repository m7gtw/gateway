package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Manual price precedence: an effective manual price
// book entry wins over the automatic catalogs for what it prices, and says
// it overrode an available automatic price. Three targets cover the three
// cases: a manual price only, a catalog price only, and both.
const precedenceFlatRate = `{"input_cost_per_token":0.000001,"output_cost_per_token":0.000002}`

// precedenceModels are cost map entries for the openai preset, built as
// parsed rows: the same models priced 1 and 2 USD per million tokens.
func precedenceModels(pricing string, ids ...string) []catalogModel {
	models := []catalogModel{}
	for _, id := range ids {
		models = append(models, catalogModel{ID: id, Source: "cost_map", Provider: "openai", Mode: "chat", Pricing: json.RawMessage(pricing)})
	}
	return models
}

func precedencePriceBook(now time.Time) []config.ManualPrice {
	from := now.Add(-time.Hour).UTC().Format(time.RFC3339)
	return []config.ManualPrice{
		{ProviderID: "a", ModelID: "manual-model", InputPerMillion: "3", OutputPerMillion: "4", EffectiveFrom: from, SourceURL: "https://example.com/prices"},
		{ProviderID: "a", ModelID: "both-model", InputPerMillion: "5", OutputPerMillion: "6", EffectiveFrom: from, SourceURL: "https://example.com/prices"},
	}
}

func precedenceConfig(now time.Time) *config.Config {
	openai, _ := config.LookupProviderPreset("openai")
	return &config.Config{
		Features:  map[string]bool{"manual_price_catalog": true, "price_source_cost_map": true},
		Providers: []config.Provider{{ID: "a", Preset: "openai", Protocol: openai.Protocol, BaseURL: openai.BaseURL}},
		Models: []config.Model{{ID: "manual", Targets: []config.Target{{Provider: "a", Model: "manual-model"}}},
			{ID: "catalog", Targets: []config.Target{{Provider: "a", Model: "catalog-model"}}},
			{ID: "both", Targets: []config.Target{{Provider: "a", Model: "both-model"}}}},
		PriceBook: precedencePriceBook(now),
	}
}

func precedenceSnapshot(t *testing.T, now time.Time) catalogSnapshot {
	t.Helper()
	return catalogSnapshot{Source: "cost_map", SourceURL: catalogURLs["cost_map"], FetchedAt: now, Models: precedenceModels(precedenceFlatRate, "catalog-model", "both-model")}
}

func TestManualPriceWinsOverTheCatalog(t *testing.T) {
	now := time.Now()
	feeds := map[string]pricingFeed{"cost_map": {snapshot: precedenceSnapshot(t, now)}}
	got := map[string]resolvedPrice{}
	for _, p := range resolvePrices(precedenceConfig(now), feeds, now) {
		got[p.Alias] = p
	}
	for alias, want := range map[string]struct {
		source, input   string
		manual, overrid bool
	}{
		"manual":  {"manual", "3", true, false},
		"catalog": {"cost_map", "1", false, false},
		"both":    {"manual", "5", true, true},
	} {
		p := got[alias]
		if p.Status != "available" || p.Source != want.source || p.InputPerMillion != want.input || p.Manual != want.manual || p.Override != want.overrid {
			t.Fatalf("%s: %+v", alias, p)
		}
	}
	// The catalog's vote stays visible beside the manual price that won.
	if both := got["both"]; len(both.Votes) != 1 || both.Votes[0].InputPerMillion != "1" || both.FetchedAt != nil || both.Confidence != "manual" {
		t.Fatalf("both: %+v", both)
	}
	// The valuation snapshot carries the markers into the ledger and spans.
	c := precedenceConfig(now)
	rate, reason, _ := resolveValuationRate(c, "both", "a", "both-model", "chat", feeds)
	if reason != "" || rate == nil || rate.Source != "manual" || !rate.Manual || !rate.Override || rate.InputPerMillion != "5" {
		t.Fatalf("valuation rate %+v %q", rate, reason)
	}
	attrs := map[string]any{}
	priceAttrs(attrs, rate)
	if attrs["price.source"] != "manual" || attrs["price.override"] != true || attrs["price.input_per_million"] != "5" {
		t.Fatalf("span price attributes %v", attrs)
	}
	if _, old := attrs["price.manual_fallback"]; old {
		t.Fatal("the old fallback marker is still written")
	}
	rate, _, _ = resolveValuationRate(c, "manual", "a", "manual-model", "chat", feeds)
	attrs = map[string]any{}
	priceAttrs(attrs, rate)
	if attrs["price.source"] != "manual" || attrs["price.override"] != nil {
		t.Fatalf("manual-only span price attributes %v", attrs)
	}
	// A manual entry is the whole price: a catalog's context tier the
	// reader cannot place, for the same model, does not leave the request
	// unresolved as it does for the catalog price alone.
	models := precedenceModels(`{"input_cost_per_token":0.000001,"output_cost_per_token":0.000002,"long_context_input_cost_per_token":0.000003}`, "both-model")
	tieredFeeds := map[string]pricingFeed{"cost_map": {snapshot: catalogSnapshot{Source: "cost_map", SourceURL: catalogURLs["cost_map"], FetchedAt: now, Models: models}}}
	if rate, reason, _ := resolveValuationRate(c, "both", "a", "both-model", "chat", tieredFeeds); reason != "" || rate == nil || !rate.Override || rate.LongContext != nil {
		t.Fatalf("manual over a tiered catalog %+v %q", rate, reason)
	}
	c.PriceBook = nil
	if _, reason, _ := resolveValuationRate(c, "both", "a", "both-model", "chat", tieredFeeds); reason != "tiered_rate_unresolved" {
		t.Fatal("the tiered catalog price alone stopped being checked")
	}
}

func TestValuationUsesTheWinningCatalogContextTier(t *testing.T) {
	now := time.Now()
	c := precedenceConfig(now)
	c.Features["price_source_modelsdev"] = true
	feeds := map[string]pricingFeed{
		"cost_map": {snapshot: catalogSnapshot{Source: "cost_map", FetchedAt: now, Models: precedenceModels(`{"input_cost_per_token":1e-7}`, "catalog-model")}},
		"modelsdev": {snapshot: catalogSnapshot{Source: "modelsdev", FetchedAt: now, Models: []catalogModel{
			{ID: "openai/catalog-model", Provider: "openai", Source: "modelsdev", OutputModalities: []string{"text"},
				Pricing: json.RawMessage(`{"input":0.1,"output":0.5,"context_over_100k":{"input":0.5,"output":2.5}}`)},
		}}},
	}
	rate, reason, _ := resolveValuationRate(c, "catalog", "a", "catalog-model", "chat", feeds)
	if reason != "" || rate == nil || rate.Source != "modelsdev" {
		t.Fatalf("rate %+v, reason %q", rate, reason)
	}
	input, output := int64(100_001), int64(100)
	v := store.EvaluateUsage(store.UsageEvent{Status: 200, InputTokens: &input, OutputTokens: &output}, rate, "")
	if v.AmountUSD == nil || *v.AmountUSD != "0.050250500000000000000000" {
		t.Fatalf("valuation %+v", v)
	}
}

// Through the gateway on PostgreSQL: each request is valued with the price
// that wins, the stored rate snapshot and the request span say where it came
// from, and only the request whose manual entry displaced an available
// catalog price is marked as an override.
func TestManualPricePrecedencePostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","model":"` + body.Model + `","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000000,"completion_tokens":1000000,"total_tokens":2000000}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	s.SetStore(db, 0)
	now := time.Now()
	editLiveConfig(s, func(c *config.Config) {
		openai, _ := config.LookupProviderPreset("openai")
		c.Providers[0].Preset, c.Providers[0].Protocol, c.Providers[0].BaseURL = "openai", openai.Protocol, openai.BaseURL
		for _, f := range []string{"usage_valuation", "usage_analytics", "automatic_price_catalog", "external_model_catalog", "price_source_cost_map", "manual_price_catalog", "span_store"} {
			c.Features[f] = true
		}
		c.PriceBook = precedencePriceBook(now)
	})
	target, _ := url.Parse(upstream.URL)
	s.client = &http.Client{Transport: rewriteHost{target}}
	s.catalogMu.Lock()
	s.catalogCache["cost_map"] = precedenceSnapshot(t, now)
	s.catalogMu.Unlock()
	s.spans = newSpanWriter(s, db, config.SpanStoreWriter{QueueSize: 1024, BatchSize: 100, Flush: 20 * time.Millisecond, MaxConnections: 2})
	s.spans.start()

	cases := []struct {
		model, traceID, source, amount string
		manual, override               bool
	}{
		// One million input and one million output tokens: the amount is the
		// sum of the two per-million rates.
		{"manual-model", "11111111111111111111111111111111", "manual", "7", true, false},
		{"catalog-model", "22222222222222222222222222222222", "cost_map", "3", false, false},
		{"both-model", "33333333333333333333333333333333", "manual", "11", true, true},
	}
	for _, tc := range cases {
		editLiveConfig(s, func(c *config.Config) {
			c.Models[0].Targets = []config.Target{{Provider: c.Providers[0].ID, Model: tc.model}}
		})
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("X-Request-Id", "precedence-"+tc.model)
		r.Header.Set("traceparent", "00-"+tc.traceID+"-00f067aa0ba902b7-01")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", tc.model, w.Code, w.Body.String())
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	report, err := db.UsageValuations(ctx, store.Filter{From: now.Add(-time.Hour), To: now.Add(time.Hour)}, 0, 10)
	if err != nil || len(report.Items) != len(cases) {
		t.Fatalf("valuations %d %v", len(report.Items), err)
	}
	byRequest := map[string]store.ValuationRow{}
	for _, item := range report.Items {
		byRequest[item.RequestID] = item
	}
	for _, tc := range cases {
		item := byRequest["precedence-"+tc.model]
		if item.State != "known" || item.Rate == nil || item.Rate.Source != tc.source || item.Rate.Manual != tc.manual || item.Rate.Override != tc.override {
			t.Fatalf("%s valuation %+v rate %+v", tc.model, item.UsageValuation, item.Rate)
		}
		exactAmount(t, item.AmountUSD, tc.amount)
	}
	// The spans are written in the background: wait until the queue is
	// empty, then until each trace is readable.
	for deadline := time.Now().Add(10 * time.Second); s.spans.snapshot().QueueDepth != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("span queue did not drain")
		}
	}
	for _, tc := range cases {
		var attrs map[string]any
		var readErr error
		for deadline := time.Now().Add(10 * time.Second); attrs == nil && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			trace, err := db.ReadTrace(ctx, tc.traceID, nil)
			if readErr = err; err != nil {
				continue
			}
			for _, sp := range trace.Spans {
				var a map[string]any
				if json.Unmarshal(sp.Attributes, &a) == nil && a["valuation_reason"] != nil {
					attrs = a
				}
			}
		}
		if attrs == nil {
			t.Fatalf("%s: no valued request span (last read: %v)", tc.model, readErr)
		}
		if attrs["price.source"] != tc.source || (attrs["price.override"] == true) != tc.override {
			t.Fatalf("%s span price attributes %v", tc.model, attrs)
		}
		if _, old := attrs["price.manual_fallback"]; old {
			t.Fatalf("%s: the old fallback marker is still written: %v", tc.model, attrs)
		}
	}
}
