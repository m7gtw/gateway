package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// cutStreamUpstream answers a chat stream with one chunk and then drops the
// connection: an answer that started and never ended. calls counts sends.
func cutStreamUpstream(t *testing.T, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"part\"},\"finish_reason\":null}]}\n\n"))
		_ = http.NewResponseController(w).Flush()
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(upstream.Close)
	return upstream
}

const cutStreamRequest = `{"model":"public","stream":true,"messages":[{"role":"user","content":"x"}]}`

// A stream the provider cut after its first byte told the client
// (stream_interrupted) and nobody else: the request's records said 200 with
// no error and the provider error counter did not move. The status stays
// the one the client received; the error code and the counter say the rest,
// with and without stream_usage.
func TestCutStreamIsRecordedAsProviderError(t *testing.T) {
	for _, usage := range []bool{false, true} {
		upstream := cutStreamUpstream(t, nil)
		s := fixture(t, upstream.URL)
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["stream_usage"] = usage })
		drain := attachEvents(t, s)
		got := call(s, "POST", "/v1/chat/completions", testToken, cutStreamRequest)
		e := oneEvent(t, drain())
		if got.Code != 200 || !strings.Contains(got.Body.String(), `"code":"stream_interrupted"`) || strings.Contains(got.Body.String(), "[DONE]") {
			t.Fatalf("stream_usage=%t client answer %d %s", usage, got.Code, got.Body.String())
		}
		if e["status"] != float64(200) || e["error_code"] != "stream_interrupted" || e["result"] != "server_error" || e["truncated"] != true {
			t.Fatalf("stream_usage=%t event: %v", usage, e)
		}
		// Usage is absent, never zero: nothing proves what was delivered.
		if tokens := e["tokens"].(map[string]any); tokens["output"] != nil {
			t.Fatalf("stream_usage=%t tokens of a cut stream: %v", usage, tokens)
		}
		var metrics strings.Builder
		s.metrics.Write(&metrics)
		if !strings.Contains(metrics.String(), `gateway_provider_errors_total{provider="a",model="public",class="stream_interrupted"} 1`) {
			t.Fatalf("stream_usage=%t provider errors:\n%s", usage, linesWith(metrics.String(), "gateway_provider_errors_total"))
		}
		if totals := s.metrics.Operational().Providers["a"]; totals.Errors != 1 || totals.Attempts != 1 {
			t.Fatalf("stream_usage=%t operational totals %+v", usage, totals)
		}
	}
}

