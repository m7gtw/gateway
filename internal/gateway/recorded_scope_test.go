package gateway

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// recordedScope decides which recorded usage a session reads. An
// organization administrator reads through its organization and nothing
// else; every other session keeps the team scope; feature plans stay a
// team's right.
func TestRecordedScope(t *testing.T) {
	tenants := &config.Config{Features: map[string]bool{"organizations": true, "organization_admins": true}}
	single := &config.Config{Features: map[string]bool{"organizations": true}}
	orgAdmin := adminSession{Role: "team_admin", OrganizationID: "acme", TeamIDs: []string{"alpha", "beta"}}
	teamRole := adminSession{Role: "team_admin", TeamIDs: []string{"alpha"}}
	global := adminSession{Role: "admin"}
	// plans: the session as feature plans leave it (beta's plan lacks the
	// route's feature, so only alpha is left).
	plans := func(s adminSession) adminSession { s.TeamIDs = []string{"alpha"}; return s }
	for _, c := range []struct {
		name    string
		c       *config.Config
		session adminSession
		query   string
		plans   bool
		code    int
		want    string
		// organizationPlan: the organization's own plan includes the
		// route; dropped: a team of now was left out by its plan.
		organizationPlan, dropped bool
	}{
		{"the organization's plan: a team that left", tenants, orgAdmin, "team=gone", true, 200, store.RecordedTeamFilter("acme", "gone"), true, false},
		{"the organization's plan: the whole organization", tenants, orgAdmin, "organization=acme", true, 200, store.OrganizationTeamFilter("acme"), true, false},
		{"the organization's plan, a team of now left out: a team that left", tenants, plans(orgAdmin), "team=gone", true, 200, store.RecordedTeamFilter("acme", "gone"), true, true},
		{"the organization's plan, a team of now left out: that team stays out", tenants, plans(orgAdmin), "team=beta", true, 403, "", true, true},
		{"the organization's plan, a team of now left out: the whole organization", tenants, plans(orgAdmin), "organization=acme", true, 403, "", true, true},
		{"its first team when none is named", tenants, orgAdmin, "", false, 200, store.RecordedTeamFilter("acme", "alpha"), false, false},
		{"one of its teams", tenants, orgAdmin, "team=beta", false, 200, store.RecordedTeamFilter("acme", "beta"), false, false},
		{"a team that left, or was never there: only its organization's rows", tenants, orgAdmin, "team=gone", false, 200, store.RecordedTeamFilter("acme", "gone"), false, false},
		{"its whole organization", tenants, orgAdmin, "organization=acme", false, 200, store.OrganizationTeamFilter("acme"), false, false},
		{"its organization and a team", tenants, orgAdmin, "organization=acme&team=gone", false, 200, store.RecordedTeamFilter("acme", "gone"), false, false},
		{"another organization", tenants, orgAdmin, "organization=globex", false, 403, "", false, false},
		{"another organization and its own team", tenants, orgAdmin, "organization=globex&team=alpha", false, 403, "", false, false},
		{"two organizations", tenants, orgAdmin, "organization=acme&organization=globex", false, 403, "", false, false},
		{"a team value shaped like a filter", tenants, orgAdmin, "team=org:globex", false, 400, "", false, false},
		{"a team value with a separator", tenants, orgAdmin, "team=alpha/globex", false, 400, "", false, false},
		{"two teams", tenants, orgAdmin, "team=alpha&team=beta", false, 400, "", false, false},
		{"no team at all: its organization", tenants, adminSession{Role: "team_admin", OrganizationID: "acme"}, "", false, 200, store.OrganizationTeamFilter("acme"), false, false},
		{"feature plans: a team whose plan includes the route", tenants, plans(orgAdmin), "team=alpha", true, 200, store.RecordedTeamFilter("acme", "alpha"), false, false},
		{"feature plans: a team whose plan leaves it out", tenants, plans(orgAdmin), "team=beta", true, 403, "", false, false},
		{"feature plans: a team that left", tenants, plans(orgAdmin), "team=gone", true, 403, "", false, false},
		{"feature plans: the whole organization", tenants, plans(orgAdmin), "organization=acme", true, 403, "", false, false},
		{"feature plans: no team named", tenants, plans(orgAdmin), "", true, 200, store.RecordedTeamFilter("acme", "alpha"), false, false},
		{"a team role: its team", tenants, teamRole, "", false, 200, "alpha", false, false},
		{"a team role: another team", tenants, teamRole, "team=gone", false, 403, "", false, false},
		{"a team role: a filter value", tenants, teamRole, "team=org:acme", false, 403, "", false, false},
		{"a global role: the team as named", tenants, global, "team=gone", false, 200, "gone", false, false},
		{"a global role: no team", tenants, global, "", false, 200, "", false, false},
		{"multi-tenant mode off: the session's teams only", single, orgAdmin, "team=gone", false, 403, "", false, false},
	} {
		r := httptest.NewRequest("GET", "/api/admin/analytics?"+c.query, nil)
		if c.plans {
			r = r.WithContext(context.WithValue(r.Context(), scopedFeatureKey{}, &scopedFeatureRights{teams: map[string]map[string]bool{}, organizationReads: c.organizationPlan, teamsDropped: c.organizationPlan && c.dropped, dropped: droppedTeams(c.dropped)}))
		}
		w := httptest.NewRecorder()
		got, ok := recordedScope(w, r, c.c, c.session)
		if code := w.Code; ok != (c.code == 200) || code != c.code || ok && got != c.want {
			t.Errorf("%s: filter %q, status %d (want %q, %d)", c.name, got, code, c.want, c.code)
		}
	}
}

