package gateway

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testwait"
)

func TestInferenceCancellationBeforeAndAfterGrant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newInferenceGate(1, 100, time.Hour)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if ticket, reason := g.admit(ctx, 1); ticket != nil || reason != "canceled" {
			t.Fatal("cancelled fast path admitted")
		}
		holder, _ := g.admit(context.Background(), 10)
		ctx, cancel = context.WithCancel(context.Background())
		done := make(chan string, 1)
		go func() {
			ticket, reason := g.admit(ctx, 20)
			if ticket != nil {
				ticket.release()
			}
			done <- reason
		}()
		synctest.Wait()
		// Grant and cancel while the gate lock prevents the waiter from claiming
		// its reservation. This exercises the ready/cancel race deterministically.
		g.mu.Lock()
		holder.slot, holder.body = false, false
		g.releaseLocked(10)
		cancel()
		g.mu.Unlock()
		if reason := <-done; reason != "canceled" {
			t.Fatalf("granted cancellation: %q", reason)
		}
		if n, b, _ := g.snapshot(); n != 0 || b != 0 {
			t.Fatalf("leaked cancelled reservation %d/%d", n, b)
		}
	})
}

func TestRelayHandoffRetainsBodyAndBuffersUntilDone(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "off", true: "on"}[enabled], func(t *testing.T) {
			s := fixture(t, "http://provider.example.test")
			l, err := (config.Network{MaxRelayStreams: 1}).Admission(0, enabled)
			if err != nil {
				t.Fatal(err)
			}
			s.limits = l
			s.inference = newInferenceGate(1, 100, 0)
			s.streams = newStreamGate(1, 1<<20)
			r := httptest.NewRequest("POST", "/", strings.NewReader("1234567890"))
			w := httptest.NewRecorder()
			done, ok := s.admitInference(w, r, 100)
			if !ok {
				t.Fatal("not admitted")
			}
			reserveStreamBuffer(r.Context(), 1234)
			s.relayingStream(r)
			s.relayingStream(r)
			n, b, _ := s.inference.snapshot()
			rn, rb, _ := s.streams.snapshot()
			if b != 10 {
				t.Fatalf("body prematurely released: %d", b)
			}
			if enabled {
				if n != 0 || rn != 1 || rb != 80<<10+1234 {
					t.Fatalf("handoff %d %d %d", n, rn, rb)
				}
			} else if n != 1 || rn != 0 {
				t.Fatal("off changed legacy lifecycle")
			}
			done()
			done()
			n, b, _ = s.inference.snapshot()
			rn, rb, _ = s.streams.snapshot()
			if n != 0 || b != 0 || rn != 0 || rb != 0 {
				t.Fatal("reservation leaked/double-released")
			}
		})
	}
}

func TestRelayFullAndInternalChildKeepGenerationSlot(t *testing.T) {
	s := fixture(t, "http://provider.example.test")
	s.limits, _ = (config.Network{}).Admission(0, true)
	s.inference = newInferenceGate(1, 100, 0)
	s.streams = newStreamGate(0, 1<<20)
	r := httptest.NewRequest("POST", "/", strings.NewReader("body"))
	done, ok := s.admitInference(httptest.NewRecorder(), r, 100)
	if !ok {
		t.Fatal("not admitted")
	}
	defer done()
	child := r.Clone(r.Context())
	childDone, ok := s.admitInference(httptest.NewRecorder(), child, 100)
	if !ok {
		t.Fatal("child consumed another slot")
	}
	reserveStreamBuffer(child.Context(), 1000)
	s.relayingStream(child)
	childDone()
	s.relayingStream(r)
	n, b, _ := s.inference.snapshot()
	rn, _, kept := s.streams.snapshot()
	if n != 1 || b != 4 || rn != 0 || kept != 1 {
		t.Fatal("full relay room or child changed parent ownership")
	}
}

func TestAdmissionCancellationWritesStop503AndClient499(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		for _, stop := range []bool{false, true} {
			s := fixture(t, "http://provider.example.test")
			s.limits, _ = (config.Network{}).Admission(0, enabled)
			ctx, cancel := context.WithCancelCause(context.Background())
			if stop {
				cancel(errGatewayStopped)
			} else {
				cancel(context.Canceled)
			}
			r := httptest.NewRequest("POST", "/", nil).WithContext(ctx)
			w := httptest.NewRecorder()
			if _, ok := s.admitInference(w, r, 100); ok {
				t.Fatal("cancelled admission succeeded")
			}
			want := 499
			if stop {
				want = 503
			}
			if w.Code != want {
				t.Fatalf("enabled=%v stop=%v status=%d want=%d", enabled, stop, w.Code, want)
			}
		}
	}
}

