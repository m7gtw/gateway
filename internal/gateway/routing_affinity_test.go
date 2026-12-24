package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

type affinityUpstream struct {
	server *httptest.Server
	hits   atomic.Int64
	fail   atomic.Bool
}

func newAffinityUpstream(t *testing.T) *affinityUpstream {
	u := &affinityUpstream{}
	u.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.hits.Add(1)
		if u.fail.Load() {
			w.WriteHeader(503)
			_, _ = io.WriteString(w, `{"error":{"message":"overloaded"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(u.server.Close)
	return u
}

const affinitySecondToken = "affinity-second-token"

// affinityServer has one weighted alias over the upstreams, with a session
// affinity policy, and two keys of different teams.
func affinityServer(t *testing.T, policy *config.RoutingAffinityPolicy, upstreams ...*affinityUpstream) *Server {
	t.Helper()
	t.Setenv("TEST_PROVIDER_KEY", "upstream-secret")
	hash := sha256.Sum256([]byte(testToken))
	second := sha256.Sum256([]byte(affinitySecondToken))
	c := &config.Config{Version: 1, Features: map[string]bool{"chat_completions": true, "weighted_routing": true, "routing_affinity": true, "metrics_endpoint": true}, Keys: []config.Key{
		{ID: "test", Principal: "app", Team: "team-a", Kind: "service_account", SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}},
		{ID: "other", Principal: "app", Team: "team-b", Kind: "service_account", SHA256: hex.EncodeToString(second[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}},
	}}
	model := config.Model{ID: "public", Capabilities: []string{"chat"}, Affinity: policy}
	one := 1
	for i, u := range upstreams {
		id := string(rune('a' + i))
		c.Providers = append(c.Providers, config.Provider{ID: "p" + id, Protocol: "openai", BaseURL: u.server.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"})
		model.Targets = append(model.Targets, config.Target{Provider: "p" + id, Model: "upstream-model", Weight: &one})
		addTestTextPrices(c, "p"+id, "upstream-model")
	}
	c.Models = []config.Model{model}
	if err := c.ValidateRoutingAffinity(); err != nil {
		t.Fatal(err)
	}
	s := New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(s.CloseIdleConnections)
	return s
}

func affinityChat(t *testing.T, s *Server, token, session string) {
	t.Helper()
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
	r.Header.Set("Authorization", "Bearer "+token)
	if session != "" {
		r.Header.Set("X-Gateway-Session-Id", session)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("chat %d %s", w.Code, w.Body.String())
	}
}

func hitsOf(upstreams ...*affinityUpstream) []int64 {
	out := make([]int64, len(upstreams))
	for i, u := range upstreams {
		out[i] = u.hits.Load()
	}
	return out
}

// A session sticks to the target that first answered it, while the weights
// still split new sessions; a failing pin moves to the target that answers
// and stays there after the first one recovers.
func TestRoutingAffinityStickinessAndFailover(t *testing.T) {
	a, b := newAffinityUpstream(t), newAffinityUpstream(t)
	s := affinityServer(t, &config.RoutingAffinityPolicy{Mode: "session"}, a, b)
	// The 1:1 weights alternate first choices: s1 lands on a, s2 on b.
	affinityChat(t, s, testToken, "s1")
	affinityChat(t, s, testToken, "s2")
	if got := hitsOf(a, b); got[0] != 1 || got[1] != 1 {
		t.Fatalf("weights split new sessions: %v", got)
	}
	for i := 0; i < 5; i++ {
		affinityChat(t, s, testToken, "s1")
	}
	if got := hitsOf(a, b); got[0] != 6 || got[1] != 1 {
		t.Fatalf("s1 not sticky: %v", got)
	}
	// Pinned requests do not consume weighted first choices: the next new
	// session continues the alternation (a), then s2 keeps b.
	affinityChat(t, s, testToken, "s3")
	affinityChat(t, s, testToken, "s2")
	if got := hitsOf(a, b); got[0] != 7 || got[1] != 2 {
		t.Fatalf("pins advanced the weighted sequence: %v", got)
	}
	// The pinned target fails: the request falls back to b and re-pins.
	a.fail.Store(true)
	affinityChat(t, s, testToken, "s1")
	if got := hitsOf(a, b); got[0] != 8 || got[1] != 3 {
		t.Fatalf("failover: %v", got)
	}
	a.fail.Store(false)
	for i := 0; i < 3; i++ {
		affinityChat(t, s, testToken, "s1")
	}
	if got := hitsOf(a, b); got[0] != 8 || got[1] != 6 {
		t.Fatalf("pin did not move to the answering target: %v", got)
	}
	status := s.affinityStatuses(s.config.Load())
	if len(status) != 1 || status[0].Entries != 3 || status[0].Moves != 1 || status[0].Hits == 0 || status[0].Header != "X-Gateway-Session-Id" || status[0].TTLSeconds != 3600 || status[0].MaxEntries != 10000 {
		t.Fatalf("status %+v", status)
	}
	// No session header: plain weighted routing, no pin written.
	before := status[0].Entries
	affinityChat(t, s, testToken, "")
	if got := s.affinityStatuses(s.config.Load())[0].Entries; got != before {
		t.Fatalf("a request without session pinned: %d", got)
	}
	got := call(s, "GET", "/metrics", "", "")
	if !strings.Contains(got.Body.String(), "gateway_routing_affinity_entries 3") || !strings.Contains(got.Body.String(), `gateway_routing_affinity_total{result="moved"} 1`) {
		t.Fatalf("metrics %s", got.Body.String())
	}
}

// Pins expire TTL after their last use; the cap evicts the least recently
// used pin; flag off writes and reads none.
func TestRoutingAffinityExpiryCapAndFlag(t *testing.T) {
	a, b := newAffinityUpstream(t), newAffinityUpstream(t)
	s := affinityServer(t, &config.RoutingAffinityPolicy{Mode: "session", TTL: "1m", MaxEntries: 100}, a, b)
	now := time.Unix(5_000_000, 0)
	s.affinity.now = func() time.Time { return now }
	affinityChat(t, s, testToken, "s1") // a
	affinityChat(t, s, testToken, "s2") // b
	now = now.Add(50 * time.Second)
	affinityChat(t, s, testToken, "s1") // pinned a, refreshed
	now = now.Add(50 * time.Second)
	// s1 was used 50s ago: still pinned. s2 expired 100s after its use.
	affinityChat(t, s, testToken, "s1")
	if got := hitsOf(a, b); got[0] != 3 || got[1] != 1 {
		t.Fatalf("sliding ttl: %v", got)
	}
	affinityChat(t, s, testToken, "s2") // expired: the weights choose (a)
	if got := hitsOf(a, b); got[0] != 4 {
		t.Fatalf("expired pin still used: %v", got)
	}
	st := s.affinityStatuses(s.config.Load())[0]
	if st.Expired != 1 {
		t.Fatalf("expiry not counted %+v", st)
	}
	for i := 0; i < 150; i++ {
		affinityChat(t, s, testToken, fmt.Sprintf("bulk-%d", i))
	}
	st = s.affinityStatuses(s.config.Load())[0]
	if st.Entries != 100 || st.Evictions < 50 {
		t.Fatalf("cap not enforced %+v", st)
	}
	// Flag off: no pin is read or written.
	next, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	next.Features["routing_affinity"] = false
	s.config.Store(next)
	if got := s.affinityStatuses(next); len(got) != 0 {
		t.Fatalf("flag off status %+v", got)
	}
	k := &next.Keys[0]
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	r.Header.Set("X-Gateway-Session-Id", "s1")
	if s.affinityFor(r, k, next, &next.Models[0], "chat", true) != nil {
		t.Fatal("flag off still scoped a pin")
	}
}

// The same session value never shares a pin across keys, teams or
// organizations, nor across capabilities; a stateful call has no scope.
func TestRoutingAffinityTenantIsolation(t *testing.T) {
	a, b := newAffinityUpstream(t), newAffinityUpstream(t)
	s := affinityServer(t, &config.RoutingAffinityPolicy{Mode: "session"}, a, b)
	c := s.config.Load()
	model := &c.Models[0]
	scope := func(k *config.Key, organization, capability, session string, allowed bool) *affinityRequest {
		r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
		if session != "" {
			r.Header.Set("X-Gateway-Session-Id", session)
		}
		r = r.WithContext(context.WithValue(r.Context(), usageContextKey{}, &usageState{organization: organization}))
		return s.affinityFor(r, k, c, model, capability, allowed)
	}
	base := scope(&c.Keys[0], "org-a", "chat", "shared", true)
	if base == nil {
		t.Fatal("no scope")
	}
	for name, other := range map[string]*affinityRequest{
		"organization": scope(&c.Keys[0], "org-b", "chat", "shared", true),
		"key and team": scope(&c.Keys[1], "org-a", "chat", "shared", true),
		"capability":   scope(&c.Keys[0], "org-a", "embeddings", "shared", true),
		"session":      scope(&c.Keys[0], "org-a", "chat", "other", true),
	} {
		if other == nil || other.key == base.key {
			t.Fatalf("%s shares the pin scope", name)
		}
	}
	if scope(&c.Keys[0], "org-a", "chat", "shared", false) != nil {
		t.Fatal("a stateful call got a pin scope")
	}
	if scope(&c.Keys[0], "org-a", "chat", strings.Repeat("x", 257), true) != nil || scope(&c.Keys[0], "org-a", "chat", "with space", true) != nil {
		t.Fatal("an unusable session value pinned")
	}
	// End to end: the second key's same session is routed on its own.
	affinityChat(t, s, testToken, "shared")           // a
	affinityChat(t, s, affinitySecondToken, "shared") // b: weights, not a's pin
	affinityChat(t, s, affinitySecondToken, "shared") // b pinned
	if got := hitsOf(a, b); got[0] != 1 || got[1] != 2 {
		t.Fatalf("cross-key pin: %v", got)
	}
}

// A pin is not used when its target left the alias, is excluded for the
// request, cools under adaptive routing or is at its destination ceiling.
func TestRoutingAffinityEligibility(t *testing.T) {
	a, b := newAffinityUpstream(t), newAffinityUpstream(t)
	s := affinityServer(t, &config.RoutingAffinityPolicy{Mode: "key"}, a, b)
	affinityChat(t, s, testToken, "") // key mode: pinned to a
	affinityChat(t, s, testToken, "")
	if got := hitsOf(a, b); got[0] != 2 || got[1] != 0 {
		t.Fatalf("key mode not sticky: %v", got)
	}
	c := s.config.Load()
	k := &c.Keys[0]
	request := func(c *config.Config, model *config.Model) []int {
		r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
		return s.affinityFor(r, k, c, model, "chat", true).order(model, "chat")
	}
	if got := request(c, &c.Models[0]); len(got) != 2 || got[0] != 0 {
		t.Fatalf("pinned order %v", got)
	}
	// A request narrowed to target b only (tag routing, conditions, an
	// organization ceiling) cannot be pinned to a.
	narrowed := c.Models[0]
	narrowed.Targets = narrowed.Targets[1:]
	if got := request(c, &narrowed); got != nil {
		t.Fatalf("pin outside the candidates %v", got)
	}
	// Destination ceiling reached: the pin yields.
	next, err := cloneConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	next.Features["destination_limits"] = true
	next.Models[0].Targets[0].Admission = &config.TargetAdmission{MaxConcurrency: 1}
	s.config.Store(next)
	release, _, err := s.acquireDestinationLimit(context.Background(), next, next.Models[0].Targets[0], &next.Providers[0])
	if err != nil {
		t.Fatal(err)
	}
	if got := request(next, &next.Models[0]); got != nil {
		t.Fatalf("pin to a saturated destination %v", got)
	}
	release()
	if got := request(next, &next.Models[0]); got == nil || got[0] != 0 {
		t.Fatalf("pin not restored after release %v", got)
	}
	// The target leaves the alias: its pin no longer matches anything.
	removed, err := cloneConfig(next)
	if err != nil {
		t.Fatal(err)
	}
	removed.Models[0].Targets = append([]config.Target{removed.Models[0].Targets[1]}, config.Target{Provider: "pb", Model: "other-model"})
	s.config.Store(removed)
	if got := request(removed, &removed.Models[0]); got != nil {
		t.Fatalf("pin to a removed target %v", got)
	}
	// Removing the policy drops the alias's pins.
	cleared, err := cloneConfig(removed)
	if err != nil {
		t.Fatal(err)
	}
	cleared.Models[0].Affinity = nil
	s.config.Store(cleared)
	if got := s.affinityStatuses(cleared); len(got) != 0 {
		t.Fatalf("status %+v", got)
	}
	s.affinity.mu.Lock()
	s.affinity.reconcileLocked(cleared)
	tables := len(s.affinity.tables)
	s.affinity.mu.Unlock()
	if tables != 0 {
		t.Fatal("pins kept after the policy was removed")
	}
}

// Adaptive routing's cooldown wins over a pin; latency routing chooses only
// for requests without a usable pin.
func TestRoutingAffinityWithAdaptiveAndLatency(t *testing.T) {
	a, b := newAffinityUpstream(t), newAffinityUpstream(t)
	s := affinityServer(t, &config.RoutingAffinityPolicy{Mode: "key"}, a, b)
	next, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	for i := range next.Models[0].Targets {
		next.Models[0].Targets[i].Weight = nil
	}
	next.Features["adaptive_routing"] = true
	next.Models[0].AdaptiveRouting = &config.AdaptiveRoutingPolicy{History: 10, FailureThreshold: 2, Cooldown: "30s"}
	if err := next.ValidateAdaptiveRouting(); err != nil {
		t.Fatal(err)
	}
	s.config.Store(next)
	affinityChat(t, s, testToken, "") // declared order: a, pinned
	a.fail.Store(true)
	affinityChat(t, s, testToken, "") // a fails once, b answers: re-pinned to b
	affinityChat(t, s, testToken, "") // b pinned
	if got := hitsOf(a, b); got[0] != 2 || got[1] != 2 {
		t.Fatalf("adaptive with affinity: %v", got)
	}
	// Pin a again by hand, then cool it: the pin must yield to adaptive.
	c := s.config.Load()
	k := &c.Keys[0]
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	req := s.affinityFor(r, k, c, &c.Models[0], "chat", true)
	req.record(&c.Models[0], 0, statusResponse(200), nil)
	model := &c.Models[0]
	for i := 0; i < 2; i++ {
		s.startAdaptiveAttempt(context.Background(), c, model, "chat", 0)(statusResponse(503), nil)
	}
	if got := s.affinityFor(r, k, c, model, "chat", true).order(model, "chat"); got != nil {
		t.Fatalf("pin to a cooling target %v", got)
	}

	// Latency routing: with no pin the fastest observed target leads; a
	// pinned request keeps its pin whatever the latency says.
	lat, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	lat.Features["adaptive_routing"] = false
	lat.Models[0].AdaptiveRouting = nil
	lat.Features["latency_routing"] = true
	lat.Models[0].LatencyRouting = &config.LatencyRoutingPolicy{MaxAge: "5m", ProbeEvery: 1000}
	s.config.Store(lat)
	model = &lat.Models[0]
	now := time.Unix(7_000_000, 0)
	s.latency.now = func() time.Time { return now }
	body := latencyChatBody()
	observe := func(target int, d time.Duration) {
		done := s.startLatencyAttempt(context.Background(), lat, model, "chat", body, target)
		now = now.Add(d)
		done(statusResponse(200), nil)
	}
	observe(0, 500*time.Millisecond)
	observe(1, 10*time.Millisecond)
	k = &lat.Keys[1]
	r = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	pinned := s.affinityFor(r, k, lat, model, "chat", true)
	pinned.record(model, 0, statusResponse(200), nil)
	if got := s.affinityFor(r, k, lat, model, "chat", true).order(model, "chat"); got == nil || got[0] != 0 {
		t.Fatalf("latency overrode the pin %v", got)
	}
	if got := s.latencyTargetOrder(lat, model, "chat", body, []int{0, 1}); got[0] != 1 {
		t.Fatalf("latency order without pin %v", got)
	}
}

// Cost routing chooses the cheapest target for a new session; the pin then
// holds even when a cheaper target appears, and a new session follows the
// new price.
func TestRoutingAffinityWithCostRouting(t *testing.T) {
	a, b := newAffinityUpstream(t), newAffinityUpstream(t)
	s := affinityServer(t, &config.RoutingAffinityPolicy{Mode: "session"}, a, b)
	next, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	for i := range next.Models[0].Targets {
		next.Models[0].Targets[i].Weight = nil
	}
	next.Features["routing_strategies"] = true
	next.Features["manual_price_catalog"] = true
	next.Models[0].RoutingStrategy = "cost"
	next.PriceBook = []config.ManualPrice{
		{ProviderID: "pa", ModelID: "upstream-model", InputPerMillion: "2", OutputPerMillion: "8", EffectiveFrom: "2026-01-01T00:00:00Z"},
		{ProviderID: "pb", ModelID: "upstream-model", InputPerMillion: "0.1", OutputPerMillion: "0.4", EffectiveFrom: "2026-01-01T00:00:00Z"},
	}
	s.config.Store(next)
	affinityChat(t, s, testToken, "s1") // cheapest: b
	cheaper, err := cloneConfig(next)
	if err != nil {
		t.Fatal(err)
	}
	cheaper.PriceBook[0].InputPerMillion, cheaper.PriceBook[0].OutputPerMillion = "0.01", "0.01"
	s.config.Store(cheaper)
	affinityChat(t, s, testToken, "s1") // pinned: b
	affinityChat(t, s, testToken, "s2") // new session: now a
	if got := hitsOf(a, b); got[0] != 1 || got[1] != 2 {
		t.Fatalf("cost with affinity: %v", got)
	}
}

func latencyChatBody() map[string]json.RawMessage {
	return map[string]json.RawMessage{"model": json.RawMessage(`"public"`), "messages": json.RawMessage(`[{"role":"user","content":"hi"}]`)}
}

// The saturation check never rebuilds admission state from a request's
// older configuration.
func TestRoutingAffinitySaturatedIsReadOnly(t *testing.T) {
	a, b := newAffinityUpstream(t), newAffinityUpstream(t)
	s := affinityServer(t, &config.RoutingAffinityPolicy{Mode: "key"}, a, b)
	old, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	old.Features["destination_limits"] = true
	old.Models[0].Targets[0].Admission = &config.TargetAdmission{MaxConcurrency: 1}
	current, err := cloneConfig(old)
	if err != nil {
		t.Fatal(err)
	}
	current.Models[0].Targets[0].Admission = &config.TargetAdmission{MaxConcurrency: 3}
	s.config.Store(current)
	release, _, err := s.acquireDestinationLimit(context.Background(), current, current.Models[0].Targets[0], &current.Providers[0])
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	key := admissionIdentity(current.Models[0].Targets[0], &current.Providers[0])
	if s.admission.saturated(old, key) {
		t.Fatal("an older configuration's ceiling was applied")
	}
	s.admission.mu.Lock()
	policy := s.admission.policies[key]
	s.admission.mu.Unlock()
	if policy.MaxConcurrency != 3 {
		t.Fatalf("admission rebuilt from a request configuration: %+v", policy)
	}
}
