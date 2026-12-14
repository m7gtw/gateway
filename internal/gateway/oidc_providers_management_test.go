package gateway

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"maps"
	"net/http/httptest"
	"slices"
	"strconv"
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

// A named provider's scopes are part of its access policy: the API sets
// them, the catalog shows them in force with their limits, a policy without
// the member (a client written before it) keeps openid alone, a list that
// breaks the bounds is refused before anything is stored, and a retried
// write with the version it read is refused, so it is recorded once. A
// scope change moves the provider's generation, ending its sessions.
func TestOIDCProvidersManagementScopesPostgres(t *testing.T) {
	s, cookie, db, _ := oidcManagementPostgres(t)
	type item struct {
		Generation int64                      `json:"generation"`
		Effective  config.OIDCProviderPolicy  `json:"effective"`
		Override   *config.OIDCProviderPolicy `json:"override"`
	}
	type catalog struct {
		Version         int64          `json:"version"`
		BaseFingerprint string         `json:"base_fingerprint"`
		Limits          map[string]int `json:"limits"`
		Items           []item         `json:"items"`
	}
	read := func() catalog {
		t.Helper()
		w := adminGet(s, "/api/v1/admin/oidc-providers", cookie)
		var c catalog
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &c) != nil || len(c.Items) != 1 {
			t.Fatalf("catalog status %d %s", w.Code, w.Body.String())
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
	put := func(c catalog, provider, requestID string) int {
		t.Helper()
		body := `{"version":` + strconv.FormatInt(c.Version, 10) + `,"expected_base_fingerprint":"` + c.BaseFingerprint + `","provider":` + provider + `}`
		r := httptest.NewRequest("PUT", "/api/v1/admin/oidc-providers/work", strings.NewReader(body))
		r.Header.Set("Cookie", cookie)
		r.Header.Set("X-CSRF-Token", auth.CSRF)
		r.Header.Set("Origin", "http://example.com")
		r.Header.Set("X-Request-Id", requestID)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w.Code
	}
	const policy = `{"label":"Work","disabled":true,"session_epoch":"v1","subject_users":{},"group_policy":null`
	cat := read()
	if cat.Limits["max_scopes"] != config.MaxOIDCScopes || cat.Limits["scope_max_bytes"] != config.OIDCScopeMaxBytes || cat.Items[0].Effective.Scopes != nil {
		t.Fatalf("initial catalog %+v", cat)
	}
	for _, bad := range []string{`,"scopes":["groups"]}`, `,"scopes":["openid","openid"]}`, `,"scopes":["openid","two words"]}`, `,"scopes":null}`} {
		if code := put(cat, policy+bad, "oidc-scopes-bad"); code != 400 {
			t.Fatalf("%s: %d", bad, code)
		}
	}
	if read().Version != cat.Version {
		t.Fatal("a refused policy was stored")
	}
	generation := cat.Items[0].Generation
	if code := put(cat, policy+`,"scopes":["openid","profile","email","groups"]}`, "oidc-scopes-set"); code != 204 {
		t.Fatal("set", code)
	}
	if code := put(cat, policy+`,"scopes":["openid","profile","email","groups"]}`, "oidc-scopes-retry"); code != 409 {
		t.Fatal("a retried write with the version it read", code)
	}
	set := read()
	want := []string{"openid", "profile", "email", "groups"}
	if set.Version != cat.Version+1 || set.Items[0].Override == nil || !slices.Equal(set.Items[0].Override.Scopes, want) || !slices.Equal(set.Items[0].Effective.Scopes, want) || set.Items[0].Generation <= generation {
		t.Fatalf("after set %+v", set)
	}
	running := s.config.Load().Admin.OIDCProviders
	if len(running) != 1 || !slices.Equal(running[0].RequestedScopes(), want) {
		t.Fatal("the running provider does not ask for the scopes", running)
	}
	if code := put(set, policy+`}`, "oidc-scopes-without"); code != 204 {
		t.Fatal("a policy without scopes", code)
	}
	if got := read(); got.Items[0].Effective.Scopes != nil || !slices.Equal(s.config.Load().Admin.OIDCProviders[0].RequestedScopes(), []string{"openid"}) {
		t.Fatal("a policy without scopes kept them", got.Items[0].Effective)
	}
	observed, err := db.OIDCSessionClock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	page, err := db.ListAudit(t.Context(), store.AuditFilter{From: time.Unix(0, 0), To: observed.Add(time.Minute), RequestID: "oidc-scopes-set", Action: "oidc_provider.set", Limit: 10})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("audit of the set: %d %v", len(page.Items), err)
	}
	if page, err = db.ListAudit(t.Context(), store.AuditFilter{From: time.Unix(0, 0), To: observed.Add(time.Minute), RequestID: "oidc-scopes-retry", Limit: 10}); err != nil || len(page.Items) != 0 {
		t.Fatal("the refused retry was audited", len(page.Items), err)
	}
}
