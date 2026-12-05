package gateway

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// A disable records its scope: a team administrator cannot enable a
// key that the global admin or an organization admin disabled, nor an
// organization admin a team the global admin disabled; each can undo its
// own and anything narrower.
func TestEnableRequiresTheDisablingScopePostgres(t *testing.T) {
	l := newOrgAdminLab(t)
	editLiveConfig(l.s, func(c *config.Config) {
		for _, flag := range []string{"reversible_disable", "ui", "recycle_bin", "trash_restore", "key_deletion"} {
			c.Features[flag] = true
		}
	})
	_, orgSecret := l.user(`{"name":"Acme admin","role":"org_admin","organization_id":"` + l.acme + `"}`)
	orgCookie, orgCSRF := l.login(orgSecret)
	_, teamSecret := l.user(`{"name":"Acme team admin","role":"team_admin","team_ids":["` + l.acmeTeam + `"]}`)
	teamCookie, teamCSRF := l.login(teamSecret)
	keyID, _ := l.managedKey(l.acmeTeam, "public")
	path := "/api/admin/keys/" + keyID
	asTeam := func(action string) *httptest.ResponseRecorder {
		return l.do(teamCookie, teamCSRF, "POST", path+"/"+action, ``)
	}
	asOrg := func(action string) *httptest.ResponseRecorder {
		return l.do(orgCookie, orgCSRF, "POST", path+"/"+action, ``)
	}
	// Global disable: neither the team nor the organization admin enables.
	if got := l.asAdmin("POST", path+"/disable", ``); got.Code != 204 {
		t.Fatalf("global disable %d %s", got.Code, got.Body.String())
	}
	if got := asTeam("enable"); got.Code != 403 || !strings.Contains(got.Body.String(), "disabled_by_wider_scope") {
		t.Fatalf("team admin enabled a global disable %d %s", got.Code, got.Body.String())
	}
	if got := asOrg("enable"); got.Code != 403 {
		t.Fatalf("org admin enabled a global disable %d %s", got.Code, got.Body.String())
	}
	if got := l.asAdmin("POST", path+"/enable", ``); got.Code != 204 {
		t.Fatalf("global enable %d %s", got.Code, got.Body.String())
	}
	// Organization disable: the team admin cannot, the org admin can.
	if got := asOrg("disable"); got.Code != 204 {
		t.Fatalf("org disable %d %s", got.Code, got.Body.String())
	}
	if got := asTeam("enable"); got.Code != 403 {
		t.Fatalf("team admin enabled an org disable %d %s", got.Code, got.Body.String())
	}
	if got := asOrg("enable"); got.Code != 204 {
		t.Fatalf("org enable %d %s", got.Code, got.Body.String())
	}
	// A team admin's own disable: it, and anyone wider, enables.
	if got := asTeam("disable"); got.Code != 204 {
		t.Fatalf("team disable %d %s", got.Code, got.Body.String())
	}
	if got := asTeam("enable"); got.Code != 204 {
		t.Fatalf("team enable own %d %s", got.Code, got.Body.String())
	}
	if got := asTeam("disable"); got.Code != 204 {
		t.Fatalf("team disable again %d", got.Code)
	}
	if got := l.asAdmin("POST", path+"/enable", ``); got.Code != 204 {
		t.Fatalf("global enable of a team disable %d", got.Code)
	}
	// A row disabled before the scope was recorded counts as global.
	l.exec(`UPDATE gateway_managed_keys SET disabled_at=now(),disabled_scope=NULL WHERE id=$1`, keyID)
	if got := asOrg("enable"); got.Code != 403 {
		t.Fatalf("org admin enabled an unscoped disable %d", got.Code)
	}
	// Delete and restore by the organization admin never undo a global
	// disable: the restored key comes back with a new secret, still disabled.
	if got := l.asAdmin("POST", path+"/enable", ``); got.Code != 204 {
		t.Fatalf("global enable %d", got.Code)
	}
	if got := l.asAdmin("POST", path+"/disable", ``); got.Code != 204 {
		t.Fatalf("global disable %d", got.Code)
	}
	if got := l.do(orgCookie, orgCSRF, "DELETE", path, ``); got.Code != 204 && got.Code != 200 {
		t.Fatalf("org delete %d %s", got.Code, got.Body.String())
	}
	restored := l.do(orgCookie, orgCSRF, "POST", "/api/admin/recycle-bin/key/"+keyID+"/restore", ``)
	if restored.Code != 200 {
		t.Fatalf("org restore %d %s", restored.Code, restored.Body.String())
	}
	var disabled bool
	if err := l.sql.QueryRow(t.Context(), `SELECT disabled_at IS NOT NULL AND disabled_scope='global' FROM gateway_managed_keys WHERE id=$1`, keyID).Scan(&disabled); err != nil || !disabled {
		t.Fatalf("restore undid a global disable: %v %v", disabled, err)
	}
	if got := asOrg("enable"); got.Code != 403 {
		t.Fatalf("org admin enabled after restore %d", got.Code)
	}
	// Teams: a global disable is not undone by the organization admin.
	if got := l.asAdmin("POST", "/api/admin/teams/"+l.acmeTeam+"/disable", ``); got.Code != 204 {
		t.Fatalf("global team disable %d %s", got.Code, got.Body.String())
	}
	if got := l.do(orgCookie, orgCSRF, "POST", "/api/admin/teams/"+l.acmeTeam+"/enable", ``); got.Code != 403 {
		t.Fatalf("org admin enabled a global team disable %d %s", got.Code, got.Body.String())
	}
	if got := l.asAdmin("POST", "/api/admin/teams/"+l.acmeTeam+"/enable", ``); got.Code != 204 {
		t.Fatalf("global team enable %d", got.Code)
	}
}
