package gateway

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/evaltypes"
)

// evaluationFixture is a PostgreSQL gateway with evals and
// evaluation_results on, two teams and a request log row per request ID.
type evaluationFixture struct {
	s           *Server
	db          *store.Store
	admin, csrf string
	conn        *pgx.Conn
	team, other store.Team
}

func newEvaluationFixture(t *testing.T, resultsFlag bool) *evaluationFixture {
	t.Helper()
	s, db, admin := ownershipFixture(t, "http://127.0.0.1:1")
	t.Setenv("TEST_RESULTS_KEY", strings.Repeat("cd", 32))
	editLiveConfig(s, func(c *config.Config) {
		c.Features["evals"] = true
		c.Features[evaltypes.EvaluationResultsFlag] = resultsFlag
		c.Storage.ProviderEncryptionKeyEnv = "TEST_RESULTS_KEY"
	})
	f := &evaluationFixture{s: s, db: db, admin: admin, csrf: strings.Split(admin, ".")[1]}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	f.conn = conn
	json.Unmarshal([]byte(f.write(t, "POST", "/api/admin/teams", `{"name":"Quality"}`)), &f.team)
	json.Unmarshal([]byte(f.write(t, "POST", "/api/admin/teams", `{"name":"Elsewhere"}`)), &f.other)
	return f
}

func (f *evaluationFixture) write(t *testing.T, method, path, body string) string {
	t.Helper()
	got := adminProviderRequest(f.s, method, path, f.admin, f.csrf, body)
	if got.Code >= 300 {
		t.Fatal(method, path, got.Code, got.Body.String())
	}
	return got.Body.String()
}

func (f *evaluationFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.conn.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err, sql)
	}
}

