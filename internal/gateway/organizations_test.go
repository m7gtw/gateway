package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// phase 1: every team has an organization, the organization model
// ceiling applies on the next request, and logs/analytics filter by it.
func TestOrganizationsPostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s, db, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	ctx := context.Background()
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	var legacy store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Legacy team"}`).Body.Bytes(), &legacy)
	if got := adminGet(s, "/api/admin/organizations", admin); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	c := s.config.Load()
	c.Features["organizations"] = true
	if got := write("POST", "/api/admin/organizations", `{"name":"Acme"}`); got.Code != 404 {
		t.Fatal("writes need organization_management", got.Code)
	}
	c.Features["organization_management"] = true

	// Migration: the team that existed before belongs to org_default.
	teams, _ := db.ListTeams(ctx)
	for _, team := range teams {
		if team.OrganizationID != config.DefaultOrganizationID {
			t.Fatalf("team %s outside the default organization: %q", team.ID, team.OrganizationID)
		}
	}
	created := write("POST", "/api/admin/organizations", `{"name":"Acme","allowed_models":["public"]}`)
	var acme store.Organization
	json.Unmarshal(created.Body.Bytes(), &acme)
	if created.Code != 201 || !acme.Restricted || len(acme.AllowedModels) != 1 || !strings.HasPrefix(acme.ID, "org_") {
		t.Fatal(created.Code, created.Body)
	}
	for body, why := range map[string]string{
		`{"name":"acme"}`: "duplicate name (case-insensitive)",
		`{"name":"X","allowed_models":["missing"]}`: "unknown model in ceiling",
		`{"name":" padded"}`:                        "invalid name",
		`{"name":"Y","allowed_models":["*"]}`:       "wildcard is not a ceiling",
		`{"name":"Z","source":"yaml"}`:              "unknown field",
	} {
		if got := write("POST", "/api/admin/organizations", body); got.Code != 400 && got.Code != 409 {
			t.Fatalf("%s accepted: %d %s", why, got.Code, got.Body)
		}
	}
	teamResp := write("POST", "/api/admin/teams", `{"name":"Acme ops","organization_id":"`+acme.ID+`"}`)
	var team store.Team
	json.Unmarshal(teamResp.Body.Bytes(), &team)
	if teamResp.Code != 201 || team.OrganizationID != acme.ID {
		t.Fatal(teamResp.Code, teamResp.Body)
	}
	if got := write("POST", "/api/admin/teams", `{"name":"Ghost","organization_id":"org_missing"}`); got.Code != 404 {
		t.Fatal("team in unknown organization", got.Code)
	}
	keyResp := write("POST", "/api/admin/keys", `{"alias":"acme","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["public"],"scopes":["route:chat"]}`)
	var key struct{ Secret string }
	json.Unmarshal(keyResp.Body.Bytes(), &key)
	chat := `{"model":"public","messages":[{"role":"user","content":"hi"}]}`
	if got := call(s, "POST", "/v1/chat/completions", key.Secret, chat); got.Code != 200 {
		t.Fatal("model inside the ceiling", got.Code, got.Body)
	}
	// Removing the model from the organization denies the very next request.
	if got := write("PUT", "/api/admin/organizations/"+acme.ID, `{"name":"Acme","allowed_models":[],"version":0}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body)
	}
	if got := call(s, "POST", "/v1/chat/completions", key.Secret, chat); got.Code == 200 {
		t.Fatal("organization ceiling ignored")
	}
	if got := write("PUT", "/api/admin/organizations/"+acme.ID, `{"name":"Acme","version":0}`); got.Code != 409 {
		t.Fatal("stale version accepted", got.Code)
	}
	// Moving the team to an unrestricted organization restores access.
	if got := write("PUT", "/api/admin/teams/"+team.ID+"/organization", `{"organization_id":"org_default","version":0}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body)
	}
	if got := call(s, "POST", "/v1/chat/completions", key.Secret, chat); got.Code != 200 {
		t.Fatal("team moved out of the restricted organization", got.Code)
	}
	if got := write("PUT", "/api/admin/teams/"+team.ID+"/organization", `{"organization_id":"`+acme.ID+`","version":0}`); got.Code != 409 {
		t.Fatal("stale team version accepted", got.Code)
	}
	if got := write("PUT", "/api/admin/teams/"+team.ID+"/organization", `{"organization_id":"`+acme.ID+`","version":1}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body)
	}
	if got := write("DELETE", "/api/admin/organizations/org_default", `{"version":0}`); got.Code != 409 || !strings.Contains(got.Body.String(), "organization_protected") {
		t.Fatal("default organization deleted", got.Code, got.Body)
	}
	if got := write("DELETE", "/api/admin/organizations/"+acme.ID, `{"version":1}`); got.Code != 409 || !strings.Contains(got.Body.String(), "organization_in_use") {
		t.Fatal("organization with teams deleted", got.Code, got.Body)
	}

	// Logs and analytics: the organization filter sees only its teams.
	legacyKey := write("POST", "/api/admin/keys", `{"alias":"legacy","kind":"service_account","principal":"svc2","team":"`+legacy.ID+`","allowed_models":["public"],"scopes":["route:chat"]}`)
	var lk struct{ Secret string }
	json.Unmarshal(legacyKey.Body.Bytes(), &lk)
	if got := call(s, "POST", "/v1/chat/completions", lk.Secret, chat); got.Code != 200 {
		t.Fatal(got.Code)
	}
	window := "from=" + time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	var page struct{ Items []store.UsageEvent }
	json.Unmarshal(adminGet(s, "/api/admin/logs?"+window+"&organization="+acme.ID, admin).Body.Bytes(), &page)
	if len(page.Items) == 0 {
		t.Fatal("organization logs empty")
	}
	for _, e := range page.Items {
		if e.Team != team.ID {
			t.Fatalf("event of team %s leaked into organization %s", e.Team, acme.ID)
		}
	}
	var report store.Report
	json.Unmarshal(adminGet(s, "/api/admin/analytics?"+window+"&organization=org_default", admin).Body.Bytes(), &report)
	// The team made one request while it was in the default organization
	// (between its two moves): that request stays there, and nothing else
	// the team did is counted for it.
	inDefault := int64(0)
	for _, b := range report.ByTeam {
		if b.Name == team.ID {
			inDefault = b.Requests
		}
	}
	if inDefault != 1 {
		t.Fatal("the default organization does not hold exactly the request the team made while in it", inDefault)
	}
	var acmeReport store.Report
	json.Unmarshal(adminGet(s, "/api/admin/analytics?"+window+"&organization="+acme.ID, admin).Body.Bytes(), &acmeReport)
	if len(acmeReport.ByTeam) != 1 || acmeReport.ByTeam[0].Name != team.ID || acmeReport.Summary.Requests != int64(len(page.Items)) {
		t.Fatal("the organization's analytics do not count the requests its log lists", acmeReport.ByTeam, acmeReport.Summary.Requests, len(page.Items))
	}
	for _, scope := range []struct {
		team  string
		count int
	}{{team.ID, len(page.Items)}, {legacy.ID, 0}} {
		got := adminGet(s, "/api/admin/logs?"+window+"&organization="+acme.ID+"&team="+scope.team, admin)
		var filtered store.LogPage
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &filtered) != nil || len(filtered.Items) != scope.count {
			t.Fatalf("organization/team intersection for %s: %d %s", scope.team, got.Code, got.Body.String())
		}
		for _, item := range filtered.Items {
			if item.Team != scope.team || item.Organization != acme.ID {
				t.Fatalf("organization/team intersection leaked an event: %+v", item)
			}
		}
	}
	if got := adminGet(s, "/api/admin/analytics?"+window+"&organization=org:x", admin); got.Code != 400 {
		t.Fatal("malformed organization filter", got.Code)
	}

	// Viewers read organizations but never write them.
	_, viewer := namedConsoleUser(t, s, admin, csrf, "viewer")
	viewerCSRF := strings.Split(viewer, ".")[2]
	if got := adminGet(s, "/api/admin/organizations", viewer); got.Code != 200 {
		t.Fatal("viewer read", got.Code)
	}
	if got := adminProviderRequest(s, "POST", "/api/admin/organizations", viewer, viewerCSRF, `{"name":"Viewer org"}`); got.Code != 403 {
		t.Fatal("viewer created an organization", got.Code)
	}

	// YAML organizations are applied at boot and read-only in the console.
	if err := db.EnsureDeclaredOrganizations(ctx, []config.Organization{{ID: "platform-org", Name: "Platform", Teams: []string{legacy.ID}}}); err != nil {
		t.Fatal(err)
	}
	if got := write("PUT", "/api/admin/organizations/platform-org", `{"name":"Renamed","version":0}`); got.Code != 409 || !strings.Contains(got.Body.String(), "organization_declared") {
		t.Fatal("declared organization edited", got.Code, got.Body)
	}
	teams, _ = db.ListTeams(ctx)
	for _, tm := range teams {
		if tm.ID == legacy.ID && tm.OrganizationID != "platform-org" {
			t.Fatal("declared team assignment not applied", tm.OrganizationID)
		}
		if tm.ID == legacy.ID {
			// Moving it from the console would be undone at the next boot.
			if got := write("PUT", "/api/admin/teams/"+legacy.ID+"/organization", `{"organization_id":"org_default","version":`+fmt.Sprint(tm.Version)+`}`); got.Code != 409 || !strings.Contains(got.Body.String(), "organization_declared") {
				t.Fatal("declared team moved", got.Code, got.Body)
			}
		}
	}
	// After its teams move out, an organization can be deleted.
	if got := write("PUT", "/api/admin/teams/"+team.ID+"/organization", `{"organization_id":"org_default","version":2}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body)
	}
	if got := write("DELETE", "/api/admin/organizations/"+acme.ID, `{"version":1}`); got.Code != 204 {
		t.Fatal(got.Code, got.Body)
	}
}

func TestOrganizationConfigValidation(t *testing.T) {
	aliases := map[string]bool{"known": true}
	c := &config.Config{Features: map[string]bool{"organizations": true, "team_management": true}, Storage: config.Storage{DatabaseURLEnv: "X"}}
	if err := c.ValidateOrganizationModels([]string{"known"}, aliases); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]string{{"missing"}, {"known", "known"}, {"*"}} {
		if c.ValidateOrganizationModels(bad, aliases) == nil {
			t.Fatal("invalid ceiling accepted", bad)
		}
	}
}
