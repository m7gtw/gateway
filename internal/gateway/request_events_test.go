package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"github.com/m7gtw/gateway/internal/testwait"
)

// attachEvents gives s a request event writer over a buffer; drain closes it
// and returns the events in the order they were written.
func attachEvents(t *testing.T, s *Server) func() []map[string]any {
	t.Helper()
	var out lockedBuffer
	w := newRequestEventWriter(&out, slog.New(slog.NewJSONHandler(io.Discard, nil)), 64)
	s.SetRequestEvents(w)
	closed := false
	t.Cleanup(func() {
		if !closed {
			w.Close(context.Background())
		}
	})
	return func() []map[string]any {
		t.Helper()
		w.Close(context.Background())
		closed = true
		var events []map[string]any
		for _, line := range strings.Split(strings.TrimRight(out.text(), "\n"), "\n") {
			if line == "" {
				continue
			}
			var e map[string]any
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				t.Fatalf("event is not one JSON line: %v %q", err, line)
			}
			events = append(events, e)
		}
		return events
	}
}

func oneEvent(t *testing.T, events []map[string]any) map[string]any {
	t.Helper()
	if len(events) != 1 {
		t.Fatalf("want one event, got %d: %v", len(events), events)
	}
	return events[0]
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Required members of schema version 1.
var requestEventSchemaV1 = map[string][]string{
	"":           {"attempts", "auto_route", "auto_route_choice", "auto_route_reason", "auto_route_transition", "cache", "cost", "duration_ms", "end_user", "ended_at", "error_code", "event", "fallbacks", "gen_ai", "guardrails", "internal", "key_id", "method", "model", "operation", "organization", "owner", "parameters", "principal", "provider", "provider_model", "request_id", "requested_model", "result", "retries", "route", "schema_version", "session_id", "span_id", "started_at", "status", "stream", "tags", "team", "timeout_kind", "tokens", "trace_id", "truncated", "ttfb_ms", "wire_api"},
	"cache":      {"hit", "kind"},
	"tokens":     {"cache_read", "cache_write", "input", "output", "reasoning"},
	"cost":       {"amount", "currency", "reason", "state"},
	"parameters": {"capped", "defaulted", "dropped", "not_applicable", "omitted", "overridden", "unsupported_dropped"},
	"gen_ai":     {"error_type", "finish_reasons", "operation_name", "provider_name", "request_model", "response_id", "response_model", "server_address", "server_port"},
}

func checkSchema(t *testing.T, e map[string]any) {
	t.Helper()
	for _, field := range []string{"project_id", "created_by"} {
		if value, present := e[field]; present {
			if id, ok := value.(string); !ok || id == "" {
				t.Fatalf("%s must be a nonempty string when present: %v", field, value)
			}
		}
	}
	got := slices.DeleteFunc(keysOf(e), func(key string) bool { return key == "project_id" || key == "created_by" })
	if !reflect.DeepEqual(got, requestEventSchemaV1[""]) {
		t.Fatalf("top-level members changed:\n got %v\nwant %v", got, requestEventSchemaV1[""])
	}
	for _, member := range []string{"cache", "tokens", "cost", "parameters", "gen_ai"} {
		nested, ok := e[member].(map[string]any)
		fields := keysOf(nested)
		if basis, present := nested["basis"]; member == "cost" && present {
			items, valid := basis.([]any)
			if nested["state"] != "estimated" || !valid || len(items) == 0 || len(items) > requestEventListLimit {
				t.Fatalf("invalid cost basis: %v", nested)
			}
			fields = slices.DeleteFunc(fields, func(key string) bool { return key == "basis" })
		}
		if !ok || !reflect.DeepEqual(fields, requestEventSchemaV1[member]) {
			t.Fatalf("%s members changed: %v", member, e[member])
		}
	}
	if e["event"] != "gateway.request" || e["schema_version"] != float64(1) {
		t.Fatalf("event identity: %v %v", e["event"], e["schema_version"])
	}
}

func TestRequestEventSchemaForAChatAnswer(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","model":"upstream-model-2026","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":3},"completion_tokens_details":{"reasoning_tokens":5}}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Features["end_user_tracking"], c.Features["session_tracking"] = true, true
	c.Projects = []config.Project{{ID: "event-project", TeamID: "platform", Name: "Event project"}}
	c.Keys[0].ProjectID = "event-project"
	drain := attachEvents(t, s)
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("X-Request-Id", "req-event-1")
	r.Header.Set("traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	r.Header.Set("X-Gateway-End-User", "user-42")
	r.Header.Set("X-Gateway-Session-Id", "session-7")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("status %d %s", w.Code, w.Body.String())
	}
	e := oneEvent(t, drain())
	checkSchema(t, e)
	want := map[string]any{
		"request_id": "req-event-1", "trace_id": "0af7651916cd43dd8448eb211c80319c", "method": "POST", "route": "POST /v1/chat/completions",
		"operation": "chat", "internal": false, "requested_model": "public", "model": "public", "auto_route": nil, "auto_route_choice": nil, "auto_route_reason": nil, "auto_route_transition": nil,
		"provider": "a", "provider_model": "upstream-model", "attempts": float64(1), "retries": float64(0), "fallbacks": float64(0),
		"status": float64(200), "result": "success", "error_code": nil, "timeout_kind": nil, "stream": false,
		"key_id": "test", "principal": "app", "team": "platform", "organization": nil, "owner": nil, "project_id": "event-project", "created_by": "yaml", "end_user": "user-42", "session_id": "session-7",
	}
	for k, v := range want {
		if !reflect.DeepEqual(e[k], v) {
			t.Errorf("%s = %#v, want %#v", k, e[k], v)
		}
	}
	// The semantic-convention block names the provider-reported
	// response model and finish reasons, and the server without its path.
	host, port, _ := net.SplitHostPort(strings.TrimPrefix(upstreamURL(s), "http://"))
	wantGenAI := map[string]any{"operation_name": "chat", "provider_name": "openai", "request_model": "upstream-model", "response_model": "upstream-model-2026",
		"response_id": "x", "finish_reasons": []any{"stop"}, "server_address": host, "server_port": mustFloat(port), "error_type": nil}
	if got := e["gen_ai"].(map[string]any); !reflect.DeepEqual(got, wantGenAI) {
		t.Errorf("gen_ai = %#v\nwant %#v", got, wantGenAI)
	}
	tokens := e["tokens"].(map[string]any)
	if tokens["input"] != float64(11) || tokens["output"] != float64(7) || tokens["cache_read"] != float64(3) || tokens["reasoning"] != float64(5) || tokens["cache_write"] != nil {
		t.Errorf("tokens = %v", tokens)
	}
	if cost := e["cost"].(map[string]any); cost["state"] != "unknown" || cost["reason"] != "valuation_disabled" || cost["amount"] != nil || cost["currency"] != nil {
		t.Errorf("unknown cost must not look like zero: %v", cost)
	}
	if cache := e["cache"].(map[string]any); cache["hit"] != false || cache["kind"] != nil {
		t.Errorf("cache = %v", cache)
	}
	if g, ok := e["guardrails"].([]any); !ok || len(g) != 0 {
		t.Errorf("guardrails = %v", e["guardrails"])
	}
	if tags, ok := e["tags"].(map[string]any); !ok || len(tags) != 0 {
		t.Errorf("tags = %v", e["tags"])
	}
	if span, _ := e["span_id"].(string); len(span) != 16 {
		t.Errorf("span_id = %v", e["span_id"])
	}
	if e["started_at"] == "" || e["ended_at"] == "" || e["ttfb_ms"] == nil {
		t.Errorf("timestamps: %v %v %v", e["started_at"], e["ended_at"], e["ttfb_ms"])
	}
}

// A request that never reaches the usage registry (no key) writes no event,
// and the default (no writer) writes nothing at all.
func TestRequestEventOnlyForUsageRequests(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"x"}]}`); got.Code != 200 {
		t.Fatal("without a writer", got.Code)
	}
	drain := attachEvents(t, s)
	call(s, "POST", "/v1/chat/completions", "", `{"model":"public","messages":[{"role":"user","content":"x"}]}`)
	call(s, "GET", "/v1/models", testToken, "")
	call(s, "GET", "/health/live", "", "")
	if events := drain(); len(events) != 0 {
		t.Fatalf("events for requests outside the usage registry: %v", events)
	}
}

// The content of a request, its answer, the provider's error text and every
// credential stay out of the event, on success and on failure.
func TestRequestEventNeverCarriesContentOrCredentials(t *testing.T) {
	const prompt, answer, providerError = "PROMPT_CANARY_7f3a sk-proj-SYNTHETICSECRET0123456789", "ANSWER_CANARY_91bc", "PROVIDER_ERROR_CANARY_44de"
	fail := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if fail {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":{"message":"` + providerError + ` echoes ` + prompt + `","type":"invalid_request_error"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"` + answer + `"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	drain := attachEvents(t, s)
	body := `{"model":"public","user":"end-user-id","messages":[{"role":"system","content":"` + prompt + `"},{"role":"user","content":"` + prompt + `"}]}`
	if got := call(s, "POST", "/v1/chat/completions", testToken, body); got.Code != 200 || !strings.Contains(got.Body.String(), answer) {
		t.Fatal("success", got.Code, got.Body.String())
	}
	fail = true
	if got := call(s, "POST", "/v1/chat/completions", testToken, body); got.Code != 400 {
		t.Fatal("provider error", got.Code)
	}
	call(s, "POST", "/v1/embeddings", testToken, `{"model":"public","input":"`+prompt+`"}`)
	events := drain()
	if len(events) != 3 {
		t.Fatalf("events = %d", len(events))
	}
	raw, _ := json.Marshal(events)
	for _, secret := range []string{"PROMPT_CANARY", "SYNTHETICSECRET", "ANSWER_CANARY", "PROVIDER_ERROR_CANARY", "upstream-secret", testToken, "Bearer", "invalid_request_error"} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatalf("event carries %q: %s", secret, raw)
		}
	}
	if events[1]["result"] != "client_error" || events[1]["status"] != float64(400) || events[1]["error_code"] != nil || events[1]["provider"] != "a" {
		t.Fatalf("provider error event: %v", events[1])
	}
}

func TestRequestEventErrorsAndGuardrails(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(500)
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{{ID: "secrets", Name: "Secrets", Mode: "block", Detectors: []string{"secret_key"}, Models: []string{"public"}}}
	drain := attachEvents(t, s)
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"use sk-abcdefghijklmnopqrstuvwxyz0123"}]}`); got.Code != 400 {
		t.Fatal("guardrail", got.Code)
	}
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"clean"}]}`); got.Code != 500 {
		t.Fatal("provider 500", got.Code)
	}
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"missing","messages":[{"role":"user","content":"clean"}]}`); got.Code != 403 {
		t.Fatal("forbidden model", got.Code)
	}
	events := drain()
	if len(events) != 3 {
		t.Fatalf("events = %v", events)
	}
	for _, e := range events {
		checkSchema(t, e)
	}
	blocked := events[0]
	if blocked["result"] != "blocked" || blocked["error_code"] != "guardrail_blocked" || blocked["status"] != float64(400) || blocked["attempts"] != nil || blocked["provider"] != nil {
		t.Fatalf("blocked event: %v", blocked)
	}
	g := blocked["guardrails"].([]any)
	if len(g) != 1 || !reflect.DeepEqual(g[0], map[string]any{"id": "secrets", "stage": "input", "outcome": "blocked", "findings": float64(1)}) {
		t.Fatalf("guardrail outcome: %v", g)
	}
	passed := events[1]
	if passed["result"] != "server_error" || passed["status"] != float64(500) || passed["attempts"] != float64(1) || passed["error_code"] != nil {
		t.Fatalf("provider failure event: %v", passed)
	}
	if g := passed["guardrails"].([]any); len(g) != 1 || g[0].(map[string]any)["outcome"] != "passed" {
		t.Fatalf("passed guardrail: %v", g)
	}
	// A refused model serves nothing, so model stays empty; the record keeps
	// the name the client asked for, which is what the operator has to grant.
	if denied := events[2]; denied["result"] != "client_error" || denied["error_code"] != "model_forbidden" || denied["model"] != nil || denied["requested_model"] != "missing" {
		t.Fatalf("denied event: %v", denied)
	}
	if calls != 1 {
		t.Fatal("provider calls", calls)
	}
}