func linesWith(text, needle string) string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, needle) {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// A complete stream arms nothing: no error code, no provider error.
func TestCompleteStreamRecordsNoProviderError(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"all\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	drain := attachEvents(t, s)
	got := call(s, "POST", "/v1/chat/completions", testToken, cutStreamRequest)
	e := oneEvent(t, drain())
	var metrics strings.Builder
	s.metrics.Write(&metrics)
	if got.Code != 200 || e["error_code"] != nil || e["result"] != "success" || e["truncated"] != false || strings.Contains(metrics.String(), `class="stream_interrupted"`) {
		t.Fatalf("complete stream: %v\n%s", e, linesWith(metrics.String(), "gateway_provider_errors_total"))
	}
}

// The circuit breaker counts the cut: a replica that accepts requests and
// drops their streams opens its circuit at the threshold, and the next
// request is refused without a send.
func TestCutStreamsOpenTheCircuit(t *testing.T) {
	var calls atomic.Int32
	upstream := cutStreamUpstream(t, &calls)
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	threshold := 2
	c.Features["circuit_breaker"] = true
	c.Resiliency.CircuitBreaker = config.CircuitBreakerConfig{FailureThreshold: &threshold, OpenDuration: "1m"}
	for i := 0; i < threshold; i++ {
		if got := call(s, "POST", "/v1/chat/completions", testToken, cutStreamRequest); got.Code != 200 {
			t.Fatalf("cut stream %d: %d %s", i, got.Code, got.Body.String())
		}
	}
	got := call(s, "POST", "/v1/chat/completions", testToken, cutStreamRequest)
	if got.Code != 503 || calls.Load() != int32(threshold) {
		t.Fatalf("after %d cut streams: status %d, sends %d: %s", threshold, got.Code, calls.Load(), got.Body.String())
	}
}

// The late outcomes: a cut counts once and only after the answer; the next
// answer that only started does not clear it, an answer relayed whole does;
// a request whose context ended is neutral.
func TestBreakerLateStreamCutFences(t *testing.T) {
	s, c, target, p := breakerFixture(t, 3)
	failures := func() int {
		s.breakers.mu.Lock()
		defer s.breakers.mu.Unlock()
		n := 0
		for _, entry := range s.breakers.entries {
			n += entry.failures
		}
		return n
	}
	attempt := func(ctx context.Context) func(int, error) {
		t.Helper()
		done, ok := s.beforeAttempt(ctx, c, target, p, "/chat/completions")
		if !ok {
			t.Fatal("attempt denied")
		}
		return done
	}
	// Before the first outcome nothing counts; after it, once.
	done := attempt(context.Background())
	done(200, errProviderStreamCut)
	if failures() != 0 {
		t.Fatal("a cut before the answer counted")
	}
	done(200, errAnswerLateOutcome)
	done(200, errProviderStreamCut)
	done(200, errProviderStreamCut)
	done(200, errProviderAnswerDone)
	if failures() != 1 {
		t.Fatalf("failures after one cut = %d", failures())
	}
	// The next answer starts: the cut stays counted until an answer ends.
	done = attempt(context.Background())
	done(200, errAnswerLateOutcome)
	if failures() != 1 {
		t.Fatalf("an answer that only started cleared the cut: %d", failures())
	}
	done(200, errProviderAnswerDone)
	if failures() != 0 {
		t.Fatalf("a whole answer did not clear the cut: %d", failures())
	}
	// A success whose caller reports no end (a video job, any path that
	// does not arm) clears a pending cut as before, so it can never stay
	// behind traffic that has no end to report; its late outcome is ignored.
	done = attempt(context.Background())
	done(200, errAnswerLateOutcome)
	done(200, errProviderStreamCut)
	done = attempt(context.Background())
	done(200, nil)
	if failures() != 0 {
		t.Fatalf("a plain success did not clear the pending cut: %d", failures())
	}
	done(200, errProviderStreamCut)
	if failures() != 0 {
		t.Fatal("a late cut counted for an attempt that announced none")
	}
	// The client left: neutral.
	ctx, cancel := context.WithCancel(context.Background())
	done = attempt(ctx)
	done(200, errAnswerLateOutcome)
	cancel()
	done(200, errProviderStreamCut)
	if failures() != 0 {
		t.Fatal("a cut after the request ended counted")
	}
	// Three cuts in a row open the circuit.
	for i := 0; i < 3; i++ {
		done = attempt(context.Background())
		done(200, errAnswerLateOutcome)
		done(200, errProviderStreamCut)
	}
	if _, ok := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions"); ok {
		t.Fatal("three cut streams left the circuit closed")
	}
	// Half-open: the probe's answer closes the circuit; its own cut
	// reopens it at once, without waiting for the threshold again.
	now := time.Now().Add(2 * time.Second)
	s.breakers.now = func() time.Time { return now }
	probe := attempt(context.Background())
	probe(200, errAnswerLateOutcome)
	if _, ok := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions"); !ok {
		t.Fatal("the probe's answer did not close the circuit")
	}
	probe(200, errProviderStreamCut)
	if _, ok := s.beforeAttempt(context.Background(), c, target, p, "/chat/completions"); ok {
		t.Fatal("a cut probe left the circuit closed")
	}
}

// A healthy destination between two cuts keeps the circuit closed.
func TestWholeAnswerClearsCutStreams(t *testing.T) {
	var cutNext atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"part\"},\"finish_reason\":null}]}\n\n"))
		_ = http.NewResponseController(w).Flush()
		if cutNext.Load() {
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		_, _ = w.Write([]byte("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	threshold := 2
	c.Features["circuit_breaker"] = true
	c.Resiliency.CircuitBreaker = config.CircuitBreakerConfig{FailureThreshold: &threshold, OpenDuration: "1m"}
	for _, cut := range []bool{true, false, true, false} {
		cutNext.Store(cut)
		if got := call(s, "POST", "/v1/chat/completions", testToken, cutStreamRequest); got.Code != 200 {
			t.Fatalf("cut=%t: %d %s", cut, got.Code, got.Body.String())
		}
	}
}

// A body the provider cuts on the buffered relay (speech, images,
// embeddings) is recorded the same way; a client that received all of it
// is not.
func TestCutBufferedAnswerIsRecorded(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Header().Set("Content-Length", "4096")
		_, _ = w.Write(make([]byte, 1024))
		_ = http.NewResponseController(w).Flush()
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
		}
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(cfg *liveConfig) {
		cfg.Models[0].Capabilities = []string{"audio_speech"}
		addTestMediaPrices(cfg, "a", "per_character", "upstream-model")
	})
	drain := attachEvents(t, s)
	got := jsonCallAs(s, "/v1/audio/speech", testToken, `{"model":"public","input":"hello","voice":"alloy"}`)
	e := oneEvent(t, drain())
	if got.Code != 200 || e["error_code"] != "stream_interrupted" || e["result"] != "server_error" || e["truncated"] != true {
		t.Fatalf("cut clip %d: %v", got.Code, e)
	}
}

