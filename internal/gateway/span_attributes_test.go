package gateway

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Attributes of the stored spans, each checked where it is produced.

func spanAttrs(t *testing.T, r store.SpanRow) map[string]any {
	t.Helper()
	out := map[string]any{}
	if len(r.Attributes) > 0 {
		if err := json.Unmarshal(r.Attributes, &out); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func spanEvents(t *testing.T, r store.SpanRow) []spanEvent {
	t.Helper()
	var out []spanEvent
	if len(r.Events) > 0 {
		if err := json.Unmarshal(r.Events, &out); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// A fallback request: each attempt is named as its OTLP span, carries the
// generation parameters the client sent, the failed one an attempt_failed
// event with its status, the next one the reason it was made; the final
// answered attempt has its ttfb. Every log line of the request names the
// identity hierarchy.
func TestSpanAttemptsExplainFallbackAndParameters(t *testing.T) {
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer failing.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(genAIAnswer))
	}))
	defer upstream.Close()
	s := fixture(t, failing.URL, upstream.URL)
	var logs lockedBuffer
	s.log = telemetry.WithContextLogger(slog.New(slog.NewJSONHandler(&logs, nil)))
	c := s.config.Load()
	c.Features["span_store"] = true
	c.Keys[0].Team = "team-a"
	s.spans = newSpanWriter(s, &recordingSpanSink{}, config.SpanStoreWriter{QueueSize: 64, BatchSize: 1, Flush: time.Second, MaxConnections: 1})
	rec, w := finishedSpans(t, s, `{"model":"public","temperature":0,"max_tokens":40,"top_p":1,"seed":7,"reasoning_effort":"low","messages":[{"role":"user","content":"secret prompt"}]}`, nil)
	if w.Code != 200 || rec == nil {
		t.Fatal(w.Code, w.Body.String())
	}
	rows := buildSpanRows(rec, c.Spans.Effective())
	first, second := rows[2], rows[3]
	if first.Name != "chat upstream-model" || second.Name != "chat upstream-model" {
		t.Fatalf("attempt names %q %q: the OTLP attempt span is named \"chat upstream-model\"", first.Name, second.Name)
	}
	a1, a2 := spanAttrs(t, first), spanAttrs(t, second)
	for _, a := range []map[string]any{a1, a2} {
		if a["gen_ai.request.temperature"] != 0.0 || a["gen_ai.request.max_tokens"] != 40.0 || a["gen_ai.request.top_p"] != 1.0 || a["gen_ai.request.seed"] != 7.0 || a["gateway.request.reasoning_effort"] != "low" {
			t.Fatalf("request parameters %v", a)
		}
	}
	if _, ok := a1["ttfb_ms"]; ok {
		t.Fatal("a failed attempt has no ttfb", a1)
	}
	if _, ok := a2["ttfb_ms"]; !ok {
		t.Fatal("the answered final attempt carries its ttfb", a2)
	}
	if a2["fallback_reason"] != "http_500" || a1["fallback_reason"] != nil {
		t.Fatalf("fallback reasons %v %v", a1, a2)
	}
	e1, e2 := spanEvents(t, first), spanEvents(t, second)
	if len(e1) != 1 || e1[0].Name != "attempt_failed" || e1[0].Attributes["http_status"] != 500.0 || e1[0].Attributes["outcome"] != "provider_error" {
		t.Fatalf("failed attempt events %+v", e1)
	}
	if len(e2) != 1 || e2[0].Name != "fallback" || e2[0].Attributes["reason"] != "http_500" {
		t.Fatalf("next attempt events %+v", e2)
	}
	if strings.Contains(string(first.Attributes)+string(first.Events)+string(second.Attributes), "secret prompt") {
		t.Fatal("content reached a span")
	}
	text := logs.text()
	if strings.Contains(text, "secret prompt") {
		t.Fatal("content reached a log line")
	}
	attempts := 0
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		if m["request_id"] == nil {
			continue
		}
		if m["key_id"] != "test" || m["principal"] != "app" || m["team"] != "team-a" || m["trace_id"] == nil {
			t.Fatalf("log line without the identity hierarchy: %s", line)
		}
		if m["msg"] == "upstream_attempt" {
			attempts++
		}
	}
	if attempts != 2 {
		t.Fatalf("upstream_attempt lines %d", attempts)
	}
}

