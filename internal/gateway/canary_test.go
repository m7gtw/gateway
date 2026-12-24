package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/testwait"
)

type canaryUpstream struct {
	server *httptest.Server
	hits   atomic.Int64
	status atomic.Int64
	delay  atomic.Int64 // milliseconds
	mu     sync.Mutex
	bodies []string
	block  chan struct{}
}

func newCanaryUpstream(t *testing.T, answer string) *canaryUpstream {
	u := &canaryUpstream{}
	u.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		u.hits.Add(1)
		u.mu.Lock()
		u.bodies = append(u.bodies, string(raw))
		block := u.block
		u.mu.Unlock()
		if block != nil {
			holdLimit := testwait.NewDeadline(t, r, "block")
			defer holdLimit.Stop()
			select {
			case <-block:
			case <-r.Context().Done():
			case <-holdLimit.C:
			}
		}
		if d := u.delay.Load(); d > 0 {
			time.Sleep(time.Duration(d) * time.Millisecond)
		}
		if code := u.status.Load(); code != 0 {
			w.WriteHeader(int(code))
			_, _ = io.WriteString(w, `{"error":{"message":"canary failure"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"`+answer+`"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	t.Cleanup(u.server.Close)
	return u
}

// canaryServer: alias "public" over stable (a), canary (b) and shadow (c)
// targets, and n keys of distinct teams; token i is "canary-key-i".
func canaryServer(t *testing.T, policy *config.CanaryPolicy, keys int, upstreams ...*canaryUpstream) *Server {
	t.Helper()
	t.Setenv("TEST_PROVIDER_KEY", "upstream-secret")
	c := &config.Config{Version: 1, Features: map[string]bool{"chat_completions": true, "canary_routing": true, "metrics_endpoint": true}}
	for i := 0; i < keys; i++ {
		hash := sha256.Sum256([]byte(fmt.Sprintf("gw_canary_test_key_with_enough_entropy_%03d", i)))
		c.Keys = append(c.Keys, config.Key{ID: fmt.Sprintf("k%d", i), Principal: "app", Team: fmt.Sprintf("team-%d", i), Kind: "service_account", SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}})
	}
	model := config.Model{ID: "public", Capabilities: []string{"chat"}, Canary: policy}
	for i, u := range upstreams {
		id := string(rune('a' + i))
		c.Providers = append(c.Providers, config.Provider{ID: "p" + id, Protocol: "openai", BaseURL: u.server.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"})
		model.Targets = append(model.Targets, config.Target{Provider: "p" + id, Model: "upstream-model"})
	}
	c.Models = []config.Model{model}
	gatewaytest.PriceModels(c)
	if err := c.ValidateCanary(); err != nil {
		t.Fatal(err)
	}
	s := New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(s.CloseIdleConnections)
	return s
}

func canaryChat(t *testing.T, s *Server, key int, session string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
	r.Header.Set("Authorization", fmt.Sprintf("Bearer gw_canary_test_key_with_enough_entropy_%03d", key))
	r.Header.Set("Content-Type", "application/json")
	if session != "" {
		r.Header.Set("X-Gateway-Session-Id", session)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func sideOf(w *httptest.ResponseRecorder) string {
	switch w.Header().Get("X-Gateway-Provider") {
	case "pa":
		return "stable"
	case "pb":
		return "canary"
	case "pc":
		return "shadow"
	}
	return "?" + w.Header().Get("X-Gateway-Provider")
}

// A key keeps its side for as long as the percent holds; the split is close
// to the percent across keys; the stable side never reaches the canary or
// the shadow, and the shadow never serves a caller.
func TestCanarySplitIsStickyPerKey(t *testing.T) {
	a, b, c := newCanaryUpstream(t, "stable"), newCanaryUpstream(t, "canary"), newCanaryUpstream(t, "shadow")
	s := canaryServer(t, &config.CanaryPolicy{Target: 1, Percent: 30, Shadow: &config.CanaryShadow{Target: 2}}, 200, a, b, c)
	canarySide := 0
	for key := 0; key < 200; key++ {
		first := canaryChat(t, s, key, "")
		if first.Code != 200 {
			t.Fatalf("key %d: %d %s", key, first.Code, first.Body.String())
		}
		side := sideOf(first)
		if side != "stable" && side != "canary" {
			t.Fatalf("key %d answered by %s", key, side)
		}
		if side == "canary" {
			canarySide++
		}
		for i := 0; i < 2; i++ {
			if again := sideOf(canaryChat(t, s, key, "")); again != side {
				t.Fatalf("key %d moved from %s to %s", key, side, again)
			}
		}
	}
	// 30% of 200 keys, with generous room for the digest's spread.
	if canarySide < 35 || canarySide > 85 {
		t.Fatalf("canary side took %d of 200 keys", canarySide)
	}
	if c.hits.Load() != 0 {
		t.Fatal("the shadow target served traffic without canary_shadow")
	}
	status := s.canaryStatuses(s.config.Load())
	if len(status) != 1 || status[0].CanaryRequests != uint64(canarySide*3) || status[0].StableRequests != uint64((200-canarySide)*3) || status[0].EffectivePercent != 30 {
		t.Fatalf("status %+v", status)
	}
}

// Sticky session: the session header decides, the key does not; percent 0
// and 100 are exact; the canary side falls back to stable on a failure.
func TestCanaryStickySessionPercentEdgesAndFallback(t *testing.T) {
	a, b := newCanaryUpstream(t, "stable"), newCanaryUpstream(t, "canary")
	s := canaryServer(t, &config.CanaryPolicy{Target: 1, Percent: 50, Sticky: "session"}, 2, a, b)
	sides := map[string]string{}
	for i := 0; i < 40; i++ {
		session := fmt.Sprintf("s-%d", i)
		sides[session] = sideOf(canaryChat(t, s, 0, session))
		if other := sideOf(canaryChat(t, s, 0, session)); other != sides[session] {
			t.Fatalf("session %s moved", session)
		}
	}
	seen := map[string]bool{}
	for _, side := range sides {
		seen[side] = true
	}
	if !seen["stable"] || !seen["canary"] {
		t.Fatalf("sessions did not split: %v", sides)
	}
	set := func(percent int) {
		next, err := cloneConfig(s.config.Load())
		if err != nil {
			t.Fatal(err)
		}
		next.Models[0].Canary.Percent = percent
		s.config.Store(next)
	}
	set(0)
	for i := 0; i < 10; i++ {
		if side := sideOf(canaryChat(t, s, 0, fmt.Sprint("z", i))); side != "stable" {
			t.Fatal("percent 0 reached the canary")
		}
	}
	set(100)
	b.status.Store(503)
	before := b.hits.Load()
	got := canaryChat(t, s, 1, "")
	if got.Code != 200 || sideOf(got) != "stable" || b.hits.Load() != before+1 {
		t.Fatalf("canary side should try the canary, then fall back: %d %s", got.Code, sideOf(got))
	}
}

// With the flag off a policy is a kill switch: only stable targets serve,
// and no shadow copy is sent.
func TestCanaryFlagOffRoutesToStableOnly(t *testing.T) {
	a, b, c := newCanaryUpstream(t, "stable"), newCanaryUpstream(t, "canary"), newCanaryUpstream(t, "shadow")
	s := canaryServer(t, &config.CanaryPolicy{Target: 1, Percent: 100, Shadow: &config.CanaryShadow{Target: 2}}, 1, a, b, c)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["canary_routing"] = false })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["canary_shadow"] = true })
	for i := 0; i < 5; i++ {
		if got := canaryChat(t, s, 0, ""); got.Code != 200 || sideOf(got) != "stable" {
			t.Fatalf("flag off: %d %s", got.Code, sideOf(got))
		}
	}
	time.Sleep(50 * time.Millisecond)
	if b.hits.Load() != 0 || c.hits.Load() != 0 {
		t.Fatalf("flag off reached canary %d shadow %d", b.hits.Load(), c.hits.Load())
	}
}

// The shadow copy goes out in the background with the same body, is not
// waited for, never answers the caller, and is bounded per alias.
func TestCanaryShadowCopyIsDiscardedAndBounded(t *testing.T) {
	a, b, c := newCanaryUpstream(t, "stable"), newCanaryUpstream(t, "canary"), newCanaryUpstream(t, "shadow")
	s := canaryServer(t, &config.CanaryPolicy{Target: 1, Percent: 0, Shadow: &config.CanaryShadow{Target: 2, MaxConcurrency: 1}}, 1, a, b, c)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["canary_shadow"] = true })
	block := make(chan struct{})
	c.mu.Lock()
	c.block = block
	c.mu.Unlock()
	started := time.Now()
	for i := 0; i < 3; i++ {
		got := canaryChat(t, s, 0, "")
		if got.Code != 200 || sideOf(got) != "stable" || !strings.Contains(got.Body.String(), `"stable"`) {
			t.Fatalf("caller answer changed: %d %s %s", got.Code, sideOf(got), got.Body.String())
		}
	}
	// The caller never waited for the blocked shadow.
	if time.Since(started) > 2*time.Second {
		t.Fatal("caller waited for the shadow")
	}
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out: %s %+v", what, *s.canaryStatuses(s.config.Load())[0].Shadow)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitFor("one shadow in flight", func() bool { return c.hits.Load() == 1 })
	st := s.canaryStatuses(s.config.Load())[0].Shadow
	if st.Sent != 1 || st.Dropped != 2 || st.InFlight != 1 {
		t.Fatalf("bound not applied: %+v", st)
	}
	close(block)
	waitFor("shadow completed", func() bool { return s.canaryStatuses(s.config.Load())[0].Shadow.Completed == 1 })
	c.mu.Lock()
	if len(c.bodies) != 1 {
		count := len(c.bodies)
		c.mu.Unlock()
		t.Fatalf("recorded %d shadow requests, want one", count)
	}
	body := c.bodies[0]
	c.mu.Unlock()
	if !strings.Contains(body, `"hi"`) {
		t.Fatalf("shadow body %s", body)
	}
	if b.hits.Load() != 0 {
		t.Fatal("percent 0 reached the canary")
	}
	// The stable side never counted the shadow's answer.
	if got := s.canaryStatuses(s.config.Load())[0]; got.StableRequests != 3 || got.CanaryRequests != 0 {
		t.Fatalf("outcomes %+v", got)
	}
	// /metrics carries the shadow series without labels for alias or key.
	m := call(s, "GET", "/metrics", "", "")
	if !strings.Contains(m.Body.String(), `gateway_canary_shadow_total{result="dropped"} 2`) {
		t.Fatalf("metrics %s", m.Body.String())
	}
}

// A shadow copy reads and writes no cache, keeps no affinity pin, counts
// for no RPM and is tagged shadow; stateful calls are never copied.
func TestCanaryShadowExemptions(t *testing.T) {
	route := shadowRoute{alias: "public"}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	r = r.WithContext(context.WithValue(r.Context(), shadowRouteKey{}, route))
	if !shadowCall(r) || shadowCall(httptest.NewRequest("POST", "/", nil)) {
		t.Fatal("shadow marker")
	}
	a, b, c := newCanaryUpstream(t, "stable"), newCanaryUpstream(t, "canary"), newCanaryUpstream(t, "shadow")
	s := canaryServer(t, &config.CanaryPolicy{Target: 1, Percent: 0, Shadow: &config.CanaryShadow{Target: 2}}, 1, a, b, c)
	cfg := s.config.Load()
	cfg.Features["canary_shadow"], cfg.Features["routing_affinity"] = true, true
	if session, _ := s.prepareExactCache(r, &cfg.Models[0], "chat", []byte(`{}`)); session != nil {
		t.Fatal("exact cache for a shadow copy")
	}
	if s.prepareSemanticCache(r, &cfg.Keys[0], "public", &cfg.Models[0], nil, nil, false, "") != nil {
		t.Fatal("semantic cache for a shadow copy")
	}
	cfg.Models[0].Affinity = &config.RoutingAffinityPolicy{Mode: "key"}
	if s.affinityFor(r, &cfg.Keys[0], cfg, &cfg.Models[0], "chat", true) != nil {
		t.Fatal("affinity for a shadow copy")
	}
	u := &usageState{tags: map[string]string{"shadow": "false", "app": "x"}}
	markShadowUsage(r, u, cfg)
	if u.tags["shadow"] != "true" || u.tags["app"] != "x" {
		t.Fatalf("tags %v", u.tags)
	}
	// A continued (stateful) call is never copied, and keeps every target
	// but the shadow even with the flag off (its provider holds the state).
	q := s.canaryFor(httptest.NewRequest("POST", "/v1/responses", nil), &cfg.Keys[0], cfg, &cfg.Models[0], true)
	q.dispatchShadow(httptest.NewRequest("POST", "/v1/responses", nil), &cfg.Keys[0], "responses", false, &cfg.Models[0], []byte(`{"model":"public"}`))
	q.dispatchShadow(httptest.NewRequest("POST", "/v1/images/generations", nil), &cfg.Keys[0], "images", true, &cfg.Models[0], []byte(`{"model":"public"}`))
	if st := s.canaryStatuses(cfg)[0].Shadow; st.Sent != 0 || st.NotEligible != 2 {
		t.Fatalf("ineligible copies %+v", st)
	}
	if q.side != canarySidePinned {
		t.Fatalf("stateful side %s", q.side)
	}
	cfg.Features["canary_routing"] = false
	if q := s.canaryFor(httptest.NewRequest("POST", "/v1/responses", nil), &cfg.Keys[0], cfg, &cfg.Models[0], true); q.side != canarySidePinned || len(q.narrow(&cfg.Models[0]).Targets) != 2 {
		t.Fatalf("continuation with the flag off: %s", q.side)
	}
	cfg.Features["canary_routing"] = true
	// Responses are copied only with store:false.
	q.side = canarySideStable
	q.dispatchShadow(httptest.NewRequest("POST", "/v1/responses", nil), &cfg.Keys[0], "responses", true, &cfg.Models[0], []byte(`{"model":"public","input":"x"}`))
	if st := s.canaryStatuses(cfg)[0].Shadow; st.Sent != 0 || st.NotEligible != 3 {
		t.Fatalf("stored responses copied %+v", st)
	}
}

// The canary target's error rate passes its threshold: the percent drops to
// 0 on the replica at once (no store: the rollback stays local), and the
// canary is not tried again until the policy changes.
func TestCanaryAutoRollbackOnErrorRate(t *testing.T) {
	a, b := newCanaryUpstream(t, "stable"), newCanaryUpstream(t, "canary")
	s := canaryServer(t, &config.CanaryPolicy{Target: 1, Percent: 100, Sticky: "request", AutoRollback: &config.CanaryAutoRollback{MinRequests: 5, MaxErrorRate: 0.5}}, 1, a, b)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["canary_auto_rollback"] = true })
	b.status.Store(500)
	for i := 0; i < 10; i++ {
		if got := canaryChat(t, s, 0, ""); got.Code != 200 || sideOf(got) != "stable" {
			t.Fatalf("request %d: %d %s", i, got.Code, sideOf(got))
		}
	}
	if b.hits.Load() != 5 {
		t.Fatalf("canary tried %d times; it should stop after 5 failures", b.hits.Load())
	}
	st := s.canaryStatuses(s.config.Load())[0]
	if !st.RolledBack || st.RollbackReason != "error_rate" || st.EffectivePercent != 0 || st.RollbackStored != "local" {
		t.Fatalf("status %+v", st)
	}
	// A latency threshold rolls back too.
	b.status.Store(0)
	b.delay.Store(60)
	next, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	next.Models[0].Canary.AutoRollback = &config.CanaryAutoRollback{MinRequests: 5, MaxLatency: "20ms"}
	s.config.Store(next)
	for i := 0; i < 8; i++ {
		canaryChat(t, s, 0, "")
	}
	if b.hits.Load() != 10 {
		t.Fatalf("latency rollback after %d canary answers", b.hits.Load()-5)
	}
	if st := s.canaryStatuses(s.config.Load())[0]; st.RollbackReason != "latency" {
		t.Fatalf("status %+v", st)
	}
	// Without the flag the thresholds are only advice.
	off, _ := cloneConfig(s.config.Load())
	off.Features["canary_auto_rollback"] = false
	off.Models[0].Canary.AutoRollback.MaxLatency = "21ms"
	s.config.Store(off)
	for i := 0; i < 8; i++ {
		canaryChat(t, s, 0, "")
	}
	if b.hits.Load() != 18 {
		t.Fatalf("flag off still rolled back: %d", b.hits.Load())
	}
}

func TestCanaryValidation(t *testing.T) {
	base := func() config.Config {
		return config.Config{Models: []config.Model{{ID: "m", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "x"}, {Provider: "b", Model: "x"}, {Provider: "c", Model: "x"}}, Canary: &config.CanaryPolicy{Target: 1, Percent: 10, Shadow: &config.CanaryShadow{Target: 2}}}}}
	}
	ok := base()
	if err := ok.ValidateCanary(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*config.Config){
		"target":  func(c *config.Config) { c.Models[0].Canary.Target = 3 },
		"percent": func(c *config.Config) { c.Models[0].Canary.Percent = 101 },
		"sticky":  func(c *config.Config) { c.Models[0].Canary.Sticky = "team" },
		"header":  func(c *config.Config) { c.Models[0].Canary.Header = "X-Session" },
		"credential": func(c *config.Config) {
			c.Models[0].Canary.Sticky, c.Models[0].Canary.Header = "session", "Authorization"
		},
		"same shadow": func(c *config.Config) { c.Models[0].Canary.Shadow.Target = 1 },
		"no stable": func(c *config.Config) {
			c.Models[0].Targets = c.Models[0].Targets[1:]
			c.Models[0].Canary.Target, c.Models[0].Canary.Shadow.Target = 0, 1
		},
		"concurrency": func(c *config.Config) { c.Models[0].Canary.Shadow.MaxConcurrency = 65 },
		"error rate": func(c *config.Config) {
			c.Models[0].Canary.AutoRollback = &config.CanaryAutoRollback{MaxErrorRate: 1.5}
		},
		"latency": func(c *config.Config) {
			c.Models[0].Canary.AutoRollback = &config.CanaryAutoRollback{MaxLatency: "11m"}
		},
		"window":       func(c *config.Config) { c.Models[0].Canary.AutoRollback = &config.CanaryAutoRollback{Window: "30s"} },
		"min requests": func(c *config.Config) { c.Models[0].Canary.AutoRollback = &config.CanaryAutoRollback{MinRequests: 4} },
		"wildcard":     func(c *config.Config) { c.Models[0].ID = "openai/*" },
		"same identity": func(c *config.Config) {
			c.Models[0].Targets[1] = config.Target{Provider: "a", Model: "x", RequestOverrides: map[string]any{"temperature": 0}}
		},
	} {
		c := base()
		mutate(&c)
		if c.ValidateCanary() == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}
