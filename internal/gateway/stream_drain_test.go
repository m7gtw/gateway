package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testwait"
)

// A measured stream whose client disconnects is read to its end
// (features.stream_settle_on_disconnect), so its reservation settles.

// drainFixtures are complete provider streams of each protocol the gateway
// settles, split after the first event: the client leaves at the split.
func drainFixtures() map[string][2]string {
	chat := func(text string) string {
		return sseEvent("", `{"id":"chat1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":{"content":"`+text+`"},"finish_reason":null}]}`)
	}
	return map[string][2]string{
		"chat": {
			chat("first"),
			chat("second") + sseEvent("", `{"id":"chat1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`) + sseEvent("", `{"id":"chat1","object":"chat.completion.chunk","model":"upstream-model","choices":[],"usage":{"prompt_tokens":2,"completion_tokens":3}}`) + sseEvent("", "[DONE]"),
		},
		"responses": {
			sseEvent("response.created", `{"type":"response.created","response":{"id":"resp_1","object":"response","model":"upstream-model","status":"in_progress","output":[]}}`),
			sseEvent("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"m","output_index":0,"content_index":0,"delta":"ok"}`) + sseEvent("response.completed", `{"type":"response.completed","response":{"id":"resp_1","object":"response","model":"upstream-model","status":"completed","output":[{"type":"message","id":"m","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok","annotations":[]}]}],"usage":{"input_tokens":2,"output_tokens":3,"total_tokens":5}}}`),
		},
		"messages": {
			sseEvent("message_start", `{"type":"message_start","message":{"id":"msg1","type":"message","role":"assistant","model":"upstream-model","content":[],"usage":{"input_tokens":2,"output_tokens":0}}}`),
			sseEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`) + sseEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`) + sseEvent("content_block_stop", `{"type":"content_block_stop","index":0}`) + sseEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`) + sseEvent("message_stop", `{"type":"message_stop"}`),
		},
		"generate_content": {
			sseEvent("", `{"modelVersion":"upstream-model","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"first"}]}}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1,"totalTokenCount":3}}`),
			sseEvent("", `{"modelVersion":"upstream-model","candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":3,"totalTokenCount":5}}`),
		},
	}
}

// goneWriter fails every write after the client left.
type goneWriter struct {
	header http.Header
	mu     sync.Mutex
	gone   bool
	body   strings.Builder
}

func (w *goneWriter) Header() http.Header { return w.header }
func (w *goneWriter) WriteHeader(int)     {}
func (w *goneWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.gone {
		return 0, errors.New("write: broken pipe")
	}
	return w.body.Write(p)
}
func (w *goneWriter) leave() { w.mu.Lock(); w.gone = true; w.mu.Unlock() }

// leavingReader serves the first part, runs leave, then serves the rest.
type leavingReader struct {
	parts []string
	leave func()
	next  int
}

func (r *leavingReader) Read(p []byte) (int, error) {
	if r.next >= len(r.parts) {
		return 0, io.EOF
	}
	if r.next == 1 && r.leave != nil {
		r.leave()
		r.leave = nil
	}
	n := copy(p, r.parts[r.next])
	r.parts[r.next] = r.parts[r.next][n:]
	if r.parts[r.next] == "" {
		r.next++
	}
	return n, nil
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func drainQuota(profile string, reservedTokens int64) *quotaRequest {
	return &quotaRequest{profile: profile, reservation: &store.QuotaReservation{UpstreamModel: "upstream-model", ReservedTokens: reservedTokens}}
}

// Every protocol: the client's context is cancelled after the first event,
// and the stream is still measured to its end without another write.
func TestStreamDrainMeasuresEveryProtocolAfterClientContextCancel(t *testing.T) {
	for profile, parts := range drainFixtures() {
		t.Run(profile, func(t *testing.T) {
			client, leave := context.WithCancel(context.Background())
			defer leave()
			linger := newClientLinger(client, nil)
			defer linger.release()
			w := &goneWriter{header: http.Header{}}
			q := drainQuota(profile, 4096)
			result := copyStreamWithUsage(linger, w, &leavingReader{parts: []string{parts[0], parts[1]}, leave: func() {
				leave()
				// The request context's watcher records the disconnect.
				deadline := time.Now().Add(2 * time.Second)
				for !linger.clientLeft() && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
			}}, profile, nil, q)
			if result.Status != "reported" || !result.clientGone || result.drained != int64(len(parts[1])) {
				t.Fatalf("result %+v", result)
			}
			if !q.responseValid || q.reportedInput == nil || *q.reportedInput != 2 || *q.reportedOutput != 3 {
				t.Fatalf("not measured: %+v", q)
			}
			if w.body.String() != parts[0] {
				t.Fatalf("wrote after the client left: %q", w.body.String())
			}
			// After the copy the request reads as cancelled by its client.
			if linger.Err() == nil || !clientCanceled(linger) {
				t.Fatal("the disconnect was not propagated after the copy")
			}
		})
	}
}

// A failed write (the connection is gone before the context says so) also
// switches to reading without writing.
func TestStreamDrainAfterClientWriteFailure(t *testing.T) {
	parts := drainFixtures()["chat"]
	linger := newClientLinger(context.Background(), nil)
	defer linger.release()
	w := &goneWriter{header: http.Header{}}
	q := drainQuota("chat", 4096)
	result := copyStreamWithUsage(linger, w, &leavingReader{parts: []string{parts[0], parts[1]}, leave: w.leave}, "chat", nil, q)
	if result.Status != "reported" || !result.clientGone || !q.responseValid || *q.reportedOutput != 3 {
		t.Fatalf("result %+v quota %+v", result, q)
	}
	if linger.Err() != nil {
		t.Fatal("a failed write alone cancelled the request")
	}
}

// Without the lingering context (the flag off) nothing changes: a failed
// write stops the read, and the reservation stays unknown.
func TestStreamDrainOffKeepsTheHold(t *testing.T) {
	parts := drainFixtures()["chat"]
	w := &goneWriter{header: http.Header{}}
	q := drainQuota("chat", 4096)
	reader := &leavingReader{parts: []string{parts[0], parts[1][:40], parts[1][40:]}, leave: w.leave}
	result := copyStreamWithUsage(context.Background(), w, reader, "chat", nil, q)
	if result.Status != "client_write_error" || result.clientGone || q.responseValid {
		t.Fatalf("result %+v quota %+v", result, q)
	}
	if reader.next != 2 {
		t.Fatal("the provider was read past the failed write")
	}
}

// The read after the disconnect is bounded: by the reservation's size, by
// the stream's clock, by the emergency stop and by a provider that never
// ends its answer. Each keeps the hold.
func TestStreamDrainBounds(t *testing.T) {
	parts := drainFixtures()["chat"]
	t.Run("reservation size", func(t *testing.T) {
		if got := streamDrainLimit(drainQuota("chat", 8)); got != streamDrainMinBytes+8*streamDrainBytesPerToken {
			t.Fatal("limit", got)
		}
		if got := streamDrainLimit(drainQuota("chat", 1<<40)); got != streamUsageMaxObservedBytes {
			t.Fatal("uncapped limit", got)
		}
		linger := newClientLinger(context.Background(), nil)
		defer linger.release()
		w := &goneWriter{header: http.Header{}}
		q := drainQuota("chat", 1)
		filler := strings.Repeat(sseEvent("", `{"id":"chat1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":{"content":"`+strings.Repeat("x", 4000)+`"},"finish_reason":null}]}`), 80)
		result := copyStreamWithUsage(linger, w, &leavingReader{parts: []string{parts[0], filler + parts[1]}, leave: w.leave}, "chat", nil, q)
		if result.Status != "client_write_error" || !result.clientGone || q.responseValid || result.drained <= streamDrainLimit(q) || result.drained >= int64(len(filler)) {
			t.Fatalf("result %+v", result)
		}
	})
	t.Run("clock", func(t *testing.T) {
		linger := newClientLinger(context.Background(), nil)
		defer linger.release()
		ctx, expire := context.WithCancelCause(linger)
		w := &goneWriter{header: http.Header{}}
		q := drainQuota("chat", 4096)
		clock := &streamTimeout{kind: "max_duration", after: time.Second}
		step := 0
		reader := readerFunc(func(p []byte) (int, error) {
			step++
			switch step {
			case 1:
				return copy(p, parts[0]), nil
			case 2:
				w.leave()
				return copy(p, parts[1][:40]), nil
			case 3:
				return copy(p, parts[1][40:80]), nil
			}
			// The provider goes quiet; the stream's clock ends the read.
			expire(clock)
			return 0, clock
		})
		result := copyStreamWithUsage(ctx, w, reader, "chat", nil, q)
		if result.Status != "client_write_error" || !result.clientGone || result.drained != 80 || q.responseValid {
			t.Fatalf("an unfinished stream was measured: %+v", result)
		}
	})
	t.Run("provider ends without its usage", func(t *testing.T) {
		linger := newClientLinger(context.Background(), nil)
		defer linger.release()
		w := &goneWriter{header: http.Header{}}
		q := drainQuota("chat", 4096)
		result := copyStreamWithUsage(linger, w, &leavingReader{parts: []string{parts[0], sseEvent("", "[DONE]")}, leave: w.leave}, "chat", nil, q)
		if !result.clientGone || q.responseValid {
			t.Fatalf("an answer without usage settled: %+v", result)
		}
	})
	t.Run("emergency stop", func(t *testing.T) {
		client, leave := context.WithCancel(context.Background())
		defer leave()
		stopped, stop := context.WithCancel(context.Background())
		linger := newClientLinger(client, stopped)
		defer linger.release()
		if !linger.arm() {
			t.Fatal("not armed")
		}
		leave()
		deadline := time.Now().Add(2 * time.Second)
		for !linger.clientLeft() && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if linger.Err() != nil {
			t.Fatal("the client's disconnect cancelled an armed stream")
		}
		stop()
		select {
		case <-linger.Done():
		case <-time.After(2 * time.Second):
			t.Fatal("the emergency stop did not end the read")
		}
		if !stoppedByPanic(linger) {
			t.Fatal("cause", context.Cause(linger))
		}
	})
	t.Run("not armed", func(t *testing.T) {
		client, leave := context.WithCancel(context.Background())
		linger := newClientLinger(client, nil)
		defer linger.release()
		leave()
		select {
		case <-linger.Done():
		case <-time.After(2 * time.Second):
			t.Fatal("an unarmed stream outlived its client")
		}
		if !clientCanceled(linger) || linger.arm() {
			t.Fatal("a cancelled request was armed")
		}
	})
}

// drainUpstream serves parts[0], waits until the client has left, then
// serves parts[1]; with holdHeaders it answers nothing at all until the
// client has left. It reports whether its own request was cancelled before
// it finished.
type drainUpstream struct {
	srv      *httptest.Server
	first    chan struct{}
	left     chan struct{}
	finished chan bool
}

func newDrainUpstream(t *testing.T, parts [2]string, holdHeaders bool) *drainUpstream {
	u := &drainUpstream{first: make(chan struct{}), left: make(chan struct{}), finished: make(chan bool, 1)}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		if !holdHeaders {
			_, _ = io.WriteString(w, parts[0])
			w.(http.Flusher).Flush()
		}
		close(u.first)
		holdLimit := testwait.NewDeadline(t, r, "u.left")
		defer holdLimit.Stop()
		select {
		case <-u.left:
		case <-r.Context().Done():
			u.finished <- false
			return
		case <-holdLimit.C:
		}
		// Give the gateway time to notice its client is gone.
		select {
		case <-time.After(300 * time.Millisecond):
		case <-r.Context().Done():
			u.finished <- false
			return
		}
		if holdHeaders {
			_, _ = io.WriteString(w, parts[0])
		}
		_, err := io.WriteString(w, parts[1])
		w.(http.Flusher).Flush()
		u.finished <- err == nil && r.Context().Err() == nil
	}))
	t.Cleanup(u.srv.Close)
	return u
}

