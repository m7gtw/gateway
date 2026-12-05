package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

func TestTrashOrganizationScopePostgres(t *testing.T) {
	l := newOrgAdminLab(t)
	editLiveConfig(l.s, func(c *config.Config) {
		for _, flag := range []string{"reversible_disable", "trash_restore", "recycle_bin", "ui"} {
			c.Features[flag] = true
		}
	})
	_, secret := l.user(`{"name":"Acme admin","role":"org_admin","organization_id":"` + l.acme + `"}`)
	cookie, csrf := l.login(secret)
	// The Globex team is deleted by the global admin.
	if got := l.asAdmin("DELETE", "/api/admin/teams/"+l.globTeam, ``); got.Code != 204 {
		t.Fatalf("delete %d %s", got.Code, got.Body.String())
	}
	// Acme's admin cannot see or restore it.
	bin := l.do(cookie, csrf, "GET", "/api/admin/recycle-bin?kind=team", "")
	if bin.Code != 200 || strings.Contains(bin.Body.String(), l.globTeam) {
		t.Fatalf("cross-org bin %d %s", bin.Code, bin.Body.String())
	}
	if got := l.do(cookie, csrf, "POST", "/api/admin/recycle-bin/team/"+l.globTeam+"/restore", ``); got.Code != 404 {
		t.Fatalf("cross-org restore %d %s", got.Code, got.Body.String())
	}
	// Inside its organization it disables, enables and restores.
	if got := l.do(cookie, csrf, "POST", "/api/admin/teams/"+l.acmeTeam+"/disable", ``); got.Code != 204 {
		t.Fatalf("own disable %d %s", got.Code, got.Body.String())
	}
	if got := l.do(cookie, csrf, "POST", "/api/admin/teams/"+l.acmeTeam+"/enable", ``); got.Code != 204 {
		t.Fatalf("own enable %d %s", got.Code, got.Body.String())
	}
	if got := l.asAdmin("DELETE", "/api/admin/teams/"+l.acmeTeam, ``); got.Code != 204 {
		t.Fatalf("delete own %d", got.Code)
	}
	if got := l.do(cookie, csrf, "POST", "/api/admin/recycle-bin/team/"+l.acmeTeam+"/restore", ``); got.Code != 204 {
		t.Fatalf("own restore %d %s", got.Code, got.Body.String())
	}
}

func trashFixture(t *testing.T) rotationFixture {
	t.Helper()
	f := newRotationFixture(t)
	for _, flag := range []string{"reversible_disable", "trash_restore", "recycle_bin", "ui"} {
		f.server.base.Features[flag] = true
	}
	f.server.config.Store(f.server.base)
	return f
}

