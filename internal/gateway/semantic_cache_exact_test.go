package gateway

import (
	"bytes"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func exactChatFixture(t *testing.T, on bool) *semanticFixture {
	t.Helper()
	f := semanticCacheFixture(t, config.SemanticCachePolicy{Enabled: true, TTL: "1h"})
	c := f.s.config.Load()
	c.Features["exact_chat_cache"] = on
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return f
}

func cacheState(t *testing.T, f *semanticFixture, token, body string, header ...string) string {
	t.Helper()
	w := callWith(f.s, token, body, header...)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return w.Header().Get("X-Gateway-Cache")
}

func callWith(s *Server, token, body string, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// The whole normalized request is the key: nested key order and spacing
// do not matter, a field of the last message besides its text does.
func TestExactChatCacheNormalizedFullRequestKey(t *testing.T) {
	tools := func(order string) string {
		if order == "a" {
			return `{"model":"public","tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object","properties":{}}}}],"messages":[{"role":"user","content":"hello"}]}`
		}
		return `{ "messages" : [ {"content":"hello", "role":"user"} ], "tools":[{"function":{"parameters":{"properties":{},"type":"object"},"name":"f"},"type":"function"}], "model":"public" }`
	}
	f := exactChatFixture(t, true)
	if got := cacheState(t, f, testToken, tools("a")); got != "miss" {
		t.Fatalf("first: %s", got)
	}
	if got := cacheState(t, f, testToken, tools("b")); got != "hit" {
		t.Fatalf("reordered request did not hit: %s", got)
	}
	named := `{"model":"public","messages":[{"role":"user","content":"hello","name":"alice"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object","properties":{}}}}]}`
	if got := cacheState(t, f, testToken, named); got != "miss" {
		t.Fatalf("a different last-message name hit: %s", got)
	}
	// Before the flag, nested order made a different key and the name was
	// not part of it.
	legacy := exactChatFixture(t, false)
	cacheState(t, legacy, testToken, tools("a"))
	if got := cacheState(t, legacy, testToken, tools("b")); got != "miss" {
		t.Fatalf("legacy reordered: %s", got)
	}
	if got := cacheState(t, legacy, testToken, strings.Replace(tools("a"), `"content":"hello"`, `"content":"hello","name":"alice"`, 1)); got != "hit" {
		t.Fatalf("legacy name: %s", got)
	}
}

func TestExactChatCacheTenantScope(t *testing.T) {
	policy := &config.SemanticCachePolicy{Enabled: true, TTL: "1h", Scope: "team"}
	c := &config.Config{Features: map[string]bool{}}
	u := &usageState{keyID: "k1", organization: "acme"}
	k := &config.Key{ID: "k1", Team: "blue"}
	if got := strings.Join(exactCacheScope(c, u, k, policy), "|"); got != "org:acme|team:blue" {
		t.Fatal(got)
	}
	policy.Scope = ""
	if got := strings.Join(exactCacheScope(c, u, k, policy), "|"); got != "org:acme|team:blue|key:k1" {
		t.Fatal(got)
	}
	u.projectID = "p1"
	if got := strings.Join(exactCacheScope(c, u, k, policy), "|"); got != "org:acme|team:blue|project:p1|key:k1" {
		t.Fatal(got)
	}
	u.projectID = ""
	// share needs the cross-tenant flag; without it the tenant prefix stays.
	policy.Share = "all"
	if got := strings.Join(exactCacheScope(c, u, k, policy), "|"); got != "org:acme|team:blue|key:k1" {
		t.Fatal(got)
	}
	c.Features["chat_cache_cross_tenant"] = true
	if got := strings.Join(exactCacheScope(c, u, k, policy), "|"); got != "share:all" {
		t.Fatal(got)
	}
	policy.Share = "organization"
	if got := strings.Join(exactCacheScope(c, u, k, policy), "|"); got != "org:acme" {
		t.Fatal(got)
	}

	// End to end: exercise two teams and the organization boundary.
	f := exactChatFixture(t, true)
	cfg := f.s.config.Load()
	model, ok := cfg.ResolveModel("public")
	if len(cfg.Keys) != 2 || !ok || model.SemanticCache == nil {
		t.Fatal("cache fixture needs two keys and a cached public alias")
	}
	cfg.Keys[0].Team, cfg.Keys[1].Team = "blue", "red"
	model.SemanticCache.Scope = "team"
	body := chatBody(user("shared question"))
	cacheState(t, f, testToken, body)
	if got := cacheState(t, f, semOtherToken, body); got != "miss" {
		t.Fatalf("another team hit: %s", got)
	}
	model.SemanticCache.Share = "organization"
	if got := cacheState(t, f, semOtherToken, chatBody(user("org question"))); got != "miss" {
		t.Fatal(got)
	}
	if got := cacheState(t, f, testToken, chatBody(user("org question"))); got != "miss" {
		t.Fatalf("share without the flag shared: %s", got)
	}
	cfg.Features["chat_cache_cross_tenant"] = true
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cacheState(t, f, testToken, chatBody(user("org question 2")))
	// Neither key has an organization here: an empty organization is not
	// one tenant, so share organization stays within the team.
	if got := cacheState(t, f, semOtherToken, chatBody(user("org question 2"))); got != "miss" {
		t.Fatalf("share organization without an organization: %s", got)
	}
	cfg.Keys[0].OrganizationID, cfg.Keys[1].OrganizationID = "acme", "beta"
	orgBody := chatBody(user("tenant question"))
	cacheState(t, f, testToken, orgBody)
	if got := cacheState(t, f, semOtherToken, orgBody); got != "miss" {
		t.Fatalf("organization sharing crossed tenants: %s", got)
	}
	cfg.Keys[1].OrganizationID = "acme"
	if got := cacheState(t, f, semOtherToken, orgBody); got != "hit" {
		t.Fatalf("organization sharing did not reach another team: %s", got)
	}
	model.SemanticCache.Share = "all"
	cacheState(t, f, testToken, chatBody(user("all question")))
	if got := cacheState(t, f, semOtherToken, chatBody(user("all question"))); got != "hit" {
		t.Fatalf("share all with the flag: %s", got)
	}
}

// A client may shorten the stored lifetime, never lengthen it.
func TestExactChatCacheRequestTTLCappedByAlias(t *testing.T) {
	f := exactChatFixture(t, true)
	mem := f.s.semanticMem.(*semanticMemory)
	expiry := func() time.Duration {
		mem.mu.Lock()
		defer mem.mu.Unlock()
		if mem.lru.Len() == 0 {
			t.Fatal("request did not populate the cache")
		}
		e := mem.lru.Front().Value.(*semanticMemoryRecord)
		return time.Until(e.expires)
	}
	cacheState(t, f, testToken, chatBody(user("short")), "X-Gateway-Cache-TTL", "30")
	if d := expiry(); d > 31*time.Second || d < 25*time.Second {
		t.Fatalf("header ttl: %s", d)
	}
	cacheState(t, f, testToken, `{"model":"public","cache":{"ttl":"2m"},"messages":[{"role":"user","content":"body"}]}`)
	if d := expiry(); d > 121*time.Second || d < 115*time.Second {
		t.Fatalf("body ttl: %s", d)
	}
	cacheState(t, f, testToken, chatBody(user("long")), "X-Gateway-Cache-TTL", "48h")
	if d := expiry(); d > time.Hour || d < 59*time.Minute {
		t.Fatalf("capped ttl: %s", d)
	}
	cacheState(t, f, testToken, chatBody(user("junk")), "X-Gateway-Cache-TTL", "soon")
	if d := expiry(); d < 59*time.Minute {
		t.Fatalf("unreadable ttl: %s", d)
	}
	// Without the flag the client's ttl is ignored.
	legacy := exactChatFixture(t, false)
	cacheState(t, legacy, testToken, chatBody(user("short")), "X-Gateway-Cache-TTL", "30")
	lm := legacy.s.semanticMem.(*semanticMemory)
	lm.mu.Lock()
	defer lm.mu.Unlock()
	if lm.lru.Len() == 0 {
		t.Fatal("request did not populate the legacy cache")
	}
	d := time.Until(lm.lru.Front().Value.(*semanticMemoryRecord).expires)
	if d < 59*time.Minute {
		t.Fatalf("legacy honored the client ttl: %s", d)
	}
}

// A hit is logged and valued as a known zero; a stream replays from it.
func TestExactChatCacheHitZeroCostAndLog(t *testing.T) {
	v := evaluateUsage(store.UsageEvent{Status: 200}, nil, cacheHitZeroCost)
	if v.State != "known" || v.Reason != "cache_hit" || v.AmountUSD == nil || *v.AmountUSD != "0" {
		t.Fatalf("%+v", v)
	}
	legacy := exactChatFixture(t, false)
	cacheState(t, legacy, testToken, chatBody(user("legacy")))
	editLiveConfig(legacy.s, func(c *config.Config) {
		c.Features["usage_analytics"], c.Features["usage_valuation"] = true, true
	})
	capture := &valuationCapture{}
	legacy.s.SetUsageRepository(capture)
	if got := cacheState(t, legacy, testToken, chatBody(user("legacy"))); got != "hit" {
		t.Fatalf("legacy cache: %s", got)
	}
	if _, value := capture.last(t); value.State != "known" || value.Reason != "cache_hit" || value.AmountUSD == nil || *value.AmountUSD != "0" {
		t.Fatalf("legacy cache valuation: %+v", value)
	}
	f := exactChatFixture(t, true)
	var logs bytes.Buffer
	f.s.log = slog.New(slog.NewJSONHandler(&logs, nil))
	cacheState(t, f, testToken, chatBody(user("logged")))
	if got := cacheState(t, f, testToken, chatBody(user("logged"))); got != "hit" {
		t.Fatal(got)
	}
	if !strings.Contains(logs.String(), `"msg":"chat_cache_hit"`) || !strings.Contains(logs.String(), `"kind":"exact"`) || strings.Contains(logs.String(), "logged\"") {
		t.Fatalf("log: %s", logs.String())
	}
	w := callWith(f.s, testToken, `{"model":"public","stream":true,"messages":[{"role":"user","content":"logged"}]}`)
	if w.Header().Get("X-Gateway-Cache") != "hit" || !strings.HasSuffix(w.Body.String(), "data: [DONE]\n\n") {
		t.Fatalf("stream replay: %v %s", w.Header(), w.Body)
	}
	if f.chats.Load() != 1 {
		t.Fatalf("provider called %d times", f.chats.Load())
	}
}
