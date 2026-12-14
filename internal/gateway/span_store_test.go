package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// The span store's request-path half and its writer, without a
// database (the PostgreSQL side is in span_store_postgres_test.go).

// recordingSpanSink keeps every batch; block, when set, holds each write
// until it is closed (a slow database).
type recordingSpanSink struct {
	mu      sync.Mutex
	batches [][]store.SpanRow
	block   chan struct{}
	fail    error
}

func (r *recordingSpanSink) EnsureSpanPartitions(context.Context, []time.Time, int) error {
	return nil
}

func (r *recordingSpanSink) WriteSpans(ctx context.Context, rows []store.SpanRow, _, _ int) (store.SpanWriteResult, error) {
	if r.block != nil {
		select {
		case <-r.block:
		case <-ctx.Done():
			return store.SpanWriteResult{}, ctx.Err()
		}
	}
	if r.fail != nil {
		return store.SpanWriteResult{}, r.fail
	}
	r.mu.Lock()
	r.batches = append(r.batches, append([]store.SpanRow(nil), rows...))
	r.mu.Unlock()
	return store.SpanWriteResult{Written: len(rows)}, nil
}

func (r *recordingSpanSink) rows() []store.SpanRow {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []store.SpanRow
	for _, b := range r.batches {
		out = append(out, b...)
	}
	return out
}

func sealedRecorder(team string) *spanRecorder {
	rec := newSpanRecorder(64)
	root := telemetry.NewRoot("")
	rec.req.team, rec.req.traceID, rec.req.spanID, rec.req.requestID = team, root.TraceID, root.SpanID, "req-"+root.SpanID
	rec.req.startNS, rec.req.endNS, rec.req.status, rec.req.origin = time.Now().UnixNano(), time.Now().UnixNano(), 200, "app"
	rec.sealed = true
	return rec
}

func spanTestServer(t *testing.T, sink spanSink, w config.SpanStoreWriter) *Server {
	t.Helper()
	s := fixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["span_store"] = true })
	s.spans = newSpanWriter(s, sink, w)
	return s
}

func TestSpanQueueFullDropsAndCountsWithoutBlocking(t *testing.T) {
	sink := &recordingSpanSink{block: make(chan struct{})}
	s := spanTestServer(t, sink, config.SpanStoreWriter{QueueSize: 64, BatchSize: 1, Flush: time.Hour, MaxConnections: 1})
	// Not started: nothing drains the queue, as with a stalled writer.
	started := time.Now()
	for i := 0; i < 200; i++ {
		rec := sealedRecorder("t1")
		rec.add(spanStep{kind: stepAttempt, sent: true, attempt: 1})
		rec.sealed = true
		s.spans.offer(rec)
	}
	if elapsed := time.Since(started); elapsed > 200*time.Millisecond {
		t.Fatalf("200 offers to a full queue took %s: the request path waited", elapsed)
	}
	snap := s.spans.snapshot()
	if snap.Queued != 64 || snap.QueueDepth != 64 {
		t.Fatalf("queued %d depth %d, want 64", snap.Queued, snap.QueueDepth)
	}
	if got := snap.Spans[store.SpanKindRequest][spanResultQueueFull]; got != 136 {
		t.Fatalf("request spans dropped %d, want 136", got)
	}
	if got := snap.Spans[store.SpanKindProviderAttempt][spanResultQueueFull]; got != 0 {
		// A sealed recorder takes no step: add after seal is ignored.
		t.Fatalf("attempt spans dropped %d, want 0 (added after seal)", got)
	}
	var b strings.Builder
	s.spans.writeMetrics(&b)
	if !strings.Contains(b.String(), `gateway_span_store_spans_total{kind="request",result="dropped_queue_full"} 136`) || !strings.Contains(b.String(), "gateway_span_store_queue_depth 64") {
		t.Fatal(b.String())
	}
}

