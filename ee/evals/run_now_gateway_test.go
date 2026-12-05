package evals

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

// The run-now routes of the evaluation family: each is behind its
// feature's flag and the permission that manages it, runs for a global
// role only where the pass covers every team, answers what it did, does
// nothing a second time and leaves a line in the audit log.
func TestRunNowRoutesPostgres(t *testing.T) {
	s, db, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	sql, ctx := fixtureSQL(t), t.Context()
	post := func(cookie, token, path string) (int, map[string]any) {
		t.Helper()
		got := adminRequest(s, "POST", path, cookie, token, "")
		out := map[string]any{}
		_ = json.Unmarshal(got.Body.Bytes(), &out)
		return got.Code, out
	}
	// csrfOf is the CSRF token of a named user's session cookie.
	csrfOf := func(cookie string) string { return strings.Split(cookie, ".")[2] }
	audited := func(action string) (n int) {
		t.Helper()
		if err := sql.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit WHERE action=$1 AND actor<>''`, action).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	backfill, fold := "/api/v1/admin/evaluations/backfill", "/api/v1/admin/evals/evaluators/fold-rules"
	// Behind the flags.
	for _, path := range []string{backfill, fold, "/api/v1/admin/automations/auto_missing/run"} {
		if code, out := post(admin, csrf, path); code != 404 {
			t.Fatal("a run with the feature off", path, code, out)
		}
	}
	editConfig(s, func(c *config.Config) {
		for _, f := range []string{"evals", evaltypes.EvaluationResultsFlag, evaltypes.EvaluationTracingFlag, evaltypes.EvaluatorsFlag, "eval_capture", corekit.TraceQueryFlag, "span_store", evaltypes.ReviewMultiFlag, evaltypes.ReviewAutomationsFlag} {
			c.Features[f] = true
		}
	})
	var team store.Team
	if got := adminRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Quality"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &team) != nil {
		t.Fatal("team", got.Code, got.Body.String())
	}
	// A team's administrator manages its evaluations, and still does not
	// run a pass that covers every team; a viewer runs nothing.
	_, teamAdmin := gatewaytest.NamedConsoleUser(t, s, admin, csrf, "team_admin", team.ID)
	_, viewer := gatewaytest.NamedConsoleUser(t, s, admin, csrf, "team_viewer", team.ID)
	for _, path := range []string{backfill, fold} {
		if code, out := post(teamAdmin, csrfOf(teamAdmin), path); code != 403 {
			t.Fatal("a team role ran a pass over every team", path, code, out)
		}
		if code, out := post(viewer, csrfOf(viewer), path); code != 403 {
			t.Fatal("a viewer ran a pass", path, code, out)
		}
		if code, _ := post(admin, "", path); code != 403 {
			t.Fatal("a run without the CSRF token", path, code)
		}
	}

	// The backfill: one older score, migrated once.
	if _, err := sql.Exec(ctx, `INSERT INTO gateway_eval_scores(id,team_id,name,data_type,value,source,target_type,target_id,created_by) VALUES('s_old',$1,'tone','boolean',1,'api','session','sess_1','key:k')`, team.ID); err != nil {
		t.Fatal(err)
	}
	if code, out := post(admin, csrf, backfill+"?limit=0"); code != 400 {
		t.Fatal("a limit out of range", code, out)
	}
	if code, out := post(admin, csrf, backfill+"?limit=5"); code != 200 || out["migrated"].(float64) != 1 || out["backfill"].(map[string]any)["remaining"].(float64) != 0 {
		t.Fatal("the first batch", code, out)
	}
	if code, out := post(admin, csrf, backfill); code != 200 || out["migrated"].(float64) != 0 {
		t.Fatal("a second batch migrated again", code, out)
	}
	if n := audited("eval.backfill.run"); n != 2 {
		t.Fatal("audit lines of the backfill runs", n)
	}

	// The conversion: one rule of before evaluators, converted once.
	if _, err := db.SaveEvaluator(ctx, store.EvalEvaluator{ID: "ev_old", TeamID: team.ID, Name: "helpful", JudgeModel: "public", Prompt: "Is {{output}} helpful?", Output: json.RawMessage(`{"data_type":"boolean"}`)}, store.EvaluatorSave{}, "test", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := sql.Exec(ctx, `INSERT INTO gateway_eval_rules(id,team_id,name,evaluator_id,sample_rate,models,filter,status,created_by,created_at) VALUES('rule_old',$1,'all','ev_old',1,'{}','{}'::jsonb,'active','test',clock_timestamp())`, team.ID); err != nil {
		t.Fatal(err)
	}
	if code, out := post(admin, csrf, fold); code != 200 || out["folded"].(float64) != 1 {
		t.Fatal("the conversion", code, out)
	}
	if code, out := post(admin, csrf, fold); code != 200 || out["folded"].(float64) != 0 {
		t.Fatal("a second conversion converted again", code, out)
	}
	if n := audited("eval.rules.fold"); n != 2 {
		t.Fatal("audit lines of the conversions", n)
	}

	// An automation's sweep: its team's administrator runs it, a viewer
	// and another team's administrator do not, and a paused one waits.
	var queue struct {
		ID string `json:"id"`
	}
	if got := adminRequest(s, "POST", "/api/v1/admin/evals/score-configs", admin, csrf, `{"team_id":"`+team.ID+`","name":"helpful","data_type":"boolean"}`); got.Code != 201 {
		t.Fatal("score config", got.Code, got.Body.String())
	}
	got := adminRequest(s, "POST", "/api/v1/admin/evals/queues", teamAdmin, csrfOf(teamAdmin), `{"team_id":"`+team.ID+`","name":"errors","scope":"trace","score_names":["helpful"]}`)
	if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &queue) != nil {
		t.Fatal("queue", got.Code, got.Body.String())
	}
	var auto store.Automation
	got = adminRequest(s, "POST", "/api/v1/admin/automations", teamAdmin, csrfOf(teamAdmin), `{"team_id":"`+team.ID+`","name":"errors","query":"status:error","destination":"queue","destination_id":"`+queue.ID+`"}`)
	if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &auto) != nil {
		t.Fatal("automation", got.Code, got.Body.String())
	}
	run := "/api/v1/admin/automations/" + auto.ID + "/run"
	if code, out := post(viewer, csrfOf(viewer), run); code != 403 {
		t.Fatal("a viewer swept an automation", code, out)
	}
	var other store.Team
	if got := adminRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Elsewhere"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &other) != nil {
		t.Fatal("team", got.Code, got.Body.String())
	}
	_, outsider := gatewaytest.NamedConsoleUser(t, s, admin, csrf, "team_admin", other.ID)
	if code, out := post(outsider, csrfOf(outsider), run); code != 404 {
		t.Fatal("another team's administrator swept the automation", code, out)
	}
	for i := 0; i < 2; i++ {
		code, out := post(teamAdmin, csrfOf(teamAdmin), run)
		if code != 200 || out["added"].(float64) != 0 || out["matched"].(float64) != 0 || out["automation"].(map[string]any)["status"] != "active" {
			t.Fatal("a sweep with nothing to add", i, code, out)
		}
	}
	if n := audited("eval.automation.run"); n != 2 {
		t.Fatal("audit lines of the sweeps", n)
	}
	if got := adminRequest(s, "POST", "/api/v1/admin/automations/"+auto.ID+"/pause", teamAdmin, csrfOf(teamAdmin), ""); got.Code != 200 {
		t.Fatal("pause", got.Code, got.Body.String())
	}
	if code, out := post(teamAdmin, csrfOf(teamAdmin), run); code != 409 || out["error"].(map[string]any)["code"] != "automation_paused" {
		t.Fatal("a paused automation swept", code, out)
	}
}
