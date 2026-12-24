package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// The test walks the gateway's own path and reports what served it.
func TestModelConnectionTestPostgres(t *testing.T) {
	var failing atomic.Bool
	var calls atomic.Int32
	var brokenCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if failing.Load() {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":{"message":"Incorrect API key provided: sk-real-secret","type":"invalid_request_error"}}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/embeddings") {
			_, _ = w.Write([]byte(`{"object":"list","model":"embed-upstream","data":[{"index":0,"embedding":[0.1,0.2]}],"usage":{"prompt_tokens":1,"total_tokens":1}}`))
			return
		}
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Model == "broken-upstream" {
			brokenCalls.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			received := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]string{"message": "Target unavailable for " + received},
			})
			return
		}
		_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","created":1,"model":"` + body.Model + `-2026","choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":1}}`))
	}))
	t.Cleanup(upstream.Close)
	s, _, admin := ownershipFixture(t, upstream.URL+"/v1")
	csrf := strings.Split(admin, ".")[1]
	c := s.config.Load()
	c.Models = append(c.Models,
		config.Model{ID: "legacy", AliasOf: "public"},
		config.Model{ID: "multi", Targets: []config.Target{{Provider: "a", Model: "broken-upstream"}, {Provider: "a", Model: "healthy-upstream"}}},
		config.Model{ID: "multi-alias", AliasOf: "multi"},
		config.Model{ID: "embed", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "a", Model: "embed-upstream"}}},
		config.Model{ID: "painter", Capabilities: []string{"image_generation"}, Targets: []config.Target{{Provider: "a", Model: "img"}}},
		config.Model{ID: "off", Disabled: true, Targets: []config.Target{{Provider: "a", Model: "x"}}},
		config.Model{ID: "tiny", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "tiny-upstream"}}},
		// The short test prompt scores "simple", routed to tiny, not the default.
		config.Model{ID: "smart", Capabilities: []string{"chat"}, AutoRoute: &config.AutoRoute{Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "tiny", "medium": "public", "complex": "public", "reasoning": "public"}}})
	addTestTextPrices(c, "a", "broken-upstream", "healthy-upstream", "embed-upstream", "tiny-upstream")
	addTestMediaPrices(c, "a", "per_image", "img")
	c.Features["auto_routing"] = true
	test := func(cookie, token, id string) (*httptest.ResponseRecorder, modelTestResult) {
		model, query, hasQuery := strings.Cut(id, "?")
		path := "/api/v1/admin/models/" + model + "/test"
		if hasQuery {
			path += "?" + query
		}
		w := adminProviderRequest(s, "POST", path, cookie, token, ``)
		var out modelTestResult
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w, out
	}
	w, got := test(admin, csrf, "public")
	if w.Code != 200 || !got.OK || got.Status != 200 || got.Provider != "a" || got.Upstream != "upstream-model-2026" || got.InputTokens != 12 || got.Capability != "chat" || got.RequestID == "" {
		t.Fatalf("chat test %d %s", w.Code, w.Body.String())
	}
	// Test the name clients send, using its canonical model's capabilities.
	c.Features["model_aliases"] = true
	if w, got = test(admin, csrf, "legacy"); w.Code != 200 || !got.OK || got.Model != "legacy" || got.Upstream != "upstream-model-2026" {
		t.Fatalf("alias test %d %s", w.Code, w.Body.String())
	}
	// The test never answers from the gateway cache.
	c.Features["semantic_cache"] = true
	c.Models[0].SemanticCache = &config.SemanticCachePolicy{Enabled: true, TTL: "1h"}
	before := calls.Load()
	test(admin, csrf, "public")
	test(admin, csrf, "public")
	if calls.Load() != before+2 {
		t.Fatal("a connection test was served from the cache", calls.Load()-before)
	}
	// An auto-routed alias may reach the aliases it routes to.
	if w, got = test(admin, csrf, "smart"); !got.OK || got.Upstream != "tiny-upstream-2026" {
		t.Fatalf("auto-routed test %d %s", w.Code, w.Body.String())
	}
	if w, got = test(admin, csrf, "embed"); !got.OK || got.Capability != "embeddings" || got.Upstream != "embed-upstream" {
		t.Fatalf("embedding test %d %s", w.Code, w.Body.String())
	}
	// The alias-level check can succeed via fallback. Each indexed probe
	// makes one wire call, reporting the declared target even on failure.
	if w, got = test(admin, csrf, "multi"); w.Code != 200 || !got.OK || got.Upstream != "healthy-upstream-2026" || brokenCalls.Load() != 1 {
		t.Fatalf("normal routing did not fall back: %d %s", w.Code, w.Body.String())
	}
	want := []modelTestAttempt{
		{Number: 1, Provider: "a", Upstream: "broken-upstream", Status: 503, Failed: true},
		{Number: 2, Provider: "a", Upstream: "healthy-upstream", Status: 200},
	}
	if !slices.Equal(got.Attempts, want) || got.AttemptsTruncated || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("normal routing attempt path: %d %s", w.Code, w.Body.String())
	}
	before = calls.Load()
	w, got = test(admin, csrf, "multi-alias?target_index=0")
	if w.Code != 200 || got.OK || got.Status != 503 || got.Provider != "a" || got.Upstream != "broken-upstream" || got.TargetIndex == nil || *got.TargetIndex != 0 || got.Error != "Target unavailable for [redacted]" || calls.Load() != before+1 || brokenCalls.Load() != 2 {
		t.Fatalf("indexed primary probe: %d %s", w.Code, w.Body.String())
	}
	if !slices.Equal(got.Attempts, want[:1]) {
		t.Fatalf("indexed probe attempt path: %d %s", w.Code, w.Body.String())
	}
	w, got = test(admin, csrf, "multi?target_index=1")
	if w.Code != 200 || !got.OK || got.Status != 200 || got.Upstream != "healthy-upstream" || got.TargetIndex == nil || *got.TargetIndex != 1 || calls.Load() != before+2 || brokenCalls.Load() != 2 {
		t.Fatalf("indexed fallback probe: %d %s", w.Code, w.Body.String())
	}
	if w, got = test(admin, csrf, "embed?target_index=0"); w.Code != 200 || !got.OK || got.Capability != "embeddings" || got.TargetIndex == nil || calls.Load() != before+3 {
		t.Fatalf("indexed embedding probe: %d %s", w.Code, w.Body.String())
	}
	before = calls.Load()
	for _, tc := range []struct {
		query string
		code  int
	}{
		{"target_index=-1", 400}, {"target_index=", 400}, {"target_index=0&target_index=1", 400},
		{"target_index=0.5", 400}, {"target_index=2", 422},
	} {
		if w, _ := test(admin, csrf, "multi?"+tc.query); w.Code != tc.code || !strings.Contains(w.Body.String(), "invalid_target_index") {
			t.Fatalf("%s: %d %s", tc.query, w.Code, w.Body.String())
		}
	}
	c.Features["model_test"] = false
	if w, _ := test(admin, csrf, "multi?target_index=0"); w.Code != 404 || !strings.Contains(w.Body.String(), "feature_disabled") {
		t.Fatalf("indexed test with flag off: %d %s", w.Code, w.Body.String())
	}
	c.Features["model_test"] = true
	if calls.Load() != before {
		t.Fatal("a refused indexed test reached the provider")
	}
	// A failing provider is reported, without its raw body or the key it echoed.
	failing.Store(true)
	w, got = test(admin, csrf, "public")
	if w.Code != 200 || got.OK || got.Status < 400 || got.ErrorCode == "" || strings.Contains(w.Body.String(), "sk-real-secret") {
		t.Fatalf("failing test %d %s", w.Code, w.Body.String())
	}
	failing.Store(false)
	before = calls.Load()
	if w, _ := test(admin, csrf, "painter"); w.Code != 422 || !strings.Contains(w.Body.String(), "not_testable") {
		t.Fatal("image model tested", w.Code, w.Body.String())
	}
	if w, _ := test(admin, csrf, "off"); w.Code != 409 {
		t.Fatal("disabled model tested", w.Code)
	}
	if w, _ := test(admin, csrf, "nope"); w.Code != 404 {
		t.Fatal("unknown model", w.Code)
	}
	if calls.Load() != before {
		t.Fatal("a refused test reached the provider")
	}
	// It spends tokens: read-only roles cannot run it.
	_, viewer := namedConsoleUser(t, s, admin, csrf, "viewer")
	for _, id := range []string{"public", "multi?target_index=1"} {
		if w, _ := test(viewer, strings.Split(viewer, ".")[2], id); w.Code != 403 {
			t.Fatal("viewer ran a model test", w.Code)
		}
	}
}

