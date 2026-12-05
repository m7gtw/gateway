package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
)

func scrape(t *testing.T, s *Server) string {
	t.Helper()
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if w.Code != 200 {
		t.Fatal("scrape", w.Code)
	}
	return w.Body.String()
}

func sampleValue(t *testing.T, text, series string) float64 {
	t.Helper()
	for _, line := range strings.Split(text, "\n") {
		if value, ok := strings.CutPrefix(line, series+" "); ok {
			v, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatal(line)
			}
			return v
		}
	}
	t.Fatalf("missing %s in\n%s", series, text)
	return 0
}

// TestInferenceMetricsObservedOnTheRequestPath drives real requests through
// the handler against mock providers and checks every series: tokens,
// known cost only, time to first token, provider latency, target fallback
// and circuit-breaker state, labeled by configured names only.
func TestInferenceMetricsObservedOnTheRequestPath(t *testing.T) {
	var fail atomic.Bool
	first, second := rateLimitedUpstream(t, &fail), rateLimitedUpstream(t, nil)
	s := pricedFixture(t, first.URL, second.URL)
	c := s.config.Load()
	c.Features["circuit_breaker"] = true
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	post := func(body string) {
		t.Helper()
		req, _ := http.NewRequest("POST", gateway.URL+"/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Request-Id", "req-canary-7f3a")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatal("status", resp.StatusCode)
		}
	}
	// Buffered on a: 9 input and 4 output tokens, valued at 0.000017 USD.
	post(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	// a answers 429, b serves: one target fallback, and a cost the
	// valuation does not know (several sends), so none is counted for b.
	fail.Store(true)
	post(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	// Streamed on a: time to first token.
	post(`{"model":"public","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`)

	text := scrape(t, s)
	if v := sampleValue(t, text, `gateway_tokens_total{provider="b",model="public",type="input"}`); v != 9 {
		t.Fatal("b input tokens", v)
	}
	if v := sampleValue(t, text, `gateway_tokens_total{provider="b",model="public",type="output"}`); v != 4 {
		t.Fatal("b output tokens", v)
	}
	if v := sampleValue(t, text, `gateway_tokens_total{provider="a",model="public",type="input"}`); v != 18 {
		t.Fatal("a input tokens (buffered + stream)", v)
	}
	if v := sampleValue(t, text, `gateway_cost_usd_total{provider="a",model="public"}`); v < 0.0000339 || v > 0.0000341 {
		t.Fatal("known cost", v)
	}
	if strings.Contains(text, `gateway_cost_usd_total{provider="b"`) {
		t.Fatal("an unknown cost was counted")
	}
	if v := sampleValue(t, text, `gateway_time_to_first_token_seconds_count{provider="a",model="public"}`); v != 1 {
		t.Fatal("time to first token is for streams only", v)
	}
	if v := sampleValue(t, text, `gateway_provider_latency_seconds_count{provider="a",model="public",result="response"}`); v != 3 {
		t.Fatal("provider latency observations", v)
	}
	if v := sampleValue(t, text, `gateway_fallbacks_total{model="public",kind="target"}`); v != 1 {
		t.Fatal("target fallbacks", v)
	}
	if v := sampleValue(t, text, `gateway_circuit_breaker_state{provider="a",model="upstream-model",state="closed"}`); v != 1 {
		t.Fatal("breaker state", v)
	}
	// Cardinality: no request ID or key ID, and every label value is a
	// configured name or a fixed word.
	if strings.Contains(text, "req-canary-7f3a") || strings.Contains(text, `"test"`) {
		t.Fatal("an identifier reached a metric label")
	}
	allowed := map[string]bool{"a": true, "b": true, "public": true, "upstream-model": true, telemetry.OverflowLabel: true, "input": true, "output": true, "cached": true, "response": true, "closed": true, "open": true, "half_open": true, "target": true, "context_window": true, "content_policy": true}
	label := regexp.MustCompile(`(\w+)="([^"]*)"`)
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "gateway_tokens_total") && !strings.HasPrefix(line, "gateway_cost_usd_total") && !strings.HasPrefix(line, "gateway_time_to_first_token") && !strings.HasPrefix(line, "gateway_provider_latency") && !strings.HasPrefix(line, "gateway_fallbacks_total") && !strings.HasPrefix(line, "gateway_circuit_breaker_state") {
			continue
		}
		for _, m := range label.FindAllStringSubmatch(line, -1) {
			if m[1] != "le" && !allowed[m[2]] {
				t.Fatalf("unbounded label %s=%q in %s", m[1], m[2], line)
			}
		}
	}
}

