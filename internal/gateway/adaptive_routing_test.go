package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func adaptiveServer(t *testing.T, urls ...string) *Server {
	t.Helper()
	t.Setenv("TEST_PROVIDER_KEY", "upstream-secret")
	hash := sha256.Sum256([]byte(testToken))
	c := &config.Config{Version: 1, Features: map[string]bool{"chat_completions": true, "adaptive_routing": true}, Keys: []config.Key{{ID: "test", Team: "platform", Principal: "app", Kind: "service_account", SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}}}}
	model := config.Model{ID: "public", Capabilities: []string{"chat"}, AdaptiveRouting: &config.AdaptiveRoutingPolicy{History: 10, FailureThreshold: 2, Cooldown: "30s"}}
	for i, u := range urls {
		id := string(rune('a' + i))
		c.Providers = append(c.Providers, config.Provider{ID: "p" + id, Protocol: "openai", BaseURL: u, APIKeyEnv: "TEST_PROVIDER_KEY"})
		model.Targets = append(model.Targets, config.Target{Provider: "p" + id, Model: "upstream-model"})
		addTestTextPrices(c, "p"+id, "upstream-model")
	}
	c.Models = []config.Model{model}
	if err := c.ValidateAdaptiveRouting(); err != nil {
		t.Fatal(err)
	}
	s := New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(s.CloseIdleConnections)
	return s
}

func statusResponse(code int) *http.Response {
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}}
}

// Decisions are a pure function of the bounded, passive history: the same
// outcomes always produce the same order, and no state change happens
// without a real attempt.
func TestAdaptiveRoutingDeterministicBoundedHistory(t *testing.T) {
	s := adaptiveServer(t, "http://a.invalid/v1", "http://b.invalid/v1", "http://c.invalid/v1")
	now := time.Unix(1_000_000, 0)
	s.adaptive.SetClock(func() time.Time { return now })
	c := s.config.Load()
	model := &c.Models[0]
	order := func() []int { return s.adaptiveTargetOrder(c, model, "chat", true, []int{0, 1, 2}) }
	record := func(target int, resp *http.Response, err error) {
		s.startAdaptiveAttempt(context.Background(), c, model, "chat", target)(resp, err)
	}
	if got := order(); got[0] != 0 || got[1] != 1 || got[2] != 2 {
		t.Fatalf("unobserved targets keep the declared order: %v", got)
	}
	// Target 0 fails once (5xx), target 1 has a slower success, target 2 a
	// faster one: lower failure share first, then lower latency.
	record(0, statusResponse(503), nil)
	record(1, statusResponse(200), nil)
	now = now.Add(time.Millisecond)
	record(2, statusResponse(200), nil)
	if got := order(); got[0] != 1 || got[2] != 0 {
		t.Fatalf("failure share must rank first: %v", got)
	}
	// Client errors are the client's: a 400 changes nothing.
	before := order()
	record(1, statusResponse(400), nil)
	if got := order(); got[0] != before[0] {
		t.Fatalf("a 400 changed the ranking: %v -> %v", before, got)
	}
	// A second consecutive failure cools target 0 for 30s.
	record(0, nil, errors.New("connection refused"))
	if got := order(); got[2] != 0 {
		t.Fatalf("cooled target not last: %v", got)
	}
	st := s.adaptiveStatuses(c)[0].Targets[0]
	if st.ConsecutiveFails != 2 || st.CoolingUntil == nil || st.Failures != 2 {
		t.Fatalf("status %+v", st)
	}
	// After the cooldown target 0 may get one recovery trial. Cool the
	// other two now, so target 0 is the only one not cooling.
	now = now.Add(31 * time.Second)
	for _, target := range []int{1, 2} {
		for i := 0; i < 5; i++ {
			record(target, statusResponse(500), nil)
		}
	}
	got := order()
	if got[0] != 0 {
		t.Fatalf("recovered target should lead once others are worse: %v", got)
	}
	recent := s.adaptiveStatuses(c)[0].Recent
	if recent[0].Reason != "recovery_trial" {
		t.Fatalf("decision %+v", recent[0])
	}
	// While the trial is in flight the others treat target 0 as cooling.
	if again := order(); again[0] == 0 {
		t.Fatalf("a second request joined the trial: %v", again)
	}
	// A successful trial clears the cooldown.
	record(0, statusResponse(200), nil)
	if st := s.adaptiveStatuses(c)[0].Targets[0]; st.ConsecutiveFails != 0 || st.CoolingUntil != nil || st.RecoveryTrialUntil != nil {
		t.Fatalf("trial success %+v", st)
	}
	// History is bounded: ten successes push both failures out of target
	// 0's window.
	for i := 0; i < 10; i++ {
		record(0, statusResponse(200), nil)
	}
	if st := s.adaptiveStatuses(c)[0].Targets[0]; st.Outcomes != 10 || st.Failures != 0 {
		t.Fatalf("history not bounded: %+v", st)
	}
	// The decision history keeps the latest 64.
	for i := 0; i < 100; i++ {
		order()
	}
	if n := len(s.adaptiveStatuses(c)[0].Recent); n != config.AdaptiveDecisionHistory {
		t.Fatalf("decision history %d", n)
	}
	// Stateful calls and narrowed candidate sets: stateful keeps the
	// order; a pinned single target is not reordered.
	if got := s.adaptiveTargetOrder(c, model, "chat", false, []int{2, 1, 0}); got[0] != 2 {
		t.Fatal("stateful call reordered")
	}
	if got := s.adaptiveTargetOrder(c, model, "chat", true, []int{1}); len(got) != 1 || got[0] != 1 {
		t.Fatal("single candidate reordered")
	}
	// Cancellations and not-sent refusals are not outcomes.
	before2 := s.adaptiveStatuses(c)[0].Targets[1].Outcomes
	ctx, cancel := context.WithCancel(context.Background())
	observe := s.startAdaptiveAttempt(ctx, c, model, "chat", 1)
	cancel()
	observe(nil, context.Canceled)
	record(1, nil, &providerNetworkUnavailable{})
	if s.adaptiveStatuses(c)[0].Targets[1].Outcomes != before2 {
		t.Fatal("cancellation or not-sent refusal recorded")
	}
}