// One event per request even when the client leaves mid-call: the 499 the
// gateway records is what the event says.
func TestRequestEventOnClientCancellation(t *testing.T) {
	arrived, done := make(chan struct{}), make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The server notices a closed connection only after the body is read.
		_, _ = io.Copy(io.Discard, r.Body)
		close(arrived)
		holdLimit := testwait.NewDeadline(t, r, "done")
		defer holdLimit.Stop()
		select {
		case <-r.Context().Done():
		case <-done:
		case <-holdLimit.C:
		}
	}))
	defer upstream.Close()
	defer close(done)
	s := fixture(t, upstream.URL)
	drain := attachEvents(t, s)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"x"}]}`)).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+testToken)
	go func() {
		<-arrived
		cancel()
	}()
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	e := oneEvent(t, drain())
	if e["status"] != float64(499) || e["result"] != "client_closed" || e["attempts"] != float64(1) {
		t.Fatalf("cancelled event: %v", e)
	}
}

func TestRequestEventStreamCountsReportedUsage(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"model\":\"upstream-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"STREAM_CANARY\"},\"finish_reason\":null}]}\n\n"))
		_ = http.NewResponseController(w).Flush()
		_, _ = w.Write([]byte("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"model\":\"upstream-model\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"model\":\"upstream-model\",\"choices\":[],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":4,\"completion_tokens_details\":{\"reasoning_tokens\":2}}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["stream_usage"] = true })
	drain := attachEvents(t, s)
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"x"}]}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), "[DONE]") {
		t.Fatal("stream", got.Code, got.Body.String())
	}
	e := oneEvent(t, drain())
	checkSchema(t, e)
	tokens := e["tokens"].(map[string]any)
	if e["stream"] != true || e["result"] != "success" || tokens["input"] != float64(9) || tokens["output"] != float64(4) || tokens["reasoning"] != float64(2) || e["ttfb_ms"] == nil {
		t.Fatalf("stream event: %v", e)
	}
	if raw, _ := json.Marshal(e); bytes.Contains(raw, []byte("STREAM_CANARY")) {
		t.Fatal("stream content in the event")
	}
}

func TestRequestEventFallbackAndRetry(t *testing.T) {
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) }))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer second.Close()
	s := fixture(t, first.URL, second.URL)
	s.config.Load().Models[0].Targets[1].Model = "second-model"
	addTestTextPrices(s.config.Load(), "b", "second-model")
	drain := attachEvents(t, s)
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"x"}]}`); got.Code != 200 {
		t.Fatal("fallback", got.Code)
	}
	e := oneEvent(t, drain())
	if e["provider"] != "b" || e["provider_model"] != "second-model" || e["attempts"] != float64(2) || e["fallbacks"] != float64(1) || e["retries"] != float64(0) {
		t.Fatalf("fallback event: %v", e)
	}
	// Retries on one target are told apart from fallbacks.
	u := &usageState{}
	for _, send := range [][2]string{{"a", "m"}, {"a", "m"}, {"b", "n"}, {"b", "n"}} {
		u.noteSend(send[0], send[1])
	}
	if u.sends != 4 || u.targetSwitches != 1 || u.sentProvider != "b" || u.sentModel != "n" {
		t.Fatalf("sends %+v", u)
	}
}

