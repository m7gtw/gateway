package evals

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The conversion of the live rules of before evaluators goes on where the
// last pass stopped, under a page and a pass bound small enough
// to see. It was the first part of TestEvaluatorsBoundsPostgres in
// internal/gateway: it changes this package's bounds and calls one
// page of a pass, so it lives here.
func TestEvaluatorRuleFoldBoundsPostgres(t *testing.T) {
	s, db, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	editConfig(s, func(c *config.Config) { c.Features["evals"] = true })
	m, sql, ctx := moduleOf(s), fixtureSQL(t), t.Context()
	var acme, globex store.Team
	for name, team := range map[string]*store.Team{"Acme": &acme, "Globex": &globex} {
		got := adminRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"`+name+`"}`)
		if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), team) != nil {
			t.Fatal("team", got.Code, got.Body.String())
		}
	}
	evaluator := func(id, team string) {
		t.Helper()
		if _, err := db.SaveEvaluator(ctx, store.EvalEvaluator{ID: id, TeamID: team, Name: "helpful", JudgeModel: "public", Prompt: "Is {{output}} helpful?", Output: json.RawMessage(`{"data_type":"boolean"}`)}, store.EvaluatorSave{}, "test", ""); err != nil {
			t.Fatal(err)
		}
	}
	evaluator("ev_acme", acme.ID)
	evaluator("ev_globex", globex.ID)
	rule := func(id, team, name, evaluatorID string) {
		t.Helper()
		if _, err := sql.Exec(ctx, `INSERT INTO gateway_eval_rules(id,team_id,name,evaluator_id,sample_rate,models,filter,status,created_by,created_at) VALUES($1,$2,$3,$4,1,'{}','{}'::jsonb,'active','test',clock_timestamp())`, id, team, name, evaluatorID); err != nil {
			t.Fatal(err)
		}
	}
	count := func(query string, args ...any) (n int) {
		t.Helper()
		if err := sql.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// Four rules of before evaluators: one of Acme's evaluator, then three
	// of Globex's, the last two with one creation time (the cursor orders
	// by (created_at, id), so a page boundary between them loses neither).
	rule("rule_a", acme.ID, "all", "ev_acme")
	for _, name := range []string{"first", "second", "third"} {
		rule("rule_g_"+name, globex.ID, name, "ev_globex")
	}
	if _, err := sql.Exec(ctx, `UPDATE gateway_eval_rules SET created_at=(SELECT max(created_at) FROM gateway_eval_rules WHERE team_id=$1) WHERE team_id=$1 AND name IN ('second','third')`, globex.ID); err != nil {
		t.Fatal(err)
	}
	page, pass := evaluatorFoldPage, evaluatorFoldPassRules
	evaluatorFoldPage, evaluatorFoldPassRules = 1, 2
	t.Cleanup(func() { evaluatorFoldPage, evaluatorFoldPassRules = page, pass })
	// A pass whose deadline has passed handles no rule, so its cursor
	// never moves past one it did not try.
	unfolded, err := db.UnfoldedRules(ctx, store.RuleCursor{}, 10)
	if err != nil || len(unfolded) != 4 {
		t.Fatal("unfolded rules", len(unfolded), err)
	}
	expired, cancelExpired := context.WithCancel(ctx)
	cancelExpired()
	if folded, handled := m.foldRulePage(ctx, expired, unfolded); folded != 0 || handled != 0 {
		t.Fatalf("a page past its deadline folded %d and handled %d rules", folded, handled)
	}
	// Pass 1 reads two rules, pass 2 the next two, pass 3 reaches the end
	// and starts again from the oldest, with nothing left. No plan or flag
	// decides it: there is one model.
	for i, want := range []int{2, 2, 0} {
		if n := m.foldRules(ctx); n != want {
			t.Fatalf("fold pass %d folded %d rules, want %d", i+1, n, want)
		}
	}
	if n := count(`SELECT count(*) FROM gateway_eval_rules WHERE migrated_to IS NULL AND deleted_at IS NULL`); n != 0 {
		t.Fatalf("%d rules left unconverted", n)
	}
	got, err := db.GetEvaluator(ctx, "ev_acme", true, nil)
	if err != nil || got.Status != store.EvaluatorActive || got.Filter != "span.kind:request" {
		t.Fatalf("Acme's evaluator: %+v %v", got.EvaluatorLive, err)
	}
	// The first rule of an evaluator becomes the evaluator's own live
	// configuration; each further rule becomes a clone.
	if n := count(`SELECT count(*) FROM gateway_eval_evaluators WHERE name LIKE 'helpful (%)'`); n != 2 {
		t.Fatalf("%d clones, want 2", n)
	}
}