// The request span of a refusal, a relayed provider error, a quota
// refusal, a skipped target and an ignored traceparent.
func TestSpanRequestEventsAndStatus(t *testing.T) {
	p := config.SpanStorePolicy{MaxAttributeBytes: 4096}
	refused := sealedRecorder("team-a")
	refused.req.status, refused.req.errorCode, refused.req.organization = 403, "model_forbidden", "org-1"
	refused.traceparentIgnored = true
	rows := buildSpanRows(refused, p)
	if rows[0].Status != "error" || rows[0].OrganizationID != "org-1" {
		t.Fatalf("a gateway refusal is an error of the request: %+v", rows[0])
	}
	ev := spanEvents(t, rows[0])
	names := []string{}
	for _, e := range ev {
		names = append(names, e.Name)
	}
	if strings.Join(names, ",") != "traceparent_ignored,refused" || ev[1].Attributes["error_code"] != "model_forbidden" {
		t.Fatalf("refusal events %+v", ev)
	}
	if spanAttrs(t, rows[0])["traceparent"] != "ignored_malformed" {
		t.Fatal("ignored traceparent attribute", string(rows[0].Attributes))
	}

	relayed := sealedRecorder("team-a")
	relayed.sealed = false
	relayed.req.status = 500
	relayed.attempts = 1
	relayed.add(spanStep{kind: stepAttempt, sent: true, failed: true, attempt: 1, status: 500, startNS: time.Now().UnixNano(), a: "a", b: "m", f: "chat", genaiName: true})
	rows = buildSpanRows(relayed, p)
	if rows[0].ErrorCode != "upstream_http_error" || rows[0].Status != "error" {
		t.Fatalf("relayed provider 500: %+v", rows[0])
	}

	quota := sealedRecorder("team-a")
	quota.sealed = false
	quota.req.status, quota.req.errorCode = 429, "quota_exceeded"
	quota.add(spanStep{kind: stepQuota, startNS: time.Now().UnixNano(), a: "tiny-budget", b: "day", c: "US$0.000008", d: "2026-11-24T00:00:00Z", e: "quota_exceeded"})
	rows = buildSpanRows(quota, p)
	if len(rows) != 1 {
		t.Fatal("a quota refusal is an event, not a span", len(rows))
	}
	ev = spanEvents(t, rows[0])
	if len(ev) != 2 || ev[0].Name != "quota_refused" || ev[0].Attributes["policy_id"] != "tiny-budget" || ev[0].Attributes["limit"] != "US$0.000008" || ev[0].Attributes["resets_at"] != "2026-11-24T00:00:00Z" || ev[0].Attributes["reason"] != "quota_exceeded" || ev[1].Name != "refused" {
		t.Fatalf("quota refusal events %+v", ev)
	}

	skipped := sealedRecorder("team-a")
	skipped.sealed = false
	skipped.attempts = 1
	skipped.add(spanStep{kind: stepAttempt, startNS: time.Now().UnixNano(), a: "a", c: "public", e: "circuit_open", f: "chat"})
	skipped.add(spanStep{kind: stepAttempt, sent: true, attempt: 1, status: 200, startNS: time.Now().UnixNano(), a: "b", b: "m", f: "chat", genaiName: true})
	rows = buildSpanRows(skipped, p)
	if rows[1].Name != "provider.chat.skipped" || spanAttrs(t, rows[1])["outcome"] != "skipped" || spanAttrs(t, rows[1])["reason"] != "circuit_open" {
		t.Fatalf("skipped target %+v %s", rows[1], rows[1].Attributes)
	}
	if spanAttrs(t, rows[2])["fallback_reason"] != "circuit_open" {
		t.Fatal("the send after a skipped target says why it was made", string(rows[2].Attributes))
	}
}

