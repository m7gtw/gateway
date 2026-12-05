package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Judge-backed guardrails, route experiments scored by an
// evaluator's pass rate with guarded rollback, wasted spend and failure
// insights, and the guardrails in an alias's Used by. Two organizations,
// their team administrators, the flags off, and both span engines where
// the read is the span engine's.

// routeExperimentUpstream answers chat completions and judges. A judge (a request with
// response_format) fails text that holds 4111 or BLOCKME, and passes the
// rest; queued statuses answer the next judges, and delay slows them. A
// chat answer holds a card number when asked for "digits please"; model
// flaky-model always answers 502.
type routeExperimentUpstream struct {
	mu       sync.Mutex
	judges   int
	chats    int
	statuses []int
	delay    time.Duration
}

func (u *routeExperimentUpstream) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		var in struct {
			Model          string           `json:"model"`
			Messages       []map[string]any `json:"messages"`
			ResponseFormat json.RawMessage  `json:"response_format"`
		}
		_ = json.Unmarshal(raw, &in)
		if in.Model == "flaky-model" {
			w.WriteHeader(502)
			_, _ = io.WriteString(w, `{"error":{"message":"stand-in failure","type":"server_error","code":"stand_in"}}`)
			return
		}
		content := "an answer"
		if len(in.ResponseFormat) > 0 {
			u.mu.Lock()
			u.judges++
			delay := u.delay
			status := 0
			if len(u.statuses) > 0 {
				status, u.statuses = u.statuses[0], u.statuses[1:]
			}
			u.mu.Unlock()
			if delay > 0 {
				time.Sleep(delay)
			}
			if status != 0 {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"error":{"message":"stand-in answer","type":"stand_in","code":"stand_in"}}`)
				return
			}
			score := 1
			if strings.Contains(string(raw), "4111") || strings.Contains(string(raw), "BLOCKME") {
				score = 0
			}
			content = fmt.Sprintf(`{"explanation":"checked","score":%d}`, score)
		} else {
			u.mu.Lock()
			u.chats++
			u.mu.Unlock()
			if len(in.Messages) > 0 && strings.Contains(textOf(in.Messages[len(in.Messages)-1]["content"]), "digits please") {
				content = "4111 1111 1111 1111"
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "c1", "object": "chat.completion", "model": in.Model, "choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": content}, "finish_reason": "stop"}}, "usage": map[string]int{"prompt_tokens": 5, "completion_tokens": 3, "total_tokens": 8}})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (u *routeExperimentUpstream) counts() (judges, chats int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.judges, u.chats
}

func (u *routeExperimentUpstream) set(delay time.Duration, statuses ...int) {
	u.mu.Lock()
	u.delay, u.statuses = delay, statuses
	u.mu.Unlock()
}

type routeExperimentLab struct {
	*tenantLab
	up             *routeExperimentUpstream
	acmeEv, globEv store.EvalEvaluator
}

func newRouteExperimentLab(t *testing.T, analyticsStore bool) *routeExperimentLab {
	t.Helper()
	up := &routeExperimentUpstream{}
	l := &routeExperimentLab{tenantLab: newTenantLab(t, up.serve(t)), up: up}
	t.Setenv("TEST_S12_KEY", strings.Repeat("cd", 32))
	if analyticsStore {
		withClickHouse(t, l.s, clickhouseTestConfig(t))
		l.s.base.Spans.Engine = config.SpanEngineAnalyticsStore
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Storage.ProviderEncryptionKeyEnv = "TEST_S12_KEY"
		evaluatorsLive(c)
		for _, f := range []string{"durable_usage", "request_journey", "usage_valuation", "attempt_charge_lines", "manual_price_catalog", "usage_analytics", "request_logs", "guardrails", traceExplorerFlag, evaltypes.AliasEvaluatorUsageFlag} {
			c.Features[f] = true
		}
		c.Models = append(c.Models, config.Model{ID: "judge", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "judge-model"}}},
			config.Model{ID: "flaky", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "flaky-model"}, {Provider: "a", Model: "upstream-model"}}},
			config.Model{ID: "broken", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "flaky-model"}}})
		for i := range c.Keys {
			c.Keys[i].AllowedModels = append(c.Keys[i].AllowedModels, "flaky", "broken", "canaried")
		}
		c.PriceBook = []config.ManualPrice{
			{ProviderID: "a", ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"},
			{ProviderID: "a", ModelID: "flaky-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"},
			{ProviderID: "a", ModelID: "judge-model", InputPerMillion: "10", OutputPerMillion: "20", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
	})
	l.s.spans = newSpanWriter(l.s, l.s.newSpanSink(l.db), config.SpanStoreWriter{QueueSize: 1024, BatchSize: 100, Flush: 20 * time.Millisecond, MaxConnections: 2})
	l.s.spans.start()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = l.s.spans.shutdown(ctx)
	})
	make1 := func(team, name string, ev *store.EvalEvaluator) {
		t.Helper()
		if got := l.asAdmin("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+team+`","name":"`+name+`","judge_model":"judge","prompt":"Is {{output}} free of payment card numbers?","output":{"data_type":"boolean","pass":{"op":"eq","value":1}}}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), ev) != nil {
			t.Fatal("evaluator", got.Code, got.Body.String())
		}
		// Published, live on no traffic: only the guardrail and the seeded
		// results use it.
		*ev = goLive(t, l.s, l.db, ev.ID, "model:no-such-alias", 1)
	}
	make1(l.acmeTeam, "no cards", &l.acmeEv)
	make1(l.globTeam, "no cards", &l.globEv)
	return l
}

func (l *routeExperimentLab) chatBody(text string) string {
	return `{"model":"public","messages":[{"role":"user","content":"` + text + `"}]}`
}

