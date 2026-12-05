package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
)

// Feature plans and a team that left, from the request to the console
// read. What the team recorded in an organization is governed by that
// organization's plan as it is now, never by the team's plan (another
// organization's by then) nor by the plan of a team still there:
//
//   - with the organization's plan, its administrator reads the rows the
//     team recorded there, and none recorded since;
//   - without one (organization plans off, or no binding) that path is
//     closed, while a team still in the organization is read under its
//     own plan;
//   - a team of now whose plan lacks the route stays out, and that does
//     not close the path to the team that left.
func TestMovedTeamFeaturePlansPostgres(t *testing.T)           { runMovedTeamFeaturePlans(t, false) }
func TestMovedTeamFeaturePlansPostgresClickHouse(t *testing.T) { runMovedTeamFeaturePlans(t, true) }

func runMovedTeamFeaturePlans(t *testing.T, analyticsStore bool) {
	l := newLadderLab(t, analyticsStore)
	team, token := l.team("Movable", l.acme), "gw_movable_token_with_enough_entropy_"+corekit.RandomHex(8)
	hash := sha256.Sum256([]byte(token))
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"evals", "evals_public_api", traceExplorerFlag, corekit.TraceQueryFlag, "usage_analytics", "request_logs"} {
			c.Features[f] = true
		}
		c.Keys = append(c.Keys, config.Key{ID: "movable", Principal: "movable-app", Kind: "service_account", Team: team, SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*", "scores:write"}})
	})
	call := func(tok, path, id, body string) {
		t.Helper()
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+tok)
		r.Header.Set("Content-Type", "application/json")
		if id != "" {
			r.Header.Set("X-Request-Id", id)
		}
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		if w.Code != 200 && w.Code != 201 {
			t.Fatal(path, id, w.Code, w.Body.String())
		}
	}
	record := func(tok, request string) {
		t.Helper()
		call(tok, "/v1/chat/completions", request, l.chatBody("a question", nil, "", false))
		l.waitFor("the usage event of "+request, func() bool {
			return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id=$1`, request) == 1
		})
		l.waitFor("the spans of "+request, func() bool {
			_, _, _, err := l.s.traceOfRequest(t.Context(), request, nil)
			return err == nil
		})
	}
	// With plans still off: one request of the team in each organization,
	// one of a team that stays in Acme, and a result on the earlier one.
	record(token, "plan-before")
	editLiveConfig(l.s, func(c *config.Config) {
		for i := range c.Keys {
			if c.Keys[i].ID == "test" {
				c.Keys[i].Scopes = append(c.Keys[i].Scopes, "scores:write")
			}
		}
	})
	call(token, "/v1/scores", "", `{"name":"quality","metric_type":"score","value":0.5,"assessment":"pass","request_id":"plan-before"}`)
	record(testToken, "plan-stays")
	call(testToken, "/v1/scores", "", `{"name":"quality","metric_type":"score","value":0.5,"assessment":"pass","request_id":"plan-stays"}`)
	if got := l.asAdmin("PUT", "/api/admin/teams/"+team+"/organization", `{"organization_id":"`+l.globex+`","version":`+l.teamVersion(team)+`}`); got.Code != 200 {
		t.Fatal("move", got.Code, got.Body.String())
	}
	record(token, "plan-after")

	// Everything but evaluation results: a feature the routes below do not
	// need themselves, which narrows what they show of evaluation.
	withoutResults := []string{}
	for _, right := range config.EntitlementRights() {
		if right != evaltypes.EvaluationResultsFlag {
			withoutResults = append(withoutResults, right)
		}
	}
	// plans sets the feature plans: the organization's binding (none when
	// organization is ""), and the plan of the team that stays in Acme.
	plans := func(organizationPlans bool, organization, stays string) {
		t.Helper()
		editLiveConfig(l.s, func(c *config.Config) {
			c.Features["plan_entitlements"] = true
			c.Features["feature_plan_entitlements"] = true
			c.Features["organization_plan_entitlements"] = organizationPlans
			p := config.PlanEntitlementsConfig{
				Plans: []config.EntitlementPlan{{ID: "full", Name: "Full", Rights: config.EntitlementRights()}, {ID: "bare", Name: "Bare", Rights: []string{"mcp_execution"}}, {ID: "no-results", Name: "No results", Rights: withoutResults}},
				// The team that left carries the bare plan in its new
				// organization: its plan must not decide what the former
				// organization reads.
				TeamBindings: []config.TeamPlanBinding{{TeamID: l.acmeTeam, PlanID: stays}, {TeamID: team, PlanID: "bare"}, {TeamID: l.globTeam, PlanID: "full"}},
			}
			if organization != "" {
				p.OrganizationBindings = []config.OrganizationPlanBinding{{OrganizationID: l.acme, PlanID: organization}, {OrganizationID: l.globex, PlanID: "full"}}
			}
			c.PlanEntitlements = p
		})
		if err := l.s.RefreshControl(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	routes := []struct {
		name string
		path func(team string) string
	}{
		{"request log", func(team string) string { return "/api/v1/admin/logs?team=" + team }},
		{"analytics", func(team string) string { return "/api/v1/admin/analytics?team=" + team }},
		{"request by its ID", func(team string) string {
			return "/api/v1/admin/requests/" + map[string]string{team: "plan-before", l.acmeTeam: "plan-stays"}[team]
		}},
		{"explorer traces", func(string) string { return "/api/v1/admin/traces?" + q("traces", "request_id:plan-*") }},
		{"evaluation results", func(string) string { return "/api/v1/admin/evaluations?limit=200" }},
	}
	// reads says what the organization's administrator gets of the team
	// that left (departed) and of the team that stays (stays) on a route.
	reads := func(path func(string) string) (departed, later, stays bool, raw string) {
		a := adminGet(l.s, path(team), l.orgAdmin)
		b := adminGet(l.s, path(l.acmeTeam), l.orgAdmin)
		return a.Code == 200 && strings.Contains(a.Body.String(), "plan-before"), strings.Contains(a.Body.String(), "plan-after") || strings.Contains(b.Body.String(), "plan-after"),
			b.Code == 200 && strings.Contains(b.Body.String(), "plan-stays"), a.Body.String() + "\n" + b.Body.String()
	}
	for _, c := range []struct {
		name                    string
		organizationPlans       bool
		organization, staysPlan string
		departed, stays         bool
	}{
		{"the organization's plan includes the route", true, "full", "full", true, true},
		{"organization plans are off", false, "", "full", false, true},
		// No binding is no ceiling for a team of now, and no plan to read
		// a team that left under.
		{"the organization has no plan", true, "", "full", false, true},
		{"the organization's plan lacks the route", true, "bare", "full", false, false},
		{"a team of now has a plan without the route", true, "full", "bare", true, false},
	} {
		plans(c.organizationPlans, c.organization, c.staysPlan)
		for _, route := range routes {
			departed, later, stays, raw := reads(route.path)
			if later {
				t.Errorf("%s, %s: the former organization's administrator reads what the team recorded after it left: %s", c.name, route.name, raw)
			}
			if departed != c.departed {
				t.Errorf("%s, %s: reads what the team that left recorded there: %t, want %t: %s", c.name, route.name, departed, c.departed, raw)
			}
			if stays != c.stays {
				t.Errorf("%s, %s: reads the team that stays: %t, want %t: %s", c.name, route.name, stays, c.stays, raw)
			}
		}
		// A team role of the former organization never reaches the team
		// that left, whatever the plans.
		for _, route := range routes {
			if got := adminGet(l.s, route.path(team), l.acmeUser); got.Code == 200 && (strings.Contains(got.Body.String(), "plan-before") || strings.Contains(got.Body.String(), "plan-after")) {
				t.Errorf("%s, %s: a team role of the former organization reads the moved team: %s", c.name, route.name, got.Body.String())
			}
		}
	}
	// A team of now whose plan has the routes but not evaluation results:
	// its results stay out of every route that shows them, also through
	// the organization, and the results the team that left recorded here
	// stay in (the organization's plan has the feature).
	plans(true, "full", "no-results")
	lq := func(query string) string { return "q=" + url.QueryEscape(query) }
	results := "request_id:plan-* evaluation.quality.assessment:pass"
	if got := adminGet(l.s, "/api/v1/admin/evaluations?limit=200", l.orgAdmin); got.Code != 200 || strings.Contains(got.Body.String(), "plan-stays") || !strings.Contains(got.Body.String(), "plan-before") {
		t.Errorf("evaluation results with a team of now left out of them: %d %s", got.Code, got.Body.String())
	}
	for name, path := range map[string]string{
		"the team's request log by an evaluation term":         "/api/v1/admin/logs?team=" + l.acmeTeam + "&" + lq(results),
		"the team's request log facets by an evaluation term":  "/api/v1/admin/logs/facets?field=team&team=" + l.acmeTeam + "&" + lq(results),
		"the organization's request log by an evaluation term": "/api/v1/admin/logs?organization=" + l.acme + "&" + lq(results),
	} {
		if got := adminGet(l.s, path, l.orgAdmin); got.Code == 200 && (strings.Contains(got.Body.String(), "plan-stays") || strings.Contains(got.Body.String(), `"`+l.acmeTeam+`"`)) {
			t.Errorf("%s resolves over the results of a team whose plan has none: %s", name, got.Body.String())
		}
	}
	if got := adminGet(l.s, "/api/v1/admin/logs?team="+team+"&"+lq(results), l.orgAdmin); got.Code != 200 || !strings.Contains(got.Body.String(), "plan-before") {
		t.Errorf("the request log of the team that left, by an evaluation term: %d %s", got.Code, got.Body.String())
	}
	var evaluators struct {
		External []struct {
			TeamID string `json:"team_id"`
		} `json:"external"`
	}
	got := adminGet(l.s, "/api/v1/admin/evals/evaluators", l.orgAdmin)
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &evaluators) != nil {
		t.Fatal("evaluators", got.Code, got.Body.String())
	}
	fromTeams := map[string]bool{}
	for _, e := range evaluators.External {
		fromTeams[e.TeamID] = true
	}
	if fromTeams[l.acmeTeam] || !fromTeams[team] {
		t.Errorf("the external evaluators come from the team without results (%t) or not from the team that left (%t): %s", fromTeams[l.acmeTeam], fromTeams[team], got.Body.String())
	}
	// With the feature back in the team's plan its results are read again.
	plans(true, "full", "full")
	if got := adminGet(l.s, "/api/v1/admin/logs?team="+l.acmeTeam+"&"+lq(results), l.orgAdmin); got.Code != 200 || !strings.Contains(got.Body.String(), "plan-stays") {
		t.Errorf("the team's request log by an evaluation term, with results in its plan: %d %s", got.Code, got.Body.String())
	}

	// What the team sends from its new organization is that
	// organization's, whatever the plans say at the former one.
	plans(true, "full", "full")
	editLiveConfig(l.s, func(c *config.Config) { c.PlanEntitlements.TeamBindings[1].PlanID = "full" })
	if err := l.s.RefreshControl(t.Context()); err != nil {
		t.Fatal(err)
	}
	record(token, "plan-later")
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='plan-later' AND organization_id=$1`, l.globex); n != 1 {
		t.Fatal("a request after the move records the new organization", n)
	}
	if got := adminGet(l.s, "/api/v1/admin/logs?team="+team, l.orgAdmin); got.Code != 200 || strings.Contains(got.Body.String(), "plan-later") || !strings.Contains(got.Body.String(), "plan-before") {
		t.Errorf("the former organization's administrator after a later request: %d %s", got.Code, got.Body.String())
	}
}
