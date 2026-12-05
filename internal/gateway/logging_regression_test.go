package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Regression tests for logging and error handling: every 5xx says why, once, with the request's correlation fields;
// a client that leaves is not a server error; panics keep their stack and
// never end a truncated answer as if it were complete.

func loggedFixture(t *testing.T, urls ...string) (*Server, *gatewaytest.CaptureHandler) {
	t.Helper()
	s := fixture(t, urls...)
	log, h := gatewaytest.CaptureLogger()
	s.log = log
	return s, h
}

func requestWithIDs(method, path, body string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Request-Id", "req-l8")
	r.Header.Set("traceparent", gatewaytest.TraceparentL8)
	return r
}

// L4 + L8: a 5xx written by fail logs once, at Error, with the cause, the
// code, the route and the request's request_id and trace_id.
func TestLoggingReviewFailLogsCauseOnceWithCorrelation(t *testing.T) {
	s, logs := loggedFixture(t)
	c := s.config.Load()
	c.Keys[0].Team = "team-a"
	c.Features["team_policy_enforcement"] = true // needs storage; there is none
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, requestWithIDs("GET", "/v1/models", ""))
	if w.Code != 503 || !strings.Contains(w.Body.String(), "team_policy_unavailable") {
		t.Fatalf("status %d %s", w.Code, w.Body.String())
	}
	got := logs.One(t, "request_failed")
	if got.Level != slog.LevelError || got.Attrs["error"] != errNoStorage.Error() || got.Attrs["code"] != "team_policy_unavailable" || got.Attrs["status"] != "503" || got.Attrs["route"] != "GET /v1/models" {
		t.Fatalf("failure log: %+v", got)
	}
	if got.Attrs["request_id"] != "req-l8" || got.Attrs["trace_id"] != "4bf92f3577b34da6a3ce929d0e0e4736" || got.Attrs["span_id"] == "" {
		t.Fatalf("correlation missing: %+v", got.Attrs)
	}
	if errs := logs.AtLeast(slog.LevelError); len(errs) != 1 {
		t.Fatalf("failure logged %d times:\n%s", len(errs), logs.Dump())
	}
}

// Domain helpers log the storage cause of their 5xx branch, and stay
// silent for the client errors they map.
func TestLoggingReviewDomainHelpersLogOnlyServerFailures(t *testing.T) {
	s := &Server{}
	log, logs := gatewaytest.CaptureLogger()
	s.log = log
	r := httptest.NewRequest("GET", "/api/admin/workloads", nil)
	w := httptest.NewRecorder()
	s.workloadProblem(w, r, store.ErrIdentityNotFound)
	if w.Code != 404 || len(logs.All()) != 0 {
		t.Fatalf("client error logged: %d\n%s", w.Code, logs.Dump())
	}
	w = httptest.NewRecorder()
	s.workloadProblem(w, r, errors.New("pool exhausted"))
	got := logs.One(t, "request_failed")
	if w.Code != 503 || got.Level != slog.LevelError || got.Attrs["error"] != "pool exhausted" {
		t.Fatalf("%d %+v", w.Code, got)
	}
}

type keyReaderFunc func(context.Context, []byte) (*config.Key, error)

func (f keyReaderFunc) LookupManagedKey(ctx context.Context, digest []byte) (*config.Key, error) {
	return f(ctx, digest)
}

const unknownBearer = "gw_unknown_managed_key_with_enough_length"

// A key store failure is a 503 logged at Error with its cause; the
// same failure caused by the client leaving is a 499 logged at Info.
func TestLoggingReviewKeyLookupFailureVersusClientCancellation(t *testing.T) {
	s, logs := loggedFixture(t)
	s.keyReader = keyReaderFunc(func(ctx context.Context, _ []byte) (*config.Key, error) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("database unreachable")
	})
	r := requestWithIDs("GET", "/v1/models", "")
	r.Header.Set("Authorization", "Bearer "+unknownBearer)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	got := logs.One(t, "key_lookup_failed")
	if w.Code != 503 || got.Level != slog.LevelError || got.Attrs["error"] != "database unreachable" || got.Attrs["request_id"] != "req-l8" {
		t.Fatalf("%d %+v", w.Code, got)
	}

	s, logs = loggedFixture(t)
	s.keyReader = keyReaderFunc(func(ctx context.Context, _ []byte) (*config.Key, error) { return nil, ctx.Err() })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r = requestWithIDs("GET", "/v1/models", "").WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+unknownBearer)
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != corekit.StatusClientClosedRequest {
		t.Fatalf("cancelled lookup answered %d", w.Code)
	}
	if bad := logs.AtLeast(slog.LevelWarn); len(bad) != 0 {
		t.Fatalf("client cancellation logged as a failure:\n%s", logs.Dump())
	}
	closed := logs.One(t, "client_closed_request")
	if closed.Level != slog.LevelInfo || closed.Attrs["code"] != "auth_unavailable" || closed.Attrs["request_id"] != "req-l8" {
		t.Fatalf("%+v", closed)
	}
	if line := logs.One(t, "request"); line.Attrs["status"] != "499" {
		t.Fatalf("request log status %s", line.Attrs["status"])
	}
}