func TestDisableEnableKeyAndTeamPostgres(t *testing.T) {
	f := trashFixture(t)
	ctx := context.Background()
	team, err := f.db.CreateTeam(ctx, "Trash team", "test")
	if err != nil {
		t.Fatal(err)
	}
	key := f.issue(t, "virtual", team.ID)
	post := func(path string) int {
		return adminProviderRequest(f.server, "POST", "/api/v1/admin"+path, f.cookie, f.csrf, `{}`).Code
	}
	if got := call(f.server, "GET", "/v1/models", key.Secret, ""); got.Code != 200 {
		t.Fatalf("live key %d", got.Code)
	}
	if code := post("/keys/" + key.Key.ID + "/disable"); code != 204 {
		t.Fatalf("disable %d", code)
	}
	if got := call(f.server, "GET", "/v1/models", key.Secret, ""); got.Code != 401 {
		t.Fatalf("disabled key authenticated %d", got.Code)
	}
	if code := post("/keys/" + key.Key.ID + "/disable"); code != 409 {
		t.Fatalf("disable twice %d", code)
	}
	if code := post("/keys/" + key.Key.ID + "/enable"); code != 204 {
		t.Fatalf("enable %d", code)
	}
	// Enabling keeps the same secret: disable is reversible.
	if got := call(f.server, "GET", "/v1/models", key.Secret, ""); got.Code != 200 {
		t.Fatalf("enabled key %d", got.Code)
	}
	if code := post("/teams/" + team.ID + "/disable"); code != 204 {
		t.Fatalf("team disable %d", code)
	}
	if got := call(f.server, "GET", "/v1/models", key.Secret, ""); got.Code != 401 {
		t.Fatalf("key of a disabled team authenticated %d", got.Code)
	}
	if code := post("/teams/" + team.ID + "/enable"); code != 204 {
		t.Fatalf("team enable %d", code)
	}
	if got := call(f.server, "GET", "/v1/models", key.Secret, ""); got.Code != 200 {
		t.Fatalf("key after team enable %d", got.Code)
	}
	if code := post("/teams/platform/disable"); code != 409 {
		t.Fatalf("YAML team disabled %d", code)
	}
	// A revoked key cannot be enabled.
	if code := adminProviderRequest(f.server, "POST", "/api/v1/admin/keys/"+key.Key.ID+"/revoke", f.cookie, f.csrf, ``).Code; code != 204 {
		t.Fatalf("revoke %d", code)
	}
	if code := post("/keys/" + key.Key.ID + "/enable"); code != 409 {
		t.Fatalf("revoked key enabled %d", code)
	}
	var audited int
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit WHERE action IN('key.disable','key.enable','team.disable','team.enable')`).Scan(&audited); err != nil || audited != 4 {
		t.Fatalf("audit %d %v", audited, err)
	}
}

func TestTrashRestoreNewSecretWindowAndScopePostgres(t *testing.T) {
	f := trashFixture(t)
	ctx := context.Background()
	team, err := f.db.CreateTeam(ctx, "Restore team", "test")
	if err != nil {
		t.Fatal(err)
	}
	key := f.issue(t, "virtual", team.ID)
	if got := adminProviderRequest(f.server, "DELETE", "/api/v1/admin/keys/"+key.Key.ID, f.cookie, f.csrf, ``); got.Code != 204 {
		t.Fatalf("delete %d", got.Code)
	}
	bin := adminGet(f.server, "/api/v1/admin/recycle-bin?kind=key", f.cookie)
	if bin.Code != 200 || !strings.Contains(bin.Body.String(), `"restore":true`) || !strings.Contains(bin.Body.String(), `"restorable_until"`) {
		t.Fatalf("bin %d %s", bin.Code, bin.Body.String())
	}
	restored := adminProviderRequest(f.server, "POST", "/api/v1/admin/recycle-bin/key/"+key.Key.ID+"/restore", f.cookie, f.csrf, ``)
	var out struct {
		Secret string `json:"secret"`
	}
	if restored.Code != 200 || json.Unmarshal(restored.Body.Bytes(), &out) != nil || out.Secret == "" || out.Secret == key.Secret || restored.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("restore %d %s", restored.Code, restored.Body.String())
	}
	// The old secret never works again; the new one does.
	if got := call(f.server, "GET", "/v1/models", key.Secret, ""); got.Code != 401 {
		t.Fatalf("old secret after restore %d", got.Code)
	}
	if got := call(f.server, "GET", "/v1/models", out.Secret, ""); got.Code != 200 {
		t.Fatalf("new secret %d", got.Code)
	}
	// The restored lineage rotates from its new credential.
	if got := f.rotate(key.Key.ID, f.cookie, f.csrf, 1, 60); got.Code != 201 {
		t.Fatalf("rotate after restore %d %s", got.Code, got.Body.String())
	}
	// A key revoked before its delete stays revoked.
	revoked := f.issue(t, "virtual", team.ID)
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/keys/"+revoked.Key.ID+"/revoke", f.cookie, f.csrf, ``); got.Code != 204 {
		t.Fatalf("revoke %d", got.Code)
	}
	if got := adminProviderRequest(f.server, "DELETE", "/api/v1/admin/keys/"+revoked.Key.ID, f.cookie, f.csrf, ``); got.Code != 204 {
		t.Fatalf("delete revoked %d", got.Code)
	}
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/recycle-bin/key/"+revoked.Key.ID+"/restore", f.cookie, f.csrf, ``); got.Code != 409 || !strings.Contains(got.Body.String(), "key_revoked") {
		t.Fatalf("revoked key restored %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/recycle-bin/key/"+key.Key.ID+"/restore", f.cookie, f.csrf, ``); got.Code != 404 {
		t.Fatalf("restore of a live key %d", got.Code)
	}
	// Outside the window a tombstone stays, but is not restorable.
	if got := adminProviderRequest(f.server, "DELETE", "/api/v1/admin/keys/"+key.Key.ID, f.cookie, f.csrf, ``); got.Code != 204 {
		t.Fatalf("delete again %d", got.Code)
	}
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `UPDATE gateway_managed_keys SET deleted_at=now()-interval '31 days' WHERE id=$1`, key.Key.ID); err != nil {
		t.Fatal(err)
	}
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/recycle-bin/key/"+key.Key.ID+"/restore", f.cookie, f.csrf, ``); got.Code != 409 || !strings.Contains(got.Body.String(), "restore_window_passed") {
		t.Fatalf("expired restore %d %s", got.Code, got.Body.String())
	}
	// A team comes back; its deleted keys stay deleted.
	other := f.issue(t, "virtual", team.ID)
	if got := adminProviderRequest(f.server, "DELETE", "/api/v1/admin/teams/"+team.ID, f.cookie, f.csrf, ``); got.Code != 204 {
		t.Fatalf("team delete %d", got.Code)
	}
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/recycle-bin/team/"+team.ID+"/restore", f.cookie, f.csrf, ``); got.Code != 204 {
		t.Fatalf("team restore %d %s", got.Code, got.Body.String())
	}
	if got := call(f.server, "GET", "/v1/models", other.Secret, ""); got.Code != 401 {
		t.Fatalf("a key revoked with its team came back %d", got.Code)
	}
	// A disabled user is restored as an enable.
	user, err := f.db.CreateConsoleUser(ctx, "Trash user", "user", []string{team.ID}, make([]byte, 32), "test", "trash-user")
	if err != nil {
		t.Fatal(err)
	}
	if got := adminProviderRequest(f.server, "DELETE", "/api/v1/admin/users/"+user.ID, f.cookie, f.csrf, ``); got.Code != 204 {
		t.Fatalf("user disable %d", got.Code)
	}
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/users/"+user.ID+"/enable", f.cookie, f.csrf, ``); got.Code != 204 {
		t.Fatalf("user enable %d %s", got.Code, got.Body.String())
	}
	// Restore is for admins: a team admin of the same team is refused.
	admin, err := f.db.CreateConsoleUser(ctx, "Team admin", "team_admin", []string{team.ID}, []byte(strings.Repeat("a", 32)), "test", "trash-team-admin")
	if err != nil {
		t.Fatal(err)
	}
	cookie := adminCookie + "=" + f.server.signSession(fmt.Sprintf("%d.%s.%s", time.Now().Add(time.Hour).Unix(), admin.ID, "ta-csrf"), f.server.base)
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/recycle-bin/team/"+team.ID+"/restore", cookie, "ta-csrf", ``); got.Code != 403 {
		t.Fatalf("team admin restore %d", got.Code)
	}
	var restores int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit WHERE action IN('key.restore','team.restore','console_user.enable')`).Scan(&restores); err != nil || restores != 3 {
		t.Fatalf("restore audit %d %v", restores, err)
	}
}

func TestTrashRoutesAndFlags(t *testing.T) {
	for _, role := range []string{"viewer", "operator", "user", "team_admin", "team_viewer"} {
		if consoleRouteAllowed(role, &http.Request{Pattern: "POST /api/admin/recycle-bin/{kind}/{id}/restore"}) {
			t.Fatalf("%s may restore", role)
		}
	}
	if _, ok := organizationAdminRoutes["POST /api/admin/recycle-bin/{kind}/{id}/restore"]; !ok {
		t.Fatal("an organization admin restores inside its organization")
	}
	s, cookie := adminFixture(t)
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/keys/vk_x/disable", cookie, strings.Split(cookie, ".")[1], ``); got.Code != 404 {
		t.Fatalf("flag off %d", got.Code)
	}
}