// blockingWriter holds the worker inside Write until released.
type blockingWriter struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	out     lockedBuffer
}

func (b *blockingWriter) Write(p []byte) (int, error) {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return b.out.Write(p)
}

// A stalled stdout never holds a request: once the queue is full, events are
// dropped and counted, one aggregated warning says so, and what was queued
// is still written when the writer closes.
func TestRequestEventQueueFullDropsWithoutBlocking(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["metrics_endpoint"] = true })
	out := &blockingWriter{entered: make(chan struct{}), release: make(chan struct{})}
	var logs lockedBuffer
	w := newRequestEventWriter(out, slog.New(slog.NewJSONHandler(&logs, nil)), 1)
	s.SetRequestEvents(w)
	chat := func() {
		if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"x"}]}`); got.Code != 200 {
			t.Fatal("chat", got.Code)
		}
	}
	chat()
	<-out.entered // the worker holds the first event in Write
	chat()        // queued
	chat()        // dropped
	chat()        // dropped
	if w.dropped.Load() != 2 {
		t.Fatalf("dropped = %d", w.dropped.Load())
	}
	metrics := call(s, "GET", "/metrics", "", "").Body.String()
	for _, line := range []string{`gateway_request_events_dropped_total{reason="queue_full"} 2`, `gateway_request_events_dropped_total{reason="write_error"} 0`, "gateway_request_events_written_total 0"} {
		if !strings.Contains(metrics, line) {
			t.Fatalf("metrics lack %q:\n%s", line, metrics)
		}
	}
	close(out.release)
	w.Close(context.Background())
	if n := strings.Count(out.out.text(), "\n"); n != 2 || w.written.Load() != 2 {
		t.Fatalf("written lines = %d (%d)", n, w.written.Load())
	}
	// After close nothing is queued; the event is counted as dropped.
	chat()
	if w.dropped.Load() != 3 {
		t.Fatalf("closed writer dropped = %d", w.dropped.Load())
	}
	if got := strings.Count(logs.text(), `"msg":"request_events_dropped"`); got != 1 || !strings.Contains(logs.text(), `"dropped_total":2`) {
		t.Fatalf("aggregated warning: %s", logs.text())
	}
}

// Shutdown closes the writer twice (main path, then the deferred cleanup).
// After a Close that timed out on a stuck write, the second returns at once
// instead of spending another cleanup window.
func TestRequestEventCloseAfterTimeoutDoesNotWaitAgain(t *testing.T) {
	out := &blockingWriter{entered: make(chan struct{}), release: make(chan struct{})}
	defer close(out.release)
	w := newRequestEventWriter(out, slog.New(slog.NewJSONHandler(io.Discard, nil)), 4)
	w.offer(requestEventJob{})
	<-out.entered
	w.offer(requestEventJob{})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	w.Close(ctx)
	cancel()
	if w.dropped.Load() != 1 {
		t.Fatalf("dropped = %d", w.dropped.Load())
	}
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	started := time.Now()
	w.Close(ctx)
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("second Close waited %s", elapsed)
	}
	if w.dropped.Load() != 1 {
		t.Fatalf("abandoned events counted twice: %d", w.dropped.Load())
	}
}

type eventStdoutFailure struct{}

func (eventStdoutFailure) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestRequestEventWriteErrorIsCounted(t *testing.T) {
	w := newRequestEventWriter(eventStdoutFailure{}, slog.New(slog.NewJSONHandler(io.Discard, nil)), 4)
	w.offer(requestEventJob{event: requestEvent{Event: requestEventName}})
	w.Close(context.Background())
	if w.failed.Load() != 1 || w.written.Load() != 0 {
		t.Fatalf("failed %d written %d", w.failed.Load(), w.written.Load())
	}
}

// Log records and events share stdout through one SyncWriter: under
// concurrent writers every line stays one whole JSON object.
func TestRequestEventsAndLogsDoNotInterleave(t *testing.T) {
	var raw lockedBuffer
	out := telemetry.NewSyncWriter(&raw)
	log := slog.New(slog.NewJSONHandler(out, nil))
	w := newRequestEventWriter(out, log, 1024)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range 50 {
				w.offer(requestEventJob{event: requestEvent{Event: requestEventName, RequestID: strings.Repeat("r", 100+i), Tags: map[string]string{"k": strings.Repeat("v", 2000)}}})
			}
		}()
		go func() {
			defer wg.Done()
			for range 50 {
				log.Info("request", "padding", strings.Repeat("p", 3000))
			}
		}()
	}
	wg.Wait()
	w.Close(context.Background())
	lines := strings.Split(strings.TrimRight(raw.text(), "\n"), "\n")
	events := 0
	for _, line := range lines {
		var v map[string]any
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			t.Fatalf("interleaved line: %v", err)
		}
		if v["event"] == requestEventName {
			events++
		}
	}
	if events+int(w.dropped.Load()) != 400 || len(lines)-events != 400 {
		t.Fatalf("events %d dropped %d logs %d", events, w.dropped.Load(), len(lines)-events)
	}
}

func TestRequestEventHelpers(t *testing.T) {
	// A 5xx is a failure of the request, except the 504 a cache-only
	// client asked for.
	if !failedStatus(504, "request_timeout") || !failedStatus(502, "") || failedStatus(504, cacheOnlyMissCode) || failedStatus(404, "model_not_found") {
		t.Error("failedStatus")
	}
	for _, tc := range []struct {
		status        int
		timeout, code string
		want          string
	}{
		{200, "", "", "success"}, {200, "idle", "", "timeout"}, {504, "", "request_timeout", "timeout"},
		{499, "", "", "client_closed"}, {429, "", "rate_limited", "rate_limited"}, {400, "", "guardrail_blocked", "blocked"},
		{502, "", "guardrail_blocked_output", "blocked"}, {404, "", "model_not_found", "client_error"}, {503, "", "circuit_open", "server_error"},
		// A cache-only miss is a 504 the client's own condition caused.
		{504, "", "cache_miss_only_if_cached", "client_error"},
	} {
		if got := requestResult(tc.status, tc.timeout, tc.code); got != tc.want {
			t.Errorf("%d/%s/%s = %s", tc.status, tc.timeout, tc.code, got)
		}
	}
	omitted := 0
	names := []string{"temperature", "a prompt with spaces", "max_completion_tokens", "", "naïve"}
	for range requestEventListLimit {
		names = append(names, "top_p")
	}
	knownOmitted := 0
	if got := safeNames([]string{"logprobs", "ghp_clientchosenkey", "n"}, &knownOmitted, knownChatFields); strings.Join(got, ",") != "logprobs,n" || knownOmitted != 1 {
		t.Fatalf("unsupported names must be known members: %v %d", got, knownOmitted)
	}
	got := safeNames(names, &omitted)
	if len(got) != requestEventListLimit || got[0] != "temperature" || got[1] != "max_completion_tokens" || omitted != 3+2 {
		t.Fatalf("safe names %v omitted %d", got, omitted)
	}
	// The code reaches the root writer through Unwrap, once, before the
	// status goes out.
	rec := &statusWriter{ResponseWriter: httptest.NewRecorder()}
	wrapped := struct{ unwrapper }{unwrapper{rec}}
	noteProblemCode(wrapped, "first_code")
	noteProblemCode(rec, "second_code")
	if rec.errorCode != "first_code" {
		t.Fatal("first code", rec.errorCode)
	}
	late := &statusWriter{ResponseWriter: httptest.NewRecorder()}
	late.WriteHeader(200)
	problem(late, 500, "late_code", "x")
	if late.errorCode != "" {
		t.Fatal("a code after the status was recorded", late.errorCode)
	}
}

type unwrapper struct{ http.ResponseWriter }

func (u unwrapper) Unwrap() http.ResponseWriter { return u.ResponseWriter }

func TestRequestEventInfrastructureView(t *testing.T) {
	s := fixture(t)
	view := s.infrastructureView(s.config.Load())["logging"].(map[string]any)["request_events"].(map[string]any)
	if view["destination"] != "off" || view["source"] != "default" || view["active"] != false || view["restart_required"] != true || view["schema_version"] != 1 {
		t.Fatalf("default view %v", view)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Logging.RequestEvents = "stdout" })
	attachEvents(t, s)
	view = s.infrastructureView(s.config.Load())["logging"].(map[string]any)["request_events"].(map[string]any)
	if view["destination"] != "stdout" || view["source"] != "yaml" || view["active"] != true {
		t.Fatalf("stdout view %v", view)
	}
}

// Under usage_valuation the event carries the same valuation the usage
// ledger would, including a zero-dollar refusal before dispatch.
func TestRequestEventCost(t *testing.T) {
	success := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"upstream-model","choices":[{"message":{"role":"assistant","content":"hello"}}],"usage":{"prompt_tokens":100,"completion_tokens":20}}`))
	}))
	defer success.Close()
	s := fixture(t, success.URL)
	c := s.config.Load()
	c.Features["usage_valuation"], c.Features["manual_price_catalog"] = true, true
	c.PriceBook = []config.ManualPrice{{ProviderID: "a", ModelID: "upstream-model", InputPerMillion: "1.25", OutputPerMillion: "2.5", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
	drain := attachEvents(t, s)
	call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	c.PriceBook = nil
	refused := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if refused.Code != 422 || !strings.Contains(refused.Body.String(), "model_price_required") {
		t.Fatalf("unpriced request: %d %s", refused.Code, refused.Body.String())
	}
	events := drain()
	if len(events) != 2 {
		t.Fatalf("events %v", events)
	}
	known := events[0]["cost"].(map[string]any)
	// 100 × 1.25 / 1M + 20 × 2.5 / 1M = 0.000175 USD, exact.
	amount, _ := known["amount"].(string)
	if known["state"] != "known" || known["currency"] != "USD" || !strings.HasPrefix(amount, "0.000175") || strings.Trim(strings.TrimPrefix(amount, "0.000175"), "0") != "" {
		t.Fatalf("known cost %v", known)
	}
	free := events[1]["cost"].(map[string]any)
	if free["state"] != "known" || free["amount"] != "0" || free["currency"] != "USD" {
		t.Fatalf("cost of refusal before dispatch %v", free)
	}
}

// A plan the adapter refuses before dispatch is no send: attempts stay null.
func TestRequestEventRefusedPlanIsNoAttempt(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls++ }))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Providers[0].Protocol = "cohere" })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].Capabilities = []string{"embeddings"} })
	drain := attachEvents(t, s)
	if got := jsonCallAs(s, "/v1/embeddings", testToken, `{"model":"public","input":[1,2,3]}`); got.Code != 422 {
		t.Fatal("refused plan", got.Code, got.Body.String())
	}
	e := oneEvent(t, drain())
	if calls != 0 || e["attempts"] != nil || e["retries"] != nil || e["fallbacks"] != nil || e["provider_model"] != nil || e["error_code"] != "unsupported_on_provider" {
		t.Fatalf("refused plan event (calls %d): %v", calls, e)
	}
}