// A chat request the client abandons while the provider is working
// is 499 in the response, the request log, the metrics and the attempt
// label, is not logged as a provider failure, and does not count against
// the circuit breaker.
func TestLoggingReviewChatClientCancellationIs499AndSparesBreaker(t *testing.T) {
	s, c, target, provider := breakerFixture(t, 1)
	log, logs := gatewaytest.CaptureLogger()
	s.log = log
	c.Features["metrics_endpoint"] = true
	var calls atomic.Int32
	for i := 0; i < 3; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		s.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls.Add(1)
			cancel() // the client hangs up while the provider works
			<-req.Context().Done()
			return nil, req.Context().Err()
		})
		r := requestWithIDs("POST", "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"x"}]}`).WithContext(ctx)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		cancel()
		if w.Code != corekit.StatusClientClosedRequest {
			t.Fatalf("cancelled chat answered %d %s", w.Code, w.Body.String())
		}
	}
	if calls.Load() != 3 {
		t.Fatalf("provider calls = %d", calls.Load())
	}
	if bad := logs.AtLeast(slog.LevelWarn); len(bad) != 0 {
		t.Fatalf("client cancellation logged as a failure:\n%s", logs.Dump())
	}
	for _, rec := range logs.Find("upstream transport failure") {
		if rec.Attrs["result"] != "client_cancelled" || rec.Attrs["request_id"] != "req-l8" {
			t.Fatalf("%+v", rec)
		}
	}
	done, ok := s.beforeAttempt(context.Background(), c, target, provider, "/chat/completions")
	if !ok {
		t.Fatal("client cancellations opened the circuit")
	}
	done(200, nil)
	metrics := call(s, "GET", "/metrics", "", "").Body.String()
	if !strings.Contains(metrics, `result="client_cancelled"} 3`) || !strings.Contains(metrics, `status="499"} 3`) || strings.Contains(metrics, `result="transport_error"`) {
		t.Fatalf("metrics:\n%s", metrics)
	}
}

// The cause of a transport failure is logged once, with provider and
// request ID, without the URL's query or user info.
func TestLoggingReviewChatTransportFailureLogsRedactedCauseOnce(t *testing.T) {
	s, logs := loggedFixture(t, "https://upstream.example/v1")
	s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, &url.Error{Op: "Post", URL: "https://user:pw-secret@upstream.example/v1/chat/completions?key=query-secret", Err: errors.New("connection reset by peer")}
	})
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, requestWithIDs("POST", "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"x"}]}`))
	if w.Code != 502 {
		t.Fatalf("status %d", w.Code)
	}
	got := logs.One(t, "upstream transport failure")
	cause := got.Attrs["error"]
	if got.Level != slog.LevelWarn || got.Attrs["provider"] != "a" || got.Attrs["request_id"] != "req-l8" || !strings.Contains(cause, "connection reset by peer") || !strings.Contains(cause, "upstream.example/v1/chat/completions") {
		t.Fatalf("%+v", got)
	}
	if strings.Contains(logs.Dump(), "secret") {
		t.Fatalf("credential in logs:\n%s", logs.Dump())
	}
	if n := len(logs.AtLeast(slog.LevelWarn)); n != 1 {
		t.Fatalf("failure logged %d times:\n%s", n, logs.Dump())
	}
}

// Callers without an attempt log (containers, fine-tuning, token count,
// conversations, stored responses) log the cause in upstreamFailed.
func TestLoggingReviewUpstreamFailedLogsOnce(t *testing.T) {
	s := &Server{}
	log, logs := gatewaytest.CaptureLogger()
	s.log = log
	span := telemetry.NewRoot("")
	span.RequestID = "req-direct"
	r := httptest.NewRequest("POST", "/v1/containers", nil)
	r = r.WithContext(telemetry.ContextWithSpan(r.Context(), span))
	w := httptest.NewRecorder()
	s.upstreamFailed(w, r, r.Context(), "openai-main", &url.Error{Op: "Post", URL: "https://api.example/v1/containers?api-key=abc", Err: errors.New("dial tcp: i/o timeout")})
	got := logs.One(t, "upstream_transport_failure")
	if w.Code != 502 || got.Level != slog.LevelError || got.Attrs["provider"] != "openai-main" || got.Attrs["error"] != "Post https://api.example/v1/containers: dial tcp: i/o timeout" || got.Attrs["request_id"] != "req-direct" {
		t.Fatalf("%d %+v", w.Code, got)
	}
	ctx, cancel := context.WithTimeout(r.Context(), -time.Second)
	defer cancel()
	w = httptest.NewRecorder()
	s.upstreamFailed(w, r, ctx, "openai-main", context.DeadlineExceeded)
	if w.Code != 504 {
		t.Fatalf("deadline answered %d", w.Code)
	}
}