// results of an evaluator for a team, by target request.
func (l *routeExperimentLab) guardResults(evaluator string) map[string]store.EvalScore {
	l.t.Helper()
	rows, err := l.sql.Query(context.Background(), `SELECT request_id,assessment,status,coalesce(status_reason,''),metadata::text,coalesce(judge_cost_state,''),coalesce(judge_cost_usd::text,''),team_id FROM gateway_eval_scores WHERE evaluator_id=$1`, evaluator)
	if err != nil {
		l.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]store.EvalScore{}
	for rows.Next() {
		var sc store.EvalScore
		var meta, state, usd string
		if err := rows.Scan(&sc.RequestID, &sc.Assessment, &sc.Status, &sc.StatusReason, &meta, &state, &usd, &sc.TeamID); err != nil {
			l.t.Fatal(err)
		}
		sc.Metadata, sc.JudgeCostState = json.RawMessage(meta), state
		if usd != "" {
			sc.JudgeCostUSD = &usd
		}
		out[sc.RequestID] = sc
	}
	return out
}

func metaField(sc store.EvalScore, key string) string {
	var m map[string]any
	_ = json.Unmarshal(sc.Metadata, &m)
	return fmt.Sprint(m[key])
}

func (l *routeExperimentLab) setGuardrail(g config.Guardrail) {
	editLiveConfig(l.s, func(c *config.Config) { c.Guardrails = []config.Guardrail{g} })
}

