package gateway

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestCodeEvaluatorsPostgres(t *testing.T)           { runCodeEvaluators(t, false) }
func TestCodeEvaluatorsPostgresClickHouse(t *testing.T) { runCodeEvaluators(t, true) }

// on both span engines, with two organizations: a
// JavaScript code evaluator judges live spans in the sandbox, a trace one
// is run on demand on a chosen trace, the sandbox's limits are error and
// skipped results, runs over a query report progress and cancel, the
// library and the runtime answer only with the flag, a placeholder blocks
// publishing, and nothing crosses organizations.
func runCodeEvaluators(t *testing.T, analyticsStore bool) {
	l := &evaluatorLab{tracingLab: newTracingLab(t, analyticsStore, true)}
	ctx := t.Context()
	admin := "/api/v1/admin"
	// The lab's judges stay out of the way.
	for _, id := range []string{l.acmeEv.ID, l.globEv.ID} {
		if _, err := l.db.SetEvaluatorStatus(ctx, id, true, nil, store.EvaluatorPaused, "test", "test", ""); err != nil {
			t.Fatal(err)
		}
	}
	// --- with the flag off: no code, the eight judges, no runtime ---
	code := `function evaluate(data) { console.log("len", data.output.length); return {value: data.output.length > 0, reasoning: "answered " + data.output.length + " chars"} }`
	body := func(name, scope, src string, extra string) string {
		raw, _ := json.Marshal(src)
		return `{"team_id":"` + l.acmeTeam + `","name":"` + name + `","scope":"` + scope + `","code":` + string(raw) + `,"output":{"data_type":"boolean","pass":{"op":"eq","value":1}}` + extra + `}`
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators", body("answered", "span", code, "")); got.Code != 404 || !strings.Contains(got.Body.String(), "code_evaluators") {
		t.Fatal("a code evaluator with the flag off", got.Code, got.Body.String())
	}
	if n := len(l.get(l.acmeUser, "/evals/evaluator-templates", 200)["data"].([]any)); n != 8 {
		t.Fatal("templates with the flag off", n)
	}
	l.get(l.acmeUser, "/evals/code-builtins", 404)
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+l.acmeEv.ID+"/run", `{"targets":[{"trace_id":"`+strings.Repeat("ab", 16)+`"}]}`, 404)

	// --- the flag on ---
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["code_evaluators"] = true
		c.Features["usage_tags"], c.Features["session_tracking"], c.Features[traceExplorerFlag] = true, true, true
		c.UsageTags = config.UsageTagPolicy{AllowedValues: map[string][]string{"env": {"prod", "dev"}}}
		c.Evaluation = config.EvaluationConfig{SpanDelay: "0s", TraceIdle: "5s", SessionIdle: "6s", Code: config.EvaluationCodeConfig{TimeoutMS: 200}}
	})
	lib := l.get(l.acmeUser, "/evals/evaluator-templates", 200)
	if n := len(lib["data"].([]any)); n < 60 || len(lib["categories"].([]any)) != 9 {
		t.Fatal("the library", n)
	}
	if rt := l.get(l.acmeUser, "/evals/code-builtins", 200); rt["limits"].(map[string]any)["timeout_ms"].(float64) != 200 {
		t.Fatal("the runtime limits", rt["limits"])
	}
	// A source that does not compile, or reads no evaluate, is refused.
	for _, bad := range []string{`function evaluate( {`, `function judge(d) { return true }`} {
		if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators", body("bad", "span", bad, "")); got.Code != 400 {
			t.Fatal("bad source accepted", bad, got.Code)
		}
	}
	span := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators", body("answered", "span", code, `,"filter":"span.kind:request"`), 201)
	spanID := span["id"].(string)
	if span["type"] != "code" {
		t.Fatal("type", span["type"])
	}
	// The version's spec holds the code.
	if v := l.get(l.acmeUser, "/evals/evaluators/"+spanID+"/versions/1", 200); !strings.Contains(v["spec_text"].(string), "## Code\nfunction evaluate(data)") {
		t.Fatal("spec text", v["spec_text"])
	}
	// The test pane runs it on a real span and shows the console output to
	// a content reader; nothing is stored.
	l.s.refreshLiveEvaluators(ctx)
	l.sendIn(testToken, "code-1", l.traceID(), "prod", "")
	trace1, span1, _, err := evalsHost(l.s).TraceOfRequest(ctx, "code-1", []string{l.acmeTeam})
	if err != nil {
		t.Fatal(err)
	}
	test := l.call(l.admin, l.csrf, "POST", admin+"/evals/evaluators/"+spanID+"/test", `{"mode":"manual","target":{"trace_id":"`+trace1+`","span_id":"`+span1+`"}}`, 200)
	row := test["rows"].([]any)[0].(map[string]any)
	if row["status"] != "ok" || row["assessment"] != "pass" || row["logs"].([]any)[0] != "len 9" || row["data"] == nil {
		t.Fatalf("manual code test: %v", row)
	}
	// Published, it judges live spans, with no judge call and no cost.
	judgesBefore := l.up.judges
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+spanID+"/publish", `{}`, 200)
	l.s.refreshLiveEvaluators(ctx)
	l.sendIn(testToken, "code-2", l.traceID(), "prod", "")
	l.waitJobs(spanID, 1)
	l.runDue(spanID)
	res := l.resultsOf(spanID)
	if len(res) != 1 || res[0].Status != "ok" || res[0].Assessment != "pass" || res[0].Source != "code" || res[0].RequestID != "code-2" || *res[0].Value != 1 || res[0].JudgeTraceID == "" {
		t.Fatalf("live code result: %+v", res)
	}
	if l.up.judges != judgesBefore {
		t.Fatal("a code evaluator called a model")
	}
	// Its run is a judge span of type code, linked to the span it judged.
	l.waitFor("the code judge span", func() bool {
		_, judge := l.trace(l.acmeUser, res[0].JudgeTraceID)
		for _, sp := range judge.Spans {
			if sp.Kind == store.SpanKindJudge && strings.Contains(string(sp.Attributes), `"gateway.evaluation.evaluator.type":"code"`) {
				return true
			}
		}
		return false
	})

	// --- a trace evaluator, run on demand on one chosen trace ---
	errorsCode := `function evaluate(data) { const n = data.spans.filter((s) => s.status === "error").length; return {value: n, reasoning: n + " of " + data.spans.length} }`
	tr := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators", `{"team_id":"`+l.acmeTeam+`","name":"errors","scope":"trace","code":`+codeJSON(errorsCode)+`,"output":{"data_type":"numeric","min":0,"max":1000,"pass":{"op":"eq","value":0}}}`, 201)
	trID := tr["id"].(string)
	// A draft does not run on demand.
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+trID+"/run", `{"targets":[{"trace_id":"`+trace1+`"}]}`, 409)
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+trID+"/publish", `{}`, 200)
	// Paused, it still runs on demand (an explicit request); live traffic
	// does not reach it.
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+trID+"/status", `{"status":"paused"}`, 200)
	// A full selection (1,000 targets with span IDs) reaches the target
	// check; one more is refused by it, not by the body's size.
	full := func(n int) string {
		t := make([]string, n)
		for i := range t {
			t[i] = fmt.Sprintf(`{"trace_id":"%032x","span_id":"%016x"}`, i+1, i+1)
		}
		return `{"targets":[` + strings.Join(t, ",") + `],"dry_run":true}`
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+trID+"/run", full(config.EvaluationMaxMaxRunTargets)); got.Code != 200 || !strings.Contains(got.Body.String(), `"matched":0`) {
		t.Fatal("a full selection", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+trID+"/run", full(config.EvaluationMaxMaxRunTargets+1)); got.Code != 400 || !strings.Contains(got.Body.String(), "too_many_targets") {
		t.Fatal("past the cap", got.Code, got.Body.String())
	}
	dry := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+trID+"/run", `{"targets":[{"trace_id":"`+trace1+`","span_id":"`+span1+`"}],"dry_run":true}`, 200)
	if dry["matched"].(float64) != 1 || dry["queued"].(float64) != 0 {
		t.Fatal("dry run", dry)
	}
	run := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+trID+"/run", `{"targets":[{"trace_id":"`+trace1+`","span_id":"`+span1+`"}]}`, 202)
	runID := run["run"].(map[string]any)["id"].(string)
	if run["queued"].(float64) != 1 || run["source"] != "trace" {
		t.Fatal("run", run)
	}
	jobs := l.jobs(trID)
	if len(jobs) != 1 || jobs[0].Kind != store.EvaluatorJobOnDemand || jobs[0].RunID != runID || jobs[0].Target != trace1 {
		t.Fatalf("on-demand jobs: %+v", jobs)
	}
	l.runDue(trID)
	if res := l.resultsOf(trID); len(res) != 1 || res[0].Scope != "trace" || res[0].TraceID != trace1 || res[0].Value == nil || *res[0].Value != 0 || res[0].Assessment != "pass" {
		t.Fatalf("on-demand trace result: %+v", res)
	}
	got := l.get(l.acmeUser, "/evals/evaluators/"+trID+"/runs/"+runID, 200)
	if p := got["progress"].(map[string]any); p["finished"] != true || p["done"].(float64) != 1 || p["outcomes"].(map[string]any)["ok"].(float64) != 1 {
		t.Fatal("progress", got)
	}
	// Running it again on the same trace judges it again.
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+trID+"/run", `{"targets":[{"trace_id":"`+trace1+`"}]}`, 202)
	if n := len(l.jobs(trID)); n != 2 {
		t.Fatal("a second run of the same target queued", n)
	}
	l.runDue(trID)

	// --- limits are results: timeout, no result, invalid result ---
	for name, src := range map[string]string{
		"loops":   `function evaluate() { while (true) {} }`,
		"nothing": `function evaluate() { return null }`,
		"array":   `function evaluate() { return [1, 2] }`,
		"throws":  `function evaluate() { throw new Error("boom") }`,
	} {
		ev := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators", body(name, "span", src, ""), 201)
		id := ev["id"].(string)
		l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+id+"/publish", `{}`, 200)
		l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+id+"/run", `{"targets":[{"trace_id":"`+trace1+`","span_id":"`+span1+`"}]}`, 202)
		l.runDue(id)
		res := l.resultsOf(id)
		want := map[string][2]string{"loops": {"error", "code_timeout"}, "nothing": {"skipped", "code_no_result"}, "array": {"error", "code_invalid_result"}, "throws": {"error", "code_error"}}[name]
		if len(res) != 1 || res[0].Status != want[0] || res[0].StatusReason != want[1] || res[0].Source != "code" {
			t.Fatalf("%s: %+v", name, res)
		}
		// A deterministic failure is final: no retry.
		if jobs := l.jobs(id); jobs[0].Status == "pending" {
			t.Fatalf("%s retried: %+v", name, jobs[0])
		}
		l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+id+"/status", `{"status":"disabled"}`, 200)
	}

	// --- a run over a query, then cancelled before it started ---
	for i := 0; i < 3; i++ {
		l.sendIn(testToken, fmt.Sprintf("code-q-%d", i), l.traceID(), "dev", "")
	}
	q := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+trID+"/run", `{"query":{"scope":"traces","q":"tag.env:dev","limit":2}}`, 202)
	qrun := q["run"].(map[string]any)
	if q["queued"].(float64) != 2 || qrun["source"] != "query" || qrun["query"] != "tag.env:dev" {
		t.Fatal("query run", q)
	}
	cancelled := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+trID+"/runs/"+qrun["id"].(string)+"/cancel", `{}`, 200)
	if cancelled["status"] != "cancelled" || cancelled["progress"].(map[string]any)["cancelled"].(float64) != 2 {
		t.Fatal("cancel", cancelled)
	}
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+trID+"/runs/"+qrun["id"].(string)+"/cancel", `{}`, 409)
	// A job of the cancelled run that comes back to the queue afterwards (a
	// retry, a released lease) ends cancelled at the next claim instead of
	// running.
	if _, err := l.sql.Exec(ctx, `UPDATE gateway_eval_jobs SET status='pending',outcome=NULL,finished_at=NULL,next_at=now() WHERE run_id=$1`, qrun["id"]); err != nil {
		t.Fatal(err)
	}
	// The worker ends the jobs of a cancelled run where it claims; that
	// none of them ran is what the count below and the absence of a
	// result prove.
	runDueEvaluatorJobs(t, l.s, l.sql)
	var waiting int
	if err := l.sql.QueryRow(ctx, `SELECT count(*) FROM gateway_eval_jobs WHERE run_id=$1 AND NOT (status='done' AND outcome='cancelled')`, qrun["id"]).Scan(&waiting); err != nil || waiting != 0 {
		t.Fatal("jobs of a cancelled run", waiting, err)
	}
	if runs := l.get(l.acmeUser, "/evals/evaluators/"+trID+"/runs", 200)["data"].([]any); len(runs) != 3 {
		t.Fatal("runs", len(runs))
	}
	// The cap.
	many := make([]string, 1001)
	for i := range many {
		many[i] = `{"trace_id":"` + fmt.Sprintf("%032x", i+1) + `"}`
	}
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+trID+"/run", `{"targets":[`+strings.Join(many, ",")+`]}`, 400)

	// --- organizations ---
	// Globex neither reads nor runs Acme's evaluator; Acme cannot run on
	// Globex's trace (it is not in Acme's span store).
	l.sendIn(globexToken, "code-globex", l.traceID(), "prod", "")
	gTrace, _, _, err := evalsHost(l.s).TraceOfRequest(ctx, "code-globex", []string{l.globTeam})
	if err != nil {
		t.Fatal(err)
	}
	l.get(l.globexUser, "/evals/evaluators/"+trID+"/runs", 404)
	l.call(l.globexUser, l.globexUserCSRF, "POST", admin+"/evals/evaluators/"+trID+"/run", `{"targets":[{"trace_id":"`+gTrace+`"}]}`, 404)
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+trID+"/run", `{"targets":[{"trace_id":"`+gTrace+`"}]}`, 422)
	// A session target is the team's only when the team has requests in it.
	l.sendIn(testToken, "code-sess-a", l.traceID(), "prod", "sess-acme")
	l.sendIn(globexToken, "code-sess-g", l.traceID(), "prod", "sess-globex")
	sess := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators", body("turns", "session", `function evaluate(d) { return d.traces.length > 0 }`, ""), 201)
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+sess["id"].(string)+"/publish", `{}`, 200)
	sdry := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+sess["id"].(string)+"/run", `{"targets":[{"session_id":"sess-acme"},{"session_id":"sess-globex"},{"session_id":"sess-nobody"}],"dry_run":true}`, 200)
	if sdry["matched"].(float64) != 1 {
		t.Fatal("session targets", sdry)
	}

	// --- evaluators declared in the configuration file ---
	declared := config.EvaluatorDeclaration{ID: "yaml_len", TeamID: l.acmeTeam, Name: "yaml_length", Code: `function evaluate(d) { return d.span.duration_ms < 60000 }`,
		Output: map[string]any{"data_type": "boolean", "pass": map[string]any{"op": "eq", "value": 1}}}
	editLiveConfig(l.s, func(c *config.Config) { c.Evaluation.Evaluators = []config.EvaluatorDeclaration{declared} })
	applyDeclaredEvaluators(l.s)
	y := l.evaluator("yaml_len")
	if y.ManagedBy != "yaml" || y.Status != store.EvaluatorActive || y.PublishedVersion == nil || *y.PublishedVersion != 1 || y.Type != store.EvaluatorTypeCode {
		t.Fatalf("declared evaluator: %+v", y.EvaluatorLive)
	}
	// The settings answer the declaration to Acme, whose evaluator it is,
	// and not to Globex.
	declaredIn := func(user string) int {
		ev := l.get(user, "/evaluation/settings", 200)["evaluation"].(map[string]any)["evaluators"]
		list, _ := ev.([]any)
		return len(list)
	}
	if a, g := declaredIn(l.acmeUser), declaredIn(l.globexUser); a != 1 || g != 0 {
		t.Fatal("declared evaluators in the settings", a, g)
	}
	for _, c := range [][3]string{{"PUT", "/evals/evaluators/yaml_len", body("yaml_length", "span", "function evaluate(d) { return false }", "")}, {"POST", "/evals/evaluators/yaml_len/status", `{"status":"paused"}`}, {"DELETE", "/evals/evaluators/yaml_len", ``}} {
		if got := l.do(l.acmeUser, l.acmeUserCSRF, c[0], admin+c[1], c[2]); got.Code != 409 {
			t.Fatal("a declared evaluator was written from the API:", c[0], c[1], got.Code, got.Body.String())
		}
	}
	applyDeclaredEvaluators(l.s)
	if v := l.evaluator("yaml_len").Version; v != 1 {
		t.Fatal("an unchanged declaration made a new version", v)
	}
	declared.Status, declared.Filter = "paused", "span.kind:request"
	editLiveConfig(l.s, func(c *config.Config) { c.Evaluation.Evaluators = []config.EvaluatorDeclaration{declared} })
	applyDeclaredEvaluators(l.s)
	if y := l.evaluator("yaml_len"); y.Version != 2 || *y.PublishedVersion != 2 || y.Status != store.EvaluatorPaused || y.Filter != "span.kind:request" {
		t.Fatalf("a changed declaration: %+v", y.EvaluatorLive)
	}
	// An edit that no longer passes the checks stops the old version: the
	// evaluator is disabled, and comes back when the entry passes again.
	broken := declared
	broken.Code = `function evaluate( {`
	editLiveConfig(l.s, func(c *config.Config) { c.Evaluation.Evaluators = []config.EvaluatorDeclaration{broken} })
	applyDeclaredEvaluators(l.s)
	if y := l.evaluator("yaml_len"); y.Status != store.EvaluatorDisabled || y.Version != 2 {
		t.Fatalf("a broken declaration: %+v", y.EvaluatorLive)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Evaluation.Evaluators = []config.EvaluatorDeclaration{declared} })
	applyDeclaredEvaluators(l.s)
	if y := l.evaluator("yaml_len"); y.Status != store.EvaluatorPaused || y.Version != 2 {
		t.Fatalf("a mended declaration: %+v", y.EvaluatorLive)
	}
	// Globex cannot take the ID of another team's declared evaluator, and
	// an evaluator the console made is never taken over by the file.
	editLiveConfig(l.s, func(c *config.Config) {
		c.Evaluation.Evaluators = []config.EvaluatorDeclaration{{ID: "yaml_len", TeamID: l.globTeam, Name: "x", Code: declared.Code, Output: declared.Output}, {ID: trID, TeamID: l.acmeTeam, Name: "errors", Code: declared.Code, Output: declared.Output}}
	})
	applyDeclaredEvaluators(l.s)
	if y := l.evaluator("yaml_len"); y.TeamID != l.acmeTeam || y.Version != 2 {
		t.Fatalf("another team took over the ID: %s %+v", y.TeamID, y.EvaluatorLive)
	}
	if e := l.evaluator(trID); e.ManagedBy == "yaml" {
		t.Fatal("the file took over a console evaluator")
	}
	// No longer declared: disabled, still managed by the file.
	editLiveConfig(l.s, func(c *config.Config) { c.Evaluation.Evaluators = nil })
	applyDeclaredEvaluators(l.s)
	if y := l.evaluator("yaml_len"); y.Status != store.EvaluatorDisabled || y.ManagedBy != "yaml" {
		t.Fatalf("a declaration removed from the file: %+v", y.EvaluatorLive)
	}
	// A declared code evaluator is left out while code evaluators are off.
	off := declared
	off.ID, off.Name = "yaml_off", "yaml_off"
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["code_evaluators"] = false
		c.Evaluation.Evaluators = []config.EvaluatorDeclaration{off}
	})
	applyDeclaredEvaluators(l.s)
	if _, err := l.db.GetEvaluator(ctx, "yaml_off", true, nil); err == nil {
		t.Fatal("a declared code evaluator was applied with code_evaluators off")
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["code_evaluators"] = true; c.Evaluation.Evaluators = nil })
	// A pending live run of a code version whose evaluator's head is now a
	// judge draft does not run JavaScript once the team loses code
	// evaluators: the gate reads the job's version, not the head.
	gate := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators", body("gate", "span", `function evaluate() { return true }`, ""), 201)
	gid := gate["id"].(string)
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+gid+"/publish", `{}`, 200)
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+gid+"/status", `{"status":"active"}`, 200)
	l.call(l.acmeUser, l.acmeUserCSRF, "PUT", admin+"/evals/evaluators/"+gid, `{"team_id":"`+l.acmeTeam+`","name":"gate","judge_model":"judge","prompt":"Judge {{input}} and {{output}}","output":{"data_type":"boolean","pass":{"op":"eq","value":1}},"scope":"span","filter":"span.kind:request"}`, 200)
	// The team loses code evaluators before the run is due. The gateway's
	// own evaluator worker runs beside the test and may claim the run
	// before the test does: whichever runs it must drop it, so the test
	// waits for the run to be gone instead of assuming it claimed it (a
	// run claimed by the worker was still leased when the test looked).
	editLiveConfig(l.s, func(c *config.Config) { c.Features["code_evaluators"] = false })
	// The run is due a minute ago, not "now" by this process's clock: the
	// queue compares the due time with the database's clock, and a
	// database a moment behind left the run not yet due when the job loop
	// looked, so nothing ever ran it (the timeouts of this step).
	if _, err := l.db.QueueEvaluatorJobs(ctx, []store.EvaluatorJob{{EvaluatorID: gid, EvaluatorVersion: 1, TeamID: l.acmeTeam, Scope: "span", Target: span1, TraceID: trace1, SpanID: span1, RequestID: "code-1", Kind: "live", DueAt: time.Now().Add(-time.Minute)}}); err != nil {
		t.Fatal(err)
	}
	gjobs := runDueEvaluatorJobs(t, l.s, l.sql)
	// Nothing ran and nothing was decided: the run is dropped (a later span
	// queues it again), and the evaluator is not paused as invalid.
	var left int
	deadline := time.Now().Add(15 * time.Second)
	for !(l.sql.QueryRow(ctx, `SELECT count(*) FROM gateway_eval_jobs WHERE evaluator_id=$1`, gid).Scan(&left) == nil && left == 0) {
		if time.Now().After(deadline) {
			// Name what holds the run, so an intermittent failure says
			// whether a worker leased it, ran it or never saw it.
			var status, owner, lastErr string
			var attempts int
			_ = l.sql.QueryRow(ctx, `SELECT status,coalesce(lease_owner,''),attempts,coalesce(error,'') FROM gateway_eval_jobs WHERE evaluator_id=$1 LIMIT 1`, gid).Scan(&status, &owner, &attempts, &lastErr)
			t.Fatalf("timed out waiting for the gated run dropped: %d left, status=%q lease_owner=%q attempts=%d error=%q, %d were due", left, status, owner, attempts, lastErr, gjobs)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n := len(l.resultsOf(gid)); n != 0 || l.evaluator(gid).Status != store.EvaluatorActive {
		t.Fatal("a code version was judged with code_evaluators off", n, l.evaluator(gid).Status)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["code_evaluators"] = true })

	// --- a template's placeholder blocks publishing ---
	ph := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators", body("contains", "span", `const TEXT = "<<FILL: the text>>"; function evaluate(d) { return String(d.input_text).includes(TEXT) }`, ""), 201)
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+ph["id"].(string)+"/publish", `{}`); got.Code != 422 || !strings.Contains(got.Body.String(), "placeholder_unfilled") {
		t.Fatal("placeholder published", got.Code, got.Body.String())
	}

	// --- an experiment: a code evaluator reads the expected output ---
	exp := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators", `{"team_id":"`+l.acmeTeam+`","name":"mentions","code":`+codeJSON(`function evaluate(d) { return String(d.output).toLowerCase().includes(String(d.expected).toLowerCase()) }`)+`,"output":{"data_type":"boolean","pass":{"op":"eq","value":1}},"runs_on":"experiments"}`, 201)
	var ds store.EvalDataset
	if got := l.asAdmin("POST", admin+"/evals/datasets", `{"team_id":"`+l.acmeTeam+`","name":"answers"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &ds) != nil {
		t.Fatal("dataset", got.Code, got.Body.String())
	}
	for id, expected := range map[string]string{"yes": "answer", "no": "Paris"} {
		if got := l.asAdmin("PUT", admin+"/evals/datasets/"+ds.ID+"/items/"+id, `{"input":"q","expected_output":"`+expected+`"}`); got.Code != 200 {
			t.Fatal("item", got.Code, got.Body.String())
		}
	}
	var er store.EvalRun
	if got := l.asAdmin("POST", admin+"/evals/runs", `{"name":"code","dataset_id":"`+ds.ID+`","model":"public","evaluator_ids":["`+exp["id"].(string)+`"]}`); got.Code >= 300 || json.Unmarshal(got.Body.Bytes(), &er) != nil {
		t.Fatal("run", got.Code, got.Body.String())
	}
	l.waitFor("the experiment", func() bool {
		return l.count(`SELECT count(*) FROM gateway_eval_runs WHERE id=$1 AND status IN('completed','failed')`, er.ID) == 1
	})
	byItem := map[string]string{}
	for _, r := range l.results(l.acmeUser, "run_id="+er.ID) {
		byItem[r.TargetID] = r.Assessment
	}
	if byItem[er.ID+"/yes"] != "pass" && byItem["yes"] != "pass" || len(byItem) != 2 {
		t.Fatalf("experiment results by item: %v", byItem)
	}
}

func codeJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