// A stalled database never slows a request: the writer is stuck in a
// write, the queue fills, and requests keep answering at once.
func TestSpanStoreSlowDatabaseNeverBlocksRequests(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(genAIAnswer))
	}))
	defer upstream.Close()
	sink := &recordingSpanSink{block: make(chan struct{})}
	defer close(sink.block)
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["span_store"] = true })
	s.spans = newSpanWriter(s, sink, config.SpanStoreWriter{QueueSize: 64, BatchSize: 1, Flush: 10 * time.Millisecond, MaxConnections: 1})
	s.spans.start()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = s.spans.shutdown(ctx)
	}()
	worst := time.Duration(0)
	for i := 0; i < 150; i++ {
		begin := time.Now()
		got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
		if got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
		worst = max(worst, time.Since(begin))
	}
	if worst > 2*time.Second {
		t.Fatalf("a request took %s with the span writer stalled", worst)
	}
	snap := s.spans.snapshot()
	if snap.Spans[store.SpanKindRequest][spanResultQueueFull] == 0 {
		t.Fatal("a stalled writer must drop and count once the queue is full", snap.Spans)
	}
}

func TestSpanWriterWritesBatches(t *testing.T) {
	sink := &recordingSpanSink{}
	s := spanTestServer(t, sink, config.SpanStoreWriter{QueueSize: 1024, BatchSize: 10, Flush: 20 * time.Millisecond, MaxConnections: 1})
	s.spans.start()
	for i := 0; i < 25; i++ {
		rec := sealedRecorder("t1")
		rec.sealed = false
		rec.add(spanStep{kind: stepRouting, startNS: time.Now().UnixNano(), count: 2, a: "ordered", b: "a"})
		rec.add(spanStep{kind: stepAttempt, sent: true, attempt: 1, status: 200, startNS: time.Now().UnixNano(), id: newSpanID(), a: "a", b: "m", c: "public"})
		rec.sealed = true
		s.spans.offer(rec)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.spans.shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	rows := sink.rows()
	if len(rows) != 75 {
		t.Fatalf("wrote %d rows, want 75 (25 requests x 3 spans)", len(rows))
	}
	for _, b := range sink.batches {
		// A batch closes once it reaches batch_size rows; a request's spans
		// are never split.
		if len(b) > 12 || len(b)%3 != 0 {
			t.Fatalf("batch of %d rows", len(b))
		}
	}
	snap := s.spans.snapshot()
	if snap.Spans[store.SpanKindRequest][spanResultWritten] != 25 || snap.Spans[store.SpanKindRouting][spanResultWritten] != 25 || snap.Spans[store.SpanKindProviderAttempt][spanResultWritten] != 25 || snap.Batches["ok"] == 0 {
		t.Fatalf("%+v", snap)
	}
	if snap.WriteCount != snap.Batches["ok"] {
		t.Fatalf("write histogram %d batches, counter %d", snap.WriteCount, snap.Batches["ok"])
	}
}

func TestSpanWriteFailureDropsAndCounts(t *testing.T) {
	sink := &recordingSpanSink{fail: errors.New("database down")}
	s := spanTestServer(t, sink, config.SpanStoreWriter{QueueSize: 64, BatchSize: 1, Flush: 10 * time.Millisecond, MaxConnections: 1})
	s.spans.start()
	s.spans.offer(sealedRecorder("t1"))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.spans.shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	snap := s.spans.snapshot()
	if snap.Spans[store.SpanKindRequest][spanResultWriteFailed] != 1 || snap.Batches["failed"] != 1 || snap.LastError != "database_error" {
		t.Fatalf("%+v", snap)
	}
}

func TestSpanSamplingKeepsAlwaysRules(t *testing.T) {
	s := spanTestServer(t, &recordingSpanSink{}, config.SpanStoreWriter{QueueSize: 64, BatchSize: 1, Flush: time.Second, MaxConnections: 1})
	policy := config.SpansConfig{}.Base()
	policy.SampleRate = 0
	plain := sealedRecorder("t1")
	if s.spans.keep(plain, policy) {
		t.Fatal("sample_rate 0 must drop a request no rule keeps")
	}
	errored := sealedRecorder("t1")
	errored.req.status = 502
	fellBack := sealedRecorder("t1")
	fellBack.req.fellBack = true
	failedAttempt := sealedRecorder("t1")
	failedAttempt.steps = append(failedAttempt.steps, spanStep{kind: stepAttempt, sent: true, failed: true, status: 500})
	flagged := sealedRecorder("t1")
	flagged.steps = append(flagged.steps, spanStep{kind: stepGuardrail, c: "would_block"})
	evaluated := sealedRecorder("t1")
	evaluated.evaluated = true
	for name, rec := range map[string]*spanRecorder{"error": errored, "failed attempt": failedAttempt, "fallback": fellBack, "guardrail_flagged": flagged, "evaluated": evaluated} {
		if !s.spans.keep(rec, policy) {
			t.Fatalf("%s must be kept at sample_rate 0", name)
		}
	}
	policy.KeepAlways = []string{config.SpanKeepFallback}
	if s.spans.keep(errored, policy) || !s.spans.keep(fellBack, policy) {
		t.Fatal("only the listed keep_always rules keep a sampled-out request")
	}
	// Head sampling is by trace: every request of a trace decides alike,
	// and about the configured share is kept.
	policy.SampleRate, policy.KeepAlways = 0.25, nil
	kept := 0
	for i := 0; i < 4000; i++ {
		rec := sealedRecorder("t1")
		other := sealedRecorder("t1")
		other.req.traceID = rec.req.traceID
		a, b := s.spans.keep(rec, policy), s.spans.keep(other, policy)
		if a != b {
			t.Fatal("two requests of one trace sampled apart")
		}
		if a {
			kept++
		}
	}
	if kept < 850 || kept > 1150 {
		t.Fatalf("kept %d of 4000 at 0.25", kept)
	}
}

// finishedSpans runs one request through the root handler with the span
// store on and returns the recorder it sealed.
func finishedSpans(t *testing.T, s *Server, body string, headers map[string]string) (*spanRecorder, *httptest.ResponseRecorder) {
	t.Helper()
	got := make(chan *usageState, 1)
	s.finishedUsageHook = func(u *usageState) { got <- u }
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	u := <-got
	return u.spans, w
}

// With the flag off nothing is collected: no recorder, the request path
// unchanged (BenchmarkChatRequest measures the allocations).
func TestSpanStoreOffCollectsNothing(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(genAIAnswer))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	s.spans = newSpanWriter(s, &recordingSpanSink{}, config.SpanStoreWriter{QueueSize: 64, BatchSize: 1, Flush: time.Second, MaxConnections: 1})
	rec, w := finishedSpans(t, s, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`, nil)
	if rec != nil || w.Code != 200 || s.spans.snapshot().Queued != 0 {
		t.Fatal("span_store off must not record", rec, w.Code)
	}
}

// A fallback request records routing and two attempts that nest inside
// the request, in send order, with the charge-line attempt numbers; the
// caller's traceparent is joined (join mode) and its span is the parent.
func TestSpanStoreRecordsFallbackAndJoinsCallerTrace(t *testing.T) {
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer failing.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(genAIAnswer))
	}))
	defer upstream.Close()
	s := fixture(t, failing.URL, upstream.URL)
	c := s.config.Load()
	c.Features["span_store"] = true
	s.spans = newSpanWriter(s, &recordingSpanSink{}, config.SpanStoreWriter{QueueSize: 64, BatchSize: 1, Flush: time.Second, MaxConnections: 1})
	caller := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	rec, w := finishedSpans(t, s, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`, map[string]string{"traceparent": caller})
	if w.Code != 200 || rec == nil {
		t.Fatal(w.Code, w.Body.String())
	}
	if !strings.HasPrefix(w.Header().Get("Traceparent"), "00-4bf92f3577b34da6a3ce929d0e0e4736-") {
		t.Fatal("join mode continues the caller's trace", w.Header().Get("Traceparent"))
	}
	rows := buildSpanRows(rec, c.Spans.Effective())
	kinds := []string{}
	for _, r := range rows {
		kinds = append(kinds, r.Kind)
	}
	if strings.Join(kinds, ",") != "request,routing,provider_attempt,provider_attempt" {
		t.Fatal(kinds)
	}
	req := rows[0]
	if req.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" || req.ParentSpanID != "00f067aa0ba902b7" || req.TraceSource != "caller" || !req.FellBack || req.Origin != "app" || req.KeyID != "test" {
		t.Fatalf("request span %+v", req)
	}
	end := req.StartedAt.Add(time.Duration(req.DurationUS) * time.Microsecond)
	for i, r := range rows[1:] {
		if r.ParentSpanID != req.SpanID || r.TraceID != req.TraceID {
			t.Fatalf("span %d not a child of the request: %+v", i, r)
		}
		if r.StartedAt.Before(req.StartedAt) || r.StartedAt.Add(time.Duration(r.DurationUS)*time.Microsecond).After(end) {
			t.Fatalf("span %d does not nest inside the request", i)
		}
	}
	first, second := rows[2], rows[3]
	if *first.Attempt != 1 || first.Status != "error" || *first.HTTPStatus != 500 || *second.Attempt != 2 || second.Status != "ok" || !first.LLMCall || !second.LLMCall {
		t.Fatalf("attempts %+v %+v", first, second)
	}
	if !second.StartedAt.After(first.StartedAt) {
		t.Fatal("attempts out of send order")
	}
	if !strings.Contains(string(first.Attributes), `"outcome":"provider_error"`) || !strings.Contains(string(second.Attributes), `"final":true`) {
		t.Fatal(string(first.Attributes), string(second.Attributes))
	}
}

