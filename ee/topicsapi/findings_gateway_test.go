package topicsapi

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// One rule per kind serves every team: a root cause with the same name in
// two teams is two alerts, and a quiet pass of one team resolves only its
// own. It was a step of TestTopicsFeaturesPostgres in internal/gateway,
// which planted the pass's findings through a bridge; a pass is
// built here, where it is in reach, and raised through the alert rules of
// a real gateway.
func TestFindingsPassPerTeamPostgres(t *testing.T) {
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	editConfig(s, func(c *config.Config) {
		for _, f := range []string{"alert_rules", "alert_channels", topicsFindingsFlag} {
			c.Features[f] = true
		}
	})
	m, sql, ctx := moduleOf(s), fixtureSQL(t), t.Context()
	var acme, globex store.Team
	for name, team := range map[string]*store.Team{"Acme": &acme, "Globex": &globex} {
		got := adminRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"`+name+`"}`)
		if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), team) != nil {
			t.Fatal("team", got.Code, got.Body.String())
		}
	}
	// One pass that looked at the tool errors of Acme and found the same
	// root cause in each of teams.
	pass := func(teams ...string) {
		t.Helper()
		p := &findingsPass{s: m, set: m.topicSettings(ctx).Applied.Findings, monitors: map[[3]string]bool{}}
		for _, team := range teams {
			p.add(finding{source: "insights", kind: "tool_errors", team: team, monitor: "tool_errors", group: "lookup", title: "Tool lookup failed", detail: map[string]any{}})
		}
		p.looked("insights", "tool_errors", acme.ID)
		p.finish(ctx)
	}
	open := func(team string) (n int) {
		t.Helper()
		if err := sql.QueryRow(ctx, `SELECT count(*) FROM gateway_alerts WHERE rule_id='insights:tool_errors' AND team_id=$1 AND state<>'resolved'`, team).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	pass(acme.ID, globex.ID)
	if open(acme.ID) != 1 || open(globex.ID) != 1 {
		t.Fatal("one alert per team and root cause", open(acme.ID), open(globex.ID))
	}
	pass()
	if open(acme.ID) != 0 || open(globex.ID) != 1 {
		t.Fatal("a quiet pass of one team resolved another's", open(acme.ID), open(globex.ID))
	}
}
