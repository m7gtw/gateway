package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func gateQueued(g *inferenceGate) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.queue)
}

// waitQueued polls until n waiters are queued, so the test controls the
// arrival order without sleeping.
func waitQueued(t *testing.T, g *inferenceGate, n int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for gateQueued(g) != n {
		if time.Now().After(deadline) {
			t.Fatalf("queued %d, want %d", gateQueued(g), n)
		}
		time.Sleep(time.Millisecond)
	}
}

// Waiters are admitted in arrival order. The broadcast gate woke them all
// on each release and the scheduler picked the winner.
func TestInferenceGateAdmitsWaitersInArrivalOrder(t *testing.T) {
	g := newInferenceGate(1, 1<<20, 5*time.Second)
	hold, _ := g.acquire(context.Background(), 1)
	const waiters = 16
	order := make(chan int, waiters)
	var wg sync.WaitGroup
	for i := 0; i < waiters; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, reason := g.acquire(context.Background(), 1)
			if release == nil {
				t.Errorf("waiter %d gave up: %s", i, reason)
				return
			}
			order <- i
			release()
		}()
		waitQueued(t, g, i+1)
	}
	hold()
	wg.Wait()
	close(order)
	next := 0
	for got := range order {
		if got != next {
			t.Fatalf("admitted waiter %d, want %d", got, next)
		}
		next++
	}
	if used, bytes, _ := g.snapshot(); used != 0 || bytes != 0 {
		t.Fatalf("leftover reservation: %d slots, %d bytes", used, bytes)
	}
}

// One freed slot admits exactly one waiter; the rest keep waiting.
func TestInferenceGateReleaseAdmitsExactlyOne(t *testing.T) {
	g := newInferenceGate(1, 1<<20, 5*time.Second)
	hold, _ := g.acquire(context.Background(), 1)
	var admitted atomic.Int32
	releases := make(chan func(), 32)
	for i := 0; i < 32; i++ {
		go func() {
			if release, _ := g.acquire(context.Background(), 1); release != nil {
				admitted.Add(1)
				releases <- release
			}
		}()
	}
	waitQueued(t, g, 32)
	hold()
	first := <-releases
	time.Sleep(20 * time.Millisecond)
	if admitted.Load() != 1 || gateQueued(g) != 31 {
		t.Fatalf("one release admitted %d, %d still queued", admitted.Load(), gateQueued(g))
	}
	first()
	for i := 1; i < 32; i++ {
		(<-releases)()
	}
	if used, _, _ := g.snapshot(); used != 0 {
		t.Fatalf("slots in use after all releases: %d", used)
	}
}

// A large body at the head is not overtaken by a smaller one that would
// fit, and once the head is admitted the smaller one follows.
func TestInferenceGateNewcomerNeverOvertakesTheQueue(t *testing.T) {
	g := newInferenceGate(4, 100, 5*time.Second)
	big, _ := g.acquire(context.Background(), 90)
	got := make(chan func(), 2)
	go func() {
		release, _ := g.acquire(context.Background(), 50)
		got <- release
	}()
	waitQueued(t, g, 1)
	go func() {
		// 90 + 10 fits the budget, but the large request came first.
		release, _ := g.acquire(context.Background(), 10)
		got <- release
	}()
	waitQueued(t, g, 2)
	time.Sleep(20 * time.Millisecond)
	if used, bytes, _ := g.snapshot(); used != 1 || bytes != 90 || gateQueued(g) != 2 {
		t.Fatalf("small request overtook the queue: %d slots, %d bytes, %d queued", used, bytes, gateQueued(g))
	}
	big()
	first, second := <-got, <-got
	if first == nil || second == nil {
		t.Fatal("queued requests were not admitted after the release")
	}
	if used, bytes, _ := g.snapshot(); used != 2 || bytes != 60 {
		t.Fatalf("after the release: %d slots, %d bytes", used, bytes)
	}
	first()
	second()
}