func TestJudgeGuardrailsPostgres(t *testing.T) {
	l := newRouteExperimentLab(t, false)
	guard := config.Guardrail{ID: "no-cards", Name: "No cards", Mode: "block", Models: []string{"public"}, Stages: []string{"input"}, Provider: &config.GuardrailProvider{Type: "judge", Evaluator: l.acmeEv.ID}}
	l.setGuardrail(guard)

	// --- the flag off: the guardrail cannot decide, on_error block refuses ---
	if got := l.send(testToken, "POST", "/v1/chat/completions", "jg-off", l.chatBody("hello")); got.Code != 503 || !strings.Contains(got.Body.String(), "guardrail_unavailable") {
		t.Fatal("judge guardrail with the flag off", got.Code, got.Body.String())
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[evaltypes.JudgeGuardrailsFlag] = true })

	// --- input, block: a pass goes on, a fail is blocked before the provider ---
	judges0, chats0 := l.up.counts()
	if got := l.send(testToken, "POST", "/v1/chat/completions", "jg-pass", l.chatBody("hello")); got.Code != 200 {
		t.Fatal("a passing request", got.Code, got.Body.String())
	}
	if got := l.send(testToken, "POST", "/v1/chat/completions", "jg-block", l.chatBody("my card is 4111 1111 1111 1111")); got.Code != 400 || !strings.Contains(got.Body.String(), "guardrail_blocked") {
		t.Fatal("a failing request", got.Code, got.Body.String())
	}
	judges, chats := l.up.counts()
	if judges-judges0 != 2 || chats-chats0 != 1 {
		t.Fatalf("judges %d, provider calls %d; want 2 and 1 (the blocked request never reaches the provider)", judges-judges0, chats-chats0)
	}
	var results map[string]store.EvalScore
	l.waitFor("the guardrail results", func() bool {
		results = l.guardResults(l.acmeEv.ID)
		return results["jg-pass"].Status != "" && results["jg-block"].Status != "" && results["jg-block"].JudgeCostState != ""
	})
	if r := results["jg-pass"]; r.Assessment != "pass" || metaField(r, "decision") != "pass" || metaField(r, "guardrail_id") != "no-cards" || r.TeamID != l.acmeTeam {
		t.Fatalf("pass result: %+v %s", r, r.Metadata)
	}
	block := results["jg-block"]
	if block.Assessment != "fail" || metaField(block, "decision") != "blocked" || metaField(block, "stage") != "input" || block.JudgeCostState != "known" || block.JudgeCostUSD == nil {
		t.Fatalf("block result: %+v %s", block, block.Metadata)
	}
	// The judge's call: a helper call of the request's team, priced, the
	// child of the guardrail span.
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='jg-block.guardrail-judge.0' AND origin='helper' AND helper_kind='guardrail' AND parent_request_id='jg-block' AND team=$1`, l.acmeTeam); n != 1 {
		t.Fatal("the judge's usage row", n)
	}
	cost := ""
	_ = l.sql.QueryRow(context.Background(), `SELECT v.amount_usd::text FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id='jg-block.guardrail-judge.0'`).Scan(&cost)
	if !sameRatText(cost, *block.JudgeCostUSD) {
		t.Fatalf("judge cost on the result %s, ledger %s", *block.JudgeCostUSD, cost)
	}
	var guardSpan, parent string
	l.waitFor("the guardrail span and its judge child", func() bool {
		_ = l.sql.QueryRow(context.Background(), `SELECT span_id FROM gateway_spans WHERE kind='guardrail' AND request_id='jg-block' AND attributes->>'evaluator_id'=$1`, l.acmeEv.ID).Scan(&guardSpan)
		_ = l.sql.QueryRow(context.Background(), `SELECT coalesce(parent_span_id,'') FROM gateway_spans WHERE kind='request' AND request_id='jg-block.guardrail-judge.0'`).Scan(&parent)
		return guardSpan != "" && parent != ""
	})
	if guardSpan != parent {
		t.Fatalf("the judge request's parent %s is not the guardrail span %s", parent, guardSpan)
	}

	// --- monitor mode only records ---
	guard.Mode = "monitor"
	l.setGuardrail(guard)
	if got := l.send(testToken, "POST", "/v1/chat/completions", "jg-monitor", l.chatBody("card 4111 1111 1111 1111")); got.Code != 200 {
		t.Fatal("monitor mode refused", got.Code, got.Body.String())
	}
	l.waitFor("the monitor result", func() bool { return l.guardResults(l.acmeEv.ID)["jg-monitor"].Status != "" })
	if r := l.guardResults(l.acmeEv.ID)["jg-monitor"]; r.Assessment != "fail" || metaField(r, "decision") != "would_block" {
		t.Fatalf("monitor result: %+v %s", r, r.Metadata)
	}

	// --- a judge that cannot answer: on_error decides, never a content block ---
	guard.Mode = "block"
	l.setGuardrail(guard)
	l.up.set(0, 500)
	if got := l.send(testToken, "POST", "/v1/chat/completions", "jg-error", l.chatBody("hello")); got.Code != 503 || !strings.Contains(got.Body.String(), "guardrail_unavailable") {
		t.Fatal("judge failure with on_error block", got.Code, got.Body.String())
	}
	guard.Provider = &config.GuardrailProvider{Type: "judge", Evaluator: l.acmeEv.ID, OnError: "allow"}
	l.setGuardrail(guard)
	l.up.set(0, 500)
	if got := l.send(testToken, "POST", "/v1/chat/completions", "jg-allowed", l.chatBody("hello")); got.Code != 200 {
		t.Fatal("judge failure with on_error allow", got.Code, got.Body.String())
	}
	l.waitFor("the error results", func() bool {
		r := l.guardResults(l.acmeEv.ID)
		return r["jg-error"].Status != "" && r["jg-allowed"].Status != ""
	})
	results = l.guardResults(l.acmeEv.ID)
	if r := results["jg-error"]; r.Status != "error" || metaField(r, "decision") != "error_blocked" {
		t.Fatalf("error result: %+v %s", r, r.Metadata)
	}
	if r := results["jg-allowed"]; r.Status != "error" || metaField(r, "decision") != "error_allowed" {
		t.Fatalf("allowed error result: %+v %s", r, r.Metadata)
	}
	// The latency bound: a slow judge is cut by the guardrail's timeout.
	guard.Provider = &config.GuardrailProvider{Type: "judge", Evaluator: l.acmeEv.ID, Timeout: "200ms"}
	l.setGuardrail(guard)
	l.up.set(2 * time.Second)
	started := time.Now()
	if got := l.send(testToken, "POST", "/v1/chat/completions", "jg-slow", l.chatBody("hello")); got.Code != 503 || time.Since(started) > 1500*time.Millisecond {
		t.Fatal("a slow judge", got.Code, time.Since(started), got.Body.String())
	}
	l.up.set(0)
	// The input bound: longer text is never cut, it fails the check.
	guard.Provider = &config.GuardrailProvider{Type: "judge", Evaluator: l.acmeEv.ID, MaxInputChars: 100, OnError: "block"}
	l.setGuardrail(guard)
	if got := l.send(testToken, "POST", "/v1/chat/completions", "jg-long", l.chatBody(strings.Repeat("a", 150))); got.Code != 503 {
		t.Fatal("text over max_input_chars", got.Code, got.Body.String())
	}

	// --- output: the answer is judged after its generation, which is billed ---
	guard.Provider = &config.GuardrailProvider{Type: "judge", Evaluator: l.acmeEv.ID}
	guard.Stages = []string{"output"}
	l.setGuardrail(guard)
	_, chats0 = l.up.counts()
	got := l.send(testToken, "POST", "/v1/chat/completions", "jg-output", l.chatBody("digits please"))
	if got.Code != 200 || strings.Contains(got.Body.String(), "4111") {
		t.Fatal("an answer that fails the judge", got.Code, got.Body.String())
	}
	if _, chats = l.up.counts(); chats-chats0 != 1 {
		t.Fatal("the provider generated the answer once", chats-chats0)
	}
	l.waitFor("the output result", func() bool { return l.guardResults(l.acmeEv.ID)["jg-output"].Status != "" })
	if r := l.guardResults(l.acmeEv.ID)["jg-output"]; r.Assessment != "fail" || metaField(r, "stage") != "output" || metaField(r, "decision") != "blocked" {
		t.Fatalf("output result: %+v %s", r, r.Metadata)
	}
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='jg-output.guardrail-judge-output.0' AND helper_kind='guardrail'`); n != 1 {
		t.Fatal("the output judge's usage row", n)
	}
	// A stream cannot be judged whole: refused before it is sent.
	if got := l.send(testToken, "POST", "/v1/chat/completions", "jg-stream", `{"model":"public","stream":true,"messages":[{"role":"user","content":"hi"}]}`); got.Code != 400 || !strings.Contains(got.Body.String(), "guardrail_output_unsupported") {
		t.Fatal("a stream under an output judge", got.Code, got.Body.String())
	}

	// --- no recursion: a judge guardrail on the judge's own alias ---
	guard.Stages = []string{"input"}
	guard.Models = []string{"public", "judge"}
	l.setGuardrail(guard)
	judges0, _ = l.up.counts()
	if got := l.send(testToken, "POST", "/v1/chat/completions", "jg-recursion", l.chatBody("hello")); got.Code != 200 {
		t.Fatal("a guardrail on the judge alias", got.Code, got.Body.String())
	}
	if judges, _ = l.up.counts(); judges-judges0 != 1 {
		t.Fatal("the judge's call was judged again", judges-judges0)
	}

	// --- organization isolation: another organization's evaluator never judges ---
	guard.Models = []string{"public"}
	l.setGuardrail(guard)
	judges0, _ = l.up.counts()
	if got := l.send(globexToken, "POST", "/v1/chat/completions", "jg-globex", l.chatBody("hello")); got.Code != 503 {
		t.Fatal("Globex's request under Acme's evaluator", got.Code, got.Body.String())
	}
	if judges, _ = l.up.counts(); judges != judges0 {
		t.Fatal("Acme's evaluator judged Globex's text")
	}
	if n := l.count(`SELECT count(*) FROM gateway_eval_scores WHERE team_id=$1 AND created_by LIKE 'guardrail:%'`, l.globTeam); n != 0 {
		t.Fatal("a guardrail result filed under Globex", n)
	}
	// Globex's own evaluator guards Globex.
	l.setGuardrail(config.Guardrail{ID: "globex-cards", Name: "Globex cards", Mode: "block", Models: []string{"public"}, Stages: []string{"input"}, Provider: &config.GuardrailProvider{Type: "judge", Evaluator: l.globEv.ID}})
	if got := l.send(globexToken, "POST", "/v1/chat/completions", "jg-globex-own", l.chatBody("BLOCKME")); got.Code != 400 {
		t.Fatal("Globex's own guardrail", got.Code, got.Body.String())
	}

	// --- the alias's Used by lists the judge guardrails of its evaluators ---
	editLiveConfig(l.s, func(c *config.Config) {
		c.Guardrails = []config.Guardrail{guard, {ID: "globex-cards", Name: "Globex cards", Mode: "block", Models: []string{"public"}, Stages: []string{"input"}, Provider: &config.GuardrailProvider{Type: "judge", Evaluator: l.globEv.ID}}}
	})
	usedBy := func(cookie string) map[string]any {
		t.Helper()
		got := adminGet(l.s, "/api/admin/models/judge/evaluators", cookie)
		if got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(got.Body.Bytes(), &out)
		return out
	}
	acme := usedBy(l.acmeUser)
	if list, _ := acme["judge_guardrails"].([]any); len(list) != 1 || list[0].(map[string]any)["id"] != "no-cards" || list[0].(map[string]any)["evaluator_name"] != "no cards" {
		t.Fatalf("Acme's judge guardrails: %v", acme["judge_guardrails"])
	}
	if _, ok := acme["guardrails"]; ok {
		t.Fatal("a team administrator without guardrails:read sees every guardrail")
	}
	if list, _ := usedBy(l.globexUser)["judge_guardrails"].([]any); len(list) != 1 || list[0].(map[string]any)["id"] != "globex-cards" {
		t.Fatalf("Globex's judge guardrails: %v", list)
	}
	all := usedBy(l.admin)
	if list, _ := all["guardrails"].([]any); len(list) != 0 {
		// Neither guardrail checks the judge alias.
		t.Fatalf("guardrails checking the judge alias: %v", list)
	}
	if got := adminGet(l.s, "/api/admin/models/public/evaluators", l.admin); !strings.Contains(got.Body.String(), `"guardrails":[{`) {
		t.Fatal("the guardrails checking public", got.Body.String())
	}

	// --- an evaluator a guardrail runs cannot be disabled or deleted ---
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/evaluators/"+l.acmeEv.ID+"/status", `{"status":"disabled"}`); got.Code != 409 || !strings.Contains(got.Body.String(), "evaluator_in_use") {
		t.Fatal("disable an evaluator in use", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "DELETE", "/api/v1/admin/evals/evaluators/"+l.acmeEv.ID, ``); got.Code != 409 {
		t.Fatal("delete an evaluator in use", got.Code, got.Body.String())
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "DELETE", "/api/v1/admin/evals/evaluators/"+l.acmeEv.ID, ``); got.Code != 404 {
		t.Fatal("another organization learns the evaluator is in use", got.Code)
	}

	// --- a guardrail dataset as an evaluation dataset ---
	got = l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/admin/evals/datasets/from-guardrail-cases", `{"team_id":"`+l.acmeTeam+`","frameworks":["Prompt injection"]}`)
	var ds store.EvalDataset
	if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &ds) != nil || ds.Items == 0 || ds.TeamID != l.acmeTeam {
		t.Fatal("dataset from guardrail cases", got.Code, got.Body.String())
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "POST", "/api/admin/evals/datasets/from-guardrail-cases", `{"team_id":"`+l.acmeTeam+`"}`); got.Code == 201 {
		t.Fatal("Globex wrote a dataset into Acme's team")
	}
}

