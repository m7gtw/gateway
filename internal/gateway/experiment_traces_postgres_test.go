package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// A 4-item run with two
// judges is 4 traces, each with the item's request span and its 2 judge
// spans nested (their judge requests under them); per-item and per-run
// cost equal the ledger; the dataset's versions name what changed, the
// diff and the restore are exact, a run pins an older version; a past run
// is judged again with an estimate first and keeps one result per item and
// evaluator; experiment_finished is recorded once per run with its team
// and organization; the alias lists the run; a suite fails below its
// threshold through the public API; another organization reads none of it.
func TestExperimentTracesPostgres(t *testing.T) { runExperimentTraces(t, false) }

func TestExperimentTracesPostgresClickHouse(t *testing.T) { runExperimentTraces(t, true) }

func runExperimentTraces(t *testing.T, analyticsStore bool) {
	l := newTracingLab(t, analyticsStore, true)
	ctx := t.Context()
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{evaltypes.ExperimentTracesFlag, "regression_suites", evaltypes.AliasEvaluatorUsageFlag, "evals_public_api"} {
			c.Features[f] = true
		}
		c.Alerting.Channels = append(c.Alerting.Channels, config.AlertChannel{ID: "experiments", Name: "Experiments", Kind: "webhook", URLEnv: "TEST_TRACING_ALERT_URL", Events: []string{config.ExperimentFinishedEvent}})
		c.Keys[0].Scopes = append(c.Keys[0].Scopes, "evals:read", "evals:write")
		c.Keys[1].Scopes = append(c.Keys[1].Scopes, "evals:read", "evals:write")
	})
	var concise store.EvalEvaluator
	if got := l.asAdmin("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+l.acmeTeam+`","name":"concise","judge_model":"judge","prompt":"Is {{output}} concise for {{input}}?","output":{"data_type":"boolean","pass":{"op":"eq","value":1}}}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &concise) != nil {
		t.Fatal("evaluator", got.Code, got.Body.String())
	}
	var ds store.EvalDataset
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+l.acmeTeam+`","name":"capitals"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &ds) != nil {
		t.Fatal("dataset", got.Code, got.Body.String())
	}
	put := func(item, body string) store.EvalDatasetItem {
		t.Helper()
		var it store.EvalDatasetItem
		if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/"+item, body); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &it) != nil {
			t.Fatal("item", item, got.Code, got.Body.String())
		}
		return it
	}
	for _, c := range []string{"fr", "de", "it", "es"} {
		put(c, `{"input":"Capital of `+c+`?","expected_output":"city `+c+`"}`)
	}
	first := put("fr", `{"input":"Capital of fr?","expected_output":"Paris","note":"fix the answer"}`)
	if first.Source != "manual" || first.CreatedBy == "" {
		t.Fatalf("a recorded write keeps its source and author: %+v", first)
	}

	// --- versions, diff ---
	var versions struct {
		Versions []store.DatasetVersion `json:"versions"`
		Total    int                    `json:"total"`
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/datasets/"+ds.ID+"/versions", l.acmeUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &versions) != nil {
		t.Fatal("versions", got.Code, got.Body.String())
	}
	if versions.Total != 5 || versions.Versions[0].Changed != 1 || versions.Versions[0].Added != 0 || versions.Versions[0].Items != 4 || versions.Versions[0].Note != "fix the answer" || versions.Versions[0].Actor == "" || versions.Versions[4].Added != 1 {
		t.Fatalf("versions %+v", versions)
	}
	before := versions.Versions[1].At
	var diff struct {
		Changes []store.DatasetItemChange `json:"changes"`
		Summary map[string]int            `json:"summary"`
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/datasets/"+ds.ID+"/diff?from="+before.Format(time.RFC3339Nano), l.acmeUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &diff) != nil {
		t.Fatal("diff", got.Code, got.Body.String())
	}
	if len(diff.Changes) != 1 || diff.Changes[0].ItemID != "fr" || diff.Changes[0].Change != "changed" || strings.Join(diff.Changes[0].Fields, ",") != "expected_output" || string(diff.Changes[0].Before.ExpectedOutput) != `"city fr"` || string(diff.Changes[0].After.ExpectedOutput) != `"Paris"` {
		t.Fatalf("diff %+v", diff)
	}
	// Another organization reads none of it.
	for _, path := range []string{"/versions", "/diff?from=" + before.Format(time.RFC3339Nano), "/items/fr/history"} {
		if got := adminGet(l.s, "/api/v1/admin/evals/datasets/"+ds.ID+path, l.globexUser); got.Code != 404 {
			t.Fatal("Globex read Acme's dataset", path, got.Code)
		}
	}

	// --- a traced run: 4 items, 2 judges, 4 traces ---
	var run store.EvalRun
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/runs", `{"name":"","dataset_id":"`+ds.ID+`","model":"public","evaluator_ids":["`+l.acmeEv.ID+`","`+concise.ID+`"]}`); got.Code >= 300 || json.Unmarshal(got.Body.Bytes(), &run) != nil {
		t.Fatal("run", got.Code, got.Body.String())
	}
	if !run.Traced || !strings.HasPrefix(run.Name, "capitals · ") {
		t.Fatalf("run %+v", run)
	}
	waitRun := func(id string) {
		t.Helper()
		l.waitFor("run "+id, func() bool {
			return l.count(`SELECT count(*) FROM gateway_eval_runs WHERE id=$1 AND status IN('completed','failed')`, id) == 1
		})
	}
	waitRun(run.ID)
	var detail struct {
		Run   store.EvalRun       `json:"run"`
		Items []store.EvalRunItem `json:"items"`
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/runs/"+run.ID, l.acmeUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &detail) != nil {
		t.Fatal("run detail", got.Code, got.Body.String())
	}
	traces := map[string]bool{}
	for _, it := range detail.Items {
		if it.Status != "completed" || it.TraceID == "" || it.SpanID == "" || it.ItemVersion == nil || len(it.Scores) != 2 {
			t.Fatalf("item %+v", it)
		}
		traces[it.TraceID] = true
		for _, sc := range it.Scores {
			if sc.TraceID != it.TraceID || sc.SpanID != it.SpanID || sc.JudgeTraceID != it.TraceID || sc.JudgeCostUSD == nil || !sameDecimal(*sc.JudgeCostUSD, "0.00011") {
				t.Fatalf("result %+v of item %s", sc, it.ItemID)
			}
		}
	}
	if len(traces) != 4 {
		t.Fatalf("%d traces for 4 items", len(traces))
	}
	// Every call the run made, item calls and judges, is in those 4 traces.
	if n := l.count(`SELECT count(DISTINCT trace_id) FROM gateway_usage_events WHERE team=$1 AND principal=$2`, l.acmeTeam, "eval:"+run.ID); n != 4 {
		t.Fatalf("the run's calls are in %d traces, not 4", n)
	}
	for _, it := range detail.Items {
		l.waitFor("the spans of "+it.ItemID, func() bool {
			code, v := l.trace(l.acmeUser, it.TraceID)
			judges := 0
			for _, sp := range v.Spans {
				if sp.Kind == store.SpanKindJudge && sp.ParentSpanID == it.SpanID {
					judges++
				}
			}
			return code == 200 && judges == 2 && len(v.Spans) >= 5
		})
	}
	item := detail.Items[0]
	_, view := l.trace(l.acmeUser, item.TraceID)
	judges, nested := 0, 0
	byID := map[string]store.SpanRow{}
	for _, sp := range view.Spans {
		byID[sp.SpanID] = sp
	}
	for _, sp := range view.Spans {
		if sp.Kind == store.SpanKindJudge {
			judges++
			if sp.ParentSpanID != item.SpanID {
				t.Fatalf("judge span %s is not a child of the item span", sp.SpanID)
			}
		}
		if sp.Kind == store.SpanKindRequest && sp.SpanID != item.SpanID && byID[sp.ParentSpanID].Kind == store.SpanKindJudge {
			nested++
		}
		if sp.SpanID == item.SpanID {
			var a map[string]any
			_ = json.Unmarshal(sp.Attributes, &a)
			if a["experiment_run_id"] != run.ID || a["experiment_dataset_id"] != ds.ID || a["experiment_item_id"] != item.ItemID || a["experiment_item_version"] == nil {
				t.Fatalf("item span attributes %v", a)
			}
		}
	}
	if judges != 2 || nested != 2 || view.JudgeOf != nil || view.Experiment == nil || view.Experiment.RunID != run.ID || view.Experiment.ItemID != item.ItemID {
		t.Fatalf("item trace: %d judges, %d nested judge requests, judge_of %+v, experiment %+v", judges, nested, view.JudgeOf, view.Experiment)
	}
	if code, _ := l.trace(l.globexUser, item.TraceID); code == 200 {
		t.Fatal("Globex read an Acme item trace")
	}
	// Run cost equals the ledger: the item calls and every judge call.
	var ledger string
	if err := l.sql.QueryRow(ctx, `SELECT sum(v.amount_usd)::text FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.team=$1 AND e.principal=$2`, l.acmeTeam, "eval:"+run.ID).Scan(&ledger); err != nil {
		t.Fatal(err)
	}
	if detail.Run.Cost == nil || detail.Run.Cost.State != "known" || !sameDecimal(detail.Run.Cost.KnownUSD, ledger) || detail.Run.Cost.Requests != 12 {
		t.Fatalf("run cost %+v, ledger %s", detail.Run.Cost, ledger)
	}
	var tr struct {
		TraceIDs []string `json:"trace_ids"`
		Query    string   `json:"query"`
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/runs/"+run.ID+"/traces", l.acmeUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &tr) != nil || len(tr.TraceIDs) != 4 || !strings.Contains(tr.Query, run.ID) {
		t.Fatal("run traces", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/runs/"+run.ID+"/traces", l.globexUser); got.Code != 404 {
		t.Fatal("Globex read Acme's run traces", got.Code)
	}

	// --- experiment_finished: once, with the run's team and organization ---
	var detailJSON []byte
	if err := l.sql.QueryRow(ctx, `SELECT detail FROM gateway_alert_events WHERE event='experiment_finished' AND subject=$1`, run.ID).Scan(&detailJSON); err != nil {
		t.Fatal("experiment_finished", err)
	}
	var ev map[string]string
	_ = json.Unmarshal(detailJSON, &ev)
	if ev["team"] != l.acmeTeam || ev["organization"] != l.acme || ev["items"] != "4" || ev["dataset_version"] != "5" || ev["status"] != "completed" || !strings.Contains(ev["scores"], "concise") || ev["duration_ms"] == "" {
		t.Fatalf("experiment_finished detail %v", ev)
	}
	// A run that ends again (a replica resumes it after the one that
	// finished it died before releasing it) reports nothing twice.
	l.exec(`UPDATE gateway_eval_runs SET status='running',lease_owner=NULL,lease_until=NULL WHERE id=$1`, run.ID)
	l.s.ResumeEvalRuns(ctx)
	l.waitFor("the resumed run to end again", func() bool {
		return l.count(`SELECT count(*) FROM gateway_eval_runs WHERE id=$1 AND status='completed'`, run.ID) == 1
	})
	if n := l.count(`SELECT count(*) FROM gateway_alert_events WHERE event='experiment_finished' AND subject=$1`, run.ID); n != 1 {
		t.Fatalf("experiment_finished recorded %d times", n)
	}

	// --- the alias lists the run, for its own organization only ---
	var used struct {
		Experiments []store.AliasExperiment `json:"experiments"`
	}
	if got := adminGet(l.s, "/api/v1/admin/models/judge/experiments", l.acmeUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &used) != nil || len(used.Experiments) != 1 || used.Experiments[0].ID != run.ID || strings.Join(used.Experiments[0].Uses, ",") != "judge" {
		t.Fatal("alias experiments", got.Code, got.Body.String())
	}
	used.Experiments = nil
	if got := adminGet(l.s, "/api/v1/admin/models/public/experiments", l.globexUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &used) != nil || len(used.Experiments) != 0 {
		t.Fatal("Globex saw Acme's experiments on the alias", got.Code, got.Body.String())
	}

	// --- re-run an evaluator on the past run ---
	var est struct {
		Estimate runEvaluationEstimate `json:"estimate"`
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/runs/"+run.ID+"/evaluations", `{"evaluator_ids":["`+concise.ID+`"],"dry_run":true}`); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &est) != nil {
		t.Fatal("estimate", got.Code, got.Body.String())
	}
	if est.Estimate.Items != 4 || est.Estimate.JudgeCalls != 4 || est.Estimate.EstimatedUSD == nil || est.Estimate.State != "known" || !sameDecimal(*est.Estimate.EstimatedUSD, "0.00044") {
		t.Fatalf("estimate %+v", est.Estimate)
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "POST", "/api/v1/admin/evals/runs/"+run.ID+"/evaluations", `{"evaluator_ids":["`+concise.ID+`"]}`); got.Code != 404 {
		t.Fatal("Globex judged Acme's run again", got.Code)
	}
	var started struct {
		Evaluation store.RunEvaluation `json:"evaluation"`
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/runs/"+run.ID+"/evaluations", `{"evaluator_ids":["`+concise.ID+`"]}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &started) != nil {
		t.Fatal("run evaluation", got.Code, got.Body.String())
	}
	l.waitFor("the run evaluation", func() bool {
		return l.count(`SELECT count(*) FROM gateway_eval_run_evaluations WHERE id=$1 AND status='completed' AND done=4`, started.Evaluation.ID) == 1
	})
	if n := l.count(`SELECT count(*) FROM gateway_eval_scores WHERE run_id=$1 AND name='concise' AND valid`, run.ID); n != 4 {
		t.Fatalf("%d concise results after the re-run, want one per item", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE principal=$1 AND request_id LIKE '%.judge.`+concise.ID+`.%'`, "eval:"+run.ID); n != 8 {
		t.Fatalf("%d judge calls of concise in the ledger, want 8", n)
	}
	// A run evaluation resumed after a restart judges no pair twice: the
	// judge calls stay 8 and the progress stays 4 of 4.
	l.exec(`UPDATE gateway_eval_run_evaluations SET status='queued',done=0 WHERE id=$1`, started.Evaluation.ID)
	l.s.ResumeEvalRuns(ctx)
	l.waitFor("the resumed run evaluation", func() bool {
		return l.count(`SELECT count(*) FROM gateway_eval_run_evaluations WHERE id=$1 AND status='completed'`, started.Evaluation.ID) == 1
	})
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE principal=$1 AND request_id LIKE '%.judge.`+concise.ID+`.%'`, "eval:"+run.ID); n != 8 {
		t.Fatalf("a resumed run evaluation paid again: %d judge calls", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_eval_run_evaluations WHERE id=$1 AND done=4 AND status='completed'`, started.Evaluation.ID); n != 1 {
		t.Fatal("the resumed run evaluation's progress")
	}

	// --- an older version, pinned ---
	var pinned store.EvalRun
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/runs", `{"name":"old","dataset_id":"`+ds.ID+`","model":"public","dataset_as_of":"`+before.Format(time.RFC3339Nano)+`"}`); got.Code >= 300 || json.Unmarshal(got.Body.Bytes(), &pinned) != nil {
		t.Fatal("pinned run", got.Code, got.Body.String())
	}
	if !pinned.DatasetAsOf.Equal(before) || pinned.Total != 4 {
		t.Fatalf("pinned run %+v", pinned)
	}
	waitRun(pinned.ID)
	if got := adminGet(l.s, "/api/v1/admin/evals/runs/"+pinned.ID, l.acmeUser); got.Code != 200 || !strings.Contains(got.Body.String(), `"city fr"`) {
		t.Fatal("the pinned run did not run the older version", got.Body.String())
	}
	// --- item history and restore ---
	var hist struct {
		Versions []store.EvalDatasetItem `json:"versions"`
		Runs     []store.ItemRun         `json:"runs"`
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/datasets/"+ds.ID+"/items/fr/history", l.acmeUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &hist) != nil || len(hist.Versions) != 2 || len(hist.Runs) != 2 || hist.Runs[1].TraceID == "" {
		t.Fatal("history", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/fr/restore", `{"valid_from":"`+hist.Versions[1].ValidFrom.Format(time.RFC3339Nano)+`"}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"city fr"`) || !strings.Contains(got.Body.String(), `"restore"`) {
		t.Fatal("restore", got.Code, got.Body.String())
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "POST", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/fr/restore", `{"valid_from":"`+hist.Versions[1].ValidFrom.Format(time.RFC3339Nano)+`"}`); got.Code != 404 {
		t.Fatal("Globex restored Acme's item", got.Code)
	}

	// --- a regression suite through the public API ---
	l.up.mu.Lock()
	l.up.failInput = "The answer names a city"
	l.up.mu.Unlock()
	put("xx", `{"input":"Capital of flaky country?","metadata":{"assertions":[{"name":"names a city","text":"The answer names a city"}]}}`)
	var suite store.EvalSuite
	body := `{"team_id":"` + l.acmeTeam + `","name":"capitals gate","dataset_id":"` + ds.ID + `","model":"public","judge_model":"judge","runs_per_item":3,"pass_threshold":2,"min_pass_rate":0.9,"assertions":[{"name":"helpful","evaluator_id":"` + l.acmeEv.ID + `"},{"name":"short","text":"The answer is one sentence"}]}`
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/suites", body); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &suite) != nil {
		t.Fatal("suite", got.Code, got.Body.String())
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "POST", "/api/v1/admin/evals/suites/"+suite.ID+"/runs", ``); got.Code != 404 {
		t.Fatal("Globex ran Acme's suite", got.Code)
	}
	public := func(token, method, path string) *httptest.ResponseRecorder {
		return l.send(token, method, path, "", "")
	}
	var verdict suiteVerdict
	if got := public(testToken, "POST", "/v1/eval-suites/"+suite.ID+"/runs"); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &verdict) != nil || verdict.Verdict != "running" {
		t.Fatal("public suite run", got.Code, got.Body.String())
	}
	if got := public(globexToken, "GET", "/v1/eval-suites/runs/"+verdict.RunID); got.Code != 404 {
		t.Fatal("a Globex key read Acme's suite run", got.Code)
	}
	waitRun(verdict.RunID)
	if got := public(testToken, "GET", "/v1/eval-suites/runs/"+verdict.RunID); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &verdict) != nil {
		t.Fatal("suite verdict", got.Code, got.Body.String())
	}
	if verdict.Verdict != "failed" || verdict.ExitCode == nil || *verdict.ExitCode != 1 || verdict.Items != 5 || verdict.PassedItems != 4 || len(verdict.FailedItems) != 1 || verdict.FailedItems[0].ItemID != "xx" || verdict.FailedItems[0].Trials != 3 || verdict.FailedItems[0].PassedTrials != 1 {
		t.Fatalf("verdict %+v", verdict)
	}
	// A result of the same name written by someone else (a reviewer, the
	// API) never decides the verdict: only the judge's own result counts.
	l.exec(`INSERT INTO gateway_eval_scores(id,team_id,name,data_type,value,source,target_type,target_id,run_id,created_by,scope,assessment,metric_type,status,valid,revision)
SELECT 'human_'||i.item_id,$2,'names a city','boolean',1,'annotation','run_item',$1||'/'||i.item_id,$1,'reviewer','run_item','pass','boolean','ok',true,1 FROM gateway_eval_run_items i WHERE i.run_id=$1 AND i.item_id LIKE 'xx:t%'`, verdict.RunID, l.acmeTeam)
	if got := public(testToken, "GET", "/v1/eval-suites/runs/"+verdict.RunID); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &verdict) != nil || verdict.Verdict != "failed" {
		t.Fatal("another result of the same name flipped the verdict", got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/runs/"+verdict.RunID+"/evaluations", `{"evaluator_ids":["`+concise.ID+`"]}`); got.Code != 409 {
		t.Fatal("a suite run was evaluated again", got.Code, got.Body.String())
	}
	// The item's own assertion was judged on its trials only.
	if n := l.count(`SELECT count(*) FROM gateway_eval_scores WHERE run_id=$1 AND name='names a city' AND source<>'annotation'`, verdict.RunID); n != 3 {
		t.Fatalf("the item assertion has %d results, want its 3 trials", n)
	}
	// At 0.8 the same results pass.
	body = strings.Replace(body, `"min_pass_rate":0.9`, `"min_pass_rate":0.8`, 1)
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/v1/admin/evals/suites/"+suite.ID, body); got.Code != 200 {
		t.Fatal("suite update", got.Code, got.Body.String())
	}
	if got := public(testToken, "POST", "/v1/eval-suites/"+suite.ID+"/runs"); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &verdict) != nil {
		t.Fatal("second suite run", got.Code, got.Body.String())
	}
	waitRun(verdict.RunID)
	if got := public(testToken, "GET", "/v1/eval-suites/runs/"+verdict.RunID); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &verdict) != nil || verdict.Verdict != "passed" || *verdict.ExitCode != 0 {
		t.Fatal("second verdict", got.Code, got.Body.String())
	}
}

// With experiment_traces off a run is exactly what it was: items are
// separate traces from their judges, nothing is recorded on the run
// items, no version history, no event, and the new routes answer 404.
func TestExperimentTracesOffPostgres(t *testing.T) {
	l := newTracingLab(t, false, true)
	var ds store.EvalDataset
	if got := l.asAdmin("POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+l.acmeTeam+`","name":"off"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &ds) != nil {
		t.Fatal("dataset", got.Code, got.Body.String())
	}
	if got := l.asAdmin("PUT", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/q", `{"input":"Capital of France?"}`); got.Code != 200 || strings.Contains(got.Body.String(), `"source"`) {
		t.Fatal("item", got.Code, got.Body.String())
	}
	var run store.EvalRun
	if got := l.asAdmin("POST", "/api/v1/admin/evals/runs", `{"name":"off","dataset_id":"`+ds.ID+`","model":"public","evaluator_ids":["`+l.acmeEv.ID+`"]}`); got.Code >= 300 || json.Unmarshal(got.Body.Bytes(), &run) != nil || run.Traced {
		t.Fatal("run", got.Code, got.Body.String())
	}
	l.waitFor("the run", func() bool {
		return l.count(`SELECT count(*) FROM gateway_eval_runs WHERE id=$1 AND status IN('completed','failed')`, run.ID) == 1
	})
	if n := l.count(`SELECT count(*) FROM gateway_eval_run_items WHERE run_id=$1 AND (trace_id IS NOT NULL OR item_version IS NOT NULL)`, run.ID); n != 0 {
		t.Fatal("run items recorded traces with the flag off")
	}
	if n := l.count(`SELECT count(*) FROM gateway_eval_dataset_versions`); n != 0 {
		t.Fatal("a version note was recorded with the flag off")
	}
	if n := l.count(`SELECT count(*) FROM gateway_alert_events WHERE event='experiment_finished'`); n != 0 {
		t.Fatal("experiment_finished recorded with the flag off")
	}
	for _, path := range []string{"/api/v1/admin/evals/datasets/" + ds.ID + "/versions", "/api/v1/admin/evals/runs/" + run.ID + "/traces", "/api/v1/admin/evals/suites", "/api/v1/admin/models/judge/experiments"} {
		if got := adminGet(l.s, path, l.admin); got.Code != 404 {
			t.Fatal(path, "answered with the flag off", got.Code)
		}
	}
	if got := l.asAdmin("POST", "/api/v1/admin/evals/runs", `{"name":"pin","dataset_id":"`+ds.ID+`","model":"public","dataset_as_of":"2026-01-01T00:00:00Z"}`); got.Code != 400 {
		t.Fatal("dataset_as_of accepted with the flag off", got.Code)
	}
}

// The verdict as the API answers it (ee/regressionsuites writes it).
// suiteVerdict is the CI answer of a suite run.
type suiteVerdict struct {
	RunID       string `json:"run_id"`
	SuiteID     string `json:"suite_id"`
	SuiteName   string `json:"suite_name"`
	Status      string `json:"status"`
	Verdict     string `json:"verdict"`
	ExitCode    *int   `json:"exit_code,omitempty"`
	Items       int    `json:"items"`
	PassedItems int    `json:"passed_items"`
	// PassRate is the share of passing items; MinPassRate the suite's.
	PassRate      *float64                `json:"pass_rate,omitempty"`
	MinPassRate   float64                 `json:"min_pass_rate"`
	RunsPerItem   int                     `json:"runs_per_item"`
	PassThreshold int                     `json:"pass_threshold"`
	Assertions    []suiteAssertionOutcome `json:"assertions"`
	FailedItems   []suiteItemOutcome      `json:"failed_items"`
	DatasetAsOf   time.Time               `json:"dataset_as_of"`
}

type suiteAssertionOutcome struct {
	Name     string   `json:"name"`
	Passed   int      `json:"passed"`
	Judged   int      `json:"judged"`
	PassRate *float64 `json:"pass_rate,omitempty"`
}

type suiteItemOutcome struct {
	ItemID        string   `json:"item_id"`
	Trials        int      `json:"trials"`
	PassedTrials  int      `json:"passed_trials"`
	PassThreshold int      `json:"pass_threshold"`
	Failing       []string `json:"failing"`
}
