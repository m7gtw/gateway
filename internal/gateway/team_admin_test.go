package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

func TestTeamAdministratorKeyScopeWithPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	s, bootstrap := adminFixture(t)
	// a key write refreshes control, which validates a
	// configuration that names its PostgreSQL URL.
	t.Setenv("TEAM_ADMIN_DATABASE_URL", databaseURL)
	s.base.Storage.DatabaseURLEnv = "TEAM_ADMIN_DATABASE_URL"
	s.SetStore(db, 0)
	for _, feature := range []string{"console_users", "team_scoped_console", "team_admin_console", "team_management", "identity_management", "key_deletion"} {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[feature] = true })
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.EnsureDeclaredTeams(ctx, s.config.Load().Keys); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(bootstrap, ".")[1]
	team := func(name string) string {
		t.Helper()
		w := adminProviderRequest(s, "POST", "/api/admin/teams", bootstrap, csrf, `{"name":"`+name+`"}`)
		if w.Code != 201 {
			t.Fatalf("team: %d %s", w.Code, w.Body.String())
		}
		var v struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v.ID
	}
	one, two := team("Team admin one"), team("Team admin two")
	created := adminProviderRequest(s, "POST", "/api/admin/users", bootstrap, csrf, `{"name":"Scoped operator","role":"team_admin","team_ids":["`+one+`"]}`)
	if created.Code != 201 {
		t.Fatalf("create user: %d %s", created.Code, created.Body.String())
	}
	var user struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &user); err != nil {
		t.Fatal(err)
	}
	login := adminProviderRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+user.Secret+`"}`)
	if login.Code != 200 {
		t.Fatalf("login: %d %s", login.Code, login.Body.String())
	}
	cookie := login.Result().Cookies()[0].String()
	userCSRF := strings.Split(cookie, ".")[2]
	keyBody := func(teamID string) string {
		return `{"alias":"service key","kind":"service_account","principal":"service app","team":"` + teamID + `","allowed_models":["public"],"scopes":["route:chat"]}`
	}
	if got := adminGet(s, "/api/admin/config", cookie); got.Code != 200 || !strings.Contains(got.Body.String(), `"can_manage_keys":true`) || strings.Contains(got.Body.String(), "example.org") {
		t.Fatalf("config: %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "POST", "/api/admin/keys", cookie, "invalid", keyBody(one)); got.Code != 403 {
		t.Fatalf("CSRF: %d", got.Code)
	}
	if got := adminProviderRequest(s, "POST", "/api/admin/keys", cookie, userCSRF, keyBody(two)); got.Code != 403 {
		t.Fatalf("foreign create: %d %s", got.Code, got.Body.String())
	}
	for _, wildcard := range []string{
		`{"alias":"wild routes","kind":"virtual","principal":"team app","team":"` + one + `","allowed_models":["public"],"scopes":["route:*"]}`,
		`{"alias":"wild models","kind":"virtual","principal":"team app","team":"` + one + `","allowed_models":["*"],"scopes":["route:chat"]}`,
		`{"alias":"mcp scope","kind":"virtual","principal":"team app","team":"` + one + `","allowed_models":["public"],"scopes":["route:chat","mcp:read"]}`,
		// Metrics:read reads every team's series; global admins only.
		`{"alias":"metrics scope","kind":"virtual","principal":"team app","team":"` + one + `","allowed_models":["public"],"scopes":["metrics:read"]}`,
	} {
		if got := adminProviderRequest(s, "POST", "/api/admin/keys", cookie, userCSRF, wildcard); got.Code != 403 {
			t.Fatalf("wildcard privilege: %d %s", got.Code, got.Body.String())
		}
	}
	wildDigest := sha256.Sum256([]byte("wildcard test credential"))
	if err := db.CreateManagedKey(ctx, store.ManagedKey{ID: "vk_wildcard_direct", Alias: "wildcard", Kind: "virtual", Principal: "test app", Team: one, AllowedModels: []string{"public"}, Scopes: []string{"route:*"}}, wildDigest[:], "wildcard-at-commit", 0, user.User.ID); !errors.Is(err, store.ErrTeamForbidden) {
		t.Fatalf("transaction must reject wildcard despite a stale HTTP role check: %v", err)
	}
	metricsDigest := sha256.Sum256([]byte("metrics test credential"))
	if err := db.CreateManagedKey(ctx, store.ManagedKey{ID: "vk_metrics_direct", Alias: "metrics", Kind: "virtual", Principal: "test app", Team: one, AllowedModels: []string{"public"}, Scopes: []string{"metrics:read"}}, metricsDigest[:], "metrics-at-commit", 0, user.User.ID); !errors.Is(err, store.ErrTeamForbidden) {
		t.Fatalf("transaction must reject metrics:read from a team admin: %v", err)
	}
	first := adminProviderRequest(s, "POST", "/api/admin/keys", cookie, userCSRF, keyBody(one))
	if first.Code != 201 {
		t.Fatalf("own create: %d %s", first.Code, first.Body.String())
	}
	var key struct {
		Key struct {
			ID string `json:"id"`
		} `json:"key"`
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &key); err != nil {
		t.Fatal(err)
	}
	if key.Secret == "" || first.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("secret must be shown once without caching")
	}
	foreign := adminProviderRequest(s, "POST", "/api/admin/keys", bootstrap, csrf, keyBody(two))
	if foreign.Code != 201 {
		t.Fatalf("foreign setup: %d %s", foreign.Code, foreign.Body.String())
	}
	var foreignKey struct {
		Key struct {
			ID string `json:"id"`
		} `json:"key"`
	}
	if err := json.Unmarshal(foreign.Body.Bytes(), &foreignKey); err != nil {
		t.Fatal(err)
	}
	if got := adminGet(s, "/api/admin/keys", cookie); got.Code != 200 || !strings.Contains(got.Body.String(), key.Key.ID) || strings.Contains(got.Body.String(), foreignKey.Key.ID) {
		t.Fatalf("key listing: %d %s", got.Code, got.Body.String())
	}
	for _, methodPath := range [][2]string{{"POST", "/api/admin/keys/" + foreignKey.Key.ID + "/revoke"}, {"DELETE", "/api/admin/keys/" + foreignKey.Key.ID}} {
		if got := adminProviderRequest(s, methodPath[0], methodPath[1], cookie, userCSRF, ""); got.Code != 404 {
			t.Fatalf("foreign key mutation: %d %s", got.Code, got.Body.String())
		}
	}
	if got := adminProviderRequest(s, "POST", "/api/admin/teams", cookie, userCSRF, `{"name":"Escalation"}`); got.Code != 403 {
		t.Fatalf("team mutation: %d", got.Code)
	}
	namedAdmin := adminProviderRequest(s, "POST", "/api/admin/users", bootstrap, csrf, `{"name":"Named administrator","role":"admin"}`)
	if namedAdmin.Code != 201 {
		t.Fatalf("named admin: %d %s", namedAdmin.Code, namedAdmin.Body.String())
	}
	var adminSecret struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(namedAdmin.Body.Bytes(), &adminSecret); err != nil {
		t.Fatal(err)
	}
	adminLogin := adminProviderRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+adminSecret.Secret+`"}`)
	if adminLogin.Code != 200 {
		t.Fatalf("named admin login: %d", adminLogin.Code)
	}
	adminCookie := adminLogin.Result().Cookies()[0].String()
	if got := adminProviderRequest(s, "POST", "/api/admin/keys", adminCookie, strings.Split(adminCookie, ".")[2], keyBody(two)); got.Code != 201 {
		t.Fatalf("named global admin key: %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "POST", "/api/admin/keys/"+key.Key.ID+"/revoke", cookie, userCSRF, ""); got.Code != 204 {
		t.Fatalf("own revoke: %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "DELETE", "/api/admin/keys/"+key.Key.ID, cookie, userCSRF, ""); got.Code != 204 {
		t.Fatalf("own delete: %d %s", got.Code, got.Body.String())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["team_admin_console"] = false })
	if got := adminGet(s, "/api/admin/session", cookie); got.Code != 401 {
		t.Fatalf("disabled flag must invalidate session: %d", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["team_admin_console"] = true })
	if got := adminProviderRequest(s, "PUT", "/api/admin/users/"+user.User.ID, bootstrap, csrf, `{"version":0,"name":"Scoped operator","role":"team_viewer","team_ids":["`+one+`"]}`); got.Code != 200 {
		t.Fatalf("downgrade: %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "POST", "/api/admin/keys", cookie, userCSRF, keyBody(one)); got.Code != 403 {
		t.Fatalf("downgraded write: %d", got.Code)
	}
	if got := adminGet(s, "/api/admin/keys", cookie); got.Code != 200 {
		t.Fatalf("downgraded read: %d", got.Code)
	}
	digest := sha256.Sum256([]byte("test key that will never be exposed"))
	err := db.CreateManagedKey(ctx, store.ManagedKey{ID: "vk_downgraded_user", Alias: "downgraded", Kind: "virtual", Principal: "test app", Team: one, AllowedModels: []string{"public"}, Scopes: []string{"route:chat"}}, digest[:], "stale-request", 0, user.User.ID)
	if !errors.Is(err, store.ErrTeamForbidden) {
		t.Fatalf("stale authorization must fail inside transaction: %v", err)
	}
}