func TestModelTestAttemptBounds(t *testing.T) {
	request := "mt" + strings.Repeat("1", 30)
	caller := &config.Key{ID: "console-model-test"}
	trace := &modelTestAttempts{caller: caller, request: request}
	ctx := context.WithValue(context.Background(), modelTestAttemptsKey{}, trace)
	ctx = context.WithValue(ctx, internalCallerKey{}, caller)
	for range 65 {
		noteModelTestAttempt(ctx, request, "a", "broken", 503, true)
	}
	noteModelTestAttempt(ctx, request, "b", "answered", 200, false)
	other := context.WithValue(ctx, internalCallerKey{}, &config.Key{ID: "helper"})
	noteModelTestAttempt(other, request, "c", "helper", 200, false)
	noteModelTestAttempt(ctx, "mt"+strings.Repeat("2", 30), "c", "shadow", 200, false)
	last := modelTestAttempt{Number: 66, Provider: "b", Upstream: "answered", Status: 200}
	if len(trace.attempts) != 64 || trace.count != 66 || trace.attempts[62].Number != 63 || trace.attempts[63] != last {
		t.Fatalf("attempt path does not preserve the first 63 and final attempt: %+v", trace)
	}
}

func TestRedactCredentialsInProviderErrors(t *testing.T) {
	for _, raw := range []string{
		"Incorrect API key provided: sk-proj-********************************************a1B2.",
		"API key not valid. Please pass a valid API key. key=AIzaSyDUMMYdummy1234567890",
		"Invalid API Key gsk_abcdef1234567890",
		"Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig",
	} {
		got := redactCredentials(raw)
		if !strings.Contains(got, "[redacted]") || strings.Contains(got, "a1B2") || strings.Contains(got, "AIzaSy") || strings.Contains(got, "gsk_abc") || strings.Contains(got, "eyJhbG") {
			t.Fatalf("%q -> %q", raw, got)
		}
	}
	if got := redactCredentials("The model gpt-4o-mini does not exist"); got != "The model gpt-4o-mini does not exist" {
		t.Fatal("plain text changed", got)
	}
}
