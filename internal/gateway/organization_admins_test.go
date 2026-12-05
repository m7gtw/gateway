package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Multi-tenant mode with PostgreSQL: an organization admin does
// everything inside its organization and nothing outside it. Every route it
// can reach checks the stored organization of the target; a request naming
// another organization is refused; it cannot grant org_admin or a global role,
// edit itself, or reach tenant ceilings and gateway-wide settings.
func TestOrganizationAdminsPostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s, db, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	editLiveConfig(s, func(c *config.Config) {
		for _, flag := range []string{"organizations", "organization_management", "granular_rbac", "team_deletion", "audit_explorer"} {
			c.Features[flag] = true
		}
	})
	write := func(cookie, token, method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, cookie, token, body)
	}
	org := func(name string) string {
		got := write(admin, csrf, "POST", "/api/admin/organizations", `{"name":"`+name+`"}`)
		var o store.Organization
		json.Unmarshal(got.Body.Bytes(), &o)
		if got.Code != 201 {
			t.Fatal("organization", got.Code, got.Body.String())
		}
		return o.ID
	}
	team := func(name, orgID string) string {
		got := write(admin, csrf, "POST", "/api/admin/teams", `{"name":"`+name+`","organization_id":"`+orgID+`"}`)
		var tm store.Team
		json.Unmarshal(got.Body.Bytes(), &tm)
		if got.Code != 201 {
			t.Fatal("team", got.Code, got.Body.String())
		}
		return tm.ID
	}
	acme, globex := org("Acme"), org("Globex")
	acmeTeam, globexTeam := team("Acme team", acme), team("Globex team", globex)
	newUser := func(body string) (int, string, string) {
		got := write(admin, csrf, "POST", "/api/admin/users", body)
		var v struct {
			User   struct{ ID string } `json:"user"`
			Secret string              `json:"secret"`
		}
		json.Unmarshal(got.Body.Bytes(), &v)
		return got.Code, v.User.ID, v.Secret
	}
	loginAs := func(secret string) string {
		got := adminProviderRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+secret+`"}`)
		if got.Code != 200 {
			t.Fatal("login", got.Code, got.Body.String())
		}
		return got.Result().Cookies()[0].String()
	}

	// Single-tenant default: the role does not exist.
	if code, _, _ := newUser(`{"name":"Org admin","role":"org_admin","organization_id":"` + acme + `"}`); code != 400 {
		t.Fatal("org_admin with the flag off", code)
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["organization_admins"] = true })
	if code, _, _ := newUser(`{"name":"Org admin","role":"org_admin"}`); code != 400 {
		t.Fatal("org_admin without an organization", code)
	}
	if code, _, _ := newUser(`{"name":"Org admin","role":"org_admin","organization_id":"` + acme + `","team_ids":["` + acmeTeam + `"]}`); code != 400 {
		t.Fatal("org_admin with explicit teams", code)
	}
	code, orgAdminID, secret := newUser(`{"name":"Acme admin","role":"org_admin","organization_id":"` + acme + `"}`)
	if code != 201 {
		t.Fatal("create org admin", code)
	}
	_, globexUser, _ := newUser(`{"name":"Globex viewer","role":"team_viewer","team_ids":["` + globexTeam + `"],"organization_id":"` + globex + `"}`)
	_, globalViewer, _ := newUser(`{"name":"Global viewer","role":"viewer"}`)
	// A user of an organization may not hold another organization's team.
	if code, _, _ := newUser(`{"name":"Mixed","role":"team_viewer","team_ids":["` + globexTeam + `"],"organization_id":"` + acme + `"}`); code != 403 {
		t.Fatal("cross-organization membership", code)
	}
	oa := loginAs(secret)
	oaCSRF := strings.Split(oa, ".")[2]
	as := func(method, path, body string) *httptest.ResponseRecorder {
		return write(oa, oaCSRF, method, path, body)
	}

	session := adminGet(s, "/api/admin/session", oa)
	if session.Code != 200 || !strings.Contains(session.Body.String(), `"organization_id":"`+acme+`"`) || !strings.Contains(session.Body.String(), acmeTeam) || strings.Contains(session.Body.String(), globexTeam) {
		t.Fatal("org admin session", session.Code, session.Body.String())
	}

	// Teams: create in its organization only; others are not found.
	if got := as("POST", "/api/admin/teams", `{"name":"Acme second","organization_id":"`+globex+`"}`); got.Code != 403 {
		t.Fatal("team in another organization", got.Code, got.Body.String())
	}
	created := as("POST", "/api/admin/teams", `{"name":"Acme second"}`)
	var second store.Team
	json.Unmarshal(created.Body.Bytes(), &second)
	if created.Code != 201 || second.OrganizationID != acme {
		t.Fatal("team in own organization", created.Code, created.Body.String())
	}
	if got := as("PUT", "/api/admin/teams/"+globexTeam, `{"name":"Taken","version":0}`); got.Code != 404 {
		t.Fatal("rename another organization's team", got.Code)
	}
	if got := as("DELETE", "/api/admin/teams/"+globexTeam, ""); got.Code != 404 {
		t.Fatal("delete another organization's team", got.Code)
	}
	if got := as("PUT", "/api/admin/teams/"+second.ID, `{"name":"Acme renamed","version":`+itoa64(second.Version)+`}`); got.Code != 200 {
		t.Fatal("rename own team", got.Code, got.Body.String())
	}

	// Users: team-scoped roles in its own teams only.
	for body, why := range map[string]string{
		`{"name":"Bad one","role":"team_viewer","team_ids":["` + globexTeam + `"]}`:                                   "another organization's team",
		`{"name":"Bad two","role":"admin"}`:                                                                           "global admin",
		`{"name":"Bad three","role":"viewer"}`:                                                                        "global viewer",
		`{"name":"Bad four","role":"org_admin","organization_id":"` + acme + `"}`:                                     "another org admin",
		`{"name":"Bad five","role":"team_viewer","team_ids":["` + acmeTeam + `"],"organization_id":"` + globex + `"}`: "naming another organization",
	} {
		if got := as("POST", "/api/admin/users", body); got.Code != 403 {
			t.Fatal(why, got.Code, got.Body.String())
		}
	}
	member := as("POST", "/api/admin/users", `{"name":"Acme member","role":"team_viewer","team_ids":["`+acmeTeam+`"]}`)
	var memberUser struct {
		User store.ConsoleUser `json:"user"`
	}
	json.Unmarshal(member.Body.Bytes(), &memberUser)
	if member.Code != 201 || memberUser.User.OrganizationID != acme {
		t.Fatal("create own user", member.Code, member.Body.String())
	}
	list := adminGet(s, "/api/admin/users", oa)
	if list.Code != 200 || !strings.Contains(list.Body.String(), memberUser.User.ID) || strings.Contains(list.Body.String(), globexUser) || strings.Contains(list.Body.String(), globalViewer) {
		t.Fatal("user list scope", list.Code, list.Body.String())
	}
	update := func(id, body string) int { return as("PUT", "/api/admin/users/"+id, body).Code }
	if code := update(globexUser, `{"version":0,"name":"Taken","role":"team_viewer","team_ids":["`+acmeTeam+`"]}`); code != 404 {
		t.Fatal("edit another organization's user", code)
	}
	if code := update(globalViewer, `{"version":0,"name":"Taken","role":"team_viewer","team_ids":["`+acmeTeam+`"]}`); code != 404 {
		t.Fatal("claim a gateway-wide user", code)
	}
	if code := update(orgAdminID, `{"version":0,"name":"Me","role":"team_admin","team_ids":["`+acmeTeam+`"]}`); code != 403 {
		t.Fatal("edit itself", code)
	}
	if code := update(memberUser.User.ID, `{"version":`+itoa64(memberUser.User.Version)+`,"name":"Promoted","role":"admin"}`); code != 403 {
		t.Fatal("promote to admin", code)
	}
	if code := update(memberUser.User.ID, `{"version":`+itoa64(memberUser.User.Version)+`,"name":"Moved","role":"team_viewer","team_ids":["`+globexTeam+`"]}`); code != 403 {
		t.Fatal("move into another organization's team", code)
	}
	if code := update(memberUser.User.ID, `{"version":`+itoa64(memberUser.User.Version)+`,"name":"Acme admin two","role":"team_admin","team_ids":["`+acmeTeam+`","`+second.ID+`"]}`); code != 200 {
		t.Fatal("edit own user", code)
	}
	if got := as("DELETE", "/api/admin/users/"+globexUser, ""); got.Code != 404 {
		t.Fatal("disable another organization's user", got.Code)
	}
	if got := as("DELETE", "/api/admin/users/"+orgAdminID, ""); got.Code != 403 {
		t.Fatal("disable itself", got.Code)
	}

	// Keys follow the team administrator rules on the organization's teams.
	key := func(teamID string) int {
		return as("POST", "/api/admin/keys", `{"alias":"acme-key","kind":"service_account","principal":"svc","team":"`+teamID+`","allowed_models":["public"],"scopes":["route:chat"]}`).Code
	}
	if code := key(globexTeam); code != 403 {
		t.Fatal("key in another organization", code)
	}
	if code := key(acmeTeam); code != 201 {
		t.Fatal("key in own organization", code, as("POST", "/api/admin/keys", `{"alias":"acme-key","kind":"service_account","principal":"svc","team":"`+acmeTeam+`","allowed_models":["public"],"scopes":["route:chat"]}`).Body.String())
	}

	// Audit: only this organization's identity events, no control events.
	audit := adminGet(s, "/api/admin/audit?limit=100", oa)
	if audit.Code != 200 || !strings.Contains(audit.Body.String(), memberUser.User.ID) || strings.Contains(audit.Body.String(), globexUser) || strings.Contains(audit.Body.String(), globexTeam) || strings.Contains(audit.Body.String(), `"source":"control"`) {
		t.Fatal("audit scope", audit.Code, audit.Body.String())
	}

	// Ceilings, tenants and gateway-wide settings stay with the global admin.
	for _, call := range []struct{ method, path, body string }{
		{"GET", "/api/admin/organizations", ""},
		{"POST", "/api/admin/organizations", `{"name":"Mine"}`},
		{"PUT", "/api/admin/organizations/" + acme, `{"name":"Acme","allowed_models":["public"],"version":0}`},
		{"PUT", "/api/admin/teams/" + acmeTeam + "/organization", `{"organization_id":"` + globex + `","version":0}`},
		{"GET", "/api/admin/invitation-email", ""},
		{"POST", "/api/admin/invitation-email/test", `{"to":"ops@example.com"}`},
		{"PUT", "/api/admin/features/console_users", `{"enabled":false}`},
		{"GET", "/api/admin/audit/export", ""},
		{"GET", "/api/admin/custom-roles", ""},
		{"GET", "/api/admin/idp-team-sync", ""},
	} {
		if got := as(call.method, call.path, call.body); got.Code != 403 {
			t.Fatal("global action reached", call.method, call.path, got.Code)
		}
	}

	// Turning the mode off ends the org admin's session.
	editLiveConfig(s, func(c *config.Config) { c.Features["organization_admins"] = false })
	if got := adminGet(s, "/api/admin/session", oa); got.Code == 200 && strings.Contains(got.Body.String(), `"authenticated":true`) {
		t.Fatal("org admin session survived the flag", got.Code, got.Body.String())
	}
	// Single-tenant global admin behavior is unchanged.
	if got := adminGet(s, "/api/admin/users", admin); got.Code != 200 || !strings.Contains(got.Body.String(), globexUser) {
		t.Fatal("global admin list", got.Code)
	}
	_ = db
}
