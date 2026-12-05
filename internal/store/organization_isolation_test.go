package store

import (
	"testing"
)

// Migration 199's remediation: a rule score whose job read another
// team's capture loses its explanation (value kept, reason set, audited);
// a score on its own team's capture, and one whose foreign capture was
// stored after the job (so the job could not have read it), keep theirs.
func TestRedactCrossTeamJudgementsPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := s.pool.Exec(ctx, sql, args...); e != nil {
			t.Fatal(sql, e)
		}
	}
	exec(`INSERT INTO gateway_eval_rules(id,team_id,name,evaluator_id,sample_rate,status,created_by) VALUES('rule-a','team-a','r','ev',1,'active','test')`)
	exec(`INSERT INTO gateway_eval_team_captures(request_id,team_id,model,content,created_at,expires_at) VALUES
 ('foreign','team-b','m','\x00',now()-interval '1 hour',now()+interval '1 day'),
 ('own','team-a','m','\x00',now()-interval '1 hour',now()+interval '1 day'),
 ('later','team-b','m','\x00',now()+interval '1 hour',now()+interval '1 day')`)
	exec(`INSERT INTO gateway_eval_jobs(rule_id,request_id,status,created_at) VALUES('rule-a','foreign','done',now()),('rule-a','own','done',now()),('rule-a','later','done',now())`)
	for _, id := range []string{"foreign", "own", "later"} {
		exec(`INSERT INTO gateway_eval_scores(id,team_id,name,data_type,value,comment,source,target_type,target_id,created_by) VALUES($1,'team-a','copy','numeric',1,'explanation of '||$2,'eval','request',$2,'rule:rule-a')`, "score-"+id, id)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n, err := redactCrossTeamJudgements(ctx, tx)
	if err != nil || tx.Commit(ctx) != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("redacted", n)
	}
	for id, want := range map[string][2]string{"score-foreign": {RedactedCrossTeamJudgement, "judged_another_team_capture"}, "score-own": {"explanation of own", ""}, "score-later": {"explanation of later", ""}} {
		var comment, reason string
		var value float64
		if err := s.pool.QueryRow(ctx, `SELECT comment,COALESCE(redacted_reason,''),value FROM gateway_eval_scores WHERE id=$1`, id).Scan(&comment, &reason, &value); err != nil {
			t.Fatal(err)
		}
		if comment != want[0] || reason != want[1] || value != 1 {
			t.Fatal(id, comment, reason, value)
		}
	}
	var audited, total int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FILTER(WHERE action='eval.score_redact' AND target_id='score-foreign'),count(*) FILTER(WHERE action='eval.capture_remediation' AND target_id='redacted_scores:1') FROM gateway_identity_audit WHERE actor='system:migration-199'`).Scan(&audited, &total); err != nil || audited != 1 || total != 1 {
		t.Fatal("audit", audited, total, err)
	}
	// A rewrite of the score clears the reason with the marker.
	sc, err := s.UpsertScore(ctx, EvalScore{ID: "score-foreign", TeamID: "team-a", Name: "copy", DataType: "numeric", Comment: "new", Source: "eval", TargetType: "request", TargetID: "foreign", CreatedBy: "rule:rule-a"})
	if err != nil || sc.ID != "score-foreign" {
		t.Fatal(err)
	}
	var reason string
	if err := s.pool.QueryRow(ctx, `SELECT COALESCE(redacted_reason,'') FROM gateway_eval_scores WHERE id='score-foreign'`).Scan(&reason); err != nil || reason != "" {
		t.Fatal("reason kept after a rewrite", reason, err)
	}
}