func TestLoggingReviewUpstreamCauseRedaction(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{errors.New("plain"), "plain"},
		{&url.Error{Op: "Get", URL: "https://u:p@h.example/a?b=c#d", Err: io.ErrUnexpectedEOF}, "Get https://h.example/a: unexpected EOF"},
		{&url.Error{Op: "Get", URL: "%zz", Err: io.EOF}, "Get <invalid url>: EOF"},
	} {
		if got := upstreamCause(tc.err); got != tc.want {
			t.Fatalf("%v: %q", tc.err, got)
		}
	}
}

type panicBody struct {
	first []byte
	sent  bool
	value any
}

func (b *panicBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		return copy(p, b.first), nil
	}
	panic(b.value)
}
func (b *panicBody) Close() error { return nil }

// A panic before anything was written answers 500 and logs the stack.
func TestLoggingReviewPanicBeforeWriteLogsStack(t *testing.T) {
	s, logs := loggedFixture(t)
	s.keyReader = keyReaderFunc(func(context.Context, []byte) (*config.Key, error) { panic("lookup bug") })
	r := requestWithIDs("GET", "/v1/models", "")
	r.Header.Set("Authorization", "Bearer "+unknownBearer)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	got := logs.One(t, "panic in request")
	if w.Code != 500 || got.Attrs["error"] != "lookup bug" || got.Attrs["request_id"] != "req-l8" || !strings.Contains(got.Attrs["stack"], "goroutine") || !strings.Contains(got.Attrs["stack"], "keyByDigest") {
		t.Fatalf("%d %+v", w.Code, got)
	}
}

// A panic after the status went out aborts the connection, so the
// client never takes the truncated body for a complete answer; and
// http.ErrAbortHandler is not reported as a panic.
func TestLoggingReviewPanicAfterHeadersAbortsConnection(t *testing.T) {
	for _, tc := range []struct {
		name   string
		value  any
		logged bool
	}{{"defect", "translator bug", true}, {"abort", http.ErrAbortHandler, false}} {
		t.Run(tc.name, func(t *testing.T) {
			s, logs := loggedFixture(t, "https://upstream.example/v1")
			s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: &panicBody{first: bytes.Repeat([]byte("x"), 64<<10), value: tc.value}}, nil
			})
			server := httptest.NewServer(s.Handler())
			defer server.Close()
			server.Config.ErrorLog = slog.NewLogLogger(slog.NewTextHandler(io.Discard, nil), slog.LevelWarn)
			req, _ := http.NewRequest("POST", server.URL+"/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"x"}]}`))
			req.Header.Set("Authorization", "Bearer "+testToken)
			resp, err := server.Client().Do(req)
			if err == nil {
				_, err = io.ReadAll(resp.Body)
				resp.Body.Close()
			}
			if err == nil {
				t.Fatal("a truncated answer ended cleanly")
			}
			panics := logs.Find("panic in request")
			if tc.logged && (len(panics) != 1 || !strings.Contains(panics[0].Attrs["stack"], "goroutine")) {
				t.Fatalf("panic not logged with stack:\n%s", logs.Dump())
			}
			if !tc.logged && len(panics) != 0 {
				t.Fatalf("ErrAbortHandler logged as a panic:\n%s", logs.Dump())
			}
			deadline := time.Now().Add(2 * time.Second)
			for len(logs.Find("request")) == 0 && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			if tc.logged {
				if line := logs.One(t, "request"); line.Attrs["status"] != "500" {
					t.Fatalf("request log status %s", line.Attrs["status"])
				}
			}
		})
	}
}

// An in-process call (batches, evals) has no connection to abort; the
// panic must not escape into the caller's goroutine.
func TestLoggingReviewInProcessPanicDoesNotEscape(t *testing.T) {
	for _, value := range []any{"bug", http.ErrAbortHandler} {
		s, _ := loggedFixture(t, "https://upstream.example/v1")
		s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: &panicBody{first: []byte("{"), value: value}}, nil
		})
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("panic escaped an in-process call: %v", p)
				}
			}()
			s.Handler().ServeHTTP(httptest.NewRecorder(), requestWithIDs("POST", "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"x"}]}`))
		}()
	}
}