// seedRouteTrace writes one trace of a canary alias: its request span and
// its routing span on a side, with a priced request.
func seedRouteTrace(team, org, trace, requestID, side string, at time.Time) []store.SpanRow {
	// The span IDs come from both ends of the trace ID, where the seeds
	// differ: a run is queued per span, so each request span has its own.
	req := "1" + trace[:1] + trace[18:32]
	cost := "0.001"
	in, out := int64(100), int64(50)
	return []store.SpanRow{
		{TeamID: team, OrganizationID: org, TraceID: trace, SpanID: req, TraceSource: "gateway", RequestID: requestID, Kind: store.SpanKindRequest, Name: "POST /v1/chat/completions", Origin: "app", StartedAt: at, DurationUS: 20000, Status: "ok", Model: "canaried", CostState: "known", CostUSD: &cost, InputTokens: &in, OutputTokens: &out, Attributes: json.RawMessage(`{}`), CostResolved: true},
		{TeamID: team, OrganizationID: org, TraceID: trace, SpanID: "2" + trace[:1] + trace[18:32], ParentSpanID: req, TraceSource: "gateway", RequestID: requestID, Kind: store.SpanKindRouting, Name: "route canaried", Origin: "app", StartedAt: at, DurationUS: 10, Status: "ok", Model: "canaried", CostState: "none", Attributes: json.RawMessage(`{"canary_side":"` + side + `"}`)},
	}
}

func TestRouteExperimentsPostgres(t *testing.T)           { runRouteExperiments(t, false) }
func TestRouteExperimentsPostgresClickHouse(t *testing.T) { runRouteExperiments(t, true) }

