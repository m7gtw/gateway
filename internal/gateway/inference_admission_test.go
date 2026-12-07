package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/m7gtw/gateway/internal/testwait"
)

func TestInferenceGateWaitsThenAdmits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newInferenceGate(2, 100, 500*time.Millisecond)
		a, _ := g.acquire(context.Background(), 10)
		b, _ := g.acquire(context.Background(), 10)
		if a == nil || b == nil {
			t.Fatal("first two must be admitted")
		}
		time.AfterFunc(50*time.Millisecond, a)
		c, reason := g.acquire(context.Background(), 10)
		if c == nil {
			t.Fatalf("third must be admitted after the fake-clock release: %q", reason)
		}
		a() // a second release of the same reservation must not free a slot
		if used, bytes, _ := g.snapshot(); used != 2 || bytes != 20 {
			t.Fatalf("after double release: %d slots, %d bytes", used, bytes)
		}
	})
}

func TestInferenceGateRejectsByReason(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newInferenceGate(1, 100, 30*time.Millisecond)
		hold, _ := g.acquire(context.Background(), 10)
		if release, reason := g.acquire(context.Background(), 10); release != nil || reason != "slots" {
			t.Fatalf("slots: %q", reason)
		}
		hold()
		// Memory: a 90-byte body is in flight, a 20-byte one does not fit.
		g = newInferenceGate(4, 100, 30*time.Millisecond)
		big, _ := g.acquire(context.Background(), 90)
		if release, reason := g.acquire(context.Background(), 20); release != nil || reason != "memory" {
			t.Fatalf("memory: %q", reason)
		}
		small, _ := g.acquire(context.Background(), 10)
		if small == nil {
			t.Fatal("a body that fits must pass while the large one runs")
		}
		big()
		small()
		// A request larger than the whole budget is clamped, never stuck forever.
		if huge, _ := g.acquire(context.Background(), 1000); huge == nil {
			t.Fatal("oversized reservation must be clamped to the budget")
		}
		// Zero wait answers at once; a canceled caller is not a rejection.
		g = newInferenceGate(1, 100, 0)
		hold, _ = g.acquire(context.Background(), 1)
		if _, reason := g.acquire(context.Background(), 1); reason != "slots" {
			t.Fatalf("zero wait: %q", reason)
		}
		g = newInferenceGate(1, 100, time.Second)
		hold, _ = g.acquire(context.Background(), 1)
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(20*time.Millisecond, cancel)
		if _, reason := g.acquire(ctx, 1); reason != "canceled" {
			t.Fatalf("canceled: %q", reason)
		}
		if _, _, rejected := g.snapshot(); rejected["slots"] != 0 {
			t.Fatalf("cancellation counted as rejection: %v", rejected)
		}
		hold()
	})
}

// Regression for the fixed limits found by gwbench: chat allowed 32
// concurrent requests and every other operation 4 (shared with admin work).
// With the defaults, 64 parallel chats and 16 parallel embeddings through
// the real handler must all succeed.
func TestDefaultAdmissionServesParallelInference(t *testing.T) {
	var mu sync.Mutex
	inflight, peak := 0, 0
	var arrived chan struct{}
	var release chan struct{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		inflight++
		peak = max(peak, inflight)
		mu.Unlock()
		arrived <- struct{}{}
		testwait.Hold(t, r, release, "release")
		mu.Lock()
		inflight--
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[],"usage":{"prompt_tokens":1,"total_tokens":1}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].Capabilities = []string{"chat", "embeddings"} })
	for _, tc := range []struct {
		path, body string
		parallel   int
	}{
		{"/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"x"}]}`, 64},
		{"/v1/embeddings", `{"model":"public","input":"x"}`, 16},
	} {
		peak = 0
		arrived = make(chan struct{}, tc.parallel)
		release = make(chan struct{})
		codes := make(chan int, tc.parallel)
		var wg sync.WaitGroup
		for i := 0; i < tc.parallel; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
				r.Header.Set("Authorization", "Bearer "+testToken)
				r.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, r)
				codes <- w.Code
			}()
		}
		for i := 0; i < tc.parallel; i++ {
			<-arrived
		}
		close(release)
		wg.Wait()
		close(codes)
		for code := range codes {
			if code != 200 {
				t.Fatalf("%s: status %d with %d parallel requests", tc.path, code, tc.parallel)
			}
		}
		if peak < tc.parallel/2 {
			t.Fatalf("%s: upstream saw at most %d concurrent of %d; requests were serialized", tc.path, peak, tc.parallel)
		}
	}
}

// Over the limit, the client gets 503 overloaded with Retry-After once the
// wait expires, and the rejection is visible in /metrics.
func TestAdmissionOverloadAnswers503AndCounts(t *testing.T) {
	release := make(chan struct{})
	arrived := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(arrived)
		testwait.Hold(t, r, release, "release")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()
	defer close(release)
	s := fixture(t, upstream.URL)
	s.inference = newInferenceGate(1, 64<<20, 0)
	s.metrics.SetAdmission(s.inference.snapshot)
	body := `{"model":"public","messages":[{"role":"user","content":"x"}]}`
	go call(s, "POST", "/v1/chat/completions", testToken, body)
	<-arrived
	got := call(s, "POST", "/v1/chat/completions", testToken, body)
	if got.Code != 503 || got.Header().Get("Retry-After") != "1" || !strings.Contains(got.Body.String(), "overloaded") {
		t.Fatalf("overload = %d %q %s", got.Code, got.Header().Get("Retry-After"), got.Body.String())
	}
	metrics := call(s, "GET", "/metrics", "", "").Body.String()
	if !strings.Contains(metrics, `gateway_inference_rejections_total{reason="slots"} 1`) || !strings.Contains(metrics, "gateway_inference_inflight 1") {
		t.Fatalf("metrics missing admission series:\n%s", metrics)
	}
}

// acquire preserves the simple all-at-once reservation API for callers that do
// not detach a relay.
func (g *inferenceGate) acquire(ctx context.Context, size int64) (func(), string) {
	ticket, reason := g.admit(ctx, size)
	if ticket == nil {
		return nil, reason
	}
	return ticket.release, ""
}