// A queued caller that gives up leaves the queue; one that times out is a
// rejection, one that is canceled is not, and neither loses a slot.
func TestInferenceGateTimeoutAndCancelLeaveTheQueue(t *testing.T) {
	g := newInferenceGate(1, 1<<20, 30*time.Millisecond)
	hold, _ := g.acquire(context.Background(), 1)
	if release, reason := g.acquire(context.Background(), 1); release != nil || reason != "slots" {
		t.Fatalf("timeout: %q", reason)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(5*time.Millisecond, cancel)
	if release, reason := g.acquire(ctx, 1); release != nil || reason != "canceled" {
		t.Fatalf("cancel: %q", reason)
	}
	if n := gateQueued(g); n != 0 {
		t.Fatalf("abandoned waiters left in the queue: %d", n)
	}
	if _, _, rejected := g.snapshot(); rejected["slots"] != 1 {
		t.Fatalf("rejections %v", rejected)
	}
	hold()
	if release, _ := g.acquire(context.Background(), 1); release == nil {
		t.Fatal("slot lost after waiters gave up")
	} else {
		release()
	}
}

// A grant that races the caller's cancellation is never lost: either the
// caller keeps it, or it goes to the next waiter. Run under -race.
func TestInferenceGateCancelRacingGrantNeverLosesASlot(t *testing.T) {
	for round := 0; round < 200; round++ {
		g := newInferenceGate(1, 1<<20, 5*time.Second)
		hold, _ := g.acquire(context.Background(), 1)
		ctx, cancel := context.WithCancel(context.Background())
		first := make(chan func(), 1)
		go func() {
			release, _ := g.acquire(ctx, 1)
			first <- release
		}()
		waitQueued(t, g, 1)
		second := make(chan func(), 1)
		go func() {
			release, _ := g.acquire(context.Background(), 1)
			second <- release
		}()
		waitQueued(t, g, 2)
		go cancel()
		hold()
		if release := <-first; release != nil {
			release()
		}
		release := <-second
		if release == nil {
			t.Fatal("next waiter never got the slot")
		}
		release()
		if used, bytes, _ := g.snapshot(); used != 0 || bytes != 0 {
			t.Fatalf("round %d: %d slots, %d bytes still reserved", round, used, bytes)
		}
	}
}

// An internal call made on behalf of a request that holds the only slot
// runs under that slot instead of waiting for a second one that only the
// caller could free. A context without a holding parent is still admitted.
func TestInternalCallUnderAHeldSlotTakesNoSecondSlot(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[],"usage":{"prompt_tokens":1,"total_tokens":1}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].Capabilities = []string{"chat", "embeddings"} })
	s.inference = newInferenceGate(1, 64<<20, 50*time.Millisecond)
	s.Handler()
	outer := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{}`))
	release, ok := s.admitInference(httptest.NewRecorder(), outer, 1<<20)
	if !ok {
		t.Fatal("outer request not admitted")
	}
	key := &s.config.Load().Keys[0]
	body := []byte(`{"model":"public","input":"x"}`)
	if rec := s.internalCall(outer.Context(), "POST", "/v1/embeddings", body, key, "outer.guardrail"); rec.Code != 200 {
		t.Fatalf("internal call under the held slot: %d %s", rec.Code, rec.Body.String())
	}
	if used, _, _ := s.inference.snapshot(); used != 1 {
		t.Fatalf("slots in use %d, want only the outer one", used)
	}
	// A background job (batch, eval) has no holding parent: it is gated.
	if rec := s.internalCall(context.Background(), "POST", "/v1/embeddings", body, key, "batch"); rec.Code != 503 {
		t.Fatalf("unparented internal call bypassed the gate: %d", rec.Code)
	}
	release()
	// After the parent released, its context no longer vouches for a slot.
	if rec := s.internalCall(outer.Context(), "POST", "/v1/embeddings", body, key, "late"); rec.Code != 200 {
		t.Fatalf("late internal call: %d", rec.Code)
	}
	if used, _, _ := s.inference.snapshot(); used != 0 {
		t.Fatalf("slots in use after everything ended: %d", used)
	}
}

// End to end: with a single slot, a chat whose moderation guardrail is an
// internal call still answers. It used to wait for a second slot until the
// admission wait expired and the guardrail failed.
func TestModerationGuardrailRunsUnderTheCallersSlot(t *testing.T) {
	var chats atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/moderations" {
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "m", "model": "mod", "results": []any{map[string]any{"flagged": false, "categories": map[string]bool{}}}})
			return
		}
		chats.Add(1)
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Models = append(c.Models, config.Model{ID: "mod", Capabilities: []string{"moderations"}, Targets: []config.Target{{Provider: "a", Model: "omni-moderation-latest"}}})
	addTestTextPrices(c, "a", "omni-moderation-latest")
	c.Guardrails = []config.Guardrail{{ID: "moderation", Name: "Moderation", Mode: "block", Provider: &config.GuardrailProvider{Type: "moderation", Model: "mod"}}}
	s.inference = newInferenceGate(1, 64<<20, 100*time.Millisecond)
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"plan a picnic"}]}`)
	if got.Code != 200 || chats.Load() != 1 {
		t.Fatalf("guarded chat at a single slot: %d chats=%d %s", got.Code, chats.Load(), got.Body.String())
	}
	if used, _, _ := s.inference.snapshot(); used != 0 {
		t.Fatalf("slots in use after the request: %d", used)
	}
}