// A provider or model that is not in the configuration (a client-sent name,
// a removed entry) is never a label value.
func TestMetricLabelsAreConfiguredNamesOnly(t *testing.T) {
	c := &config.Config{Providers: []config.Provider{{ID: "openai"}}, Models: []config.Model{{ID: "chat"}}}
	if metricProvider(c, "openai") != "openai" || metricModel(c, "chat") != "chat" {
		t.Fatal("configured names must be kept")
	}
	for _, v := range []string{"", "client-supplied", "agent:x", "sk-123"} {
		if metricProvider(c, v) != telemetry.OverflowLabel || metricModel(c, v) != telemetry.OverflowLabel {
			t.Fatal("unconfigured value kept", v)
		}
	}
	// A new configuration snapshot is read again, not served from the cache.
	next := &config.Config{Models: []config.Model{{ID: "client-supplied"}}}
	if metricModel(next, "client-supplied") != "client-supplied" || metricModel(c, "client-supplied") != telemetry.OverflowLabel {
		t.Fatal("label set not bound to its configuration")
	}
	if metricModel(nil, "chat") != telemetry.OverflowLabel {
		t.Fatal("nil configuration")
	}
}

// The semantic fallback counts its kind when it dispatches, and a streamed
// answer relayed from it is one time-to-first-token observation, the inner
// call's, not a second one for the outer request.
func TestSemanticFallbackIsCounted(t *testing.T) {
	refusal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		_, _ = io.WriteString(w, `{"error":{"message":"This model's maximum context length is 10 tokens","code":"context_length_exceeded"}}`)
	}))
	defer refusal.Close()
	s := fixture(t, refusal.URL, rateLimitedUpstream(t, nil).URL)
	c := s.config.Load()
	c.Features["semantic_fallbacks"] = true
	c.Models[0].Targets = c.Models[0].Targets[:1]
	c.Models[0].ContextWindowFallback = "big"
	c.Keys[0].AllowedModels = append(c.Keys[0].AllowedModels, "big")
	c.Models = append(c.Models, config.Model{ID: "big", Targets: []config.Target{{Provider: "b", Model: "upstream-model"}}})
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","stream":true,"messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 || got.Header().Get("X-Gateway-Fallback") != "context_window:big" {
		t.Fatal("fallback not served", got.Code, got.Header())
	}
	text := scrape(t, s)
	if v := sampleValue(t, text, `gateway_fallbacks_total{model="public",kind="context_window"}`); v != 1 {
		t.Fatal("semantic fallback", v)
	}
	if v := sampleValue(t, text, `gateway_time_to_first_token_seconds_count{provider="b",model="big"}`); v != 1 {
		t.Fatal("inner time to first token", v)
	}
	if strings.Count(text, "gateway_time_to_first_token_seconds_count{") != 1 {
		t.Fatal("the relayed fallback answer was observed twice", text)
	}
}

// The remaining budget of each configured policy is read from the shared
// ledger; per-end-user policies (their label space is the clients') are not.
func TestBudgetRemainingGaugePostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s := fixture(t)
	c := s.config.Load()
	c.Features["budget_limits"] = true
	c.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "team_usd", Subject: "team", SubjectID: "platform", BudgetUSD: "2.5", BudgetPeriod: "day"}, {ID: "per_user", Subject: "end_user", SubjectID: "platform", BudgetUSD: "1", BudgetPeriod: "day"}}}
	s.SetStore(db, 0)
	text := scrape(t, s)
	if v := sampleValue(t, text, `gateway_budget_remaining_usd{policy="team_usd"}`); v != 2.5 {
		t.Fatal("remaining budget", v)
	}
	if strings.Contains(text, `policy="per_user"`) {
		t.Fatal("per-end-user policy exported")
	}
	// Off: no read, no series.
	c.Features["budget_limits"] = false
	var out strings.Builder
	s.writeBudgetMetrics(context.Background(), &out, c)
	if out.Len() != 0 {
		t.Fatal("budget series without budget_limits")
	}
}