// usage writes a request log row of team.
func (f *evaluationFixture) usage(t *testing.T, team, requestID, traceID, session string) {
	t.Helper()
	f.exec(t, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,session_id,end_user,organization_id) VALUES(now(),$1,$2,'user:ana','key_1',$3,'chat','support-model','a',200,1,NULLIF($4,''),'eu-1','org_default')`, requestID, traceID, team, session)
}

// The backfill migrates scores written before the flag: trace
// IDs from their request IDs (the latest event of a reused ID), source and
// scope from the old columns, the evaluator and its version lifted from
// the metadata, the assessment from the evaluator's current pass criteria,
// assessment_backfilled marked, a judge explanation moved to encrypted
// reasoning; it is resumable (rows already migrated are left alone) and
// another team's request log rows are never used.
func TestEvaluationBackfillPostgres(t *testing.T) {
	f := newEvaluationFixture(t, true)
	ctx := context.Background()
	trace1, trace2 := strings.Repeat("a", 32), strings.Repeat("b", 32)
	f.usage(t, f.team.ID, "req_1", strings.Repeat("0", 32), "")
	f.usage(t, f.team.ID, "req_1", trace1, "sess_1") // reused ID: the latest event wins
	f.usage(t, f.other.ID, "req_2", strings.Repeat("e", 32), "")
	f.usage(t, f.team.ID, "req_2", trace2, "")
	f.exec(t, `INSERT INTO gateway_eval_evaluators(id,team_id,name,judge_model,prompt,output,version) VALUES('ev_pass',$1,'helpful','m','Rate {{output}} please','{"data_type":"numeric","min":0,"max":1,"pass":{"op":"gte","value":0.7}}',3),
 ('ev_code',$1,'has_word','','','{"data_type":"boolean"}',1)`, f.team.ID)
	f.exec(t, `UPDATE gateway_eval_evaluators SET rule='{"kind":"contains","value":"x"}' WHERE id='ev_code'`)
	f.exec(t, `INSERT INTO gateway_eval_scores(id,team_id,name,data_type,value,string_value,comment,source,target_type,target_id,metadata,created_by) VALUES
 ('s_judge',$1,'helpful','numeric',0.9,NULL,'Because the answer is right.','eval','request','req_1','{"evaluator_id":"ev_pass","evaluator_version":2,"judge_request_id":"evalrule.r.req_1"}','rule:r'),
 ('s_fail',$1,'helpful','numeric',0.2,NULL,NULL,'eval','request','req_2','{"evaluator_id":"ev_pass","evaluator_version":3}','rule:r'),
 ('s_code',$1,'has_word','boolean',1,NULL,NULL,'eval','request','req_2','{"evaluator_id":"ev_code","evaluator_version":1}','rule:c'),
 ('s_human',$1,'tone','categorical',NULL,'good','looks fine','annotation','request','req_1',NULL,'user_a'),
 ('s_api',$1,'thumbs','boolean',1,NULL,NULL,'api','session','sess_1',NULL,'key:k'),
 ('s_run',$1,'helpful','numeric',0.5,NULL,'meh','eval','run_item','run_x/item_1','{"evaluator_id":"ev_pass","evaluator_version":3}','evaluator:ev_pass')`, f.team.ID)
	// A first pass of two rows, then the rest: resumable.
	// An administrator asks for a batch now instead of waiting for the
	// worker's next pass.
	backfill := func(limit int) (migrated int64) {
		t.Helper()
		var out struct {
			Migrated int64 `json:"migrated"`
		}
		if err := json.Unmarshal([]byte(f.write(t, "POST", "/api/v1/admin/evaluations/backfill?limit="+strconv.Itoa(limit), "")), &out); err != nil {
			t.Fatal(err)
		}
		return out.Migrated
	}
	if n := backfill(2); n != 2 {
		t.Fatal(n)
	}
	st, err := f.db.BackfillState(ctx)
	if err != nil || st.Migrated != 2 || st.Remaining != 4 || st.FinishedAt != nil {
		t.Fatalf("%+v %v", st, err)
	}
	for backfill(100) != 0 {
	}
	st, _ = f.db.BackfillState(ctx)
	if st.Migrated != 6 || st.Remaining != 0 || st.FinishedAt == nil {
		t.Fatalf("%+v", st)
	}
	get := func(id string) store.EvalScore {
		sc, err := f.db.GetScore(ctx, id, true, nil)
		if err != nil {
			t.Fatal(id, err)
		}
		return sc
	}
	judge := get("s_judge")
	if judge.Scope != "span" || judge.TraceID != trace1 || judge.RequestID != "req_1" || judge.SessionID != "sess_1" || judge.Source != "llm" || judge.EvaluatorID != "ev_pass" || judge.EvaluatorVersion == nil || *judge.EvaluatorVersion != 2 ||
		judge.JudgeRequestID != "evalrule.r.req_1" || judge.Assessment != "pass" || !judge.AssessmentBackfilled || judge.MetricType != "score" || judge.Origin != "app" || judge.KeyID != "key_1" || judge.Principal != "user:ana" || judge.OrganizationID != "org_default" || judge.Model != "support-model" {
		t.Fatalf("judge %+v", judge)
	}
	if judge.Comment != "" || judge.ReasoningRef == "" {
		t.Fatalf("judge reasoning not moved: %+v", judge)
	}
	var plain []byte
	if err := f.conn.QueryRow(ctx, `SELECT ciphertext FROM gateway_eval_reasoning WHERE id='s_judge'`).Scan(&plain); err != nil || strings.Contains(string(plain), "Because") {
		t.Fatal("reasoning not encrypted", err)
	}
	var shown struct {
		Reasoning      string `json:"reasoning"`
		ReasoningState string `json:"reasoning_state"`
	}
	if err := json.Unmarshal([]byte(f.write(t, "GET", "/api/v1/admin/evaluations/s_judge", "")), &shown); err != nil || shown.Reasoning != "Because the answer is right." {
		t.Fatal("reasoning not readable by a content reader", err, shown)
	}
	if fail := get("s_fail"); fail.Assessment != "fail" || fail.TraceID != trace2 {
		t.Fatalf("another team's request log row was used or the pass criteria ignored: %+v", fail)
	}
	if code := get("s_code"); code.Source != "code" || code.Assessment != "none" {
		t.Fatalf("code %+v", code)
	}
	if human := get("s_human"); human.Source != "human" || human.Comment != "looks fine" || human.ReasoningRef != "" || human.Assessment != "none" || !human.AssessmentBackfilled {
		t.Fatalf("human comments stay in clear %+v", human)
	}
	// A result with no request behind it records what a request would: its
	// team's organization (one chain, Organization -> Team), the same tenant
	// as the team's other results.
	if api := get("s_api"); api.Scope != "session" || api.SessionID != "sess_1" || api.Source != "api" || api.OrganizationID == "" || api.OrganizationID != get("s_human").OrganizationID {
		t.Fatalf("api %+v", api)
	}
	if run := get("s_run"); run.Scope != "run_item" || run.Origin != "experiment" || run.Assessment != "fail" {
		t.Fatalf("run %+v", run)
	}
}

// Regressions: a human result keeps its trace in annotated
// retention, and an end-user erasure removes results on the user's
// request spans and their encrypted reasoning, not only request targets.
func TestEvaluationRetentionAndErasurePostgres(t *testing.T) {
	f := newEvaluationFixture(t, true)
	ctx := context.Background()
	f.exec(t, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,end_user) VALUES(now()-interval '1 hour','req_e',$1,'user:ana','key_1',$2,'chat','m','a',200,1,'eu-erase')`, strings.Repeat("c", 32), f.team.ID)
	f.exec(t, `INSERT INTO gateway_eval_scores(id,team_id,name,data_type,value,source,target_type,target_id,created_by,scope,trace_id,span_id,request_id,end_user,reasoning_ref) VALUES
 ('s_span',$1,'latency','boolean',1,'api','span',$2,'key:k','span',$3,'00f067aa0ba902b7','req_e','eu-erase','s_span'),
 ('s_rev',$1,'tone','categorical',NULL,'human','request','req_e','user_a','span',$3,NULL,'req_e','eu-erase',NULL)`, f.team.ID, strings.Repeat("c", 32)+"/00f067aa0ba902b7", strings.Repeat("c", 32))
	f.exec(t, `INSERT INTO gateway_eval_reasoning(id,team_id,request_id,ciphertext) VALUES('s_span',$1,'req_e','\x00')`, f.team.ID)
	got, err := f.db.AnnotatedRequestsBetween(ctx, time.Now().Add(-2*time.Hour), time.Now(), 10)
	if err != nil || len(got) != 1 || got[0].RequestID != "req_e" {
		t.Fatal("a human result no longer keeps its trace", got, err)
	}
	job, _, err := f.db.RequestEndUserDeletion(ctx, "", f.team.ID, "eu-erase", "req-del")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10 && job.State == "pending"; i++ {
		if job, _, err = f.db.ProcessEndUserDeletion(ctx, job.ID, 100, store.EndUserMinSettle); err != nil {
			t.Fatal(err)
		}
	}
	var scores, reasoning int
	if err := f.conn.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_eval_scores WHERE request_id='req_e'),(SELECT count(*) FROM gateway_eval_reasoning WHERE request_id='req_e')`).Scan(&scores, &reasoning); err != nil || scores != 0 || reasoning != 0 {
		t.Fatal("erasure left results or reasoning", job.State, scores, reasoning, err)
	}
}
