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

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func TestIdentityInventoryQueryIsClosedAndBounded(t *testing.T) {
	for kind, invalid := range map[string][]string{
		"keys":  {"limit=0", "limit=101", "offset=-1", "offset=10001", "limit=+2", "offset=1.0", "limit=", "limit=999999999999999999999999", "search=one&search=two", "offset=0&offset=0", "typo=all", "status=disabled", "kind=admin", "source=yaml", "role=admin", "team_id=bad%20team", "search=%00", "search=%ff", "search=" + strings.Repeat("a", 129), "search=%ZZ", "status=active;limit=10"},
		"teams": {"status=revoked", "status=active%7Cdeleted", "source=other", "role=viewer", "kind=virtual"},
		"users": {"status=deleted", "status=active%7Cdisabled", "role=root", "role=admin%7Cviewer", "kind=virtual", "source=console"},
	} {
		for _, query := range invalid {
			t.Run(kind+"/"+query, func(t *testing.T) {
				if _, err := parseInventoryQuery(query, kind); err == nil {
					t.Fatalf("accepted invalid %s query %q", kind, query)
				}
			})
		}
	}
	for _, kind := range []string{"keys", "teams", "users"} {
		f, err := parseInventoryQuery("", kind)
		if err != nil || f.Limit != 25 || f.Offset != 0 {
			t.Fatalf("default %s: %+v %v", kind, f, err)
		}
		f, err = parseInventoryQuery("limit=100&offset=10000&search="+url.QueryEscape(`literal%_\`)+"&team_id=team_123&status=all", kind)
		if err != nil || f.Search != `literal%_\` || f.Limit != 100 || f.Offset != 10000 || f.TeamID != "team_123" {
			t.Fatalf("valid inverse %s: %+v %v", kind, f, err)
		}
	}
}

func TestIdentityInventoryUsesExistingRolePermissions(t *testing.T) {
	allowed := map[string]map[string]bool{
		"keys":  {"admin": true, "viewer": true, "user": true, "team_viewer": true, "team_admin": true},
		"teams": {"admin": true, "viewer": true, "user": true, "team_viewer": true, "team_admin": true},
		"users": {"admin": true},
	}
	for kind, roles := range allowed {
		for _, role := range []string{"admin", "viewer", "operator", "user", "team_admin", "team_viewer", "unknown"} {
			r := &http.Request{Pattern: "GET /api/admin/" + kind + "/page"}
			if got := consoleRouteAllowed(role, r); got != roles[role] {
				t.Errorf("%s/%s = %t, want %t", kind, role, got, roles[role])
			}
		}
	}
}

func TestIdentityInventoryHTTPGuardsAndLiveMembershipPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	s, admin := adminFixture(t)
	// a key write refreshes control, which validates a
	// configuration that names its PostgreSQL URL.
	t.Setenv("IDENTITY_INVENTORY_DATABASE_URL", databaseURL)
	s.base.Storage.DatabaseURLEnv = "IDENTITY_INVENTORY_DATABASE_URL"
	s.SetStore(db, 0)
	for _, feature := range []string{"identity_inventory", "identity_management", "team_management", "console_users", "team_scoped_console", "team_admin_console", "granular_rbac", "key_deletion", "team_deletion"} {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[feature] = true })
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := db.EnsureDeclaredTeams(ctx, s.config.Load().Keys); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(admin, ".")[1]
	team := func(name string) string {
		t.Helper()
		got := adminWrite(s, "/api/admin/teams", admin, csrf, `{"name":"`+name+`"}`)
		if got.Code != 201 {
			t.Fatalf("create team: %d %s", got.Code, got.Body.String())
		}
		var item store.Team
		if err := json.Unmarshal(got.Body.Bytes(), &item); err != nil {
			t.Fatal(err)
		}
		return item.ID
	}
	one, two := team("Inventory%_ one"), team("Inventory two")
	createKey := func(teamID string) string {
		t.Helper()
		got := adminWrite(s, "/api/admin/keys", admin, csrf, `{"alias":"Inventory%_ key","kind":"virtual","principal":"inventory test","team":"`+teamID+`","allowed_models":["public"],"scopes":["route:chat"]}`)
		if got.Code != 201 {
			t.Fatalf("create key: %d %s", got.Code, got.Body.String())
		}
		var created struct {
			Key store.ManagedKey `json:"key"`
		}
		if err := json.Unmarshal(got.Body.Bytes(), &created); err != nil {
			t.Fatal(err)
		}
		return created.Key.ID
	}
	oneKey, twoKey := createKey(one), createKey(two)
	var seenKeys []string
	for _, offset := range []string{"0", "1"} {
		got := adminGet(s, "/api/v1/admin/keys/page?search=Inventory%25_&limit=1&offset="+offset, admin)
		var page store.InventoryPage[store.KeyInventoryItem]
		if err := json.Unmarshal(got.Body.Bytes(), &page); got.Code != 200 || err != nil || page.Total != 2 || len(page.Items) != 1 || page.Truncated != (offset == "0") {
			t.Fatalf("bounded literal inventory page %s: %d %s %v", offset, got.Code, got.Body.String(), err)
		}
		seenKeys = append(seenKeys, page.Items[0].ID)
	}
	if seenKeys[0] == seenKeys[1] {
		t.Fatal("pagination repeated an identity")
	}
	var scopedID string
	var membershipCookie string
	for _, role := range []string{"team_viewer", "team_admin", "user", "viewer", "operator"} {
		membership := ""
		if corekit.ScopedConsoleRole(role) {
			membership = `,"team_ids":["` + one + `"]`
		}
		created := adminWrite(s, "/api/admin/users", admin, csrf, `{"name":"Inventory `+role+`","role":"`+role+`"`+membership+`}`)
		if created.Code != 201 {
			t.Fatalf("create %s: %d %s", role, created.Code, created.Body.String())
		}
		var user struct {
			User   store.ConsoleUser `json:"user"`
			Secret string            `json:"secret"`
		}
		if err := json.Unmarshal(created.Body.Bytes(), &user); err != nil {
			t.Fatal(err)
		}
		login := httptest.NewRecorder()
		loginRequest := httptest.NewRequest("POST", "/api/admin/login", strings.NewReader(`{"token":"`+user.Secret+`"}`))
		s.Handler().ServeHTTP(loginBodyRecorder{ResponseRecorder: login}, loginRequest)
		if login.Code != 200 {
			t.Fatalf("login %s: %d %s", role, login.Code, login.Body.String())
		}
		cookie := login.Result().Cookies()[0].String()
		if role == "team_admin" {
			membershipCookie = cookie
		}
		for _, kind := range []string{"keys", "teams", "users"} {
			got := adminGet(s, "/api/v1/admin/"+kind+"/page?limit=1", cookie)
			want := 200
			if role == "operator" || kind == "users" {
				want = 403
			}
			if got.Code != want || got.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%s/%s = %d %s", role, kind, got.Code, got.Body.String())
			}
			if want != 200 {
				continue
			}
			if strings.Contains(got.Body.String(), user.Secret) || strings.Contains(got.Body.String(), "token_hash") || strings.Contains(got.Body.String(), "secret_hash") {
				t.Fatal("credential appeared in inventory")
			}
			if corekit.ScopedConsoleRole(role) && (strings.Contains(got.Body.String(), two) || strings.Contains(got.Body.String(), twoKey)) {
				t.Fatalf("cross-team inventory %s: %s", kind, got.Body.String())
			}
		}
		if corekit.ScopedConsoleRole(role) {
			for _, kind := range []string{"keys", "teams"} {
				got := adminGet(s, "/api/v1/admin/"+kind+"/page?team_id="+two, cookie)
				if got.Code != 403 {
					t.Fatalf("foreign %s filter: %d", kind, got.Code)
				}
				if got := adminGet(s, "/api/v1/admin/"+kind+"/page?status=deleted", cookie); got.Code != 403 {
					t.Fatalf("scoped deleted %s filter: %d", kind, got.Code)
				}
			}
			got := adminGet(s, "/api/v1/admin/keys/page?search=Inventory%25_", cookie)
			var result store.InventoryPage[store.KeyInventoryItem]
			if err := json.Unmarshal(got.Body.Bytes(), &result); err != nil || result.Total != 1 || len(result.Items) != 1 || result.Items[0].ID != oneKey {
				t.Fatalf("scoped literal count/page: %d %s %v", got.Code, got.Body.String(), err)
			}
			if role == "team_viewer" {
				scopedID = user.User.ID
				// Disable invalidates the cookie on the very next request.
				if got := adminDelete(s, "/api/admin/users/"+scopedID, admin, csrf); got.Code != 204 {
					t.Fatalf("disable viewer: %d %s", got.Code, got.Body.String())
				}
				if got := adminGet(s, "/api/v1/admin/keys/page", cookie); got.Code != 401 {
					t.Fatalf("disabled session inventory: %d", got.Code)
				}
			}
		}
	}
	if got := adminDelete(s, "/api/admin/teams/"+one, admin, csrf); got.Code != 204 {
		t.Fatalf("remove last active membership: %d %s", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/v1/admin/keys/page", membershipCookie); got.Code != 401 {
		t.Fatalf("removed last membership must invalidate inventory session: %d %s", got.Code, got.Body.String())
	}
	for _, kind := range []string{"keys", "teams", "users"} {
		path := "/api/v1/admin/" + kind + "/page"
		if got := adminGet(s, path, ""); got.Code != 401 {
			t.Fatalf("unauthenticated %s: %d", kind, got.Code)
		}
		if got := adminGet(s, path+"?typo=all", admin); got.Code != 400 {
			t.Fatalf("invalid query %s: %d", kind, got.Code)
		}
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["identity_inventory"] = false })
		if got := adminGet(s, path, admin); got.Code != 404 {
			t.Fatalf("flag off %s: %d", kind, got.Code)
		}
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["identity_inventory"] = true })
		canonical := adminGet(s, path+"?limit=1", admin)
		legacy := adminGet(s, "/api/admin/"+kind+"/page?limit=1", admin)
		if canonical.Code != 200 || canonical.Body.String() != legacy.Body.String() {
			t.Fatalf("canonical/alias %s: %d/%d %s", kind, canonical.Code, legacy.Code, canonical.Body.String())
		}
	}
	// Reads fail closed if the identity database is no longer reachable.
	db.Close()
	if got := adminGet(s, "/api/v1/admin/keys/page", admin); got.Code != 503 {
		t.Fatalf("closed database inventory: %d %s", got.Code, got.Body.String())
	}
}