// An open circuit skips the target with a provider_attempt span of
// outcome skipped, as for every other skip reason.
func TestSpanCircuitOpenTargetIsSkippedAttempt(t *testing.T) {
	if circuitSkipReason(errCircuitOpen) != "circuit_open" || circuitSkipReason(errHealthUnavailable) != "target_unhealthy" {
		t.Fatal("circuit skip reasons")
	}
}

// The routing span names the strategy that ordered the targets.
func TestRoutingStrategyNameReportsApplied(t *testing.T) {
	one := 1
	weighted := &config.Model{ID: "w", Targets: []config.Target{{Provider: "a", Model: "m", Weight: &one}, {Provider: "b", Model: "m", Weight: &one}}}
	c := &config.Config{Features: map[string]bool{"weighted_routing": true}}
	if got := routingStrategyName(c, weighted, false, true, "chat", nil); got != "weighted" {
		t.Fatal(got)
	}
	if got := routingStrategyName(c, weighted, false, false, "responses", nil); got != "ordered" {
		t.Fatal("a stateful call keeps its order:", got)
	}
	if got := routingStrategyName(&config.Config{Features: map[string]bool{}}, weighted, false, true, "chat", nil); got != "ordered" {
		t.Fatal("weights with weighted_routing off order nothing:", got)
	}
	cost := &config.Model{ID: "c", RoutingStrategy: "cost", Targets: []config.Target{{Provider: "a"}, {Provider: "b"}}}
	if got := routingStrategyName(&config.Config{Features: map[string]bool{"routing_strategies": true}}, cost, false, true, "chat", nil); got != "cost" {
		t.Fatal(got)
	}
	if got := routingStrategyName(c, weighted, true, true, "chat", nil); got != "affinity" {
		t.Fatal(got)
	}
}

// The budget refusal names the policy, the exact ceiling and its reset.
func TestQuotaRefusalMessageNamesLimitAndReset(t *testing.T) {
	resets := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
	w := httptest.NewRecorder()
	(&Server{}).quotaExceeded(w, httptest.NewRequest("GET", "/", nil), &store.QuotaExceeded{PolicyID: "tiny-budget", Dimension: "day", Limit: 8_000_000, ResetsAt: resets, RetryAfter: 60, Subject: "key"})
	var body struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	want := "Budget limit exceeded: policy tiny-budget allows US$0.000008 per UTC calendar day; it resets at 2026-11-24T00:00:00Z"
	if w.Code != 429 || body.Error.Code != "quota_exceeded" || body.Error.Message != want {
		t.Fatalf("%d %q", w.Code, body.Error.Message)
	}
	if got := quotaRefusalMessage(&store.QuotaExceeded{PolicyID: "tpm", Dimension: "tokens", Limit: 1000, ResetsAt: resets, Subject: "team"}); got != "Token limit exceeded: policy tpm allows 1000 tokens per minute; it resets at 2026-11-24T00:00:00Z" {
		t.Fatal(got)
	}
	if got := quotaRefusalMessage(&store.QuotaExceeded{PolicyID: "life", Dimension: "lifetime", Limit: 1_000_000_000_000, Subject: "key"}); got != "Budget limit exceeded: policy life allows US$1 for the policy's lifetime; a lifetime budget never resets" {
		t.Fatal(got)
	}
	if got := quotaRefusalMessage(&store.QuotaExceeded{PolicyID: "soft", Dimension: "day", Limit: 9223372036854775807, Subject: "key"}); strings.Contains(got, "allows") {
		t.Fatal("an internal ceiling is not a limit:", got)
	}
	// Another subject's ceiling (the gateway's, a provider's, an
	// organization's) is not disclosed to the caller.
	for _, subject := range []string{"global", "provider", "organization", "model"} {
		got := quotaRefusalMessage(&store.QuotaExceeded{PolicyID: "global-monthly", Dimension: "month", Limit: 50_000_000_000_000_000, ResetsAt: resets, Subject: subject})
		if strings.Contains(got, "US$") || got != "Budget limit exceeded: policy global-monthly; it resets at 2026-11-24T00:00:00Z" {
			t.Fatal(subject, got)
		}
	}
}

