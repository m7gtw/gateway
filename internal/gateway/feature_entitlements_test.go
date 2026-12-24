package gateway

import (
	"context"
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
