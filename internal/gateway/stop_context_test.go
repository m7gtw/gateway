package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"github.com/m7gtw/gateway/internal/testwait"
)

// Detaching a completed handler must not cancel the context used by deferred
// receipts/usage. Its parent still owns cancellation; an active handler is cut
// by the emergency stop, with a distinct cause. No wall-clock race decides it.
func TestStopContextOwnershipAndCancellationCause(t *testing.T) {
	for _, scenario := range []string{"detach", "stop", "client_first", "stop_first", "deadline"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := fixture(t)
				parent, cancel := context.WithCancel(context.Background())
				defer cancel()
				if scenario == "deadline" {
					var end context.CancelFunc
					parent, end = context.WithDeadline(parent, time.Now().Add(time.Second))
					defer end()
				}
				r := httptest.NewRequest("POST", "/v1/chat/completions", nil).WithContext(parent)
				guarded, detach, ok := s.guardPanic(httptest.NewRecorder(), r)
				if !ok {
					t.Fatal("fresh switch refused request")
				}
				defer detach()
				ctx := guarded.Context()
				switch scenario {
				case "detach":
					detach()
					s.applyPanic(store.PanicState{Engaged: true})
					synctest.Wait()
					if ctx.Err() != nil {
						t.Fatal("normal completion cancelled receipt context")
					}
					cancel()
				case "client_first":
					cancel()
					s.applyPanic(store.PanicState{Engaged: true})
				case "stop", "stop_first":
					s.applyPanic(store.PanicState{Engaged: true})
					synctest.Wait()
					if scenario == "stop_first" {
						cancel()
					}
				case "deadline":
					time.Sleep(time.Second)
				}
				synctest.Wait()
				if ctx.Err() == nil {
					t.Fatal("request cancellation was lost")
				}
				stop := scenario == "stop" || scenario == "stop_first"
				if stoppedByPanic(ctx) != stop {
					t.Fatalf("stop cause=%v for %s: %v", stoppedByPanic(ctx), scenario, context.Cause(ctx))
				}
				wantStatus := corekit.StatusClientClosedRequest
				if stop {
					wantStatus = http.StatusServiceUnavailable
				} else if scenario == "deadline" {
					wantStatus = http.StatusGatewayTimeout
				}
				if got := upstreamErrorStatus(ctx, ctx.Err()); got != wantStatus {
					t.Fatalf("status=%d want %d", got, wantStatus)
				}
				if clientCanceled(ctx) != (wantStatus == corekit.StatusClientClosedRequest) {
					t.Fatal("gateway stop/deadline was confused with a client cancellation")
				}
				if stop && !errors.Is(context.Cause(ctx), errGatewayStopped) {
					t.Fatal("stop cause lost")
				}
			})
		})
	}
}