// A reservation larger than the whole limit of the caller's own ceiling is a
// final refusal: 422 with no Retry-After, naming the reservation, the limit
// and the output limit to lower (for realtime, its own fields). The message
// does not promise that no limit ever admits it: a raised limit, a
// temporary budget increase included, can.
func TestQuotaRefusalOverTheWholeLimitIsFinal(t *testing.T) {
	resets := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
	w := httptest.NewRecorder()
	(&Server{}).quotaExceeded(w, httptest.NewRequest("GET", "/", nil), &store.QuotaExceeded{PolicyID: "tpm", Dimension: "tokens", Limit: 1000, Reserved: 4096, ExceedsLimit: true, ResetsAt: resets, RetryAfter: 30, Subject: "team"})
	var body struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	want := "Request exceeds the token limit: policy tpm allows 1000 tokens per minute, and this request reserves at least 4096 tokens for its input estimate plus its output limit, so no window can admit it unless the policy's limit is raised; lower max_tokens (or max_output_tokens), or use a model whose target sets a smaller max_output_tokens"
	if w.Code != 422 || body.Error.Code != "quota_request_exceeds_limit" || body.Error.Message != want || w.Header().Get("Retry-After") != "" || w.Header().Get("X-Gateway-Quota-Policy") != "tpm" || w.Header().Get("X-Gateway-Quota-Dimension") != "tokens" {
		t.Fatalf("%d %v %q", w.Code, w.Header(), body.Error.Message)
	}
	budget := &store.QuotaExceeded{PolicyID: "daily", Dimension: "day", Limit: 1_000_000, Reserved: 2_000_000, ExceedsLimit: true, ResetsAt: resets, RetryAfter: 30, Subject: "key"}
	if got := quotaRefusalMessage(budget); got != "Request exceeds the budget limit: policy daily allows US$0.000001 per UTC calendar day, and this request reserves at least US$0.000002 for its input estimate plus its output limit, so no window can admit it unless the limit is raised (a temporary budget increase included); lower max_tokens (or max_output_tokens), or use a model whose target sets a smaller max_output_tokens" {
		t.Fatal(got)
	}
	// A realtime response names the session's and the response's fields.
	if got := quotaRefusalMessageFor(&store.QuotaExceeded{PolicyID: "rt", Dimension: "tokens", Limit: 1000, Reserved: 8192, ExceedsLimit: true, Subject: "key"}, quotaRealtimeReservation); !strings.HasSuffix(got, "; lower max_output_tokens (or max_response_output_tokens) in the session or the response") || strings.Contains(got, "max_tokens") {
		t.Fatal(got)
	}
	if quotaRefusalReason(&store.QuotaExceeded{ExceedsLimit: true, Subject: "key"}) != "quota_request_exceeds_limit" || quotaRefusalReason(&store.QuotaExceeded{}) != "quota_exceeded" {
		t.Fatal("refusal reasons")
	}
}

// Over the whole limit of a ceiling that is not the caller's own (the
// gateway's, a provider's, a model's, an organization's, a customer's), the
// answer is the ordinary 429 of a full window, byte for byte: same code,
// same Retry-After, same message, no limit. A 422 there would let a key
// holder bisect max_tokens to learn the operator's ceiling.
func TestQuotaRefusalOverAnotherSubjectsWholeLimitRevealsNothing(t *testing.T) {
	resets := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
	answer := func(e *store.QuotaExceeded) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		(&Server{}).quotaExceeded(w, httptest.NewRequest("GET", "/", nil), e)
		return w
	}
	for _, subject := range []string{"global", "provider", "model", "organization", "customer", config.QuotaClientSubject} {
		full := answer(&store.QuotaExceeded{PolicyID: "inventory", Dimension: "day", Limit: 1_000_000, Reserved: 900_000, ResetsAt: resets, RetryAfter: 30, Subject: subject})
		over := answer(&store.QuotaExceeded{PolicyID: "inventory", Dimension: "day", Limit: 1_000_000, Reserved: 2_000_000, ExceedsLimit: true, ResetsAt: resets, RetryAfter: 30, Subject: subject})
		if over.Code != 429 || over.Code != full.Code || over.Body.String() != full.Body.String() || over.Header().Get("Retry-After") != "30" || !reflect.DeepEqual(over.Header(), full.Header()) {
			t.Fatalf("%s: over the whole limit %d %v %s; a full window %d %v %s", subject, over.Code, over.Header(), over.Body.String(), full.Code, full.Header(), full.Body.String())
		}
		if strings.Contains(over.Body.String(), "US$") || quotaRefusalReason(&store.QuotaExceeded{ExceedsLimit: true, Subject: subject}) != "quota_exceeded" {
			t.Fatalf("%s: %s", subject, over.Body.String())
		}
	}
}

