package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// delegatedPromptRoutes are the prompt writes a team may delegate to its
// members. Listed here, not read from the implementation, so a
// widened delegation fails these tests.
var delegatedPromptRoutes = map[string]bool{
	"PUT /api/admin/prompts/{id}":          true,
	"POST /api/admin/prompts/{id}/publish": true,
	"DELETE /api/admin/prompts/{id}":       true,
	// Improve and the team's Improve alias reach members too;
	// the handlers refuse without the delegated write right, or without
	// administering the team.
	"POST /api/admin/prompts/{id}/versions/{revision}/improve": true,
	"PUT /api/admin/prompt-improve/{team}":                     true,
	"DELETE /api/admin/prompt-improve/{team}":                  true,
	// Moving a label is a publication: the handler requires the
	// delegated publish right.
	"PUT /api/admin/prompts/{id}/labels/{label}":    true,
	"DELETE /api/admin/prompts/{id}/labels/{label}": true,
}

func TestConsolePermissionMatrixDefaultDeny(t *testing.T) {
	for _, role := range []string{"admin", "viewer", "operator", "team_admin", "team_viewer", "user", "unknown", ""} {
		for _, method := range []string{"GET", "POST", "PUT", "DELETE"} {
			r := httptest.NewRequest(method, "/api/admin/future", nil)
			r.Pattern = method + " /api/admin/future"
			if consoleRouteAllowed(role, r) {
				t.Fatalf("unknown route granted to %s", role)
			}
		}
	}
	for _, role := range []string{"operator", "user", "viewer", "team_admin", "team_viewer"} {
		for pattern, permission := range controlRoutePermissions {
			r := httptest.NewRequest("GET", "/", nil)
			r.Pattern = pattern
			allowed := consoleRouteAllowed(role, r)
			if (permission == "users:manage" || permission == "features:manage" || permission == "teams:manage") && allowed {
				t.Fatalf("%s may mutate governance %s", role, pattern)
			}
			if role == "operator" && (permission == "keys:read" || permission == "keys:manage" || permission == "analytics:read" || permission == "logs:read" || permission == "audit:read") && allowed {
				t.Fatalf("operator identity/usage leakage %s", pattern)
			}
			// Team members reach the four key routes a team may delegate
			//; the store refuses unless the key's team does.
			// Members also reach the delegated prompt draft routes;
			// the store refuses unless the team holds the delegation.
			delegable := role != "viewer" && (memberKeyRoutes[pattern] || ((role == "user" || role == "team_admin") && delegatedPromptRoutes[pattern]))
			if (role == "user" || role == "viewer" || role == "team_viewer") && strings.HasSuffix(permission, ":manage") && allowed && !delegable {
				t.Fatalf("read role %s can mutate %s", role, pattern)
			}
		}
	}
	// Positive controls: a test which simply denies everything must fail.
	for _, pattern := range []string{"PUT /api/admin/providers/{id}", "PUT /api/admin/models/{id}", "PUT /api/admin/mcp/servers/{id}", "PUT /api/admin/rate-policies/{id}"} {
		r := httptest.NewRequest("PUT", "/", nil)
		r.Pattern = pattern
		if !consoleRouteAllowed("operator", r) {
			t.Fatalf("operator must manage %s", pattern)
		}
	}
}

func TestOperatorLifecycleAndDowngradeWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	s, bootstrap := adminFixture(t)
	for _, flag := range []string{"console_users", "granular_rbac", "identity_management", "team_management", "rate_limits", "rate_policy_management"} {
		s.base.Features[flag] = true
	}
	t.Setenv("TEST_RBAC_DATABASE_URL", url)
	s.base.Storage.DatabaseURLEnv = "TEST_RBAC_DATABASE_URL"
	s.SetStore(db, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(bootstrap, ".")[1]
	created := adminProviderRequest(s, "POST", "/api/admin/users", bootstrap, csrf, `{"name":"Operations","role":"operator"}`)
	if created.Code != 201 {
		t.Fatalf("create %d %s", created.Code, created.Body.String())
	}
	var u struct {
		User struct {
			ID string `json:"id"`
		}
		Secret string
	}
	if err := json.Unmarshal(created.Body.Bytes(), &u); err != nil {
		t.Fatal(err)
	}
	login := adminProviderRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+u.Secret+`"}`)
	if login.Code != 200 {
		t.Fatalf("login %d %s", login.Code, login.Body.String())
	}
	cookie := login.Result().Cookies()[0].String()
	opCSRF := strings.Split(cookie, ".")[2]
	config := adminGet(s, "/api/v1/admin/config", cookie)
	var state struct {
		Keys        []any
		PriceBook   []any `json:"price_book"`
		Permissions []string
		CanManage   bool `json:"can_manage"`
	}
	if json.Unmarshal(config.Body.Bytes(), &state) != nil || config.Code != 200 || len(state.Keys) != 0 || len(state.PriceBook) != 0 || state.CanManage || len(state.Permissions) == 0 {
		t.Fatalf("config redaction %d %s", config.Code, config.Body.String())
	}
	for _, path := range []string{"/users", "/keys", "/teams", "/analytics", "/logs", "/audit"} {
		if got := adminGet(s, "/api/v1/admin"+path, cookie); got.Code != 403 {
			t.Fatalf("operator read %s %d", path, got.Code)
		}
	}
	for _, tc := range []struct{ method, path string }{{"POST", "/users"}, {"POST", "/keys"}, {"POST", "/teams"}, {"PUT", "/features/ui"}} {
		if got := adminProviderRequest(s, tc.method, "/api/v1/admin"+tc.path, cookie, opCSRF, `{}`); got.Code != 403 {
			t.Fatalf("operator write %s %d", tc.path, got.Code)
		}
	}
	body := fmt.Sprintf(`{"version":%d,"policy":{"id":"operator-rpm","subject":"team","subject_id":"platform","rpm":20}}`, s.version.Load())
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/rate-policies/operator-rpm", cookie, "wrong", body); got.Code != 403 {
		t.Fatalf("CSRF %d", got.Code)
	}
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/rate-policies/operator-rpm", cookie, opCSRF, body); got.Code != 200 {
		t.Fatalf("operational write %d %s", got.Code, got.Body.String())
	}
	if _, err := db.UpdateConsoleUser(ctx, u.User.ID, "Downgraded", "viewer", nil, 0, "test", "downgrade"); err != nil {
		t.Fatal(err)
	}
	if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/rate-policies/operator-rpm", cookie, opCSRF, fmt.Sprintf(`{"version":%d}`, s.version.Load())); got.Code != 403 {
		t.Fatalf("stale cookie retained operator %d %s", got.Code, got.Body.String())
	}
	if _, err := db.UpdateConsoleUser(ctx, u.User.ID, "Operations", "operator", nil, 1, "test", "upgrade"); err != nil {
		t.Fatal(err)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["granular_rbac"] = false })
	if got := adminGet(s, "/api/v1/admin/session", cookie); got.Code != 401 {
		t.Fatalf("disabled new role %d", got.Code)
	}
}

func TestScopedPromptPermissionsSeparateReadFromRender(t *testing.T) {
	for _, role := range []string{"user", "team_viewer", "team_admin", "viewer", "operator", "admin"} {
		for pattern, action := range controlRoutePermissions {
			if !strings.HasPrefix(action, "prompts:") {
				continue
			}
			r := httptest.NewRequest("GET", "/", nil)
			r.Pattern = pattern
			want := role == "admin" || ((role == "user" || role == "team_viewer" || role == "team_admin") && action == "prompts:read") || ((role == "user" || role == "team_admin") && delegatedPromptRoutes[pattern])
			if got := consoleRouteAllowed(role, r); got != want {
				t.Fatalf("%s %s allowed=%v want=%v", role, pattern, got, want)
			}
		}
	}
	if controlRoutePermissions["POST /api/admin/prompts/{id}/render"] != "prompts:render" {
		t.Fatal("render must not share the delegated read action")
	}
}