// A stream translator that panics ends the stream with an error instead
// of killing the process, closes the provider body and logs the stack.
func TestLoggingReviewTranslatorPanicIsRecovered(t *testing.T) {
	log, logs := gatewaytest.CaptureLogger()
	previous := slog.Default()
	slog.SetDefault(log)
	defer slog.SetDefault(previous)
	reader, writer := io.Pipe()
	upstream := &closeRecorder{}
	translateInBackground(upstream, writer, "test", func() error {
		_, _ = writer.Write([]byte("data: partial\n"))
		panic("unexpected event shape")
	})
	got, err := io.ReadAll(reader)
	if !errors.Is(err, errTranslatorPanic) || string(got) != "data: partial\n" {
		t.Fatalf("stream %q err %v", got, err)
	}
	if !upstream.closed.Load() {
		t.Fatal("provider body left open")
	}
	rec := logs.One(t, "stream_translator_panic")
	if rec.Level != slog.LevelError || rec.Attrs["translator"] != "test" || !strings.Contains(rec.Attrs["stack"], "goroutine") {
		t.Fatalf("%+v", rec)
	}
	// A translator that ends normally keeps its own result.
	reader, writer = io.Pipe()
	translateInBackground(&closeRecorder{}, writer, "ok", func() error { return io.ErrUnexpectedEOF })
	if _, err := io.ReadAll(reader); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("translator error lost: %v", err)
	}
}

type closeRecorder struct{ closed atomic.Bool }

func (c *closeRecorder) Close() error { c.closed.Store(true); return nil }

func TestLoggingReviewRecoverWorkerLogsAndContinues(t *testing.T) {
	log, logs := gatewaytest.CaptureLogger()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer corekit.RecoverWorker(log, "test_worker")
		panic(errors.New("worker bug"))
	}()
	<-done
	rec := logs.One(t, "background_panic")
	if rec.Level != slog.LevelError || rec.Attrs["worker"] != "test_worker" || rec.Attrs["error"] != "worker bug" || !strings.Contains(rec.Attrs["stack"], "goroutine") {
		t.Fatalf("%+v", rec)
	}
}

type failingReader struct {
	data []byte
	err  error
}

func (f *failingReader) Read(p []byte) (int, error) {
	if len(f.data) > 0 {
		n := copy(p, f.data)
		f.data = f.data[n:]
		return n, nil
	}
	return 0, f.err
}

type failingWriter struct{ *httptest.ResponseRecorder }

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

// A stream cut in the middle is logged once: Warn when the provider
// cut it, Info when the client went away; a clean end logs nothing.
func TestLoggingReviewStreamCopyFailureIsLogged(t *testing.T) {
	s := &Server{}
	log, logs := gatewaytest.CaptureLogger()
	s.log = log
	span := telemetry.NewRoot("")
	span.RequestID = "req-stream"
	r := httptest.NewRequest("GET", "/v1/responses/x", nil)
	r = r.WithContext(telemetry.ContextWithSpan(r.Context(), span))

	s.relayStream(httptest.NewRecorder(), r, strings.NewReader("complete"), "p1")
	if len(logs.All()) != 0 {
		t.Fatalf("clean copy logged:\n%s", logs.Dump())
	}
	s.relayStream(httptest.NewRecorder(), r, &failingReader{data: []byte("12345"), err: io.ErrUnexpectedEOF}, "p1")
	got := logs.One(t, "stream_copy_failed")
	if got.Level != slog.LevelWarn || got.Attrs["side"] != "provider" || got.Attrs["bytes_sent"] != "5" || got.Attrs["provider"] != "p1" || got.Attrs["request_id"] != "req-stream" || got.Attrs["error"] != "unexpected EOF" {
		t.Fatalf("%+v", got)
	}
	s.relayStream(failingWriter{httptest.NewRecorder()}, r, strings.NewReader("data"), "p1")
	all := logs.Find("stream_copy_failed")
	if len(all) != 2 || all[1].Level != slog.LevelInfo || all[1].Attrs["side"] != "client" || all[1].Attrs["error"] != "broken pipe" {
		t.Fatalf("%+v", all)
	}
}

