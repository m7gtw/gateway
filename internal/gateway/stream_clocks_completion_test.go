package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/telemetry"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

func terminalClockChat() string {
	return sseEvent("", `{"id":"clock-proof","object":"chat.completion.chunk","model":"model","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`) + sseEvent("", `{"id":"clock-proof","object":"chat.completion.chunk","model":"model","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`) + sseEvent("", "[DONE]")
}
func observeTerminalClock(data string, err error) (streamUsageResult, *quotaRequest, *valuationAttempt) {
	q := &quotaRequest{profile: "chat", reservation: &store.QuotaReservation{UpstreamModel: "model"}}
	rate := valuationRate()
	rate.ModelID = "model"
	value := &valuationAttempt{rate: rate, profile: "chat", model: "model", attempts: 1, inputPayload: []byte(`{"messages":[{"role":"user","content":"hello"}]}`)}
	result := copyStreamWithUsage(context.Background(), httptest.NewRecorder(), io.MultiReader(strings.NewReader(data), errorReader{err}), "chat", value, q)
	return result, q, value
}

func TestStreamTerminalOwnClockKeepsProofAndUnknownInverses(t *testing.T) {
	valid := terminalClockChat()
	for _, tc := range []struct {
		name, data string
		err        error
		known      bool
	}{
		{"idle after DONE", valid, &streamTimeout{kind: "idle", after: time.Second}, true},
		{"max after DONE", valid, &streamTimeout{kind: "max_duration", after: time.Second}, true},
		{"transport after DONE", valid, errors.New("synthetic transport failure"), false},
		{"missing DONE", strings.TrimSuffix(valid, sseEvent("", "[DONE]")), &streamTimeout{kind: "idle"}, false},
		{"partial event after DONE", valid + "data: {", &streamTimeout{kind: "idle"}, false},
		{"missing counters", strings.Replace(valid, `"completion_tokens":1`, `"completion_tokens":null`, 1), &streamTimeout{kind: "idle"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, q, value := observeTerminalClock(tc.data, tc.err)
			if tc.known {
				requireStreamReport(t, result, 3, 1)
				if !q.responseValid || q.tokens() == nil || q.tokens().Input != 3 || q.tokens().Output != 1 || value.tokens == nil || value.tokens.Input != 3 || value.tokens.Output != 1 || result.readErr != nil {
					t.Fatal("terminal clock lost financial proof")
				}
			} else if result.Status == "reported" || q.responseValid || value.tokens != nil {
				t.Fatalf("unproven stream became known: %+v", result)
			}
		})
	}
	// The existing durable detector must retain the same native provider proof.
	s := fixture(t)
	receipt := &durableReceipt{requestContext: context.Background()}
	r := httptest.NewRequest("POST", "/", nil).WithContext(context.WithValue(context.Background(), usageContextKey{}, &usageState{durable: receipt}))
	response := &http.Response{StatusCode: 200, Body: io.NopCloser(io.MultiReader(strings.NewReader(valid), errorReader{&streamTimeout{kind: "idle"}}))}
	s.observeDurableResponse(r, response, "chat", true)
	result := copyStreamWithUsage(r.Context(), httptest.NewRecorder(), response.Body, "chat", nil)
	_ = response.Body.Close()
	requireStreamReport(t, result, 3, 1)
	if !receipt.complete() {
		t.Fatal("late own clock revoked provider terminal proof")
	}
	// Preserve each native profile's existing terminal boundary. Gemini still
	// requires EOF; a finishing candidate/usage event alone is not that proof.
	for _, profile := range []struct {
		file, name    string
		input, output int64
		known         bool
	}{
		{"chat", "chat", 12, 7, true}, {"messages", "messages", 11, 5, true}, {"responses", "responses", 3, 9, true}, {"gemini", "generate_content", 8, 6, false},
	} {
		t.Run(profile.name, func(t *testing.T) {
			data := streamFixture(t, profile.file)
			result := copyStreamWithUsage(context.Background(), httptest.NewRecorder(), io.MultiReader(bytes.NewReader(data), errorReader{&streamTimeout{kind: "idle"}}), profile.name, nil)
			if profile.known {
				requireStreamReport(t, result, profile.input, profile.output)
			} else if result.Status == "reported" {
				t.Fatal("Gemini acquired EOF proof from a clock")
			}
		})
	}
}

func TestStreamTerminalClockMoneyPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	ctx := context.Background()
	base := authorQuotaBase()
	for _, known := range []bool{true, false} {
		a := authorQuotaAdmission()
		a.RequestID = fmt.Sprintf("terminal-clock-known-%v", known)
		reservation, err := db.ReserveQuota(ctx, base, a)
		if err != nil {
			t.Fatal(err)
		}
		failure := error(&streamTimeout{kind: "idle"})
		if !known {
			failure = errors.New("synthetic transport failure")
		}
		result, q, value := observeTerminalClock(terminalClockChat(), failure)
		if err := db.SettleQuotaTokens(ctx, reservation.ID, q.tokens(), q.responseValid, false); err != nil {
			t.Fatal(err)
		}
		event := valuationEvent("platform")
		event.RequestID = a.RequestID
		event.TraceID = strings.Repeat("a", 32)
		event.InputTokens, event.OutputTokens = result.InputTokens, result.OutputTokens
		event.Tokens = value.tokens
		reason := value.reason
		if !known {
			reason = usagerepo.IndeterminateValuationReason(reason)
		}
		valuation := value.evaluate(event, value.rate, reason)
		if known && valuation.State != "known" || !known && (valuation.State != "estimated" || valuation.AmountUSD == nil || len(valuation.Basis) == 0) {
			t.Fatalf("financial state=%s", valuation.State)
		}
		id := corekit.RandomHex(16)
		if err := db.BeginDurableUsage(ctx, id, event, nil); err != nil {
			t.Fatal(err)
		}
		if err := db.FinalizeDurableUsage(ctx, id, event, &valuation, !known); err != nil {
			t.Fatal(err)
		}
		got, err := db.RequestInTeams(ctx, event.RequestID, []string{"platform"})
		if err != nil {
			t.Fatal(err)
		}
		if known {
			if got.InputTokens == nil || got.OutputTokens == nil || *got.InputTokens != 3 || *got.OutputTokens != 1 {
				t.Fatal("durable PG lost known terminal counters")
			}
		} else if got.InputTokens != nil || got.OutputTokens != nil {
			t.Fatal("unknown transport gained counters")
		}
	}
	ledger, err := db.QuotaLedger(ctx, 10, 0)
	if err != nil || len(ledger) != 2 {
		t.Fatal(ledger, err)
	}
	states := map[string]string{}
	for _, row := range ledger {
		states[row.RequestID] = row.State
	}
	if states["terminal-clock-known-true"] != "settled" || states["terminal-clock-known-false"] != "unknown" {
		t.Fatal("reservation proof weakened", states)
	}
}

func cacheClockRequest(s *Server, question, header, id string, w http.ResponseWriter) {
	body, _ := json.Marshal(map[string]any{"model": "public", "stream": true, "stream_options": map[string]bool{"include_usage": true}, "messages": []any{user(question)}})
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(string(body)))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Request-Id", id)
	if header != "" {
		r.Header.Set(timeoutHeader, header)
	}
	s.Handler().ServeHTTP(w, r)
}
func TestStreamCacheHeaderExactAndSemanticParity(t *testing.T) {
	f := semanticCacheFixture(t, semanticPolicy())
	if got := call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function"))); got.Code != 200 {
		t.Fatal(got.Code)
	}
	f.s.base.Features["stream_timeouts"], f.s.base.Features["request_timeout_header"] = true, true
	for _, tc := range []struct{ question, kind string }{{"write a python function", "exact"}, {"fix this function", "semantic"}} {
		chats, embeds := f.chats.Load(), f.embeddings.Load()
		bad := httptest.NewRecorder()
		cacheClockRequest(f.s, tc.question, "bad", "cache-invalid", bad)
		if bad.Code != 400 || f.chats.Load() != chats || f.embeddings.Load() != embeds {
			t.Fatal("invalid header reached cache embedding/provider")
		}
		f.s.base.Features["request_timeout_header"] = false
		ignored := httptest.NewRecorder()
		cacheClockRequest(f.s, tc.question, "bad", "cache-ignored", ignored)
		if ignored.Code != 200 || ignored.Header().Get("X-Gateway-Cache-Kind") != tc.kind {
			t.Fatalf("ignored header %d %v", ignored.Code, ignored.Header())
		}
		f.s.base.Features["request_timeout_header"] = true
		good := httptest.NewRecorder()
		cacheClockRequest(f.s, tc.question, "10000", "cache-valid", good)
		if good.Code != 200 || good.Header().Get("X-Gateway-Cache-Kind") != tc.kind || !strings.Contains(good.Body.String(), "[DONE]") || f.chats.Load() != chats {
			t.Fatal("valid cache replay changed routing or failed")
		}
	}
}

type cacheDelayWriter struct {
	*httptest.ResponseRecorder
	delayed bool
}