// End to end against PostgreSQL, over real connections: the client reads
// the first event and closes, or (early) closes while the gateway still
// waits for the provider's first byte, as a client that exits right after
// opening a call does. With the flag the provider's answer is read
// to its end and the reservation settles at the measured usage; without it
// the provider call is cut and the reservation stays unknown.
func TestStreamSettleOnDisconnectWithPostgres(t *testing.T) {
	routes := map[string]struct{ path, protocol, request string }{
		"chat":             {"/v1/chat/completions", "openai", `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_tokens":8,"stream":true,"stream_options":{"include_usage":true}}`},
		"responses":        {"/v1/responses", "openai", `{"model":"public","input":"hi","max_output_tokens":16,"stream":true}`},
		"messages":         {"/v1/messages", "anthropic", `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_tokens":8,"stream":true}`},
		"generate_content": {"/v1beta/models/public:streamGenerateContent?alt=sse", "gemini", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":8}}`},
	}
	type drainCase struct {
		capability   string
		drain, early bool
	}
	cases := []drainCase{{"messages", true, true}, {"messages", false, true}, {"chat", true, true}}
	for capability := range routes {
		cases = append(cases, drainCase{capability, true, false}, drainCase{capability, false, false})
	}
	for _, tc := range cases {
		{
			capability, drain, early, route := tc.capability, tc.drain, tc.early, routes[tc.capability]
			name := capability + "/held"
			if drain {
				name = capability + "/settled"
			}
			if early {
				name += " before the first byte"
			}
			t.Run(name, func(t *testing.T) {
				db, url := isolatedPostgresStore(t)
				upstream := newDrainUpstream(t, drainFixtures()[capability], early)
				s, _ := adminFixture(t)
				s.base.Providers[0].ID = "provider"
				s.base.Models[0].Targets[0].Provider = "provider"
				s.base.Providers[0].Protocol = route.protocol
				s.base.Providers[0].BaseURL = upstream.srv.URL + "/v1"
				s.base.Models[0].Capabilities = []string{capability}
				s.base.Models[0].Targets[0].Paths = map[string]string{capability: "/" + capability}
				if capability == "generate_content" {
					s.base.Models[0].Targets[0].Paths = nil
				}
				s.base.Keys[0].Scopes = []string{"route:*"}
				for _, flag := range []string{"budget_limits", "tpm_limits", "durable_usage", "quota_native_protocols", "quota_streaming", "stream_usage", "anthropic_messages", "gemini_generate_content", "openai_responses"} {
					s.base.Features[flag] = true
				}
				s.base.Features[streamSettleOnDisconnectFlag] = drain
				s.base.Storage.DatabaseURLEnv = "TEST_STREAM_DRAIN_DB"
				t.Setenv("TEST_STREAM_DRAIN_DB", url)
				s.base.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "team_limit", Subject: "team", SubjectID: "platform", TPM: 100000, BudgetUSD: "1", BudgetPeriod: "day"}}, Rates: []config.QuotaRate{{ProviderID: "provider", Model: "upstream-model", Connection: config.QuotaConnection(s.base.Providers[0]), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "drain_v1"}}}
				s.SetStore(db, 0)
				if err := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); err != nil {
					t.Fatal(err)
				}
				if err := s.RefreshControl(context.Background()); err != nil {
					t.Fatal(err)
				}
				gateway := httptest.NewServer(s.Handler())
				defer gateway.Close()
				ctx, hangUp := context.WithCancel(context.Background())
				defer hangUp()
				req, _ := http.NewRequestWithContext(ctx, "POST", gateway.URL+route.path, strings.NewReader(route.request))
				req.Header.Set("Authorization", "Bearer "+testToken)
				req.Header.Set("Content-Type", "application/json")
				client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
				if early {
					// The client leaves once the provider has the request and
					// before it answered anything.
					go func() {
						if resp, err := client.Do(req); err == nil {
							resp.Body.Close()
						}
					}()
					select {
					case <-upstream.first:
					case <-time.After(5 * time.Second):
						t.Fatal("the provider was never called")
					}
					hangUp()
				} else {
					resp, err := client.Do(req)
					if err != nil {
						t.Fatal(err)
					}
					if resp.StatusCode != 200 {
						raw, _ := io.ReadAll(resp.Body)
						t.Fatalf("status %d %s", resp.StatusCode, raw)
					}
					select {
					case <-upstream.first:
					case <-time.After(5 * time.Second):
						t.Fatal("the provider was never called")
					}
					buf := make([]byte, 64)
					if _, err := resp.Body.Read(buf); err != nil {
						t.Fatal(err)
					}
					// The client cuts the connection in the middle of the stream.
					hangUp()
					resp.Body.Close()
				}
				close(upstream.left)
				var completed bool
				select {
				case completed = <-upstream.finished:
				case <-time.After(10 * time.Second):
					t.Fatal("the provider call never ended")
				}
				if completed != drain {
					t.Fatalf("provider answer read to its end: %v, want %v", completed, drain)
				}
				want := "unknown"
				if drain {
					want = "settled"
				}
				var ledger []store.QuotaReservation
				var err error
				deadline := time.Now().Add(10 * time.Second)
				for {
					ledger, err = db.QuotaLedger(context.Background(), 10, 0)
					if err != nil {
						t.Fatal(err)
					}
					if len(ledger) == 1 && ledger[0].State == want || time.Now().After(deadline) {
						break
					}
					time.Sleep(50 * time.Millisecond)
				}
				if len(ledger) != 1 || ledger[0].State != want {
					t.Fatalf("ledger %+v", ledger)
				}
				if drain && (ledger[0].InputTokens == nil || *ledger[0].InputTokens != 2 || ledger[0].OutputTokens == nil || *ledger[0].OutputTokens != 3 || ledger[0].ActualUSD == nil || *ledger[0].ActualUSD != "0.000005") {
					t.Fatalf("settled at another amount: %+v", ledger[0])
				}
			})
		}
	}
}