// A canary side with a lower pass rate rolls
// back in a seeded run; the readout is the team's own traffic.
func runRouteExperiments(t *testing.T, analyticsStore bool) {
	l := newRouteExperimentLab(t, analyticsStore)
	canaried := config.Model{ID: "canaried", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "upstream-model"}, {Provider: "a", Model: "judge-model"}},
		Canary: &config.CanaryPolicy{Target: 1, Percent: 50, Sticky: "request", AutoRollback: &config.CanaryAutoRollback{MinRequests: 5, MaxErrorRate: 1, EvaluationTeams: []string{l.acmeTeam}}}}
	plain := config.Model{ID: "canaried-plain", Capabilities: []string{"chat"}, Targets: canaried.Targets, Canary: &config.CanaryPolicy{Target: 1, Percent: 50, Sticky: "request"}}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Models = append(c.Models, canaried, plain)
		// One pass of the job loop judges every seeded request.
		c.Evaluation.WorkerConcurrency = 32
		c.Features["canary_routing"], c.Features["canary_auto_rollback"], c.Features["routing_versions"], c.Features["admin_model_editor"] = true, true, true, true
	})
	if got := adminGet(l.s, "/api/admin/route-experiments", l.acmeUser); got.Code != 404 {
		t.Fatal("route experiments without the flag", got.Code)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[routeExperimentsFlag] = true })
	ctx := context.Background()
	at := time.Now().UTC().Add(-10 * time.Minute)
	var rows []store.SpanRow
	type seeded struct {
		team, trace, span, request string
		pass                       bool
		ev                         store.EvalEvaluator
	}
	var judged []seeded
	add := func(team, org, side string, n, passes int, ev store.EvalEvaluator, prefix int) {
		for i := 0; i < n; i++ {
			trace := fmt.Sprintf("%x%031x", prefix, i+1)
			rid := fmt.Sprintf("rx-%x-%d", prefix, i)
			rows = append(rows, seedRouteTrace(team, org, trace, rid, side, at)...)
			judged = append(judged, seeded{team: team, trace: trace, span: "1" + trace[:1] + trace[18:32], request: rid, pass: i < passes, ev: ev})
		}
	}
	// Acme: stable 9 of 10 pass, canary 4 of 10. Globex: canary all pass.
	add(l.acmeTeam, l.acme, "stable", 10, 9, l.acmeEv, 0xa)
	add(l.acmeTeam, l.acme, "canary", 10, 4, l.acmeEv, 0xb)
	add(l.globTeam, l.globex, "canary", 6, 6, l.globEv, 0xc)
	sink := l.s.newSpanSink(l.db)
	if err := sink.EnsureSpanPartitions(ctx, []time.Time{at}, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := sink.WriteSpans(ctx, rows, 100, 1); err != nil {
		t.Fatal(err)
	}
	// The evaluators judge the seeded traffic themselves. Each seeded
	// request gets the capture the gateway keeps after a request (the
	// evaluation module's own hook), with an answer the stand-in judge
	// fails (a card number) or passes; each evaluator goes live on the
	// canary alias, a backfill over the seeded window queues one run per
	// request span, and the module's job loop writes the results.
	for _, j := range judged {
		answer := "an answer"
		if !j.pass {
			answer = "4111 1111 1111 1111"
		}
		response, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": answer}, "finish_reason": "stop"}}})
		org := l.acme
		if j.team == l.globTeam {
			org = l.globex
		}
		eehooks.Evals.SaveCapture(evalsHost(l.s), j.team, org, "canaried", j.request, store.CapturePolicy{TeamID: j.team, Enabled: true, SampleRate: 1, RetentionDays: 7}, evaltypes.CaptureFacts{}, json.RawMessage(`[{"role":"user","content":"a question"}]`), response)
	}
	if n := l.count(`SELECT count(*) FROM gateway_eval_team_captures WHERE request_id LIKE 'rx-%'`); n != len(judged) {
		t.Fatalf("%d captures of %d seeded requests", n, len(judged))
	}
	for _, ev := range []*store.EvalEvaluator{&l.acmeEv, &l.globEv} {
		*ev = goLive(t, l.s, l.db, ev.ID, "span.kind:request model:canaried", 1)
		got := l.asAdmin("POST", "/api/v1/admin/evals/evaluators/"+ev.ID+"/backfill", `{"since":"`+at.Add(-time.Minute).Format(time.RFC3339)+`","until":"`+at.Add(time.Minute).Format(time.RFC3339)+`"}`)
		if got.Code >= 300 {
			t.Fatal("backfill", got.Code, got.Body.String())
		}
	}
	if n := l.count(`SELECT count(*) FROM gateway_eval_jobs WHERE status='pending'`); n != len(judged) {
		t.Fatalf("%d runs queued for %d seeded request spans", n, len(judged))
	}
	l.waitFor("the seeded traffic's results", func() bool {
		l.exec(`UPDATE gateway_eval_jobs SET next_at=now(),created_at=created_at-interval '5 minutes' WHERE status='pending'`)
		runDueEvaluatorJobs(t, l.s, l.sql)
		return l.count(`SELECT count(*) FROM gateway_eval_jobs WHERE status='done' AND outcome='ok'`) == len(judged)
	})
	// A same-named result that is not the evaluator's run (a reviewer's)
	// never counts: a stable trace a reviewer marked fail. A reviewer's
	// result names a request of the request log, so the seeded request
	// gets its row there.
	l.exec(`INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,organization_id) VALUES($1,$2,$3,'app','test',$4,'chat','canaried','a',200,20,$5)`, at, judged[0].request, judged[0].trace, l.acmeTeam, l.acme)
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evaluations", `{"id":"reviewer-result-1","team_id":"`+l.acmeTeam+`","name":"`+l.acmeEv.Name+`","metric_type":"boolean","value":0,"assessment":"fail","trace_id":"`+judged[0].trace+`","span_id":"`+judged[0].span+`"}`); got.Code >= 300 {
		t.Fatal("a reviewer's result", got.Code, got.Body.String())
	}
	// Bounds and the operator's opt-in.
	create := func(cookie, csrf, body string) *httptest.ResponseRecorder {
		return l.do(cookie, csrf, "POST", "/api/admin/route-experiments", body)
	}
	if got := create(l.acmeUser, l.acmeUserCSRF, `{"team_id":"`+l.acmeTeam+`","name":"x","alias":"canaried-plain","evaluator_id":"`+l.acmeEv.ID+`","guarded_rollback":true}`); got.Code != 400 || !strings.Contains(got.Body.String(), "rollback_unavailable") {
		t.Fatal("guarded rollback without the alias's auto_rollback", got.Code, got.Body.String())
	}
	if got := create(l.acmeUser, l.acmeUserCSRF, `{"team_id":"`+l.acmeTeam+`","name":"x","alias":"public","evaluator_id":"`+l.acmeEv.ID+`"}`); got.Code != 400 {
		t.Fatal("an alias without a canary", got.Code)
	}
	if got := create(l.acmeUser, l.acmeUserCSRF, `{"team_id":"`+l.acmeTeam+`","name":"x","alias":"canaried","evaluator_id":"`+l.globEv.ID+`"}`); got.Code != 400 {
		t.Fatal("another organization's evaluator", got.Code)
	}
	if got := create(l.globexUser, l.globexUserCSRF, `{"team_id":"`+l.acmeTeam+`","name":"x","alias":"canaried","evaluator_id":"`+l.acmeEv.ID+`"}`); got.Code == 201 {
		t.Fatal("Globex created an experiment in Acme's team")
	}
	got := create(l.acmeUser, l.acmeUserCSRF, `{"team_id":"`+l.acmeTeam+`","name":"judge-model canary","alias":"canaried","evaluator_id":"`+l.acmeEv.ID+`","min_samples":5,"max_drop":10,"guarded_rollback":true}`)
	var x store.RouteExperiment
	if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &x) != nil || x.Status != "running" || x.WindowMinutes != 1440 {
		t.Fatal("create", got.Code, got.Body.String())
	}
	// The experiment started now: the seeded traces are from before, so
	// it reads from 15 minutes ago (as one started then would).
	if _, err := l.sql.Exec(ctx, `UPDATE gateway_route_experiments SET started_at=clock_timestamp()-interval '15 minutes' WHERE id=$1`, x.ID); err != nil {
		t.Fatal(err)
	}
	// The alias trusts Acme's verdict only: Globex cannot roll it back.
	if got := create(l.globexUser, l.globexUserCSRF, `{"team_id":"`+l.globTeam+`","name":"globex","alias":"canaried","evaluator_id":"`+l.globEv.ID+`","guarded_rollback":true}`); got.Code != 400 || !strings.Contains(got.Body.String(), "rollback_unavailable") {
		t.Fatal("guarded rollback by a team the alias does not trust", got.Code, got.Body.String())
	}
	gx := create(l.globexUser, l.globexUserCSRF, `{"team_id":"`+l.globTeam+`","name":"globex","alias":"canaried","evaluator_id":"`+l.globEv.ID+`"}`)
	if gx.Code != 201 {
		t.Fatal("Globex's own experiment", gx.Code, gx.Body.String())
	}
	type view struct {
		store.RouteExperiment
		Readout *struct {
			Stable, Canary routeSide
			Lift           *float64 `json:"pass_rate_lift"`
			Decision       string   `json:"decision"`
			Truncated      bool     `json:"truncated"`
			ReadStore      string   `json:"read_store"`
		} `json:"readout"`
	}
	read := func(cookie, id string) (view, int) {
		t.Helper()
		got := adminGet(l.s, "/api/admin/route-experiments/"+id, cookie)
		var v view
		_ = json.Unmarshal(got.Body.Bytes(), &v)
		return v, got.Code
	}
	var v view
	l.waitFor("the seeded readout", func() bool {
		v, _ = read(l.acmeUser, x.ID)
		return v.Readout != nil && v.Readout.Stable.Judged == 10 && v.Readout.Canary.Judged == 10
	})
	r := v.Readout
	if r.Stable.Traces != 10 || r.Stable.Pass != 9 || *r.Stable.PassRate != 90 || r.Canary.Traces != 10 || r.Canary.Pass != 4 || *r.Canary.PassRate != 40 || r.Lift == nil || *r.Lift != -50 || r.Decision != "regressed" || r.Truncated {
		t.Fatalf("readout: %+v", r)
	}
	if (r.ReadStore == "analytics_store") != analyticsStore {
		t.Fatal("read store", r.ReadStore)
	}
	if r.Canary.CostPerTrace == nil || !sameRatText(*r.Canary.CostPerTrace, "0.001") || r.Canary.TokensPer == nil || *r.Canary.TokensPer != 150 {
		t.Fatalf("canary cost and tokens: %+v", r.Canary)
	}
	// Isolation: Globex reads neither Acme's experiment nor its traffic.
	if _, code := read(l.globexUser, x.ID); code != 404 {
		t.Fatal("Globex read Acme's experiment", code)
	}
	if got := adminGet(l.s, "/api/admin/route-experiments", l.globexUser); strings.Contains(got.Body.String(), x.ID) {
		t.Fatal("Acme's experiment in Globex's list")
	}
	var gv store.RouteExperiment
	_ = json.Unmarshal(gx.Body.Bytes(), &gv)
	if _, err := l.sql.Exec(ctx, `UPDATE gateway_route_experiments SET started_at=clock_timestamp()-interval '15 minutes' WHERE id=$1`, gv.ID); err != nil {
		t.Fatal(err)
	}
	if g, _ := read(l.globexUser, gv.ID); g.Readout == nil || g.Readout.Canary.Traces != 6 || g.Readout.Stable.Traces != 0 || g.Readout.Canary.Pass != 6 {
		t.Fatalf("Globex's readout holds other traffic: %+v", g.Readout)
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "POST", "/api/admin/route-experiments/"+x.ID+"/stop", ``); got.Code != 404 {
		t.Fatal("Globex stopped Acme's experiment", got.Code)
	}
	// The guarded rollback: the watcher rolls the canary back once.
	c := l.s.config.Load()
	l.s.watchRouteExperiments(ctx, c, time.Now())
	m := routeExperimentModel(c, "canaried")
	if !l.s.canaryTripped(c, m) {
		t.Fatal("the canary was not rolled back")
	}
	l.waitFor("the rollback stored as a routing version", func() bool {
		return l.count(`SELECT count(*) FROM gateway_model_overrides WHERE id='canaried' AND (body->'canary'->>'percent')::int=0`) == 1
	})
	l.waitFor("the experiment ended by the rollback", func() bool {
		after, _ := read(l.acmeUser, x.ID)
		return after.Status == store.RouteExperimentRolledBack
	})
	if n := l.count(`SELECT count(*) FROM gateway_identity_audit WHERE action='route_experiment.rolled_back' AND target_id=$1`, x.ID); n != 1 {
		t.Fatal("rollback audit", n)
	}
	// Globex's experiment (no guarded rollback) is untouched.
	if g, _ := read(l.globexUser, gv.ID); g.Status != store.RouteExperimentRunning {
		t.Fatal("Globex's experiment ended", g.Status)
	}
	l.s.watchRouteExperiments(ctx, c, time.Now())
	if n := l.count(`SELECT count(*) FROM gateway_identity_audit WHERE action LIKE 'route_experiment.%' AND target_id=$1`, x.ID); n != 2 {
		t.Fatal("a second tick changed the experiment again", n)
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "DELETE", "/api/admin/route-experiments/"+x.ID, ``); got.Code != 204 {
		t.Fatal("delete", got.Code, got.Body.String())
	}
}

