package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func featureInferenceRequest(server *Server, method, path, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.Handler().ServeHTTP(w, r)
	return w
}

func featurePlanFixture(t *testing.T) rotationFixture {
	t.Helper()
	f := organizationEntitlementFixture(t)
	f.server.base.Features["feature_plan_entitlements"] = true
	f.server.config.Store(f.server.base)
	if err := f.server.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	return f
}
func featurePlanGrant(t *testing.T, f rotationFixture, version int64, rights ...string) int64 {
	t.Helper()
	v, err := f.db.SetEntitlementPlan(context.Background(), f.server.base.EntitlementPolicy(), config.EntitlementPlan{ID: "base", Name: "Feature plan", Rights: rights}, version, false, "", "feature-plan-change")
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func featureChat(f rotationFixture, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(w, r)
	return w
}
func TestFeaturePlanActualHTTPAndFreshRevocationPostgres(t *testing.T) {
	f := featurePlanFixture(t)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"synthetic","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`))
	}))
	defer upstream.Close()
	f.server.base.Providers[0].BaseURL = upstream.URL
	f.server.config.Store(f.server.base)
	if err := f.server.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	body := `{"model":"public","messages":[{"role":"user","content":"synthetic"}]}`
	if got := featureChat(f, body); got.Code != 403 || calls.Load() != 0 {
		t.Fatal("ungranted route sent", got.Code)
	}
	version := featurePlanGrant(t, f, 0, "chat_completions")
	if got := featureChat(f, body); got.Code != 200 || calls.Load() != 1 {
		t.Fatal("allowed route", got.Code, got.Body.String())
	}
	// New requests cannot reuse a prior positive grant, including a held inherited context.
	featurePlanGrant(t, f, version, "mcp_execution")
	if got := featureChat(f, body); got.Code != 403 || calls.Load() != 1 {
		t.Fatal("revoked route reused admission", got.Code)
	}
	r := httptest.NewRequest("GET", "/v1/models", nil)
	r.Header.Set("Authorization", "Bearer "+testToken)
	w := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(w, r)
	if w.Code != 200 || strings.Contains(w.Body.String(), `"id":"public"`) {
		t.Fatal("catalog advertised denied alias", w.Code)
	}
	previous, err := cloneConfig(f.server.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	previous.Features["feature_plan_entitlements"] = false
	f.server.config.Store(previous)
	if got := featureChat(f, body); got.Code != 200 {
		t.Fatal("legacy flag-off compatibility", got.Code)
	}
	if !f.server.config.Load().Features["chat_completions"] || !f.server.config.Load().Features["plan_entitlements"] {
		t.Fatal("tenant admission mutated operator switches")
	}
}
func TestFeaturePlanConfiguredCachePolicyAndWarmHitPostgres(t *testing.T) {
	f := featurePlanFixture(t)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-test","object":"chat.completion","created":1,"model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"cached"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`))
	}))
	defer upstream.Close()
	c := f.server.base
	c.Features["semantic_cache"] = true
	c.Models[0].SemanticCache = &config.SemanticCachePolicy{Enabled: true, TTL: "30s"}
	c.Providers[0].BaseURL = upstream.URL
	f.server.config.Store(c)
	if err := f.server.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	version := featurePlanGrant(t, f, 0, "chat_completions")
	body := `{"model":"public","messages":[{"role":"user","content":"cache feature"}]}`
	if got := featureChat(f, body); got.Code != 403 || calls.Load() != 0 {
		t.Fatal("cache policy bypass", got.Code)
	}
	version = featurePlanGrant(t, f, version, "chat_completions", "semantic_cache")
	for i := 0; i < 2; i++ {
		if got := featureChat(f, body); got.Code != 200 {
			t.Fatal("entitled cache request", got.Code, got.Body.String())
		}
		if err := f.server.semanticWrites.wait(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("cache baseline not exercised", calls.Load())
	}
	featurePlanGrant(t, f, version, "chat_completions")
	if got := featureChat(f, body); got.Code != 403 || calls.Load() != 1 {
		t.Fatal("warm cache survived plan revocation", got.Code)
	}
}
func TestFeaturePlanNestedResponsesAndTokenCountPostgres(t *testing.T) {
	f := featurePlanFixture(t)
	f.server.base.Features["openai_responses"] = true
	f.server.base.Models[0].Capabilities = []string{"responses"}
	f.server.config.Store(f.server.base)
	if err := f.server.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	featurePlanGrant(t, f, 0, "openai_responses")
	for _, fields := range []string{`,"conversation":"foreign"`, `,"previous_response_id":"foreign"`, `,"tools":[{"type":"code_interpreter","container":"auto"}]`, `,"store":true`} {
		body := `{"model":"public","input":"test","store":false` + fields + `}`
		if strings.Contains(fields, `"store":true`) {
			body = `{"model":"public","input":"test","store":true}`
		}
		got := featureInferenceRequest(f.server, "POST", "/v1/responses", testToken, body)
		if got.Code != 403 {
			t.Fatal("stateful Responses bypass", fields, got.Code, got.Body.String())
		}
	}
	got := featureInferenceRequest(f.server, "POST", "/v1/responses/input_tokens", testToken, `{"model":"public","input":"test","conversation":"foreign"}`)
	if got.Code != 403 {
		t.Fatal("conversation token count bypass", got.Code)
	}
}
func TestFeaturePlanMetadataAndScopedDeniedRequestsPostgres(t *testing.T) {
	f := featurePlanFixture(t)
	reader := entitlementConsoleUser(t, f, "team_viewer", []string{"platform"})
	got := adminProviderRequest(f.server, "GET", "/api/v1/admin/config", reader.Cookie, "", "")
	var cfg struct {
		Features map[string]bool `json:"features"`
		Access   map[string]bool `json:"feature_access"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &cfg) != nil || !cfg.Features["feature_plan_entitlements"] || cfg.Access["chat_completions"] || !cfg.Access["rate_limits"] {
		t.Fatal("scoped projection incorrect", got.Code)
	}
	for _, path := range []string{"/api/v1/admin/analytics", "/api/v1/admin/logs", "/api/v1/admin/analytics/export", "/api/v1/admin/logs/export"} {
		got = adminProviderRequest(f.server, "GET", path, reader.Cookie, "", "")
		if got.Code != 403 {
			t.Fatal("unentitled scoped view", path, got.Code)
		}
	}
	catalog := adminProviderRequest(f.server, "GET", "/api/v1/admin/entitlements", f.cookie, "", "")
	if catalog.Code != 200 || !strings.Contains(catalog.Body.String(), `"scope":"operator"`) || !strings.Contains(catalog.Body.String(), `"scope":"tenant"`) {
		t.Fatal("feature applicability not published", catalog.Code)
	}
}
