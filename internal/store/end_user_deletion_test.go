package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

type endUserFixture struct {
	t   *testing.T
	s   *Store
	ctx context.Context
	n   int
}

// request records one request of (team, end user): a usage event with a
// valued token count, a finalized durable receipt, a content capture, an
// evaluation capture and a client address.
func (f *endUserFixture) request(team, endUser string, receiptAge string) string {
	f.t.Helper()
	f.n++
	rid := fmt.Sprintf("req-%s-%d", team, f.n)
	event := fmt.Sprintf("%032x", f.n)
	var eu any
	if endUser != "" {
		eu = endUser
	}
	stmts := []struct {
		q    string
		args []any
	}{
		{`INSERT INTO gateway_usage_events(internal_event_id,event_fingerprint,occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens,end_user) VALUES($1,'fp-'||$1,now()-interval '1 hour',$2,'trace-'||$2,'p','key-'||$3,$3,'chat','m','mock',200,5,11,7,$4)`, []any{event, rid, team, eu}},
		{`INSERT INTO gateway_durable_usage(internal_event_id,request_id,trace_id,principal,key_id,team,operation,model,end_user,state,finalized_at,final_fingerprint,accepted_at) VALUES($1,$2,'trace-'||$2,'p','key-'||$3,$3,'chat','m',$4,'completed',now()-$5::interval,'final-'||$1,now()-interval '1 hour')`, []any{event, rid, team, eu, receiptAge}},
		{`INSERT INTO gateway_content_captures(id,request_id,team_id,key_id,model,operation,status,captured,stream,request_bytes,response_bytes,request_truncated,response_truncated,output_blocked,key_ref,wrapped_key,ciphertext,occurred_at,expires_at) VALUES('cc_'||$1,$2,$3,'key-'||$3,'m','chat',200,'both',false,1,1,false,false,false,'0123456789abcdef','\x00','\x00',now(),now()+interval '30 days')`, []any{event, rid, team}},
		{`INSERT INTO gateway_eval_team_captures(request_id,team_id,model,content,expires_at) VALUES($1,$2,'m','\x00',now()+interval '30 days')`, []any{rid, team}},
		{`INSERT INTO gateway_request_client_sources(request_id,trace_id,key_id,team,client_ip,observed_at,expires_at) VALUES($1,'trace-'||$1,'key-'||$2,$2,'198.51.100.7',now(),now()+interval '7 days')`, []any{rid, team}},
		{`INSERT INTO gateway_eval_scores(id,team_id,name,data_type,value,comment,source,target_type,target_id,created_by) VALUES('s-'||$1,$2,'quality','numeric',1,'judge quoted the prompt','eval','request',$1,'judge')`, []any{rid, team}},
		{`INSERT INTO gateway_eval_comments(id,team_id,target_type,target_id,content,author) VALUES('c-'||$1,$2,'request',$1,'reviewer note','admin')`, []any{rid, team}},
	}
	for _, st := range stmts {
		if _, err := f.s.pool.Exec(f.ctx, st.q, st.args...); err != nil {
			f.t.Fatal(err)
		}
	}
	return rid
}

