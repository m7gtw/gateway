package store

import (
	"errors"
	"testing"
	"time"
)

// The request log's origin against PostgreSQL: the resumable
// backfill classifies only rows that carry both identifiers the gateway
// mints for its own calls, and the origin filter and dimension read a row
// without an origin as app.
func TestUsageOriginBackfillPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	now := time.Now().UTC()
	insert := func(requestID, key string) int64 {
		t.Helper()
		var id int64
		if err := s.pool.QueryRow(ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms) VALUES($3,$1,'t',$2,$2,'team-a','chat','m','p',200,10) RETURNING id`, requestID, key, now).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	want := map[int64]string{
		insert("evalrule.rule_1.req-1.0", "eval:rule:rule_1"):  "evaluation",
		insert("eval.run_1.item_1", "eval:run_1"):              "experiment",
		insert("eval.run_1.item_1.judge.ev_1.0", "eval:run_1"): "evaluation",
		insert("req-9.judge.0", "evaltest:abcdef012345"):       "playground",
		insert("plain-request", "key_1"):                       "",
		// A client that copies the gateway's request ID shape with its own
		// key stays app, and so does an eval key with a foreign request ID.
		insert("evalrule.rule_1.req-1.0", "key_1"):        "",
		insert("eval.run_1.item_1.judge.ev_1.0", "key_1"): "",
		insert("custom-id", "eval:rule:rule_1"):           "",
	}
	// A dataset item whose ID itself ends like a judge's request: the
	// run's own call for it is the experiment's, its judge's is evaluation.
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_eval_datasets(id,team_id,name) VALUES('ds_1','team-a','d');
INSERT INTO gateway_eval_runs(id,team_id,name,dataset_id,dataset_as_of,model,evaluators,status,created_by) VALUES('run_2','team-a','r','ds_1',now(),'m','[]','completed','t');
INSERT INTO gateway_eval_run_items(run_id,item_id,status,input) VALUES('run_2','q.judge.ev_1.1','completed','{}')`); err != nil {
		t.Fatal(err)
	}
	want[insert("eval.run_2.q.judge.ev_1.1", "eval:run_2")] = "experiment"
	want[insert("eval.run_2.q.judge.ev_1.1.judge.ev_1.0", "eval:run_2")] = "evaluation"
	stamped := insert("stamped", "key_1")
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_usage_events SET origin='helper' WHERE id=$1`, stamped); err != nil {
		t.Fatal(err)
	}
	want[stamped] = "helper"
	target, err := s.UsageOriginTarget(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// A span of 2 identifiers: several passes, each resumable.
	var total int64
	for i := 0; ; i++ {
		n, done, err := s.BackfillUsageOrigin(ctx, 2, target)
		if err != nil {
			t.Fatal(err)
		}
		total += n
		if done {
			break
		}
		if i > 1000 {
			t.Fatal("backfill did not finish")
		}
	}
	if total != 6 {
		t.Fatalf("classified %d rows, want 6", total)
	}
	for id, origin := range want {
		var got string
		if err := s.pool.QueryRow(ctx, `SELECT coalesce(origin,'') FROM gateway_usage_events WHERE id=$1`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != origin {
			t.Errorf("row %d: origin %q, want %q", id, got, origin)
		}
	}
	st, err := s.UsageOriginBackfill(ctx)
	if err != nil || !st.Done || st.Classified != 6 || st.Cursor != target || st.FinishedAt == nil {
		t.Fatalf("state %+v, %v", st, err)
	}
	// A finished pass is a no-op; a row written later is past the target.
	later := insert("evalrule.rule_1.req-2.0", "eval:rule:rule_1")
	if n, done, err := s.BackfillUsageOrigin(ctx, 100, target); err != nil || n != 0 || !done {
		t.Fatal(n, done, err)
	}
	// A new target (the flag came on again) resumes from the cursor.
	if n, done, err := s.BackfillUsageOrigin(ctx, 100, later); err != nil || n != 1 || !done {
		t.Fatal(n, done, err)
	}
	// The value domain is closed.
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_usage_events SET origin='judge' WHERE id=$1`, later); err == nil {
		t.Fatal("an origin outside the fixed set was stored")
	}
	// A second replica holding the state row is told so, not blocked.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT 1 FROM gateway_usage_origin_backfill WHERE id=1 FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.BackfillUsageOrigin(ctx, 100, later+10); !errors.Is(err, ErrBackfillBusy) {
		t.Fatal("want ErrBackfillBusy, got", err)
	}
	_ = tx.Rollback(ctx)

	// Reads: the filter and the ranking treat a row without origin as app.
	f := Filter{From: now.Add(-time.Hour), To: now.Add(time.Hour), Origin: "evaluation"}
	sum, err := s.Summary(ctx, f)
	if err != nil || sum.Requests != 4 {
		t.Fatalf("evaluation summary %+v, %v", sum, err)
	}
	f.Origin = "app"
	if sum, err = s.Summary(ctx, f); err != nil || sum.Requests != 4 {
		t.Fatalf("app summary %+v, %v", sum, err)
	}
	f.Origin = ""
	var r Report
	if err := s.AttachOriginBreakdown(ctx, f, &r); err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, b := range r.ByOrigin {
		got[b.Name] = b.Requests
	}
	if got["app"] != 4 || got["evaluation"] != 4 || got["experiment"] != 2 || got["playground"] != 1 || got["helper"] != 1 {
		t.Fatalf("by_origin %v", got)
	}
	page, err := s.ListUsage(ctx, LogFilter{Filter: Filter{From: f.From, To: f.To, Origin: "playground"}, Status: "all", Limit: 10})
	if err != nil || len(page.Items) != 1 || page.Items[0].Origin != "playground" {
		t.Fatalf("log filter %+v, %v", page.Items, err)
	}
	// An origin outside the fixed set never reaches SQL as text.
	if originClause("origin", "x' OR '1'='1") != "" {
		t.Fatal("an unknown origin produced a clause")
	}
}
