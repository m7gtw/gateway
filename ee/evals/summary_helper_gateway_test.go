package evals

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// A comparison summary's model call is a helper call of the
// team, linked to the console request that asked for it.
// It was a step of TestOriginLinksPostgres in internal/gateway,
// which made the call through a bridge.
func TestSummaryHelperCallPostgres(t *testing.T) {
	s, _, admin := ownershipFixture(t, chatUpstream(t, "summary"))
	csrf := strings.Split(admin, ".")[1]
	var team store.Team
	if got := adminRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Quality"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &team) != nil {
		t.Fatal("team", got.Code, got.Body.String())
	}
	editConfig(s, func(c *config.Config) {
		// Origins and helper kinds are recorded with evaluation tracing.
		c.Features["evals"], c.Features[evaltypes.EvaluationResultsFlag], c.Features[evaltypes.EvaluationTracingFlag] = true, true, true
		c.Keys[0].Team = team.ID
	})
	m, sql := moduleOf(s), fixtureSQL(t)
	key := m.Running().Keys[0]
	if rec := m.summaryChat(t.Context(), &key, "cmp-1", "cmp-1.experiment_summary", "public", "figures"); rec.Code != 200 {
		t.Fatal("summary helper", rec.Code, rec.Body.String())
	}
	if row := helperRowOf(t, sql, "cmp-1.experiment_summary"); row.origin != "helper" || row.kind != helperExperimentSummary || row.parent != "cmp-1" || row.team != team.ID {
		t.Fatalf("the summary's request log row: %+v", row)
	}
}
