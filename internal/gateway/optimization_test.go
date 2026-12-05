package gateway

import (
	"context"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"strings"
	"testing"
	"time"
)

func optRate(in, out, cacheRead string) config.QuotaRate {
	return config.QuotaRate{InputUSDPerMillion: in, OutputUSDPerMillion: out, CacheReadUSDPerMillion: cacheRead, Revision: "r1"}
}

// Each request belongs to one effect class: a cache hit is never also a
// prompt-cache or routing saving, and a served routed request splits into
// the routing difference at full price plus the prompt-cache difference on
// the served model. Missing prices are counted, never valued as zero.
func TestOptimizationEffectsNoDoubleCountingAndUnpriced(t *testing.T) {
	rates := map[string]config.QuotaRate{"cheap": optRate("1", "2", "0.1"), "expensive": optRate("10", "20", "")}
	rows := []store.OptimizationRow{
		{Model: "cheap", CacheKind: "exact", Requests: 10, AvoidedInput: 1_000_000, AvoidedOutput: 1_000_000, CachedInput: 999},
		{Model: "cheap", AutoRoute: "auto", RouteBaseline: "expensive", Requests: 5, InputTokens: 1_000_000, OutputTokens: 1_000_000, CachedInput: 500_000},
		{Model: "unknown", Requests: 3, InputTokens: 10, OutputTokens: 10, CachedInput: 5},
	}
	effects := optimizationEffects(rows, optimizationPricer{rates: rates}, "test")
	got := map[string]optimizationEffect{}
	for _, e := range effects {
		got[e.Effect] = e
	}
	// Cache: 1M in at $1 + 1M out at $2 = $3; its 999 cached tokens are not
	// also a prompt-cache saving.
	if got["gateway_cache"].EstimatedUSD != "3" || got["gateway_cache"].Requests != 10 {
		t.Fatal(got["gateway_cache"])
	}
	// Prompt cache: 500k cached at (1 - 0.1) = $0.45; the unknown model is
	// counted as unpriced.
	if got["provider_prompt_cache"].EstimatedUSD != "0.45" || got["provider_prompt_cache"].UnpricedRows != 3 {
		t.Fatal(got["provider_prompt_cache"])
	}
	// Routing: candidate $30 - served $3 = $27 at full price.
	if got["auto_routing"].EstimatedUSD != "27" || got["auto_routing"].Requests != 5 {
		t.Fatal(got["auto_routing"])
	}
	if got["prompt_compression"].State != "not_measured" || got["reasoning_control"].State != "not_measured" {
		t.Fatal("unmeasured effects must not claim savings")
	}
	// A cache hit without stored usage and a row whose cache reads exceed
	// its input are unpriced, never zero.
	odd := optimizationEffects([]store.OptimizationRow{{Model: "cheap", CacheKind: "exact", Requests: 4, AvoidedUnknown: 4}, {Model: "cheap", Requests: 2, InputTokens: 10, CachedInput: 50}}, optimizationPricer{rates: rates}, "test")
	if odd[0].UnpricedRows != 4 || odd[1].UnpricedRows != 2 || odd[1].EstimatedUSD != "0" {
		t.Fatal(odd[0], odd[1])
	}
	// A routed request whose candidate has no price is unpriced, not zero.
	effects = optimizationEffects([]store.OptimizationRow{{Model: "cheap", AutoRoute: "auto", RouteBaseline: "nowhere", Requests: 2, InputTokens: 1, OutputTokens: 1}}, optimizationPricer{rates: rates}, "test")
	if effects[2].UnpricedRows != 2 || effects[2].EstimatedUSD != "0" {
		t.Fatal(effects[2])
	}
}

func optimizationEvents(t *testing.T, db *store.Store, at time.Time, n int, input, output, cached int64) {
	t.Helper()
	for i := 0; i < n; i++ {
		in, out, c := input, output, cached
		if err := db.Record(context.Background(), store.UsageEvent{At: at, RequestID: "opt", TraceID: strings.Repeat("a", 32), Principal: "app", KeyID: "test", Team: "platform", Operation: "chat", Model: "public", Provider: "provider", Status: 200, InputTokens: &in, OutputTokens: &out, CachedInputTokens: &c}); err != nil {
			t.Fatal(err)
		}
	}
}