// Once the client has left, no new provider call goes out for it: a retry
// or a fallback that would dispatch again ends the operation instead, and
// the gateway's own nested calls never act on the request's context.
func TestStreamDrainSendsNoNewProviderCallForAGoneClient(t *testing.T) {
	client, leave := context.WithCancel(context.Background())
	defer leave()
	linger := newClientLinger(client, nil)
	defer linger.release()
	measured := context.WithValue(context.Context(linger), usageContextKey{}, &usageState{quota: drainQuota("chat", 16)})
	first := armStreamAttempt(measured)
	if first != linger {
		t.Fatal("the first provider call of a measured stream did not arm the context")
	}
	if armStreamAttempt(measured) != nil {
		t.Fatal("a second call claimed a context it did not arm")
	}
	leave()
	deadline := time.Now().Add(2 * time.Second)
	for !linger.clientLeft() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if measured.Err() != nil {
		t.Fatal("the armed call was cancelled by its client")
	}
	// The answer of the first call was dropped; the next dispatch finds the
	// client gone and ends the operation as a client cancellation.
	if armStreamAttempt(measured) != nil || measured.Err() == nil || !clientCanceled(measured) {
		t.Fatal("a provider call would go out for a client that left")
	}

	// An unmeasured stream never arms, and a nested call never sees it.
	plain := newClientLinger(context.Background(), nil)
	defer plain.release()
	if armStreamAttempt(plain) != nil {
		t.Fatal("an unmeasured stream armed the context")
	}
	nested := context.WithValue(context.WithoutCancel(measured), clientLingerKey{}, (*clientLinger)(nil))
	if clientLingerFrom(nested) != nil {
		t.Fatal("a nested call sees the request's lingering context")
	}
	// A parent that ends by its deadline is not a client cancellation.
	timed, stop := context.WithTimeout(context.Background(), time.Millisecond)
	defer stop()
	late := newClientLinger(timed, nil)
	defer late.release()
	select {
	case <-late.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("the parent's deadline did not end the context")
	}
	if clientCanceled(late) {
		t.Fatal("a deadline was read as the client leaving")
	}
}