// The request log row keeps the code, and the log's error filter finds the
// row although its status is 200 (PostgreSQL).
func TestCutStreamRequestLogRowPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	upstream := cutStreamUpstream(t, nil)
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["usage_analytics"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].Team = "platform" })
	s.SetStore(db, 0)
	send := func(id, body string) {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("X-Request-Id", id)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", id, w.Code, w.Body.String())
		}
		_, _ = io.Copy(io.Discard, w.Body)
	}
	send("cut-1", cutStreamRequest)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	window := store.Filter{From: time.Now().Add(-time.Minute), To: time.Now().Add(time.Minute)}
	list := func(status string) []store.UsageEvent {
		page, err := db.ListUsage(ctx, store.LogFilter{Filter: window, Status: status, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		return page.Items
	}
	failed := list("error")
	if len(failed) != 1 || failed[0].RequestID != "cut-1" || failed[0].Status != 200 || failed[0].ErrorCode != "stream_interrupted" || failed[0].OutputTokens != nil {
		t.Fatalf("error filter: %+v", failed)
	}
	if ok := list("success"); len(ok) != 0 {
		t.Fatalf("success filter kept the cut stream: %+v", ok)
	}
	if all := list("all"); len(all) != 1 {
		t.Fatalf("all: %+v", all)
	}
}

// The OTLP server span of a cut answer is an error with its cause, though
// its HTTP status is the 200 already sent.
func TestCutStreamServerSpanIsAnError(t *testing.T) {
	upstream := cutStreamUpstream(t, nil)
	s := fixture(t, upstream.URL)
	got := make(chan *usageState, 1)
	s.finishedUsageHook = func(u *usageState) { got <- u }
	call(s, "POST", "/v1/chat/completions", testToken, cutStreamRequest)
	u := <-got
	if u.streamCut != "provider" {
		t.Fatalf("stream cut %q", u.streamCut)
	}
	if g := s.serverGenAI(s.config.Load(), u, 200, nil); g == nil || g.ErrorType != "stream_interrupted" {
		t.Fatalf("server span error type: %+v", g)
	}
}

// Every way a started answer is cut has its code; a problem code the client
// received wins, and an error status needs none.
func TestOutcomeErrorCode(t *testing.T) {
	for _, tc := range []struct {
		cut, problem string
		status       int
		want         string
	}{
		{"", "", 200, ""},
		{"provider", "", 200, "stream_interrupted"},
		{"provider", "", 0, "stream_interrupted"},
		{"gateway", "", 200, "stream_aborted"},
		{"client", "", 200, "client_closed_stream"},
		{"provider", "guardrail_blocked_output", 200, "guardrail_blocked_output"},
		{"gateway", "", 500, ""},
		{"client", "", 499, ""},
	} {
		rec := &statusWriter{status: tc.status, errorCode: tc.problem}
		if got := outcomeErrorCode(rec, &usageState{streamCut: tc.cut}); got != tc.want {
			t.Errorf("cut %q problem %q status %d: %q, want %q", tc.cut, tc.problem, tc.status, got, tc.want)
		}
	}
	for _, code := range []string{streamInterruptedCode, streamAbortedCode, streamClientClosedCode} {
		found := false
		for _, known := range store.CutAnswerCodes {
			found = found || known == code
		}
		if !found {
			t.Errorf("%s is not in store.CutAnswerCodes", code)
		}
	}
}

// The request journey of a cut answer says it failed, and a cut code is
// never read as a refusal before the provider.
func TestRequestJourneyOfCutAnswer(t *testing.T) {
	base := store.UsageEvent{At: time.Unix(10, 0), RequestID: "r1", TraceID: strings.Repeat("a", 32), Team: "t1", Model: "m", Provider: "p", Status: 200, DurationMS: 9}
	view := func(e store.UsageEvent) requestJourneyView {
		return buildRequestJourney("r1", store.RequestJourneyRecords{Events: []store.JourneyEvent{{UsageEvent: e}}}, journeyVisibility{})
	}
	cut := base
	cut.ErrorCode = streamInterruptedCode
	if v := view(cut); journeyStageState(v, "upstream") != "failed" || journeyStageState(v, "response") != "failed" || journeyStageState(v, "admission") != "passed" {
		t.Fatalf("provider cut: %+v", v.Stages)
	}
	left := base
	left.ErrorCode, left.Provider = streamClientClosedCode, ""
	if v := view(left); journeyStageState(v, "admission") != "passed" || journeyStageState(v, "response") != "failed" {
		t.Fatalf("client cut without a provider: %+v", v.Stages)
	}
	if v := view(base); journeyStageState(v, "response") != "succeeded" {
		t.Fatalf("whole answer: %+v", v.Stages)
	}
}
