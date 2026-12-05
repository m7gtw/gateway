package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The all-teams view of an organization administrator's Usage. The
// console asks the usage routes for ?organization=<its own organization>
// and shows the total with the by-team ranking. Two organizations, two
// teams each: every administrator reads its own organization whole and
// nothing of the other, and a team role never reads an organization.
func TestOrganizationUsageTotalPostgres(t *testing.T) {
	l := newTenantLab(t, (&recordingUpstream{}).serve(t))
	ctx := context.Background()
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"usage_valuation", "analytics_export", "analytics_rollups", "budget_charge_reports"} {
			c.Features[f] = true
		}
	})
	acmeLabs, globexLabs := l.team("Acme labs", l.acme), l.team("Globex labs", l.globex)
	_, secret := l.user(`{"name":"Globex admin","role":"org_admin","organization_id":"` + l.globex + `"}`)
	globexAdmin, _ := l.login(secret)
	_, secret = l.user(`{"name":"Acme reader","role":"team_viewer","organization_id":"` + l.acme + `","team_ids":["` + acmeLabs + `"]}`)
	acmeViewer, _ := l.login(secret)

	at := time.Now().Add(-10 * time.Minute)
	serial := at.UnixNano()
	seed := func(team, organization string, n int) {
		t.Helper()
		for i := range n {
			serial++
			e := store.UsageEvent{At: at.Add(time.Duration(i) * time.Second), RequestID: fmt.Sprintf("org-usage-%s-%d", team, i), TraceID: fmt.Sprintf("%032x", serial), Principal: "seed", KeyID: "seed", Team: team, Organization: organization, Operation: "chat", Model: "public", Provider: "a", Status: 200, DurationMS: 100}
			in, out := int64(5), int64(3)
			e.InputTokens, e.OutputTokens = &in, &out
			if err := l.db.Record(ctx, e); err != nil {
				t.Fatal(err)
			}
		}
	}
	want := map[string]map[string]int64{
		l.acme:   {l.acmeTeam: 3, acmeLabs: 2},
		l.globex: {l.globTeam: 5, globexLabs: 7},
	}
	for organization, teams := range want {
		for team, n := range teams {
			seed(team, organization, int(n))
		}
	}
	days := "from=" + time.Now().UTC().AddDate(0, 0, -2).Format("2006-01-02") + "&to=" + time.Now().UTC().Format("2006-01-02")
	// Today's rollups, built from the rows above.
	today := time.Now().UTC().Truncate(24 * time.Hour)
	if err := l.db.BuildRollups(ctx, today.Add(-24*time.Hour), today); err != nil {
		t.Fatal(err)
	}
	rollupRequests := func(cookie, query string) (int, int64) {
		t.Helper()
		got := adminGet(l.s, "/api/admin/analytics/rollups?"+days+"&"+query, cookie)
		var v struct {
			Days []struct {
				Requests int64 `json:"requests"`
			} `json:"days"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &v)
		var n int64
		for _, d := range v.Days {
			n += d.Requests
		}
		return got.Code, n
	}
	window := "from=" + time.Now().Add(-time.Hour).UTC().Format(time.RFC3339) + "&to=" + time.Now().Add(30*time.Second).UTC().Format(time.RFC3339)

	// Each administrator: the organization's total and its teams, one row
	// each, with nothing of the other organization.
	for _, c := range []struct{ name, cookie, own, other string }{
		{"Acme's administrator", l.orgAdmin, l.acme, l.globex},
		{"Globex's administrator", globexAdmin, l.globex, l.acme},
	} {
		report := analyticsReport(t, l.s, "/api/admin/analytics?organization="+c.own+"&"+window, c.cookie)
		var total int64
		for _, n := range want[c.own] {
			total += n
		}
		if report.Summary.Requests != total || report.Summary.InputTokens != 5*total || report.Summary.OutputTokens != 3*total {
			t.Errorf("%s: the organization total is %+v, want %d requests", c.name, report.Summary, total)
		}
		if len(report.ByTeam) != len(want[c.own]) {
			t.Errorf("%s: %d teams in the breakdown, want %d: %+v", c.name, len(report.ByTeam), len(want[c.own]), report.ByTeam)
		}
		for _, row := range report.ByTeam {
			if n, ok := want[c.own][row.Name]; !ok || row.Requests != n {
				t.Errorf("%s: team %s with %d requests is not its own breakdown", c.name, row.Name, row.Requests)
			}
		}
		for _, e := range report.Recent {
			if _, ok := want[c.own][e.Team]; !ok {
				t.Errorf("%s: a recent request of team %s", c.name, e.Team)
			}
		}
		// The cost estimates and the CSV summary of the same selection.
		got := adminGet(l.s, "/api/admin/valuation?organization="+c.own+"&"+window, c.cookie)
		var valuation struct {
			Coverage struct {
				Events int64 `json:"events"`
			} `json:"coverage"`
			ByTeam []struct {
				Name string `json:"name"`
			} `json:"by_team"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &valuation) != nil || valuation.Coverage.Events != total {
			t.Errorf("%s: valuation %d, %d events, want %d: %s", c.name, got.Code, valuation.Coverage.Events, total, got.Body.String())
		}
		for _, row := range valuation.ByTeam {
			if _, ok := want[c.own][row.Name]; !ok {
				t.Errorf("%s: valuation lists team %s", c.name, row.Name)
			}
		}
		export := adminGet(l.s, "/api/admin/analytics/export?organization="+c.own+"&"+window, c.cookie)
		if export.Code != 200 {
			t.Errorf("%s: export %d %s", c.name, export.Code, export.Body.String())
		}
		for team := range want[c.other] {
			if strings.Contains(export.Body.String(), team) || strings.Contains(got.Body.String(), team) {
				t.Errorf("%s: an export or a valuation names team %s of the other organization", c.name, team)
			}
		}
		for team := range want[c.own] {
			if !strings.Contains(export.Body.String(), team) {
				t.Errorf("%s: the export misses its team %s", c.name, team)
			}
		}
		// The other organization, whole or through one of its teams.
		// The charge consistency report behind the cost estimates.
		if got := adminGet(l.s, "/api/admin/valuation/consistency?organization="+c.own+"&"+window, c.cookie); got.Code != 200 {
			t.Errorf("%s: its organization's charge consistency: %d %s", c.name, got.Code, got.Body.String())
		}
		for _, route := range []string{"/api/admin/analytics?" + window + "&", "/api/admin/valuation?" + window + "&", "/api/admin/valuation/consistency?" + window + "&", "/api/admin/analytics/export?" + window + "&", "/api/admin/analytics/rollups?" + days + "&"} {
			if got := adminGet(l.s, route+"organization="+c.other, c.cookie); got.Code != 403 || !strings.Contains(got.Body.String(), "organization_forbidden") {
				t.Errorf("%s read %s of the other organization: %d %s", c.name, route, got.Code, got.Body.String())
			}
		}
		// The daily rollups of its own organization add up to the same total.
		if code, n := rollupRequests(c.cookie, "organization="+c.own); code != 200 || n != total {
			t.Errorf("%s: its organization's rollups: %d, %d requests, want %d", c.name, code, n, total)
		}
		// A team of the other organization, named with its own organization
		// or alone (what the console sends for one team): nothing.
		for team := range want[c.other] {
			for _, query := range []string{"organization=" + c.own + "&team=" + team, "team=" + team} {
				report := analyticsReport(t, l.s, "/api/admin/analytics?"+query+"&"+window, c.cookie)
				if report.Summary.Requests != 0 || len(report.ByTeam) != 0 || len(report.Recent) != 0 {
					t.Errorf("%s read team %s of the other organization (%s): %+v", c.name, team, query, report.Summary)
				}
			}
		}
	}

	// A team role does not gain the organization: naming it is refused on
	// every route, and its own read stays its team's.
	for _, c := range []struct {
		name, cookie, team string
	}{
		{"a team administrator", l.acmeUser, l.acmeTeam},
		{"a team viewer", acmeViewer, acmeLabs},
	} {
		for _, organization := range []string{l.acme, l.globex} {
			// One refusal on every route, the rollups included: the role's
			// team is fixed, so it cannot also name an organization.
			for _, route := range []string{"/api/admin/analytics?" + window, "/api/admin/valuation?" + window, "/api/admin/valuation/consistency?" + window, "/api/admin/analytics/export?" + window, "/api/admin/analytics/rollups?" + days} {
				if got := adminGet(l.s, route+"&organization="+organization, c.cookie); got.Code != 400 || !strings.Contains(got.Body.String(), "invalid_filter") {
					t.Errorf("%s read %s of organization %s: %d %s", c.name, route, organization, got.Code, got.Body.String())
				}
			}
		}
		// Its own rollups stay its team's.
		if code, n := rollupRequests(c.cookie, ""); code != 200 || n != want[l.acme][c.team] {
			t.Errorf("%s: its own rollups: %d, %d requests, want %d", c.name, code, n, want[l.acme][c.team])
		}
		report := analyticsReport(t, l.s, "/api/admin/analytics?"+window, c.cookie)
		if report.Summary.Requests != want[l.acme][c.team] || len(report.ByTeam) != 1 || report.ByTeam[0].Name != c.team {
			t.Errorf("%s: its own read is %+v %+v", c.name, report.Summary, report.ByTeam)
		}
	}

	// A gateway-wide role names any organization, on the rollups as on the
	// totals: each answer is that organization's, and none is everything.
	for organization, teams := range want {
		var total int64
		for _, n := range teams {
			total += n
		}
		if report := analyticsReport(t, l.s, "/api/admin/analytics?organization="+organization+"&"+window, l.admin); report.Summary.Requests != total {
			t.Errorf("the global administrator's totals of %s: %d requests, want %d", organization, report.Summary.Requests, total)
		}
		if code, n := rollupRequests(l.admin, "organization="+organization); code != 200 || n != total {
			t.Errorf("the global administrator's rollups of %s: %d, %d requests, want %d", organization, code, n, total)
		}
	}
	for _, query := range []string{"organization=org:x", "organization=" + l.acme + "&team=" + l.acmeTeam} {
		for _, route := range []string{"/api/admin/analytics?" + window, "/api/admin/analytics/rollups?" + days} {
			if got := adminGet(l.s, route+"&"+query, l.admin); got.Code != 400 || !strings.Contains(got.Body.String(), "invalid_filter") {
				t.Errorf("the global administrator, %s on %s: %d %s", query, route, got.Code, got.Body.String())
			}
		}
	}
}
