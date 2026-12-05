package topicsapi

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

// The run-now routes of Topics: each is behind its flag and
// topics:configure, answers what it did, does nothing a second time and
// leaves a line in the audit log.
func TestRunNowRoutesPostgres(t *testing.T) {
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	sql, ctx := fixtureSQL(t), t.Context()
	post := func(cookie, token, path string) (int, map[string]any) {
		t.Helper()
		got := adminRequest(s, "POST", path, cookie, token, "")
		out := map[string]any{}
		_ = json.Unmarshal(got.Body.Bytes(), &out)
		return got.Code, out
	}
	audited := func(action string) (n int) {
		t.Helper()
		if err := sql.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit WHERE action=$1 AND actor<>''`, action).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	run, findings := "/api/v1/admin/topics/run", "/api/v1/admin/topics/findings/run"
	// Behind the flags.
	for _, path := range []string{run, findings} {
		if code, out := post(admin, csrf, path); code != 404 {
			t.Fatal("a pass with the feature off", path, code, out)
		}
	}
	editConfig(s, func(c *config.Config) {
		for _, f := range []string{"evals", "span_store", topicsFlag, topicsFindingsFlag, "alert_rules"} {
			c.Features[f] = true
		}
	})
	var team store.Team
	if got := adminRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Support"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &team) != nil {
		t.Fatal("team", got.Code, got.Body.String())
	}
	// A team's administrator manages its maps and does not run a pass of
	// the gateway's worker.
	_, teamAdmin := gatewaytest.NamedConsoleUser(t, s, admin, csrf, "team_admin", team.ID)
	for _, path := range []string{run, findings} {
		if code, out := post(teamAdmin, strings.Split(teamAdmin, ".")[2], path); code != 403 {
			t.Fatal("a team role ran a pass", path, code, out)
		}
		if code, _ := post(admin, "", path); code != 403 {
			t.Fatal("a pass without the CSRF token", path, code)
		}
	}
	// No map and no span: a pass works nothing, twice.
	for i := 0; i < 2; i++ {
		if code, out := post(admin, csrf, run); code != 200 || out["maps_worked"].(float64) != 0 {
			t.Fatal("a worker pass", i, code, out)
		}
		if code, out := post(admin, csrf, findings); code != 200 || out["findings"].(float64) != 0 {
			t.Fatal("a findings pass", i, code, out)
		}
	}
	if a, b := audited("topics.run"), audited("topics.findings.run"); a != 2 || b != 2 {
		t.Fatal("audit lines of the passes", a, b)
	}
	// Findings without the alert rules have nowhere to go.
	editConfig(s, func(c *config.Config) { c.Features["alert_rules"] = false })
	if code, out := post(admin, csrf, findings); code != 404 {
		t.Fatal("a findings pass without alert_rules", code, out)
	}
}