// Cache writes and reasoning have their own token series.
func TestTokenSeriesCacheWriteAndReasoning(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:1")
	c := s.config.Load()
	write, reasoning := int64(120), int64(3)
	u := &usageState{cacheWriteTokens: &write, reasoningTokens: &reasoning}
	s.recordInferenceMetrics(c, &statusWriter{}, u, usageEventView{provider: "a", model: "public", status: 200}, time.Now())
	var b strings.Builder
	s.metrics.Write(&b)
	for _, line := range []string{`gateway_tokens_total{provider="a",model="public",type="cache_write"} 120`, `gateway_tokens_total{provider="a",model="public",type="reasoning"} 3`} {
		if !strings.Contains(b.String(), line) {
			t.Fatalf("missing %s in\n%s", line, b.String())
		}
	}
}

// An embedding answer reports its input only: valued from its usage, with
// no output tokens, instead of refused as an unsupported operation.
func TestEmbeddingsAreValuedFromTheirUsage(t *testing.T) {
	if got := valuationRequestProfile("embeddings", []byte(`{"input":"x"}`), false); got != "" {
		t.Fatal(got)
	}
	u := &usageState{operation: "embeddings"}
	(&usageCapture{body: []byte(`{"object":"list","data":[],"usage":{"prompt_tokens":8,"total_tokens":8}}`)}).parse(u)
	if u.inputTokens == nil || *u.inputTokens != 8 || u.outputTokens == nil || *u.outputTokens != 0 {
		t.Fatalf("embedding counters %v %v", u.inputTokens, u.outputTokens)
	}
	chat := &usageState{operation: "chat"}
	(&usageCapture{body: []byte(`{"usage":{"prompt_tokens":8}}`)}).parse(chat)
	if chat.outputTokens != nil {
		t.Fatal("a chat answer without completion tokens stays unknown")
	}
}

// The request parameters of each dialect, and only numbers and the
// allowlisted effort.
func TestRequestParamsDialects(t *testing.T) {
	s := fixture(t)
	read := func(body string, gemini bool) *telemetry.RequestParams {
		var m map[string]json.RawMessage
		_ = json.Unmarshal([]byte(body), &m)
		u := &usageState{spans: newSpanRecorder(8)}
		r := httptest.NewRequest("POST", "/", nil)
		r = r.WithContext(&requestRoot{Context: r.Context(), usage: u})
		s.noteRequestParams(r, m, gemini)
		return u.genParams
	}
	p := read(`{"temperature":0.2,"max_output_tokens":99,"reasoning":{"effort":"high"},"stop":["secret"]}`, false)
	if p == nil || p.Temperature != 0.2 || p.MaxTokens != 99 || telemetry.ReasoningEfforts[p.Effort] != "high" {
		t.Fatalf("responses %+v", p)
	}
	p = read(`{"generationConfig":{"temperature":1,"topK":40,"maxOutputTokens":64,"candidateCount":2}}`, true)
	if p == nil || p.Temperature != 1 || p.TopK != 40 || p.MaxTokens != 64 || p.ChoiceCount != 2 {
		t.Fatalf("gemini %+v", p)
	}
	if p := read(`{"temperature":"hot","reasoning_effort":"maximal"}`, false); p != nil {
		t.Fatal("non-numbers and unknown efforts are not parameters", p)
	}
}