func droppedTeams(dropped bool) []string {
	if dropped {
		return []string{"beta"}
	}
	return nil
}

// The helpers that decide what a session reads of a team it names, and of
// captured content, when it reads through its organization.
func TestOrganizationReaderScopes(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"organizations": true, "organization_admins": true}}
	admin := adminSession{Role: "team_admin", UserID: "usr_a", OrganizationID: "acme", TeamIDs: []string{"alpha"}, AdminTeamIDs: []string{"alpha"}, OrganizationReads: true, OrganizationWhole: true, PlanDroppedTeams: []string{"beta"}}
	member := adminSession{Role: "team_admin", UserID: "usr_m", TeamIDs: []string{"alpha"}, AdminTeamIDs: []string{"alpha"}}
	for name, got := range map[string]bool{
		"a team of the session":                              equalScope(readerTeamScope(admin, "alpha"))("alpha"),
		"a team that left: its rows of the organization":     equalScope(readerTeamScope(admin, "gone"))(store.OrganizationTeamScope("acme", "gone")),
		"a team of now its plan left out":                    equalScope(readerTeamScope(admin, "beta"))(),
		"a filter-shaped team":                               equalScope(readerTeamScope(admin, "org:globex"))(),
		"a team role naming another team":                    equalScope(readerTeamScope(member, "gone"))(),
		"the whole scope holds the organization":             strings.Join(readerScope(admin), ",") == "alpha,"+store.OrganizationScope("acme"),
		"a team role's scope is its teams":                   strings.Join(readerScope(member), ",") == "alpha",
		"a record of a team outside a team role: nothing":    len(recordScope(member, "gone")) == 0,
		"an evaluation scope without the organization entry": equalScope(evalScopeNamed(evaltypes.Scope{Teams: []string{"alpha"}}, admin, "gone"))(),
		"an evaluation scope with it":                        equalScope(evalScopeNamed(evaltypes.Scope{Teams: readerScope(admin)}, admin, "gone"))(store.OrganizationTeamScope("acme", "gone")),
		"an evaluation scope a plan narrowed, a team of now": equalScope(evalScopeNamed(evaltypes.Scope{Teams: []string{store.OrganizationScope("acme")}}, admin, "alpha"))(),
		"an evaluation scope, a filter-shaped team":          equalScope(evalScopeNamed(evaltypes.Scope{Teams: readerScope(admin)}, admin, store.OrganizationScope("acme")))(),
	} {
		if !got {
			t.Errorf("%s: wrong scope", name)
		}
	}
	// Content. The organization administrator holds its role's content
	// permissions over what was recorded in its organization; a
	// content:read grant for a team outside the session gives nothing and
	// never puts that team in the list as a team.
	grant := &store.ContentReader{UserID: "usr_a", Teams: []string{"gone", "alpha"}}
	if a := contentAccessFor(c, admin, grant, "gone"); a != contentAccessFor(c, admin, nil, "gone") || !a.Structure {
		t.Errorf("a grant for a team outside the session changed what is read of it: %+v", a)
	}
	_, teams := contentTeams(c, admin, grant, contentAccess.Content)
	if strings.Join(teams, ",") != "alpha,"+store.OrganizationScope("acme") {
		t.Errorf("the content scope of an organization administrator with a grant: %v", teams)
	}
	memberGrant := &store.ContentReader{UserID: "usr_m", Teams: []string{"gone"}}
	if a := contentAccessFor(c, member, memberGrant, "gone"); a.Any() {
		t.Errorf("a team role reads content of a team outside it through a grant: %+v", a)
	}
	if _, teams := contentTeams(c, member, memberGrant, func(a contentAccess) bool { return a.Structure }); strings.Join(teams, ",") != "alpha" {
		t.Errorf("the content scope of a team role: %v", teams)
	}

	// A plan right that leaves a team of now out also ends the whole
	// organization for that right; one departed team's rows stay.
	r := httptest.NewRequest("GET", "/api/admin/analytics/query", nil)
	right := tenantPlanRight(t)
	r = r.WithContext(context.WithValue(r.Context(), scopedFeatureKey{}, &scopedFeatureRights{teams: map[string]map[string]bool{"alpha": {right: true}}, organization: map[string]bool{right: true}}))
	in := []string{"alpha", "beta", store.OrganizationScope("acme"), store.OrganizationTeamScope("acme", "gone")}
	if got := strings.Join(teamsWithRight(r, in, right), ","); got != "alpha,"+store.OrganizationTeamScope("acme", "gone") {
		t.Errorf("a right one team lacks: %s", got)
	}
	if got := strings.Join(teamsWithRight(r, []string{"alpha", store.OrganizationScope("acme")}, right), ","); got != "alpha,"+store.OrganizationScope("acme") {
		t.Errorf("a right every team holds: %s", got)
	}
}

func equalScope(got []string, _ bool) func(want ...string) bool {
	return func(want ...string) bool { return strings.Join(got, ",") == strings.Join(want, ",") }
}

// tenantPlanRight is some right that feature plans treat as a team's.
func tenantPlanRight(t *testing.T) string {
	t.Helper()
	for _, f := range config.FeaturePlanCatalog() {
		if config.TenantPlanFeature(f.ID) {
			return f.ID
		}
	}
	t.Fatal("no tenant plan feature")
	return ""
}
