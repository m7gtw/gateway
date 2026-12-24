package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestIdentityDetailRangeIsClosed(t *testing.T) {
	from := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	to := time.Now().UTC().Format(time.RFC3339)
	for _, q := range []string{"from=", "to=", "from=" + url.QueryEscape(from), "from=" + url.QueryEscape(from) + "&to=" + url.QueryEscape(to) + "&team=other", "from=x&to=y", "from=x&from=y&to=z", "limit=1", "from=%ff&to=x", "from=2020-01-01T00:00:00Z&to=2021-01-01T00:00:00Z"} {
		if _, _, e := parseIdentityDetailRange(httptest.NewRequest("GET", "/?"+q, nil)); e == nil {
			t.Fatal("accepted", q)
		}
	}
	for _, q := range []string{"", "from=" + url.QueryEscape(from) + "&to=" + url.QueryEscape(to)} {
		if _, _, e := parseIdentityDetailRange(httptest.NewRequest("GET", "/?"+q, nil)); e != nil {
			t.Fatal(e)
		}
	}
}
func TestIdentityDetailPolicyUsesRealWildcardIntersection(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"team_policy_enforcement": true}, TeamPolicies: []config.TeamPolicy{{Team: "team_one", AllowedModels: []string{"public"}, Scopes: []string{"route:chat", "mcp:read"}}}}
	snap := store.IdentityDetailSnapshot{Key: &store.KeyInventoryItem{ManagedKey: store.ManagedKey{AllowedModels: []string{"*"}, Scopes: []string{"route:*"}}}, Team: &store.TeamInventoryItem{Team: store.Team{ID: "team_one"}}}
	p := identityDetailPolicy(c, snap)
	if len(p.AllowedModels) != 1 || p.AllowedModels[0] != "public" || len(p.Scopes) != 1 || p.Scopes[0] != "route:chat" || !p.Enforced || p.Source != "yaml" {
		t.Fatalf("wrong ceiling %+v", p)
	}
	snap.TeamPolicy = &config.TeamPolicy{Team: "team_one", AllowedModels: []string{}, Scopes: []string{}}
	p = identityDetailPolicy(c, snap)
	if len(p.AllowedModels) != 0 || p.Source != "console" {
		t.Fatal("override not honored")
	}
	snap.TeamPolicy = nil
	c.TeamPolicies = nil
	p = identityDetailPolicy(c, snap)
	if p.State != "missing" || len(p.Scopes) != 0 {
		t.Fatal("missing policy grants")
	}
	c.Features["team_policy_enforcement"] = false
	p = identityDetailPolicy(c, snap)
	if len(p.Scopes) != 1 || p.Scopes[0] != "route:*" || p.Source != "key" {
		t.Fatal("latent policy enforcement", p)
	}
	snap.User = &store.ConsoleUser{Role: "viewer"}
	p = identityDetailPolicy(c, snap)
	if p.State != "console_role" || len(p.ConsolePermissions) == 0 || len(p.Scopes) != 0 {
		t.Fatal("role conflated", p)
	}
}
func TestIdentityDetailHTTPFlagsPermissionsAndStoragePostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	s, admin := adminFixture(t)
	// a key write refreshes control, which validates a
	// configuration that names its PostgreSQL URL.
	t.Setenv("IDENTITY_DETAIL_DATABASE_URL", databaseURL)
	s.base.Storage.DatabaseURLEnv = "IDENTITY_DETAIL_DATABASE_URL"
	if err := db.EnsureDeclaredTeams(t.Context(), s.base.Keys); err != nil {
		t.Fatal(err)
	}
	s.SetStore(db, 0)
	for _, flag := range []string{"identity_inventory", "identity_details", "identity_management", "team_management", "console_users", "team_scoped_console", "granular_rbac", "usage_analytics", "request_logs", "audit_explorer"} {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[flag] = true })
	}
	csrf := strings.Split(admin, ".")[1]
	created := adminWrite(s, "/api/admin/teams", admin, csrf, `{"name":"Detail team"}`)
	if created.Code != 201 {
		t.Fatal(created.Code, created.Body.String())
	}
	var team store.Team
	json.Unmarshal(created.Body.Bytes(), &team)
	keyResp := adminWrite(s, "/api/admin/keys", admin, csrf, `{"alias":"Detail key","kind":"virtual","principal":"detail","team":"`+team.ID+`","allowed_models":["public"],"scopes":["route:chat"]}`)
	if keyResp.Code != 201 {
		t.Fatal(keyResp.Code, keyResp.Body.String())
	}
	var key struct {
		Key store.ManagedKey `json:"key"`
	}
	if err := json.Unmarshal(keyResp.Body.Bytes(), &key); err != nil || key.Key.UpdatedAt == nil || !key.Key.UpdatedAt.Equal(key.Key.CreatedAt) {
		t.Fatalf("created key timestamps: created=%v updated=%v (%v)", key.Key.CreatedAt, key.Key.UpdatedAt, err)
	}
	list := adminGet(s, "/api/v1/admin/keys", admin)
	var listed struct {
		Data []struct {
			ID        string          `json:"id"`
			Source    string          `json:"source"`
			UpdatedAt json.RawMessage `json:"updated_at"`
		} `json:"data"`
	}
	if err := json.Unmarshal(list.Body.Bytes(), &listed); list.Code != 200 || err != nil {
		t.Fatalf("key list: status %d (%v)", list.Code, err)
	}
	var managed, yaml bool
	for _, row := range listed.Data {
		if row.ID == key.Key.ID {
			var updated time.Time
			if err := json.Unmarshal(row.UpdatedAt, &updated); err != nil || !updated.Equal(*key.Key.UpdatedAt) {
				t.Fatalf("listed managed timestamp: %s (%v)", row.UpdatedAt, err)
			}
			managed = true
		}
		if row.Source == "yaml" {
			if string(row.UpdatedAt) != "null" {
				t.Fatalf("listed YAML timestamp: %s, want null", row.UpdatedAt)
			}
			yaml = true
		}
	}
	if !managed || !yaml {
		t.Fatalf("missing list entries: managed=%v YAML=%v", managed, yaml)
	}
	for _, path := range []string{"/api/v1/admin/keys/" + key.Key.ID + "/detail", "/api/admin/keys/" + key.Key.ID + "/detail", "/api/v1/admin/teams/" + team.ID + "/detail"} {
		got := adminGet(s, path, admin)
		var detail IdentityDetail
		if got.Code != 200 || got.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(got.Body.Bytes(), &detail) != nil || detail.Usage.Summary == nil || detail.Policy.AllowedModels == nil {
			t.Fatal(got.Code, got.Body.String())
		}
		if strings.Contains(got.Body.String(), "secret_sha256") {
			t.Fatal("secret")
		}
		if strings.Contains(path, "/keys/") && (detail.Key == nil || detail.Key.UpdatedAt == nil || !detail.Key.UpdatedAt.Equal(*key.Key.UpdatedAt)) {
			t.Fatalf("%s: key detail did not return the recorded update time", path)
		}
	}
	for _, kind := range []string{"keys", "teams", "users"} {
		path := "/api/v1/admin/" + kind + "/missing/detail"
		if got := adminGet(s, path, admin); got.Code != 404 {
			t.Fatal(got.Code, got.Body.String())
		}
		req := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code != 401 {
			t.Fatal("anonymous", w.Code)
		}
		for _, role := range []string{"admin", "viewer", "operator", "user", "team_viewer", "team_admin", "unknown"} {
			r := &http.Request{Pattern: "GET /api/admin/" + kind + "/{id}/detail"}
			want := consolePermissions(role)[map[string]string{"keys": "keys:read", "teams": "teams:read", "users": "users:manage"}[kind]]
			if consoleRouteAllowed(role, r) != want {
				t.Fatal("role matrix", role, kind)
			}
		}
	}
	path := "/api/v1/admin/keys/" + key.Key.ID + "/detail"
	for _, flag := range []string{"identity_details", "identity_inventory", "identity_management"} {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[flag] = false })
		if got := adminGet(s, path, admin); got.Code != 404 {
			t.Fatal("flag", flag, got.Code)
		}
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[flag] = true })
	}
	if got := adminGet(s, path+"?team_id=other", admin); got.Code != 400 {
		t.Fatal("unknown query", got.Code)
	}
	db.Close()
	if got := adminGet(s, path, admin); got.Code != 503 {
		t.Fatal("storage", got.Code)
	}
}

func TestIdentityDetailRestrictedLimitsNeverConsultGlobalStore(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"rate_limits": true, "budget_limits": true, "tpm_limits": true}}
	s := &Server{} // A call to storage would panic. Restricted projection must not call it.
	snap := store.IdentityDetailSnapshot{Key: &store.KeyInventoryItem{ManagedKey: store.ManagedKey{ID: "key_one"}}, Team: &store.TeamInventoryItem{Team: store.Team{ID: "team_one"}}}
	limits := IdentityDetailLimits{}
	if e := s.identityDetailLimits(context.Background(), c, map[string]bool{"rates:read": true, "quotas:read": true}, []string{"team_one"}, snap, &limits); e != nil || limits.State != "restricted" || limits.RPM != nil || limits.Quotas != nil {
		t.Fatal("scoped limits queried or leaked", e, limits)
	}
	limits = IdentityDetailLimits{}
	snap.User = &store.ConsoleUser{ID: "usr_one"}
	if e := s.identityDetailLimits(context.Background(), c, map[string]bool{"rates:read": true, "quotas:read": true}, nil, snap, &limits); e != nil || limits.State != "unavailable" || limits.RPM != nil || limits.Quotas != nil {
		t.Fatal("inferred user account", e, limits)
	}
}
