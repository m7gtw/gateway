package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

func TestMembershipRolesBootAndDependency(t *testing.T) {
	if config.RuntimeMutableFeature("membership_roles") || !config.KnownFeature("membership_roles") {
		t.Fatal("membership_roles must be a known boot flag")
	}
	c := &config.Config{Features: map[string]bool{"membership_roles": true}}
	if corekit.KeyAdminTeams(c, adminSession{Role: "team_viewer", TeamIDs: []string{"a"}, AdminTeamIDs: []string{"a"}}) == nil || len(corekit.KeyAdminTeams(c, adminSession{Role: "team_viewer", AdminTeamIDs: []string{"a"}})) != 0 {
		t.Fatal("membership role must never grant key administration to other roles")
	}
	if got := corekit.KeyAdminTeams(&config.Config{Features: map[string]bool{}}, adminSession{Role: "team_admin", TeamIDs: []string{"a", "b"}, AdminTeamIDs: []string{"a"}}); len(got) != 2 {
		t.Fatal("flag off keeps legacy team_admin over every membership", got)
	}
}

func TestMembershipRolesNarrowTeamAdministrationPostgres(t *testing.T) {
	s, _, admin := ownershipFixture(t, "http://localhost:12345/v1")
	csrf := strings.Split(admin, ".")[1]
	team := func(name string) string {
		w := adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"`+name+`"}`)
		var v struct{ ID string }
		json.Unmarshal(w.Body.Bytes(), &v)
		return v.ID
	}
	a, b := team("Membership A"), team("Membership B")
	body := func(role string, memberships string) string {
		return `{"name":"Mixed admin","role":"` + role + `","team_ids":["` + a + `","` + b + `"],"memberships":` + memberships + `}`
	}
	mixed := `[{"team_id":"` + a + `","role":"admin"},{"team_id":"` + b + `","role":"member"}]`
	// Flag off: explicit memberships are rejected rather than silently ignored.
	if got := adminProviderRequest(s, "POST", "/api/admin/users", admin, csrf, body("team_admin", mixed)); got.Code != 400 {
		t.Fatal("memberships accepted with flag off", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["membership_roles"] = true })
	for _, invalid := range []string{body("team_viewer", mixed), body("team_admin", `[{"team_id":"`+a+`","role":"owner"}]`), body("team_admin", `[{"team_id":"team_other","role":"admin"}]`), body("team_admin", `[{"team_id":"`+a+`","role":"admin"},{"team_id":"`+a+`","role":"member"}]`)} {
		if got := adminProviderRequest(s, "POST", "/api/admin/users", admin, csrf, invalid); got.Code != 400 {
			t.Fatal("invalid membership accepted", invalid, got.Code)
		}
	}
	created := adminProviderRequest(s, "POST", "/api/admin/users", admin, csrf, body("team_admin", mixed))
	if created.Code != 201 || !strings.Contains(created.Body.String(), `"admin_team_ids":["`+a+`"]`) {
		t.Fatal(created.Code, created.Body.String())
	}
	var user struct {
		User   struct{ ID string } `json:"user"`
		Secret string              `json:"secret"`
	}
	json.Unmarshal(created.Body.Bytes(), &user)
	login := adminProviderRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+user.Secret+`"}`)
	cookie := login.Result().Cookies()[0].String()
	userCSRF := strings.Split(cookie, ".")[2]
	cfg := adminGet(s, "/api/admin/config", cookie)
	if !strings.Contains(cfg.Body.String(), `"admin_team_ids":["`+a+`"]`) || !strings.Contains(cfg.Body.String(), `"can_manage_keys":true`) {
		t.Fatal("config admin teams", cfg.Body.String())
	}
	key := func(teamID string) string {
		return `{"alias":"scoped","kind":"virtual","principal":"app","team":"` + teamID + `","allowed_models":["public"],"scopes":["route:chat"]}`
	}
	if got := adminProviderRequest(s, "POST", "/api/admin/keys", cookie, userCSRF, key(a)); got.Code != 201 {
		t.Fatal("admin membership create", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "POST", "/api/admin/keys", cookie, userCSRF, key(b)); got.Code != 403 {
		t.Fatal("member membership must not create keys", got.Code, got.Body.String())
	}
	// A key in the member team stays readable but cannot be revoked by them;
	// since they see it, the refusal says why instead of hiding it.
	owned := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, key(b))
	var k struct {
		Key struct{ ID string } `json:"key"`
	}
	json.Unmarshal(owned.Body.Bytes(), &k)
	if got := adminProviderRequest(s, "POST", "/api/admin/keys/"+k.Key.ID+"/revoke", cookie, userCSRF, ``); got.Code != 403 || !strings.Contains(got.Body.String(), "action_not_delegated") {
		t.Fatal("member team key revoked", got.Code)
	}
	if got := adminGet(s, "/api/admin/keys", cookie); !strings.Contains(got.Body.String(), k.Key.ID) {
		t.Fatal("member team keys must stay readable")
	}
	// Omitting memberships keeps the legacy default: team_admin is admin everywhere.
	legacy := adminProviderRequest(s, "POST", "/api/admin/users", admin, csrf, `{"name":"Legacy admin","role":"team_admin","team_ids":["`+b+`"]}`)
	if legacy.Code != 201 || !strings.Contains(legacy.Body.String(), `"admin_team_ids":["`+b+`"]`) {
		t.Fatal("legacy default", legacy.Code, legacy.Body.String())
	}
}
