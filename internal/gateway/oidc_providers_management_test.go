package gateway

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"maps"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func oidcManagementTestConfig(t *testing.T, dsn string) (*Server, string) {
	t.Helper()
	s, cookie := adminFixture(t)
	t.Setenv("TEST_NAMED_POLICY_SECRET", "synthetic-oidc-policy-secret-value")
	t.Setenv("TEST_NAMED_POLICY_DB", dsn)
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_NAMED_POLICY_DB"
	for _, name := range []string{"console_users", "identity_management", "team_management", "granular_rbac", "oidc_provider_management"} {
		c.Features[name] = true
	}
	c.Models[0].Capabilities = []string{"chat"}
	c.Admin.OIDCProviders = []config.NamedOIDCProvider{{ID: "work", Disabled: true, OIDC: config.OIDC{Label: "Work", SessionEpoch: "v1", IssuerURL: "http://127.0.0.1:9/realms/work", ClientID: "gateway", ClientSecretEnv: "TEST_NAMED_POLICY_SECRET", RedirectURL: "http://localhost:8080/api/v1/admin/auth/oidc/work/callback", AllowedEndpointOrigins: []string{"http://127.0.0.1:9"}, AllowLoopbackHTTP: true, SubjectUsers: map[string]string{}}}}
	if err := c.Validate(); err != nil {
		t.Fatal("static management fixture", err)
	}
	base := *c
	base.Features = maps.Clone(c.Features)
	base.Admin.OIDCProviders = config.CloneNamedOIDCProviders(c.Admin.OIDCProviders)
	s.setBase(&base)
	return s, cookie
}
func TestOIDCProvidersManagementFixtureConfig(t *testing.T) {
	_, _ = oidcManagementTestConfig(t, "postgres://synthetic:synthetic@127.0.0.1:9/synthetic?sslmode=disable")
}
func oidcManagementPostgres(t *testing.T) (*Server, string, *store.Store, string) {
	t.Helper()
	db, dsn := isolatedPostgresStore(t)
	s, cookie := oidcManagementTestConfig(t, dsn)
	s.SetStore(db, 0)
	if err := db.EnsureOIDCProviderBase(t.Context(), s.base.Admin.OIDCProviders, 0, s.base.Features); err != nil {
		t.Fatal(err)
	}
	return s, cookie, db, dsn
}
func TestOIDCProvidersManagementFreshSnapshotHeldControlPostgres(t *testing.T) {
	s, cookie, _, dsn := oidcManagementPostgres(t)
	s.controlMu.Lock()
	got := adminGet(s, "/api/v1/admin/oidc-providers", cookie)
	s.controlMu.Unlock()
	if got.Code != 200 {
		t.Fatalf("fresh matching snapshot contended with control refresh: %d", got.Code)
	}
	var initial map[string]any
	if json.Unmarshal(got.Body.Bytes(), &initial) != nil || initial["version"] != float64(0) {
		t.Fatal("initial version")
	}
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err = conn.Exec(t.Context(), `UPDATE gateway_control_state SET version=version+1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	s.controlMu.Lock()
	stale := adminGet(s, "/api/v1/admin/oidc-providers", cookie)
	s.controlMu.Unlock()
	if stale.Code != 503 || strings.Contains(stale.Body.String(), `"items"`) {
		t.Fatalf("stale snapshot escaped busy refresh: %d", stale.Code)
	}
	if err = s.RefreshControl(t.Context()); err != nil {
		t.Fatal(err)
	}
	current := adminGet(s, "/api/v1/admin/oidc-providers", cookie)
	var view map[string]any
	if current.Code != 200 || json.Unmarshal(current.Body.Bytes(), &view) != nil || view["version"] != float64(1) {
		t.Fatalf("unlocked refresh did not expose current version: %d", current.Code)
	}
}
func TestOIDCProvidersManagementRevertAdoptHandlerPostgres(t *testing.T) {
	s, cookie, db, _ := oidcManagementPostgres(t)
	read := func() store.OIDCProviderCatalog {
		t.Helper()
		w := adminGet(s, "/api/v1/admin/oidc-providers", cookie)
		var c store.OIDCProviderCatalog
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &c) != nil {
			t.Fatalf("catalog status %d", w.Code)
		}
		return c
	}
	session := adminGet(s, "/api/v1/admin/session", cookie)
	var auth struct {
		CSRF string `json:"csrf_token"`
	}
	if session.Code != 200 || json.Unmarshal(session.Body.Bytes(), &auth) != nil || auth.CSRF == "" {
		t.Fatal("admin CSRF")
	}
	mutate := func(method, path string, body any, want int, requestID string) {
		t.Helper()
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
		r.Header.Set("Cookie", cookie)
		r.Header.Set("X-CSRF-Token", auth.CSRF)
		r.Header.Set("Origin", "http://example.com")
		r.Header.Set("X-Request-Id", requestID)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s status %d", method, w.Code)
		}
	}
	cat := read()
	policy := config.CloneOIDCProviderPolicy(cat.Items[0].Effective)
	policy.Label = "Changed label"
	mutate("PUT", "/api/v1/admin/oidc-providers/work", map[string]any{"version": cat.Version, "expected_base_fingerprint": cat.BaseFingerprint, "provider": policy}, 204, "oidc-policy-set")
	cat = read()
	if cat.Items[0].Override == nil || cat.Items[0].Effective.Label != policy.Label {
		t.Fatal("override not persisted")
	}
	before := cat.Version
	guard := map[string]any{"version": cat.Version, "expected_base_fingerprint": cat.BaseFingerprint}
	mutate("DELETE", "/api/v1/admin/oidc-providers/work", guard, 204, "oidc-policy-revert")
	cat = read()
	if cat.Version != before+1 || cat.Items[0].Override != nil || cat.Items[0].Effective.Label != cat.Items[0].Declared.Label {
		t.Fatal("revert did not restore actual YAML policy")
	}
	mutate("DELETE", "/api/v1/admin/oidc-providers/work", guard, 409, "oidc-policy-stale-revert")
	before = cat.Version
	mutate("POST", "/api/v1/admin/oidc-providers/adopt-base", map[string]any{"version": cat.Version, "expected_base_fingerprint": cat.BaseFingerprint}, 204, "oidc-policy-adopt")
	cat = read()
	if cat.Version != before+1 || cat.BaseMismatch {
		t.Fatal("same-base reviewed adoption")
	}
	observed, err := db.OIDCSessionClock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ request, action string }{{"oidc-policy-set", "oidc_provider.set"}, {"oidc-policy-revert", "oidc_provider.revert"}, {"oidc-policy-adopt", "oidc_provider.adopt_base"}} {
		page, err := db.ListAudit(t.Context(), store.AuditFilter{From: time.Unix(0, 0), To: observed.Add(time.Minute), RequestID: tc.request, Action: tc.action, Limit: 10})
		if err != nil || len(page.Items) != 1 || page.Items[0].RequestID != tc.request {
			t.Fatalf("committed audit %s count %d err %v", tc.action, len(page.Items), err)
		}
	}
}