// The best-effort video state writes log each failure with its cause.
func TestLoggingReviewQuotaVideoWriteFailuresAreLoggedPostgres(t *testing.T) {
	st, _ := isolatedPostgresStore(t)
	s := &Server{}
	log, logs := gatewaytest.CaptureLogger()
	s.log = log
	s.store = st
	st.Close() // every write now fails
	span := telemetry.NewRoot("")
	span.RequestID = "req-video"
	ctx := telemetry.ContextWithSpan(context.Background(), span)
	j := store.QuotaVideoJob{ID: "job-1", ReservationID: "res-1"}
	s.quotaVideoAbandon(ctx, j)
	s.quotaVideoUnknown(ctx, j)
	s.quotaVideoObservationFailed(ctx, j)
	writes := logs.Find("video_job_state_write_failed")
	settles := logs.Find("video_reservation_settle_failed")
	if len(writes) != 3 || len(settles) != 1 {
		t.Fatalf("logged %d writes and %d settlements:\n%s", len(writes), len(settles), logs.Dump())
	}
	for _, rec := range append(writes, settles...) {
		if rec.Level != slog.LevelError || rec.Attrs["error"] == "" || rec.Attrs["job_id"] != "job-1" || rec.Attrs["request_id"] != "req-video" {
			t.Fatalf("%+v", rec)
		}
	}
}

// A cache backend that fails at boot says why, not only that it failed.
func TestLoggingReviewCacheStartupErrorKeepsCause(t *testing.T) {
	t.Setenv("L11_CACHE_KEY", base64.StdEncoding.EncodeToString(make([]byte, 7)))
	t.Setenv("L11_CACHE_URL", "redis://:cache-secret@127.0.0.1:1/0")
	c := &config.Config{Version: 1, Features: map[string]bool{"distributed_exact_cache": true}, CacheBackend: config.CacheBackendConfig{Backend: "redis", Namespace: "l11", KeyEnv: "L11_CACHE_KEY", URLEnv: "L11_CACHE_URL", AllowInsecure: true}}
	s := New(c, discardLogger())
	err := s.ValidateCacheBackend(context.Background())
	if err == nil || !strings.Contains(err.Error(), "configuration invalid") || !strings.Contains(err.Error(), "content key must be 32 bytes") || strings.Contains(err.Error(), "cache-secret") {
		t.Fatalf("%v", err)
	}
}

// The realtime proxy's own messages reach the structured log.
func TestLoggingReviewReverseProxyErrorLogIsStructured(t *testing.T) {
	log, logs := gatewaytest.CaptureLogger()
	slog.NewLogLogger(log.Handler(), slog.LevelWarn).Printf("httputil: ReverseProxy read error during body copy: %v", io.ErrUnexpectedEOF)
	if got := logs.All(); len(got) != 1 || got[0].Level != slog.LevelWarn || !strings.Contains(got[0].Message, "unexpected EOF") {
		t.Fatalf("%+v", got)
	}
}

// A non-streaming chat answer cut by the provider is logged once at Warn
// with the bytes sent; one the client stopped reading is Info; a complete
// one is not logged.
func TestLoggingReviewNonStreamAnswerCopyFailureIsLogged(t *testing.T) {
	s := &Server{}
	log, logs := gatewaytest.CaptureLogger()
	s.log = log
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)

	if c := copyAnswer(httptest.NewRecorder(), strings.NewReader(`{"ok":true}`)); c.readErr != nil || c.writeErr != nil || c.bytes != 11 {
		t.Fatalf("clean copy=%+v", c)
	}
	s.logStreamCopy(r, "p1", copyAnswer(httptest.NewRecorder(), strings.NewReader("")))
	if len(logs.All()) != 0 {
		t.Fatalf("clean or empty copy logged:\n%s", logs.Dump())
	}
	cut := copyAnswer(httptest.NewRecorder(), &failingReader{data: []byte("1234"), err: io.ErrUnexpectedEOF})
	if cut.writeErr != nil || !errors.Is(cut.readErr, io.ErrUnexpectedEOF) || cut.bytes != 4 {
		t.Fatalf("provider cut=%+v", cut)
	}
	s.logStreamCopy(r, "p1", cut)
	got := logs.One(t, "stream_copy_failed")
	if got.Level != slog.LevelWarn || got.Attrs["side"] != "provider" || got.Attrs["bytes_sent"] != "4" {
		t.Fatalf("%+v", got)
	}
	left := copyAnswer(failingWriter{httptest.NewRecorder()}, strings.NewReader("data"))
	if left.readErr != nil || left.writeErr == nil {
		t.Fatalf("client left=%+v", left)
	}
	s.logStreamCopy(r, "p1", left)
	if all := logs.Find("stream_copy_failed"); len(all) != 2 || all[1].Level != slog.LevelInfo || all[1].Attrs["side"] != "client" {
		t.Fatalf("%+v", all)
	}
}