// A stream the provider cuts after it started keeps its 200 but is not a
// success: result server_error and truncated, with and without stream_usage.
func TestRequestEventCutStreamIsNotSuccess(t *testing.T) {
	for _, usage := range []bool{false, true} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"part\"},\"finish_reason\":null}]}\n\n"))
			_ = http.NewResponseController(w).Flush()
			conn, _, err := http.NewResponseController(w).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		}))
		s := fixture(t, upstream.URL)
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["stream_usage"] = usage })
		drain := attachEvents(t, s)
		got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","stream":true,"messages":[{"role":"user","content":"x"}]}`)
		e := oneEvent(t, drain())
		upstream.Close()
		if got.Code != 200 || e["status"] != float64(200) || e["result"] != "server_error" || e["truncated"] != true {
			t.Fatalf("stream_usage=%t cut stream event: %v", usage, e)
		}
	}
}

func TestRequestEventInternalOrigin(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) }))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	drain := attachEvents(t, s)
	r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"public","input":"x"}`))
	r = r.WithContext(withInternalOrigin(r.Context()))
	r.Header.Set("Authorization", "Bearer "+testToken)
	s.Handler().ServeHTTP(httptest.NewRecorder(), r)
	if e := oneEvent(t, drain()); e["internal"] != true || e["truncated"] != false {
		t.Fatalf("internal origin: %v", e)
	}
}

func upstreamURL(s *Server) string { return s.config.Load().Providers[0].BaseURL }

func mustFloat(v string) float64 {
	n, err := strconv.Atoi(v)
	if err != nil {
		panic(err)
	}
	return float64(n)
}

// TestRefusedModelNameIsBounded: the name kept for a refused model is the
// client's own text without control characters, cut to 128 characters.
func TestRefusedModelNameIsBounded(t *testing.T) {
	for in, want := range map[string]string{
		"claude-sonnet-5-5":      "claude-sonnet-5-5",
		"  spaced name \n":       "spaced name",
		"a\x00b\x1b[31mc\u202e":  "ab[31mc",
		strings.Repeat("é", 300): strings.Repeat("é", 128),
		"\x01\x02":               "",
		"bad\xffbyte":            "badbyte",
	} {
		if got := refusedModelName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// TestJourneyShowsTheRefusedModelName: the request detail names the model a
// refused request asked for whatever the model_aliases flag says (the name
// is all the record has), and keeps hiding an alias's requested name with
// the flag off.
func TestJourneyShowsTheRefusedModelName(t *testing.T) {
	journey := func(e store.UsageEvent, show journeyVisibility) requestJourneyView {
		return buildRequestJourney("r1", store.RequestJourneyRecords{Events: []store.JourneyEvent{{UsageEvent: e}}}, show)
	}
	routed := func(view requestJourneyView) string {
		for _, stage := range view.Stages {
			if stage.ID != "routing" {
				continue
			}
			for _, f := range stage.Facts {
				if f.Name == "requested_model" {
					return f.Value
				}
			}
		}
		return ""
	}
	refused := store.UsageEvent{RequestID: "r1", Operation: "messages", Status: 403, ErrorCode: "model_forbidden", RequestedModel: "claude-sonnet-5-5"}
	if view := journey(refused, journeyVisibility{}); view.Event.RequestedModel != "claude-sonnet-5-5" || routed(view) != "claude-sonnet-5-5" {
		t.Fatalf("refused name hidden: %+v", view.Event.UsageEvent)
	}
	served := store.UsageEvent{RequestID: "r1", Operation: "chat", Status: 200, Model: "public", RequestedModel: "other-name"}
	if view := journey(served, journeyVisibility{}); view.Event.RequestedModel != "" || routed(view) != "" {
		t.Fatalf("alias name shown with the flag off: %+v", view.Event.UsageEvent)
	}
	if view := journey(served, journeyVisibility{RequestedModel: true}); view.Event.RequestedModel != "other-name" {
		t.Fatalf("alias name hidden with the flag on: %+v", view.Event.UsageEvent)
	}
}