// Baselines freeze approved rates and are immutable; a later window is
// valued at the baseline's rates, sparse and changed workloads are never
// compared, and recommendations carry their sample, basis and caveats.
func TestOptimizationBaselineAndReportWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	csrf := strings.Split(cookie, ".")[1]
	s.base.Providers[0].ID = "provider"
	s.base.Models[0].Targets[0].Provider = "provider"
	for _, flag := range []string{"usage_analytics", "optimization_insights"} {
		s.base.Features[flag] = true
	}
	s.base.Storage.DatabaseURLEnv = "TEST_OPT_DB"
	t.Setenv("TEST_OPT_DB", url)
	s.base.Quotas = config.QuotaConfig{Rates: []config.QuotaRate{{ProviderID: "provider", Model: "upstream-model", Connection: config.QuotaConnection(s.base.Providers[0]), InputUSDPerMillion: "1", OutputUSDPerMillion: "2", CacheReadUSDPerMillion: "0.1", Revision: "opt_v1"}}}
	if err := s.base.Validate(); err != nil {
		t.Fatal(err)
	}
	s.SetStore(db, 0)
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Hour)
	baseFrom, baseTo := now.AddDate(0, 0, -20), now.AddDate(0, 0, -10)
	optimizationEvents(t, db, baseFrom.Add(time.Hour), 60, 2000, 100, 0)
	body := `{"name":"before","from":"` + baseFrom.Format(time.RFC3339) + `","to":"` + baseTo.Format(time.RFC3339) + `"}`
	if w := adminProviderRequest(s, "POST", "/api/v1/admin/optimization/baselines", cookie, "bad", body); w.Code != 403 {
		t.Fatal("CSRF", w.Code)
	}
	w := adminProviderRequest(s, "POST", "/api/v1/admin/optimization/baselines", cookie, csrf, body)
	var baseline struct {
		ID   string `json:"id"`
		Body struct {
			Rates map[string]config.QuotaRate `json:"rates"`
		} `json:"body"`
	}
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &baseline) != nil || baseline.Body.Rates["public"].Revision != "opt_v1" {
		t.Fatal("baseline", w.Code, w.Body.String())
	}
	conn := reviewQuotaConnection(t, url)
	for _, statement := range []string{`UPDATE gateway_optimization_baselines SET name='x'`, `DELETE FROM gateway_optimization_baselines`, `TRUNCATE gateway_optimization_baselines`} {
		if _, err := conn.Exec(context.Background(), statement); err == nil || !strings.Contains(err.Error(), "immutable") {
			t.Fatal("baselines must be immutable", statement, err)
		}
	}
	// Window: same workload, now with cached input. A later price change
	// must not move the comparison: it uses the baseline's rates.
	winFrom := now.AddDate(0, 0, -5)
	optimizationEvents(t, db, winFrom.Add(time.Hour), 60, 2000, 100, 1500)
	// The live configuration, which the report reads.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Quotas.Rates[0].InputUSDPerMillion = "100" })
	q := "/api/v1/admin/optimization?baseline_id=" + baseline.ID + "&from=" + winFrom.Format(time.RFC3339) + "&to=" + now.Add(time.Hour).Format(time.RFC3339)
	r := adminGet(s, q, cookie)
	var report struct {
		Basis   string `json:"basis"`
		Applies bool   `json:"applies_changes"`
		Models  []struct {
			Model, State    string
			BaselineCostPer *string `json:"baseline_estimated_usd_per_request"`
			WindowCostPer   *string `json:"window_estimated_usd_per_request"`
		} `json:"models"`
		Effects []struct {
			Effect       string `json:"effect"`
			EstimatedUSD string `json:"estimated_usd"`
		} `json:"effects"`
	}
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &report) != nil || report.Applies || !strings.Contains(report.Basis, baseline.ID) || len(report.Models) != 1 || report.Models[0].State != "comparable" {
		t.Fatal("report", r.Code, r.Body.String())
	}
	// Baseline: 2000 in at $1/M + 100 out at $2/M = $0.0022 per request.
	// Window: 500 in at $1 + 1500 cache reads at $0.1 + 100 out at $2 = $0.00085.
	if *report.Models[0].BaselineCostPer != "0.0022" || *report.Models[0].WindowCostPer != "0.00085" {
		t.Fatal("exact per-request estimates at the baseline's rates", *report.Models[0].BaselineCostPer, *report.Models[0].WindowCostPer)
	}
	// Sparse sample: a window with too few requests is never compared.
	sparse := "/api/v1/admin/optimization?baseline_id=" + baseline.ID + "&from=" + now.Add(2*time.Hour).Format(time.RFC3339) + "&to=" + now.Add(3*time.Hour).Format(time.RFC3339)
	optimizationEvents(t, db, now.Add(2*time.Hour+time.Minute), 3, 2000, 100, 0)
	if r = adminGet(s, sparse, cookie); r.Code != 200 || !strings.Contains(r.Body.String(), `"state":"insufficient_sample"`) || strings.Contains(r.Body.String(), "window_estimated_usd_per_request") {
		t.Fatal("sparse", r.Body.String())
	}
	// Changed workload: ten times longer prompts are not comparable.
	changedFrom := now.Add(4 * time.Hour)
	optimizationEvents(t, db, changedFrom.Add(time.Minute), 60, 20000, 100, 0)
	if r = adminGet(s, "/api/v1/admin/optimization?baseline_id="+baseline.ID+"&from="+changedFrom.Format(time.RFC3339)+"&to="+changedFrom.Add(time.Hour).Format(time.RFC3339), cookie); r.Code != 200 || !strings.Contains(r.Body.String(), `"state":"workload_changed"`) {
		t.Fatal("changed workload", r.Body.String())
	}
	// A window overlapping the baseline compares requests with themselves.
	if o := adminGet(s, "/api/v1/admin/optimization?baseline_id="+baseline.ID+"&from="+baseFrom.Format(time.RFC3339)+"&to="+winFrom.Format(time.RFC3339), cookie); o.Code != 400 || !strings.Contains(o.Body.String(), "window_overlaps_baseline") {
		t.Fatal("overlap", o.Code)
	}
	// The long uncached prompts make a prompt-cache recommendation, with a
	// ceiling, its sample and caveats, and no policy change.
	if !strings.Contains(r.Body.String(), `"kind":"prompt_cache_underused"`) || !strings.Contains(r.Body.String(), `"sample_requests":60`) {
		t.Fatal("recommendation", r.Body.String())
	}
	// A long-context tier buckets the rows by the rate's threshold: the
	// 20,000-token prompts are above 10,000, so the whole request is in the
	// long tier: 60 × 20,000 × ($300 − $30) per million.
	live := s.config.Load()
	live.Quotas.Rates[0].LongContext = &config.QuotaLongContext{ThresholdTokens: 10000, InputUSDPerMillion: "300", OutputUSDPerMillion: "400", CacheReadUSDPerMillion: "30"}
	if r = adminGet(s, "/api/v1/admin/optimization?from="+changedFrom.Format(time.RFC3339)+"&to="+changedFrom.Add(time.Hour).Format(time.RFC3339), cookie); r.Code != 200 || !strings.Contains(r.Body.String(), `"ceiling_usd":"324"`) {
		t.Fatal("long-context ceiling", r.Body.String())
	}
	live.Quotas.Rates[0].LongContext.ThresholdTokens = 20000
	if r = adminGet(s, "/api/v1/admin/optimization?from="+changedFrom.Format(time.RFC3339)+"&to="+changedFrom.Add(time.Hour).Format(time.RFC3339), cookie); r.Code != 200 || !strings.Contains(r.Body.String(), `"ceiling_usd":"119.88"`) {
		t.Fatal("at the threshold the base tier applies", r.Body.String())
	}
	live.Quotas.Rates[0].LongContext = nil
	// Without a baseline the basis says current rates.
	if r = adminGet(s, "/api/v1/admin/optimization", cookie); r.Code != 200 || !strings.Contains(r.Body.String(), "current approved rates") {
		t.Fatal("no baseline", r.Body.String())
	}
	if r = adminGet(s, "/api/v1/admin/optimization?baseline_id=ob_"+strings.Repeat("0", 24), cookie); r.Code != 404 {
		t.Fatal("missing baseline", r.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["optimization_insights"] = false })
	if r = adminGet(s, "/api/v1/admin/optimization", cookie); r.Code != 404 {
		t.Fatal("flag off", r.Code)
	}
	if r = adminGet(s, "/api/v1/admin/optimization/baselines", cookie); r.Code != 404 {
		t.Fatal("baselines with the flag off", r.Code)
	}
	// The stored baseline is kept and applies again when the flag is back on.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["optimization_insights"] = true })
	if r = adminGet(s, q, cookie); r.Code != 200 || !strings.Contains(r.Body.String(), baseline.ID) {
		t.Fatal("baseline after the flag is back on", r.Code, r.Body.String())
	}
	for route, want := range map[string]string{"GET /api/admin/optimization": "quotas:read", "GET /api/admin/optimization/baselines": "quotas:read", "POST /api/admin/optimization/baselines": "quotas:manage"} {
		if controlRoutePermissions[route] != want {
			t.Fatal(route)
		}
	}
}