func (w *cacheDelayWriter) Write(p []byte) (int, error) {
	if !w.delayed {
		w.delayed = true
		time.Sleep(time.Second)
	}
	return w.ResponseRecorder.Write(p)
}

func TestStreamCacheLookupKeepsLegacyDeadlineStart(t *testing.T) {
	f := semanticCacheFixture(t, config.SemanticCachePolicy{Enabled: true, TTL: "1h"})
	call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function")))
	f.s.base.Network.RequestTimeout = "100ms"
	for _, enabled := range []bool{false, true} {
		f.s.base.Features["request_timeout_header"] = enabled
		synctest.Test(t, func(t *testing.T) {
			w := &cacheDelayWriter{ResponseRecorder: httptest.NewRecorder()}
			cacheClockRequest(f.s, "write a python function", "", "cache-legacy-boundary", w)
			if w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "hit" || !strings.Contains(w.Body.String(), "[DONE]") {
				t.Fatalf("absent header shifted legacy hit deadline %d", w.Code)
			}
		})
	}
}

func TestStreamCacheReplayUsesOwnWriteAndLoweredMaxClocks(t *testing.T) {
	f := semanticCacheFixture(t, config.SemanticCachePolicy{Enabled: true, TTL: "1h"})
	call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function")))
	f.s.base.Features["stream_timeouts"], f.s.base.Features["request_timeout_header"] = true, true
	f.s.base.Network.StreamIdleTimeout = "100ms"
	f.s.base.Network.StreamFirstByteTimeout = "100ms"
	f.s.base.Network.StreamMaxDuration = "1s"
	f.s.base.Network.ClientWriteStallTimeout = "500ms"
	for _, header := range []string{"", "200"} {
		synctest.Test(t, func(t *testing.T) {
			w := &cancellationDeadlineWriter{ResponseRecorder: httptest.NewRecorder(), started: make(chan struct{}), release: make(chan struct{})}
			var caught any
			func() {
				defer func() { caught = recover() }()
				cacheClockRequest(f.s, "write a python function", header, "cache-blocked", w)
			}()
			if caught != http.ErrAbortHandler {
				t.Fatalf("cache blocked write did not abort: %v", caught)
			}
			if strings.Contains(w.Body.String(), "[DONE]") || f.chats.Load() != 1 {
				t.Fatal("failed cache replay sent DONE or called provider")
			}
			if used, body, _ := f.s.inference.snapshot(); used != 0 || body != 0 {
				t.Fatal("cache abort leaked admission")
			}
			w.mu.Lock()
			cleared := w.deadline.IsZero()
			w.mu.Unlock()
			if !cleared {
				t.Fatal("cache replay retained deadline")
			}
		})
	}
}

func TestStreamCacheReplayAttributionPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	f := semanticCacheFixture(t, semanticPolicy())
	c := f.s.base
	c.Features["usage_analytics"], c.Features["usage_valuation"], c.Features["stream_timeouts"], c.Features["request_timeout_header"] = true, true, true, true
	c.Storage.DatabaseURLEnv = "TEST_CACHE_CLOCK_DB"
	t.Setenv("TEST_CACHE_CLOCK_DB", url)
	f.s.SetStore(db, 0)
	if got := call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function"))); got.Code != 200 {
		t.Fatal(got.Code)
	}
	if err := f.s.WaitSemanticCacheWrites(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i, question := range []string{"write a python function", "fix this function"} {
		id := fmt.Sprintf("cache-clock-pg-%d", i)
		got := httptest.NewRecorder()
		cacheClockRequest(f.s, question, "10000", id, got)
		if got.Code != 200 || got.Header().Get("X-Gateway-Cache") != "hit" || f.chats.Load() != 1 {
			t.Fatal("PG cache replay called generation provider")
		}
		event, err := db.Request(context.Background(), id)
		if err != nil || event.InputTokens != nil || event.OutputTokens != nil {
			t.Fatalf("cache attribution lost or charged: %+v %v", event, err)
		}
	}
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var count int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_usage_valuations v JOIN gateway_usage_events e ON e.id=v.usage_id WHERE e.request_id IN('cache-clock-pg-0','cache-clock-pg-1') AND v.reason='cache_hit' AND v.state='known' AND v.amount_usd=0 AND e.input_tokens IS NULL AND e.output_tokens IS NULL AND e.avoided_input_tokens IS NOT NULL AND e.cache_kind IN('exact','semantic')`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("cache valuation=%d %v", count, err)
	}
}

func TestStreamCacheLoweringHeaderBoundsLegacyReplay(t *testing.T) {
	f := semanticCacheFixture(t, config.SemanticCachePolicy{Enabled: true, TTL: "1h"})
	call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function")))
	f.s.base.Features["request_timeout_header"] = true
	var logs lockedBuffer
	f.s.log = telemetry.WithContextLogger(slog.New(slog.NewJSONHandler(&logs, nil)))
	synctest.Test(t, func(t *testing.T) {
		w := &cancellationDeadlineWriter{ResponseRecorder: httptest.NewRecorder(), started: make(chan struct{}), release: make(chan struct{})}
		var caught any
		func() {
			defer func() { caught = recover() }()
			cacheClockRequest(f.s, "write a python function", "200", "cache-legacy-lowered", w)
		}()
		if caught != http.ErrAbortHandler {
			t.Fatalf("lowered legacy cache replay not aborted: %v", caught)
		}
		if !strings.Contains(logs.text(), `"timeout_kind":"request"`) || strings.Contains(w.Body.String(), "[DONE]") || f.chats.Load() != 1 {
			t.Fatal("legacy cache deadline mislabeled, replayed or sent DONE")
		}
	})
}

func TestStreamCacheBlockedRealSocketPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "cached-large", "object": "chat.completion", "model": "upstream-model", "choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": strings.Repeat("x", 220<<10)}, "finish_reason": "stop"}}, "usage": map[string]int{"prompt_tokens": 3, "completion_tokens": 1}})
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	enableSemanticCache(t, s, config.SemanticCachePolicy{Enabled: true, TTL: "1h"})
	c := s.base
	c.Storage.DatabaseURLEnv = "TEST_REAL_CACHE_CLOCK_DB"
	t.Setenv("TEST_REAL_CACHE_CLOCK_DB", url)
	c.Features["usage_analytics"], c.Features["usage_valuation"], c.Features["stream_timeouts"] = true, true, true
	c.Network.ClientWriteStallTimeout = "100ms"
	c.Network.StreamMaxDuration = "1s"
	s.SetStore(db, 0)
	if got := call(s, "POST", "/v1/chat/completions", testToken, chatBody(user("cached socket"))); got.Code != 200 {
		t.Fatal(got.Code)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := s.WaitSemanticCacheWrites(ctx); err != nil {
		t.Fatal(err)
	}
	completed := make(chan struct{})
	socketErrors := make(chan error, 1)
	handler := s.Handler()
	gateway := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { defer close(completed); handler.ServeHTTP(w, r) }))
	gateway.Config.ErrorLog = slog.NewLogLogger(s.log.Handler(), slog.LevelWarn)
	gateway.Config.ConnState = func(conn net.Conn, state http.ConnState) {
		if state == http.StateNew {
			if tcp, ok := conn.(*net.TCPConn); ok {
				if err := tcp.SetWriteBuffer(4 << 10); err != nil {
					socketErrors <- err
				}
			}
		}
	}
	gateway.Start()
	defer gateway.Close()
	conn, err := net.Dial("tcp", gateway.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.(*net.TCPConn).SetReadBuffer(1024); err != nil {
		t.Fatal(err)
	}
	body := `{"model":"public","stream":true,"messages":[{"role":"user","content":"cached socket"}]}`
	if _, err := fmt.Fprintf(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: gateway.test\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nX-Request-Id: cache-real-nonreader\r\nContent-Length: %d\r\n\r\n%s", testToken, len(body), body); err != nil {
		t.Fatal(err)
	}
	// Read headers only; the bounded cached response must not fit these deliberately
	// small test socket buffers. No payload is collected or printed as evidence.
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	reader := bufio.NewReaderSize(conn, 1024)
	first, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(first, "200") {
		t.Fatalf("headers unavailable: %v", err)
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if line == "\r\n" {
			break
		}
	}
	select {
	case <-completed:
	case <-ctx.Done():
		t.Fatal("cached nonreader did not release its handler")
	}
	select {
	case err := <-socketErrors:
		t.Fatal(err)
	default:
	}
	event, err := db.Request(context.Background(), "cache-real-nonreader")
	if err != nil || event.TimeoutKind != "client_stall" || event.InputTokens != nil || event.OutputTokens != nil || calls.Load() != 1 {
		t.Fatalf("cached socket attribution/call count incorrect: kind=%s calls=%d err=%v", event.TimeoutKind, calls.Load(), err)
	}
	if used, bytes, _ := s.inference.snapshot(); used != 0 || bytes != 0 {
		t.Fatal("cached socket leaked admission")
	}
}