func TestRelayConstructorRejectsSmallAutoMemoryBeforeServing(t *testing.T) {
	base := fixture(t, "http://provider.example.test").base
	base.Features["stream_admission"] = true
	if s, err := NewWithMemoryLimit(base, nil, 47<<20); s != nil || err == nil {
		t.Fatal("tiny automatic memory accepted")
	}
	base.Network.MaxBufferedRequestMiB = 8
	s, err := NewWithMemoryLimit(base, nil, 47<<20)
	if err != nil || !s.AdmissionLimits().OverShare {
		t.Fatal("explicit setting did not win with diagnostic")
	}
}

// The first delivered byte is an explicit arrival barrier. It proves that the
// actual Chat handler invokes handoff, not merely that the helper works.
type relayArrivalWriter struct {
	*httptest.ResponseRecorder
	first chan struct{}
	once  sync.Once
}

func (w *relayArrivalWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(p)
	w.once.Do(func() { close(w.first) })
	return n, err
}

func TestRelayActualChatHandlerHandoffAndFallback(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		for _, observe := range []bool{false, true} {
			t.Run(fmt.Sprintf("enabled=%v/usage=%v", enabled, observe), func(t *testing.T) {
				release := make(chan struct{})
				var releaseOnce sync.Once
				unblock := func() { releaseOnce.Do(func() { close(release) }) }
				defer unblock()
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					if !strings.Contains(string(body), `"stream":true`) {
						w.Header().Set("Content-Type", "application/json")
						io.WriteString(w, `{"choices":[]}`)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"first\"}}]}\n\n")
					w.(http.Flusher).Flush()
					testwait.Hold(t, r, release, "release")
					io.WriteString(w, "data: [DONE]\n\n")
				}))
				defer upstream.Close()
				s := fixture(t, upstream.URL)
				s.base.Features["stream_usage"] = observe
				s.limits, _ = (config.Network{MaxRelayStreams: 1}).Admission(0, enabled)
				s.inference = newInferenceGate(1, 1<<20, 0)
				s.streams = newStreamGate(1, 1<<20)
				body := `{"model":"public","stream":true,"messages":[{"role":"user","content":"x"}]}`
				r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
				r.Header.Set("Authorization", "Bearer "+testToken)
				r.Header.Set("Content-Type", "application/json")
				writer := &relayArrivalWriter{ResponseRecorder: httptest.NewRecorder(), first: make(chan struct{})}
				done := make(chan struct{})
				go func() { defer close(done); s.Handler().ServeHTTP(writer, r) }()
				<-writer.first
				n, b, _ := s.inference.snapshot()
				count, reserved, _ := s.streams.snapshot()
				if b != int64(len(body)) {
					t.Errorf("handler released retained body: %d", b)
				}
				expectedSlots := 1
				expectedRelays := 0
				if enabled {
					expectedSlots, expectedRelays = 0, 1
					want := int64(80 << 10)
					if observe {
						want += 2 * streamUsageMaxEventBytes
					}
					if reserved != want {
						t.Errorf("observer reservation=%d want=%d", reserved, want)
					}
				}
				if n != expectedSlots || count != expectedRelays {
					t.Errorf("actual handler slots=%d relays=%d", n, count)
				}
				next := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"next"}]}`)
				wantStatus := 503
				if enabled {
					wantStatus = 200
				}
				if next.Code != wantStatus {
					t.Errorf("next request status=%d want=%d", next.Code, wantStatus)
				}
				unblock()
				<-done
				if !strings.Contains(writer.Body.String(), "[DONE]") {
					t.Fatal("stream failed to finish")
				}
				n, b, _ = s.inference.snapshot()
				count, reserved, _ = s.streams.snapshot()
				if n != 0 || b != 0 || count != 0 || reserved != 0 {
					t.Fatal("handler leaked admission ownership")
				}
			})
		}
	}
}