// Real TCP proves that cancellation reaches the provider and that the public
// answer/logs/breaker distinguish an administrative stop from a client leaving.
// Channels establish both sides of the boundary; the deadline is a failure
// guard, never a measurement or a sleep used to make the request pass.
func TestEmergencyStopCancelsProviderWith503AndNoBreakerFailure(t *testing.T) {
	started, ended, unblock := make(chan struct{}), make(chan struct{}), make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(started)
		holdLimit := testwait.NewDeadline(t, r, "unblock")
		defer holdLimit.Stop()
		select {
		case <-r.Context().Done():
			close(ended)
		case <-unblock:
		case <-holdLimit.C:
		}
	}))
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["circuit_breaker"] = true })
	var out lockedBuffer
	s.log = telemetry.WithContextLogger(slog.New(slog.NewJSONHandler(&out, nil)))
	gw := httptest.NewServer(s.Handler())
	client := &http.Client{Transport: &http.Transport{}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer func() { cancel(); close(unblock); client.CloseIdleConnections(); gw.Close(); upstream.Close() }()
	r, err := http.NewRequestWithContext(ctx, "POST", gw.URL+"/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"private-stop-prompt"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("X-Request-Id", "stop-proof")
	r.Header.Set("traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	type result struct {
		status int
		body   []byte
		err    error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := client.Do(r)
		if err != nil {
			done <- result{err: err}
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		done <- result{resp.StatusCode, body, err}
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("provider was not reached")
	}
	s.applyPanic(store.PanicState{Engaged: true, Actor: "test", Reason: "stop test"})
	select {
	case got := <-done:
		if got.err != nil || got.status != http.StatusServiceUnavailable || !strings.Contains(string(got.body), `"gateway_panic"`) {
			t.Fatalf("stopped answer=%d %s, %v", got.status, got.body, got.err)
		}
	case <-ctx.Done():
		t.Fatal("stopped client request did not finish")
	}
	select {
	case <-ended:
	case <-ctx.Done():
		t.Fatal("provider request was not cancelled")
	}
	s.breakers.mu.Lock()
	for _, entry := range s.breakers.entries {
		if entry.failures != 0 {
			t.Errorf("administrative stop counted as provider failure: %d", entry.failures)
		}
	}
	s.breakers.mu.Unlock()
	var sawRequest, sawAttempt bool
	for _, line := range strings.Split(strings.TrimSpace(out.text()), "\n") {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if record["msg"] != "request" && record["msg"] != "upstream_attempt" {
			continue
		}
		if record["status"] != float64(503) || record["request_id"] != "stop-proof" || record["trace_id"] != "0af7651916cd43dd8448eb211c80319c" {
			t.Errorf("stop log lost status/correlation: %s", line)
		}
		if record["msg"] == "upstream_attempt" && record["result"] != "gateway_panic" {
			t.Errorf("stop classified as a provider/client fault: %s", line)
		}
		sawRequest = sawRequest || record["msg"] == "request"
		sawAttempt = sawAttempt || record["msg"] == "upstream_attempt"
	}
	if !sawRequest || !sawAttempt || strings.Contains(out.text(), "private-stop-prompt") || strings.Contains(out.text(), testToken) || strings.Contains(out.text(), "upstream-secret") {
		t.Fatal("stop logs missing or contain private request/credentials")
	}
	// Release creates a fresh context; a later request is not tied to the
	// cancelled generation, while control and health were never blocked.
	s.applyPanic(store.PanicState{})
	later, detach, ok := s.guardPanic(httptest.NewRecorder(), httptest.NewRequest("POST", "/v1/chat/completions", nil))
	if !ok || later.Context().Err() != nil {
		t.Fatal("released switch reused the cancelled request context")
	}
	detach()
	if got := call(s, "GET", "/health/live", "", ""); got.Code != http.StatusOK {
		t.Fatal("health unavailable after stop release")
	}
}

func TestStoppedFailureUsesAdministrativeProblem(t *testing.T) {
	s := fixture(t)
	var out lockedBuffer
	s.log = telemetry.WithContextLogger(slog.New(slog.NewJSONHandler(&out, nil)))
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errGatewayStopped)
	for _, err := range []error{nil, errors.New("bounded fixture failure")} {
		w := httptest.NewRecorder()
		s.fail(w, httptest.NewRequest("POST", "/v1/files", nil).WithContext(ctx), 500, "fixture_failure", "fixture", err)
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"gateway_panic"`) {
			t.Fatalf("stop became a server/client failure: %d %s", w.Code, w.Body.String())
		}
	}
	if out.text() != "" {
		t.Fatal("administrative stop was logged again as a server/client fault")
	}
}

type appendBaselineWriter struct{ http.ResponseWriter }

func (w appendBaselineWriter) WriteHeader(status int) {
	for _, name := range []string{"X-Content-Type-Options", "Cross-Origin-Resource-Policy", "Cross-Origin-Opener-Policy", "Permissions-Policy", "X-Request-Id", "Traceparent"} {
		w.Header().Add(name, "appended")
	}
	w.ResponseWriter.WriteHeader(status)
}

func TestBaselineHeaderAppendsDoNotOverwriteNeighborValues(t *testing.T) {
	s := fixture(t)
	r := httptest.NewRequest("GET", "/health/live", nil)
	r.Header.Set("X-Request-Id", "header-proof")
	r.Header.Set("traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(appendBaselineWriter{w}, r)
	for name, want := range map[string]string{
		"X-Content-Type-Options": "nosniff", "Cross-Origin-Resource-Policy": "same-origin", "Cross-Origin-Opener-Policy": "same-origin",
		"Permissions-Policy": "camera=(), microphone=(), geolocation=(), payment=(), usb=()", "X-Request-Id": "header-proof",
	} {
		got := w.Header().Values(name)
		if len(got) != 2 || got[0] != want || got[1] != "appended" {
			t.Errorf("header %s=%v", name, got)
		}
	}
	got := w.Header().Values("traceparent")
	if len(got) != 2 || !strings.HasPrefix(got[0], "00-0af7651916cd43dd8448eb211c80319c-") || got[1] != "appended" {
		t.Errorf("traceparent=%v", got)
	}
}