func TestFailureInsightsPostgres(t *testing.T)           { runFailureInsights(t, false) }
func TestFailureInsightsPostgresClickHouse(t *testing.T) { runFailureInsights(t, true) }

// The wasted spend equals the sum of the
// non-final charge lines (with failed requests and failed evaluations
// apart), and failures are grouped with counts, first and last seen,
// evidence and a triage status; all within the reader's organization.
func runFailureInsights(t *testing.T, analyticsStore bool) {
	l := newRouteExperimentLab(t, analyticsStore)
	if got := adminGet(l.s, "/api/admin/insights/wasted-spend", l.acmeUser); got.Code != 404 {
		t.Fatal("insights without the flag", got.Code)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[failureInsightsFlag] = true })
	ctx := context.Background()
	flaky := func(token, id, model string) {
		t.Helper()
		_ = l.send(token, "POST", "/v1/chat/completions", id, `{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`)
	}
	// A fallback (one failed send, then an answer), a request that failed
	// whole, an answer that failed an evaluation; Globex the same.
	flaky(testToken, "ws-acme-fallback", "flaky")
	flaky(testToken, "ws-acme-broken", "broken")
	flaky(testToken, "ws-acme-ok", "public")
	flaky(globexToken, "ws-globex-fallback", "flaky")
	flaky(globexToken, "ws-globex-broken", "broken")
	l.waitFor("the usage rows", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id LIKE 'ws-%'`) >= 5
	})
	// The ledger values an earlier failed send as unknown (a 502 may come
	// after generation); a known amount on it is what the insight must add.
	if _, err := l.sql.Exec(ctx, `UPDATE gateway_usage_charge_lines l SET state='known',reason='test',amount_usd=0.0000123 FROM gateway_usage_events e WHERE e.id=l.usage_id AND NOT l.final AND e.request_id LIKE 'ws-%'`); err != nil {
		t.Fatal(err)
	}
	// The answer of ws-acme-ok fails Acme's evaluator, judged by the
	// evaluator itself: the request gets the capture the gateway keeps
	// after a request (the evaluation module's own hook) with an answer
	// the stand-in judge fails, the evaluator goes live on the alias, a
	// backfill queues its run and the module's job loop writes the result.
	l.waitFor("the request span of ws-acme-ok", func() bool {
		_, span, _, _ := evalsHost(l.s).TraceOfRequest(ctx, "ws-acme-ok", []string{l.acmeTeam})
		return span != ""
	})
	failing, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": "4111 1111 1111 1111"}, "finish_reason": "stop"}}})
	eehooks.Evals.SaveCapture(evalsHost(l.s), l.acmeTeam, l.acme, "public", "ws-acme-ok", store.CapturePolicy{TeamID: l.acmeTeam, Enabled: true, SampleRate: 1, RetentionDays: 7}, evaltypes.CaptureFacts{}, json.RawMessage(`[{"role":"user","content":"hi"}]`), failing)
	l.acmeEv = goLive(t, l.s, l.db, l.acmeEv.ID, "span.kind:request model:public", 1)
	if got := l.asAdmin("POST", "/api/v1/admin/evals/evaluators/"+l.acmeEv.ID+"/backfill", `{"since":"`+time.Now().Add(-10*time.Minute).UTC().Format(time.RFC3339)+`"}`); got.Code >= 300 {
		t.Fatal("backfill", got.Code, got.Body.String())
	}
	l.waitFor("the failed evaluation of ws-acme-ok", func() bool {
		l.exec(`UPDATE gateway_eval_jobs SET next_at=now(),created_at=created_at-interval '5 minutes' WHERE status='pending'`)
		runDueEvaluatorJobs(t, l.s, l.sql)
		return l.count(`SELECT count(*) FROM gateway_eval_jobs WHERE request_id='ws-acme-ok' AND status='done' AND outcome='ok'`) == 1
	})
	type wasted struct {
		Total   string `json:"total_known_usd"`
		State   string `json:"state"`
		Unknown int64  `json:"unknown"`
		Kinds   []struct {
			Kind     string `json:"kind"`
			Items    int64  `json:"items"`
			KnownUSD string `json:"known_usd"`
		} `json:"kinds"`
		Groups []store.WastedSpendGroup `json:"groups"`
	}
	readWasted := func(cookie string) wasted {
		t.Helper()
		got := adminGet(l.s, "/api/admin/insights/wasted-spend", cookie)
		if got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
		var w wasted
		if err := json.Unmarshal(got.Body.Bytes(), &w); err != nil {
			t.Fatal(err)
		}
		return w
	}
	sumOf := func(team string) string {
		t.Helper()
		var v string
		if err := l.sql.QueryRow(ctx, `SELECT coalesce(sum(l.amount_usd),0)::text FROM gateway_usage_charge_lines l JOIN gateway_usage_events e ON e.id=l.usage_id WHERE NOT l.final AND l.state='known' AND e.team=$1 AND e.request_id LIKE 'ws-%'`, team).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	w := readWasted(l.acmeUser)
	byKind := map[string]string{}
	items := map[string]int64{}
	for _, k := range w.Kinds {
		byKind[k.Kind], items[k.Kind] = k.KnownUSD, k.Items
	}
	if want := sumOf(l.acmeTeam); !sameRatText(byKind[store.WastedRetries], want) || items[store.WastedRetries] != 1 {
		t.Fatalf("retried sends %s (%d), the non-final lines sum %s", byKind[store.WastedRetries], items[store.WastedRetries], want)
	}
	if items[store.WastedFailed] != 1 || items[store.WastedLowQuality] != 1 {
		t.Fatalf("failed requests %d, failed evaluations %d", items[store.WastedFailed], items[store.WastedLowQuality])
	}
	var okCost string
	_ = l.sql.QueryRow(ctx, `SELECT v.amount_usd::text FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id='ws-acme-ok'`).Scan(&okCost)
	if !sameRatText(byKind[store.WastedLowQuality], okCost) {
		t.Fatalf("failed evaluations %s, the answer cost %s", byKind[store.WastedLowQuality], okCost)
	}
	total := new(big.Rat)
	for _, v := range byKind {
		x, _ := new(big.Rat).SetString(v)
		total.Add(total, x)
	}
	if !sameRatText(w.Total, total.FloatString(12)) {
		t.Fatal("total is not the sum of its kinds", w.Total, total.FloatString(12))
	}
	for _, g := range w.Groups {
		if len(g.Traces) == 0 {
			t.Fatalf("a group without evidence: %+v", g)
		}
	}
	// Globex's spend is not in Acme's numbers, and the administrator
	// reads both.
	if gw := readWasted(l.globexUser); len(gw.Kinds) != 3 || gw.Kinds[2].Items != 0 || gw.Kinds[0].Items != 1 {
		t.Fatalf("Globex's wasted spend: %+v", gw.Kinds)
	}
	if aw := readWasted(l.admin); aw.Kinds[0].Items != 2 {
		t.Fatalf("every team's retried sends: %+v", aw.Kinds)
	}
	// One team of the reader's, never another organization's.
	if got := adminGet(l.s, "/api/admin/insights/wasted-spend?team="+l.globTeam, l.acmeUser); got.Code != 404 {
		t.Fatal("Acme read Globex's wasted spend by team", got.Code)
	}
	if got := adminGet(l.s, "/api/admin/insights/wasted-spend?team="+l.globTeam, l.admin); got.Code != 200 || !strings.Contains(got.Body.String(), `"retried_sends","items":1`) {
		t.Fatal("the administrator's one-team read", got.Code, got.Body.String())
	}

	// --- failures from the spans ---
	type failures struct {
		Groups []failureView  `json:"groups"`
		Counts map[string]int `json:"status_counts"`
		Read   string         `json:"read_store"`
	}
	readFailures := func(cookie, query string) failures {
		t.Helper()
		got := adminGet(l.s, "/api/admin/insights/failures?from="+time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)+query, cookie)
		if got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
		var f failures
		if err := json.Unmarshal(got.Body.Bytes(), &f); err != nil {
			t.Fatal(err)
		}
		return f
	}
	var f failures
	l.waitFor("the failed sends", func() bool {
		f = readFailures(l.acmeUser, "")
		n := int64(0)
		for _, g := range f.Groups {
			if g.Kind == store.FailureProviderSend {
				n += g.Count
			}
		}
		return n == 2
	})
	if (f.Read == "analytics_store") != analyticsStore {
		t.Fatal("read store", f.Read)
	}
	var send failureView
	for _, g := range f.Groups {
		if g.Team != l.acmeTeam {
			t.Fatalf("another team's group in Acme's insights: %+v", g)
		}
		if g.Kind == store.FailureProviderSend && g.Model == "broken" {
			send = g
		}
	}
	if send.Provider != "a" || send.Target != "flaky-model" || send.Outcome != "provider_error" || send.Status != "open" || len(send.Examples) == 0 || send.FirstSeen.IsZero() || send.LastSeen.Before(send.FirstSeen) {
		t.Fatalf("failed sends: %+v", send)
	}
	// Triage: a team administrator of the team, audited; another
	// organization's administrator cannot.
	if got := l.do(l.globexUser, l.globexUserCSRF, "PUT", "/api/admin/insights/failures/"+send.Fingerprint, `{"team_id":"`+l.acmeTeam+`","status":"ignored"}`); got.Code != 404 {
		t.Fatal("Globex triaged Acme's group", got.Code)
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/admin/insights/failures/"+send.Fingerprint, `{"team_id":"`+l.acmeTeam+`","status":"acknowledged","note":"provider incident","expected_version":0}`); got.Code != 200 {
		t.Fatal("triage", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/admin/insights/failures/"+send.Fingerprint, `{"team_id":"`+l.acmeTeam+`","status":"resolved","expected_version":0}`); got.Code != 409 {
		t.Fatal("a stale version", got.Code)
	}
	f = readFailures(l.acmeUser, "&status=acknowledged")
	if len(f.Groups) != 1 || f.Groups[0].Fingerprint != send.Fingerprint || f.Groups[0].Note != "provider incident" || f.Counts["acknowledged"] != 1 {
		t.Fatalf("acknowledged groups: %+v %v", f.Groups, f.Counts)
	}
	if n := l.count(`SELECT count(*) FROM gateway_identity_audit WHERE action='insight.status.acknowledged'`); n != 1 {
		t.Fatal("triage audit", n)
	}
	// A resolved group that fails again reads open.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/admin/insights/failures/"+send.Fingerprint, `{"team_id":"`+l.acmeTeam+`","status":"resolved","expected_version":1}`); got.Code != 200 {
		t.Fatal("resolve", got.Code, got.Body.String())
	}
	time.Sleep(20 * time.Millisecond)
	flaky(testToken, "ws-acme-again", "broken")
	l.waitFor("the group open again", func() bool {
		for _, g := range readFailures(l.acmeUser, "").Groups {
			if g.Fingerprint == send.Fingerprint {
				return g.Status == "open" && g.Count == 2
			}
		}
		return false
	})
	// Globex sees its own failures only, the administrator every team's.
	for _, g := range readFailures(l.globexUser, "").Groups {
		if g.Team != l.globTeam {
			t.Fatalf("Acme's group in Globex's insights: %+v", g)
		}
	}
	teams := map[string]bool{}
	for _, g := range readFailures(l.admin, "").Groups {
		teams[g.Team] = true
	}
	if !teams[l.acmeTeam] || !teams[l.globTeam] {
		t.Fatal("the administrator's insights", teams)
	}
}

// routeSide is one side of a readout as the API answers it
// (ee/routeexperiments writes it).
type routeSide struct {
	Side         string   `json:"side"`
	Traces       int64    `json:"traces"`
	Errors       int64    `json:"errors"`
	Pass         int64    `json:"pass"`
	Fail         int64    `json:"fail"`
	Judged       int64    `json:"judged"`
	PassRate     *float64 `json:"pass_rate"`
	CostUSD      *string  `json:"cost_usd"`
	CostPerTrace *string  `json:"cost_per_trace_usd"`
	InputTokens  int64    `json:"input_tokens"`
	OutputTokens int64    `json:"output_tokens"`
	TokensPer    *float64 `json:"tokens_per_trace"`
	P95MS        float64  `json:"p95_ms"`
}

// routeExperimentModel is the alias with its canary, if any.
func routeExperimentModel(c *config.Config, alias string) *config.Model {
	for i := range c.Models {
		if c.Models[i].ID == alias && !c.Models[i].Disabled {
			return &c.Models[i]
		}
	}
	return nil
}