// The writer measures its own lag: from the newest request of a batch to
// its commit.
func TestSpanWriterReportsWriteLag(t *testing.T) {
	sink := &recordingSpanSink{}
	s := spanTestServer(t, sink, config.SpanStoreWriter{QueueSize: 64, BatchSize: 1, Flush: time.Hour, MaxConnections: 1})
	rec := sealedRecorder("team-a")
	rec.req.endNS = time.Now().Add(-1500 * time.Millisecond).UnixNano()
	s.spans.flush([]*spanRecorder{rec}, nil)
	snap := s.spans.snapshot()
	if snap.WriteLagSeconds == nil || *snap.WriteLagSeconds < 1.4 || *snap.WriteLagSeconds > 30 {
		t.Fatalf("write lag %v", snap.WriteLagSeconds)
	}
}

// Regressions: price entries need prices:read, a client's 499 is no
// refusal, and a request a keep rule keeps is never "sampled out".
func TestSpanRegressions(t *testing.T) {
	sp := store.SpanRow{Attributes: []byte(`{"outcome":"answered","price.source":"manual","price.input_per_million":"1","valuation_reason":"text_token_estimate"}`)}
	redactPriceAttributes(&sp, false)
	if strings.Contains(string(sp.Attributes), "price.") || strings.Contains(string(sp.Attributes), "valuation_reason") || !strings.Contains(string(sp.Attributes), `"outcome":"answered"`) {
		t.Fatal(string(sp.Attributes))
	}
	kept := store.SpanRow{Attributes: []byte(`{"price.source":"manual"}`)}
	redactPriceAttributes(&kept, true)
	if !strings.Contains(string(kept.Attributes), "price.source") {
		t.Fatal("a reader with prices:read keeps the price entry")
	}
	cancelled := sealedRecorder("team-a")
	cancelled.req.status, cancelled.req.errorCode = 499, "client_closed_request"
	rows := buildSpanRows(cancelled, config.SpanStorePolicy{MaxAttributeBytes: 2048})
	if rows[0].Status != "ok" || len(rows[0].Events) != 0 {
		t.Fatalf("a client cancel is no gateway refusal: %+v", rows[0])
	}
	s := fixture(t)
	c := s.config.Load()
	zero := 0.0
	c.Spans.SampleRate = &zero
	now := time.Now()
	anchor := store.RequestAnchor{TraceID: "4bf92f3577b34da6a3ce929d0e0e4736", OccurredAt: now, Status: 200, Attempts: 1}
	if got := s.spanAbsence(c, anchor, now); got != spanStateSampledOut {
		t.Fatal(got)
	}
	anchor.Status = 502
	if got := s.spanAbsence(c, anchor, now); got != spanStateNotStored {
		t.Fatal("a 5xx is kept by the error rule, so its spans were dropped, not sampled out:", got)
	}
	anchor.Status, anchor.Attempts = 200, 2
	if got := s.spanAbsence(c, anchor, now); got != spanStateNotStored {
		t.Fatal("a fallback is kept by the fallback rule:", got)
	}
	anchor.Attempts, anchor.GuardrailBlocked = 1, true
	if got := s.spanAbsence(c, anchor, now); got != spanStateNotStored {
		t.Fatal("a blocked request is kept by the guardrail rule:", got)
	}
	anchor.GuardrailBlocked = false
	none := []string{}
	c.Spans.KeepAlways = &none
	anchor.Status, anchor.Attempts = 502, 2
	if got := s.spanAbsence(c, anchor, now); got != spanStateSampledOut {
		t.Fatal("without keep rules only the sample decides:", got)
	}
	anchor.OccurredAt = now.AddDate(0, 0, -30)
	if got := s.spanAbsence(c, anchor, now); got != spanStateExpired {
		t.Fatal(got)
	}
}