// End to end with mock providers: a failing provider is moved out of the
// way after the threshold, its key-pool health is honored, and no request
// is ever sent that a client did not make.
func TestAdaptiveRoutingEndToEndNoProbing(t *testing.T) {
	var first, second atomic.Int64
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first.Add(1)
		w.WriteHeader(503)
		io.WriteString(w, `{"error":{"message":"overloaded"}}`)
	}))
	defer failing.Close()
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		second.Add(1)
		io.WriteString(w, `{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer healthy.Close()
	s := adaptiveServer(t, failing.URL+"/v1", healthy.URL+"/v1")
	body := `{"model":"public","messages":[{"role":"user","content":"hi"}]}`
	for i := 0; i < 6; i++ {
		if got := call(s, "POST", "/v1/chat/completions", testToken, body); got.Code != 200 {
			t.Fatalf("request %d: %d %s", i, got.Code, got.Body.String())
		}
	}
	// Only the first request reached the failing target (declared order,
	// nothing observed yet) and fell back; from then on its failure share
	// ranks it behind the healthy one. Every upstream call belongs to a
	// client request: 6 healthy answers plus that one failure.
	if first.Load() != 1 || second.Load() != 6 {
		t.Fatalf("failing=%d healthy=%d", first.Load(), second.Load())
	}
	status := s.adaptiveStatuses(s.config.Load())
	if len(status) != 1 || status[0].Targets[0].FailureShare != 1 || status[0].Targets[1].Failures != 0 || status[0].Targets[1].Outcomes != 6 || status[0].Recent[0].Target != 1 {
		t.Fatalf("status %+v", status)
	}
	// Flag off: the declared order returns immediately.
	next, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	next.Features["adaptive_routing"] = false
	s.config.Store(next)
	if got := s.adaptiveTargetOrder(next, &next.Models[0], "chat", true, []int{0, 1}); got[0] != 0 {
		t.Fatal("flag off kept adaptive order")
	}
}

// Key health: a pooled provider whose last credential selection found every
// key cooling goes last while that cooldown lasts.
func TestAdaptiveRoutingKeyPoolHealth(t *testing.T) {
	s := adaptiveServer(t, "http://a.invalid/v1", "http://b.invalid/v1")
	now := time.Unix(2_000_000, 0)
	s.adaptive.SetClock(func() time.Time { return now })
	next, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	next.Providers[0].Credentials = []config.ProviderCredential{{ID: "one"}}
	s.config.Store(next)
	s.providerCredentials.mu.Lock()
	s.providerCredentials.snapshot = next
	s.providerCredentials.providers = map[string]*providerCredentialOwner{"pa": {generation: &providerCredentialGeneration{exhaustedUntil: now.Add(time.Minute)}}}
	s.providerCredentials.mu.Unlock()
	if got := s.adaptiveTargetOrder(next, &next.Models[0], "chat", true, []int{0, 1}); got[0] != 1 {
		t.Fatalf("exhausted key pool not moved last: %v", got)
	}
	if st := s.adaptiveStatuses(next)[0]; !st.Targets[0].KeysExhausted || st.Recent[0].Cooling != 1 {
		t.Fatalf("status %+v", st)
	}
	now = now.Add(2 * time.Minute)
	if got := s.adaptiveTargetOrder(next, &next.Models[0], "chat", true, []int{0, 1}); got[0] != 0 {
		t.Fatalf("recovered key pool not restored: %v", got)
	}
}

// A failure is forgiven with time, a cooled target gets its recovery trial
// even while a peer is healthy, and an expired gateway deadline counts
// against the target while a client cancellation does not.
func TestAdaptiveRoutingRecoveryAndDeadlines(t *testing.T) {
	s := adaptiveServer(t, "http://a.invalid/v1", "http://b.invalid/v1")
	now := time.Unix(3_000_000, 0)
	s.adaptive.SetClock(func() time.Time { return now })
	c := s.config.Load()
	model := &c.Models[0]
	order := func() []int { return s.adaptiveTargetOrder(c, model, "chat", true, []int{0, 1}) }
	record := func(target int, resp *http.Response, err error) {
		s.startAdaptiveAttempt(context.Background(), c, model, "chat", target)(resp, err)
	}
	record(0, statusResponse(503), nil)
	record(1, statusResponse(200), nil)
	if got := order(); got[0] != 1 {
		t.Fatalf("fresh failure should demote: %v", got)
	}
	// Ten cooldowns (30s each) later the single failure no longer counts.
	now = now.Add(301 * time.Second)
	if got := order(); got[0] != 0 {
		t.Fatalf("old failure never forgiven: %v", got)
	}
	// Two consecutive failures cool target 0; after the cooldown it gets
	// one trial first although target 1 is healthy.
	record(0, statusResponse(500), nil)
	record(0, statusResponse(500), nil)
	record(1, statusResponse(200), nil)
	if got := order(); got[0] != 1 {
		t.Fatalf("cooled target first: %v", got)
	}
	now = now.Add(31 * time.Second)
	if got := order(); got[0] != 0 || s.adaptiveStatuses(c)[0].Recent[0].Reason != "recovery_trial" {
		t.Fatalf("no recovery trial: %v", got)
	}
	if got := order(); got[0] != 1 {
		t.Fatalf("second request joined the trial: %v", got)
	}
	// An uncounted result (a 400) still ends the trial.
	record(0, statusResponse(400), nil)
	if st := s.adaptiveStatuses(c)[0].Targets[0]; st.RecoveryTrialUntil != nil {
		t.Fatalf("trial not ended: %+v", st)
	}
	// A gateway deadline with no answer is a failure of the target...
	deadlineCtx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	before := s.adaptiveStatuses(c)[0].Targets[1]
	observe := s.startAdaptiveAttempt(context.Background(), c, model, "chat", 1)
	_ = deadlineCtx
	observe(nil, context.DeadlineExceeded)
	after := s.adaptiveStatuses(c)[0].Targets[1]
	if after.Outcomes != before.Outcomes+1 || after.Failures != before.Failures+1 {
		t.Fatalf("deadline not counted: %+v -> %+v", before, after)
	}
	// ...while a client cancellation is not.
	clientCtx, clientCancel := context.WithCancel(context.Background())
	observe = s.startAdaptiveAttempt(clientCtx, c, model, "chat", 1)
	clientCancel()
	observe(nil, context.Canceled)
	if s.adaptiveStatuses(c)[0].Targets[1].Outcomes != after.Outcomes {
		t.Fatal("client cancellation counted")
	}
	// With a credential pool, a 429 belongs to one key, not the target.
	next, err := cloneConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	next.Features["provider_credential_pools"] = true
	next.Providers[1].Credentials = []config.ProviderCredential{{ID: "k1"}}
	s.config.Store(next)
	s.startAdaptiveAttempt(context.Background(), next, &next.Models[0], "chat", 1)(statusResponse(429), nil)
	if st := s.adaptiveStatuses(next)[0].Targets[1]; st.Outcomes != 0 {
		// The provider changed, so the state reset; the pooled 429 must
		// not have been recorded at all.
		t.Fatalf("pooled 429 counted: %+v", st)
	}
}

func TestAdaptiveRoutingValidation(t *testing.T) {
	base := func() config.Config {
		return config.Config{Models: []config.Model{{ID: "m", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "x"}, {Provider: "b", Model: "x"}}, AdaptiveRouting: &config.AdaptiveRoutingPolicy{History: 50, FailureThreshold: 3, Cooldown: "30s"}}}}
	}
	ok := base()
	if err := ok.ValidateAdaptiveRouting(); err != nil {
		t.Fatal(err)
	}
	one := 1
	for name, mutate := range map[string]func(*config.Config){
		"history":   func(c *config.Config) { c.Models[0].AdaptiveRouting.History = 9 },
		"threshold": func(c *config.Config) { c.Models[0].AdaptiveRouting.FailureThreshold = 0 },
		"cooldown":  func(c *config.Config) { c.Models[0].AdaptiveRouting.Cooldown = "11m" },
		"one":       func(c *config.Config) { c.Models[0].Targets = c.Models[0].Targets[:1] },
		"weights":   func(c *config.Config) { c.Models[0].Targets[0].Weight = &one },
		"latency": func(c *config.Config) {
			c.Models[0].LatencyRouting = &config.LatencyRoutingPolicy{MaxAge: "1m", ProbeEvery: 10}
		},
		"strategy": func(c *config.Config) { c.Models[0].RoutingStrategy = "cost" },
		"images":   func(c *config.Config) { c.Models[0].Capabilities = []string{"images"} },
		"wildcard": func(c *config.Config) { c.Models[0].ID = "openai/*" },
	} {
		c := base()
		mutate(&c)
		if c.ValidateAdaptiveRouting() == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}