// In link mode the gateway mints its own trace id; the caller's ids are
// kept apart and recorded as a caller link, never as the stored tree.
func TestSpanStoreLinkModeKeepsCallerTraceApart(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(genAIAnswer))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Features["span_store"] = true
	c.Spans.CallerTrace = config.SpanCallerTraceLink
	s.spans = newSpanWriter(s, &recordingSpanSink{}, config.SpanStoreWriter{QueueSize: 64, BatchSize: 1, Flush: time.Second, MaxConnections: 1})
	caller := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	rec, w := finishedSpans(t, s, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`, map[string]string{"traceparent": caller})
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	rows := buildSpanRows(rec, c.Spans.Effective())
	req := rows[0]
	if req.TraceID == "4bf92f3577b34da6a3ce929d0e0e4736" || req.ParentSpanID != "" || req.TraceSource != "gateway" || req.CallerTraceID != "4bf92f3577b34da6a3ce929d0e0e4736" || req.CallerParentSpanID != "00f067aa0ba902b7" {
		t.Fatalf("%+v", req)
	}
	if !strings.Contains(string(req.Links), `"relation":"caller"`) || strings.Contains(w.Header().Get("Traceparent"), "4bf92f3577b34da6a3ce929d0e0e4736") {
		t.Fatal(string(req.Links), w.Header().Get("Traceparent"))
	}
	// The exported server span carries an OTLP link to the caller's span, so
	// an OpenTelemetry backend still joins the two traces.
	if links := (&usageState{spans: rec}).callerLinks(); len(links) != 1 || links[0].TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" || links[0].SpanID != "00f067aa0ba902b7" {
		t.Fatalf("%+v", links)
	}
	if links := (&usageState{spans: newSpanRecorder(4)}).callerLinks(); links != nil {
		t.Fatal("join mode exports no link")
	}
}

func TestSpanRecorderBoundsSpansPerRequest(t *testing.T) {
	rec := newSpanRecorder(4)
	for i := 0; i < 10; i++ {
		rec.add(spanStep{kind: stepGuardrail, a: "g", b: "input", c: "passed"})
	}
	if len(rec.steps) != 3 || rec.dropped != 7 {
		t.Fatalf("steps %d dropped %d", len(rec.steps), rec.dropped)
	}
	root := telemetry.NewRoot("")
	rec.req.traceID, rec.req.spanID, rec.req.team = root.TraceID, root.SpanID, "t1"
	rows := buildSpanRows(rec, config.SpansConfig{}.Base())
	if len(rows) != 4 || rows[0].DroppedSpans != 7 || !strings.Contains(string(rows[0].Attributes), `"dropped_spans":7`) {
		t.Fatal(len(rows), rows[0].DroppedSpans, string(rows[0].Attributes))
	}
}

// An MCP Apps resource operation is stored as a tool span of its server,
// named by its method, with its outcome and the size served; a tool call
// keeps its own name.
func TestSpanStoreKeepsMCPAppResourceOperations(t *testing.T) {
	rec := newSpanRecorder(8)
	root := telemetry.NewRoot("")
	r := httptest.NewRequest("GET", "/", nil).WithContext(context.WithValue(context.Background(), usageContextKey{}, &usageState{spans: rec}))
	spanAppResource(r, root.Child(), time.Now(), 200, "alpha", "resources/read", "served", 4096)
	spanAppResource(r, root.Child(), time.Now(), 404, "alpha", "resources/list", "not_found", 0)
	spanTool(r, root.Child(), time.Now(), 200, "alpha", "show")
	rec.req.traceID, rec.req.spanID, rec.req.team = root.TraceID, root.SpanID, "t1"
	rows := buildSpanRows(rec, config.SpansConfig{}.Base())
	got := map[string]string{}
	for _, row := range rows[1:] {
		got[row.Name] = row.Kind + " " + string(row.Attributes)
	}
	for name, want := range map[string][]string{
		"resources/read":    {"tool ", `"server":"alpha"`, `"method":"resources/read"`, `"outcome":"served"`, `"bytes":4096`},
		"resources/list":    {"tool ", `"outcome":"not_found"`, `"resources":0`},
		"execute_tool show": {"tool ", `"tool":"show"`},
	} {
		for _, part := range want {
			if !strings.Contains(got[name], part) {
				t.Fatalf("%s: %q lacks %s", name, got[name], part)
			}
		}
	}
	if strings.Contains(got["execute_tool show"], "outcome") {
		t.Fatalf("a tool call carries a resource outcome: %s", got["execute_tool show"])
	}
}

func TestSpanAttributesStayWithinBound(t *testing.T) {
	m := map[string]any{"route": strings.Repeat("r", 600), "status": 200, "operation": "chat", "requested_model": strings.Repeat("m", 300)}
	b := corekit.BoundAttributes(m, 256)
	if len(b) > 256 || !strings.Contains(string(b), `"attributes_truncated":true`) || !strings.Contains(string(b), `"status":200`) {
		t.Fatal(len(b), string(b))
	}
}

func TestSpanStorePolicyValidation(t *testing.T) {
	base := config.SpansConfig{}.Base()
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*config.SpanStorePolicy){
		"sample above 1":   func(p *config.SpanStorePolicy) { p.SampleRate = 1.5 },
		"unknown keep":     func(p *config.SpanStorePolicy) { p.KeepAlways = []string{"annotated"} },
		"retention 0":      func(p *config.SpanStorePolicy) { p.RetentionDays = 0 },
		"caller trace":     func(p *config.SpanStorePolicy) { p.CallerTrace = "adopt" },
		"script link":      func(p *config.SpanStorePolicy) { p.LogLinkTemplate = "javascript:alert(1)" },
		"http link":        func(p *config.SpanStorePolicy) { p.APMLinkTemplate = "http://apm.example.com/{trace_id}" },
		"unknown hole":     func(p *config.SpanStorePolicy) { p.APMLinkTemplate = "https://apm.example.com/{secret}" },
		"attribute bounds": func(p *config.SpanStorePolicy) { p.MaxAttributeBytes = 10 },
	} {
		p := base
		edit(&p)
		if p.Validate() == nil {
			t.Fatalf("%s must be refused", name)
		}
	}
	ok := base
	ok.LogLinkTemplate, ok.APMLinkTemplate = "https://logs.example.com/search?q=trace_id:{trace_id}", "http://localhost:16686/trace/{caller_trace_id}"
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	var decoded config.SpanStorePolicy
	if err := decoded.UnmarshalJSON([]byte(`{"sample_rate":1}`)); err == nil {
		t.Fatal("a partial policy must be refused")
	}
}

// A send with no answer is a transport failure without an HTTP status, as
// on its charge line, even though the client got a gateway 502.
func TestSpanTransportFailureHasNoStatus(t *testing.T) {
	rec := sealedRecorder("t1")
	rec.attempts = 1
	rec.steps = append(rec.steps, spanStep{kind: stepAttempt, sent: true, failed: true, transport: true, attempt: 1, status: 502, startNS: time.Now().UnixNano(), a: "a", b: "m"})
	rows := buildSpanRows(rec, config.SpansConfig{}.Base())
	at := rows[1]
	if at.HTTPStatus != nil || !strings.Contains(string(at.Attributes), `"outcome":"transport_failure"`) || at.Status != "error" {
		t.Fatalf("%+v %s", at.HTTPStatus, at.Attributes)
	}
}

// A client cannot mark its own request as evaluation traffic with a
// request ID that looks like a judge's.
func TestSpanOriginIgnoresClientJudgeLookalike(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(genAIAnswer))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["span_store"] = true })
	s.spans = newSpanWriter(s, &recordingSpanSink{}, config.SpanStoreWriter{QueueSize: 64, BatchSize: 1, Flush: time.Second, MaxConnections: 1})
	rec, w := finishedSpans(t, s, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`, map[string]string{"X-Request-Id": "x.judge.y"})
	if w.Code != 200 || rec.req.origin != "app" {
		t.Fatal(w.Code, rec.req.origin)
	}
}