func (f *endUserFixture) scalar(q string, args ...any) int64 {
	f.t.Helper()
	var n int64
	if err := f.s.pool.QueryRow(f.ctx, q, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// TestEndUserDeletionCoverageIsolationAndFinancePostgres: dry run counts,
// exact team scoping, financial columns kept, receipts deferred during the
// quiet period, idempotent requests, completion clears the value and the
// audit never names it.
func TestEndUserDeletionCoverageIsolationAndFinancePostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	f := &endUserFixture{t: t, s: s, ctx: ctx}
	for i := 0; i < 3; i++ {
		f.request("alpha", "alice@example.test", "1 hour")
	}
	bob := f.request("alpha", "bob", "1 hour")
	betaAlice := f.request("beta", "alice@example.test", "1 hour") // same value, other team
	recent := f.request("alpha", "alice@example.test", "1 minute")
	// Replay keys: one naming alice's request goes with it; those naming
	// another end user's request, or another team's, stay.
	for i, c := range [][2]string{{"alpha", recent}, {"alpha", bob}, {"beta", betaAlice}} {
		if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_request_replay_claims(team_id,actor,key_sha256,original_request_id) VALUES($1,'console:ana',$2,$3)`, c[0], fmt.Sprintf("%064x", i), c[1]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_counters(subject,subject_id,dimension,window_start,used) VALUES('end_user','alpha/alice@example.test','day',date_trunc('day',now()),18)`); err != nil {
		t.Fatal(err)
	}
	// An abandoned receipt: never finalized, reconciled as indeterminate two
	// days ago. A receipt reconciled an hour ago is not yet abandoned.
	for i, age := range []string{"2 days", "1 hour"} {
		if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_durable_usage(internal_event_id,request_id,trace_id,principal,key_id,team,operation,model,end_user,state,accepted_at,lease_until,updated_at) VALUES($1,$2,'t','p','key-alpha','alpha','chat','m','alice@example.test','indeterminate',now()-$3::interval,now()-$3::interval,now()-$3::interval)`, fmt.Sprintf("%032x", 900+i), fmt.Sprintf("abandoned-%d", i), age); err != nil {
			t.Fatal(err)
		}
	}
	before := f.scalar(`SELECT sum(input_tokens+output_tokens) FROM gateway_usage_events`)
	dry, err := s.CountEndUserData(ctx, "alpha", "alice@example.test")
	if err != nil || dry.UsageEvents != 4 || dry.DurableReceipts != 6 || dry.ContentCaptures != 4 || dry.EvalCaptures != 4 || dry.EvalAnnotations != 8 || dry.ClientSources != 4 || dry.RetainedQuotaCounters != 1 {
		t.Fatalf("dry run %+v %v", dry, err)
	}
	if f.scalar(`SELECT count(*) FROM gateway_end_user_deletions`) != 0 {
		t.Fatal("dry run created a job")
	}
	job, created, err := s.RequestEndUserDeletion(ctx, "", "alpha", "alice@example.test", "req-del-1")
	if err != nil || !created || job.State != "pending" {
		t.Fatal(job, created, err)
	}
	again, created, err := s.RequestEndUserDeletion(ctx, "", "alpha", "alice@example.test", "req-del-2")
	if err != nil || created || again.ID != job.ID {
		t.Fatal("repeat was not idempotent", again, created, err)
	}
	// Batches of two drain four events; the fresh receipt waits.
	for i := 0; i < 10; i++ {
		job, _, err = s.ProcessEndUserDeletion(ctx, job.ID, 2, EndUserMinSettle)
		if err != nil {
			t.Fatal(err)
		}
		if job.State != "pending" {
			break
		}
	}
	if job.State != "waiting_receipts" || job.DeferredReceipts != 2 || job.Counts.UsageEvents != 4 || job.Counts.DurableReceipts != 4 || job.Counts.ContentCaptures != 4 || job.Counts.EvalCaptures != 4 || job.Counts.EvalAnnotations != 8 || job.Counts.ClientSources != 4 {
		t.Fatalf("after batches %+v", job)
	}
	if f.scalar(`SELECT count(*) FROM gateway_usage_events WHERE end_user='alice@example.test' AND team='alpha'`) != 0 {
		t.Fatal("events still attributed")
	}
	if f.scalar(`SELECT count(*) FROM gateway_request_replay_claims WHERE original_request_id=$1`, recent) != 0 || f.scalar(`SELECT count(*) FROM gateway_request_replay_claims`) != 2 {
		t.Fatal("replay keys: the erased request's kept, or another's removed")
	}
	// Other team and other end user untouched; tokens and fingerprints kept.
	if f.scalar(`SELECT count(*) FROM gateway_usage_events WHERE team='beta' AND end_user='alice@example.test'`) != 1 || f.scalar(`SELECT count(*) FROM gateway_content_captures WHERE team_id='beta'`) != 1 || f.scalar(`SELECT count(*) FROM gateway_usage_events WHERE end_user='bob'`) != 1 {
		t.Fatal("deletion crossed a team or end user")
	}
	if f.scalar(`SELECT sum(input_tokens+output_tokens) FROM gateway_usage_events`) != before || f.scalar(`SELECT count(*) FROM gateway_usage_events WHERE event_fingerprint IS NULL`) != 0 || f.scalar(`SELECT count(*) FROM gateway_quota_counters WHERE subject='end_user'`) != 1 {
		t.Fatal("financial evidence changed")
	}
	if f.scalar(`SELECT count(*) FROM gateway_durable_usage WHERE request_id=$1 AND end_user IS NOT NULL`, recent) != 1 || f.scalar(`SELECT count(*) FROM gateway_durable_usage WHERE request_id='abandoned-1' AND end_user IS NOT NULL`) != 1 {
		t.Fatal("receipt in its quiet period was anonymized")
	}
	if f.scalar(`SELECT count(*) FROM gateway_durable_usage WHERE request_id='abandoned-0' AND end_user IS NULL`) != 1 {
		t.Fatal("abandoned receipt kept the value")
	}
	if f.scalar(`SELECT count(*) FROM gateway_eval_scores WHERE team_id='beta'`) != 1 || f.scalar(`SELECT count(*) FROM gateway_eval_comments WHERE team_id='alpha'`) != 1 {
		t.Fatal("annotations of other teams or end users were touched")
	}
	// A new request for the same subject joins the open job.
	if j, created, err := s.RequestEndUserDeletion(ctx, "", "alpha", "alice@example.test", "req-del-3"); err != nil || created || j.ID != job.ID {
		t.Fatal("open job not reused", j, created, err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_durable_usage SET finalized_at=now()-interval '1 hour' WHERE request_id=$1`, recent); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_durable_usage SET updated_at=now()-interval '2 days',lease_until=now()-interval '2 days' WHERE request_id='abandoned-1'`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3 && job.State != "settling"; i++ {
		if job, _, err = s.ProcessEndUserDeletion(ctx, job.ID, 2, EndUserMinSettle); err != nil {
			t.Fatal(err)
		}
	}
	// Everything found is erased, but requests in flight at the cutoff may
	// still record usage: the job waits out the quiet period, then sweeps.
	if job.State != "settling" || job.CompletedAt != nil {
		t.Fatalf("settling %+v", job)
	}
	f.request("alpha", "alice@example.test", "1 hour") // finished after the request, started before the cutoff
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_end_user_deletions SET cutoff=now()-interval '16 minutes' WHERE id=$1`, job.ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4 && job.State != "completed"; i++ {
		if job, _, err = s.ProcessEndUserDeletion(ctx, job.ID, 2, EndUserMinSettle); err != nil {
			t.Fatal(err)
		}
	}
	if job.State != "completed" || job.CompletedAt == nil || job.Counts.DurableReceipts != 7 || job.Counts.UsageEvents != 5 {
		t.Fatalf("completion %+v", job)
	}
	if f.scalar(`SELECT count(*) FROM gateway_end_user_deletions WHERE end_user IS NOT NULL OR subject_digest IS NOT NULL`) != 0 {
		t.Fatal("the erased value survived in the job")
	}
	if f.scalar(`SELECT count(*) FROM gateway_control_audit WHERE target_id LIKE '%alice%' OR actor LIKE '%alice%' OR request_id LIKE '%alice%'`) != 0 {
		t.Fatal("audit repeats the erased value")
	}
	if f.scalar(`SELECT count(*) FROM gateway_control_audit WHERE target_id=$1 AND action IN ('end_user.delete.request','end_user.delete.complete')`, job.ID) != 2 {
		t.Fatal("audit trail incomplete")
	}
	// After completion the request is idempotent in effect: a new job finds nothing.
	next, created, err := s.RequestEndUserDeletion(ctx, "", "alpha", "alice@example.test", "req-del-4")
	if err != nil || !created || next.ID == job.ID {
		t.Fatal(next, created, err)
	}
	if next, _, err = s.ProcessEndUserDeletion(ctx, next.ID, 2, EndUserMinSettle); err != nil || next.State != "settling" || next.Counts.UsageEvents != 0 {
		t.Fatalf("second job %+v %v", next, err)
	}
}

// TestEndUserDeletionLegalHoldAndPartialFailurePostgres: a hold refuses new
// jobs and pauses open ones; a failing batch rolls back entirely and the
// retry completes.
func TestEndUserDeletionLegalHoldAndPartialFailurePostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	f := &endUserFixture{t: t, s: s, ctx: ctx}
	f.request("alpha", "carol", "1 hour")
	f.request("alpha", "carol", "1 hour")
	job, _, err := s.RequestEndUserDeletion(ctx, "", "alpha", "carol", "req-c")
	if err != nil {
		t.Fatal(err)
	}
	hold, err := s.PlaceLegalHold(ctx, "", "Preserve for case", "", "req-hold")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RequestEndUserDeletion(ctx, "", "alpha", "dave", "req-d"); !errors.Is(err, ErrLegalHoldActive) {
		t.Fatal("hold did not refuse a new job", err)
	}
	if job, _, err = s.ProcessEndUserDeletion(ctx, job.ID, 10, EndUserMinSettle); err != nil || job.State != "held" {
		t.Fatalf("held %+v %v", job, err)
	}
	if f.scalar(`SELECT count(*) FROM gateway_usage_events WHERE end_user='carol'`) != 2 {
		t.Fatal("held job deleted data")
	}
	if err := s.ReleaseLegalHold(ctx, "", hold.ID, "released", "req-rel"); err != nil {
		t.Fatal(err)
	}
	// Partial failure: the client-source delete fails after captures were
	// deleted in the same batch; nothing may persist.
	if _, err := s.pool.Exec(ctx, `CREATE FUNCTION deletion_fail() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'synthetic failure'; END$$; CREATE TRIGGER deletion_fail BEFORE DELETE ON gateway_request_client_sources FOR EACH ROW EXECUTE FUNCTION deletion_fail()`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ProcessEndUserDeletion(ctx, job.ID, 10, EndUserMinSettle); err == nil {
		t.Fatal("injected failure not reported")
	}
	if f.scalar(`SELECT count(*) FROM gateway_content_captures`) != 2 || f.scalar(`SELECT count(*) FROM gateway_usage_events WHERE end_user='carol'`) != 2 {
		t.Fatal("a failed batch left partial changes")
	}
	if j, _ := s.EndUserDeletion(ctx, job.ID); j.LastError != "batch_failed" || j.State == "completed" {
		t.Fatalf("failure not recorded %+v", j)
	}
	if _, err := s.pool.Exec(ctx, `DROP TRIGGER deletion_fail ON gateway_request_client_sources`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_end_user_deletions SET cutoff=cutoff-interval '16 minutes' WHERE id=$1`, job.ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3 && job.State != "completed"; i++ {
		if job, _, err = s.ProcessEndUserDeletion(ctx, job.ID, 10, EndUserMinSettle); err != nil {
			t.Fatal(err)
		}
	}
	if job.State != "completed" || job.Counts.UsageEvents != 2 || job.Counts.ClientSources != 2 || job.LastError != "" {
		t.Fatalf("retry %+v", job)
	}
}
