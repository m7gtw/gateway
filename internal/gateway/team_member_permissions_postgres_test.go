package gateway

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A team delegates key actions to plain members, only for its keys.
func TestTeamMemberPermissionsPostgres(t *testing.T) {
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:9/v1")
	csrf := strings.Split(admin, ".")[1]
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["key_rotation"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["key_deletion"] = true })
	var team, other struct{ ID string }
	json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Delegating"}`).Body.Bytes(), &team)
	json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Closed"}`).Body.Bytes(), &other)
	_, member := namedConsoleUser(t, s, admin, csrf, "team_viewer", team.ID)
	memberCSRF := strings.Split(member, ".")[2]
	_, lead := namedConsoleUser(t, s, admin, csrf, "team_admin", team.ID)
	leadCSRF := strings.Split(lead, ".")[2]
	_, foreignLead := namedConsoleUser(t, s, admin, csrf, "team_admin", other.ID)
	foreignCSRF := strings.Split(foreignLead, ".")[2]
	keyBody := func(teamID, model string) string {
		return `{"alias":"self-service","kind":"virtual","principal":"member","team":"` + teamID + `","allowed_models":["` + model + `"],"scopes":["route:chat"]}`
	}

	// Default: a member reads but issues nothing.
	if g := adminProviderRequest(s, "POST", "/api/admin/keys", member, memberCSRF, keyBody(team.ID, "public")); g.Code != 403 || !strings.Contains(g.Body.String(), "action_not_delegated") {
		t.Fatal("member issued a key without delegation", g.Code, g.Body.String())
	}
	if g := adminGet(s, "/api/v1/admin/teams/"+team.ID+"/member-permissions", member); g.Code != 200 || !strings.Contains(g.Body.String(), `"member_permissions":[]`) {
		t.Fatal(g.Code, g.Body.String())
	}
	// Only who administers the team delegates; a member never widens itself.
	if g := adminProviderRequest(s, "PUT", "/api/v1/admin/teams/"+team.ID+"/member-permissions", foreignLead, foreignCSRF, `{"member_permissions":["keys:create"]}`); g.Code != 404 {
		t.Fatal("another team's admin delegated", g.Code)
	}
	if g := adminProviderRequest(s, "PUT", "/api/v1/admin/teams/"+team.ID+"/member-permissions", member, memberCSRF, `{"member_permissions":["keys:create"]}`); g.Code != 403 {
		t.Fatal("member delegated to itself", g.Code)
	}
	if g := adminProviderRequest(s, "PUT", "/api/v1/admin/teams/"+team.ID+"/member-permissions", lead, leadCSRF, `{"member_permissions":["keys:create","keys:update"]}`); g.Code != 400 {
		t.Fatal("unknown action accepted", g.Code)
	}
	if g := adminProviderRequest(s, "PUT", "/api/v1/admin/teams/"+team.ID+"/member-permissions", lead, leadCSRF, `{"member_permissions":["keys:create","keys:revoke"]}`); g.Code != 200 {
		t.Fatal(g.Code, g.Body.String())
	}

	// The console learns what the member may do.
	var cfg struct {
		MemberKeyActions map[string][]string `json:"member_key_actions"`
		CanManageKeys    bool                `json:"can_manage_keys"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/config", member).Body.Bytes(), &cfg)
	if !cfg.CanManageKeys || len(cfg.MemberKeyActions[team.ID]) != 2 {
		t.Fatalf("config %+v", cfg)
	}

	// Delegated: create in its team, with a team administrator's limits.
	created := adminProviderRequest(s, "POST", "/api/admin/keys", member, memberCSRF, keyBody(team.ID, "public"))
	var key struct {
		Key struct{ ID string } `json:"key"`
	}
	json.Unmarshal(created.Body.Bytes(), &key)
	if created.Code != 201 || key.Key.ID == "" {
		t.Fatal(created.Code, created.Body.String())
	}
	if g := adminProviderRequest(s, "POST", "/api/admin/keys", member, memberCSRF, keyBody(team.ID, "*")); g.Code != 403 {
		t.Fatal("member issued a wildcard key", g.Code)
	}
	if g := adminProviderRequest(s, "POST", "/api/admin/keys", member, memberCSRF, keyBody(other.ID, "public")); g.Code != 403 {
		t.Fatal("member issued a key in another team", g.Code)
	}
	// Not delegated: the member sees the key, so the refusal says why.
	if g := adminProviderRequest(s, "POST", "/api/admin/keys/"+key.Key.ID+"/rotate", member, memberCSRF, `{"version":0,"overlap_seconds":0,"expires_at":"`+time.Now().Add(48*time.Hour).UTC().Format(time.RFC3339)+`"}`); g.Code != 403 || !strings.Contains(g.Body.String(), "action_not_delegated") {
		t.Fatal("member rotated without delegation", g.Code, g.Body.String())
	}
	if g := adminProviderRequest(s, "DELETE", "/api/admin/keys/"+key.Key.ID, member, memberCSRF, ``); g.Code != 403 || !strings.Contains(g.Body.String(), "action_not_delegated") {
		t.Fatal("member deleted without delegation", g.Code, g.Body.String())
	}
	// The lead also delegates rotation; the member now rotates its key.
	adminProviderRequest(s, "PUT", "/api/v1/admin/teams/"+team.ID+"/member-permissions", lead, leadCSRF, `{"member_permissions":["keys:create","keys:revoke","keys:rotate"]}`)
	if g := adminProviderRequest(s, "POST", "/api/admin/keys/"+key.Key.ID+"/rotate", member, memberCSRF, `{"version":0,"overlap_seconds":0,"expires_at":"`+time.Now().Add(48*time.Hour).UTC().Format(time.RFC3339)+`"}`); g.Code != 200 && g.Code != 201 {
		t.Fatal("delegated rotation", g.Code, g.Body.String())
	}
	if g := adminProviderRequest(s, "POST", "/api/admin/keys/"+key.Key.ID+"/revoke", member, memberCSRF, ``); g.Code != 204 && g.Code != 200 {
		t.Fatal("delegated revoke", g.Code, g.Body.String())
	}

	// Each action is its own grant: revoking alone does not issue keys.
	adminProviderRequest(s, "PUT", "/api/v1/admin/teams/"+team.ID+"/member-permissions", lead, leadCSRF, `{"member_permissions":["keys:revoke"]}`)
	if g := adminProviderRequest(s, "POST", "/api/admin/keys", member, memberCSRF, keyBody(team.ID, "public")); g.Code != 403 || !strings.Contains(g.Body.String(), "action_not_delegated") {
		t.Fatal("revoke grant issued a key", g.Code, g.Body.String())
	}
	// Withdrawing the delegation closes it again at once.
	adminProviderRequest(s, "PUT", "/api/v1/admin/teams/"+team.ID+"/member-permissions", admin, csrf, `{"member_permissions":[]}`)
	if g := adminProviderRequest(s, "POST", "/api/admin/keys", member, memberCSRF, keyBody(team.ID, "public")); g.Code != 403 {
		t.Fatal("withdrawn delegation still issues keys", g.Code)
	}
	if g := adminGet(s, "/api/v1/admin/teams/"+other.ID+"/member-permissions", member); g.Code != 404 {
		t.Fatal("foreign team permissions readable", g.Code)
	}
}
