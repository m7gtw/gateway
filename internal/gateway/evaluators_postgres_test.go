package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/m7gtw/gateway/internal/eehooks"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func TestEvaluatorsPostgres(t *testing.T)           { runEvaluatorsAcceptance(t, false) }
func TestEvaluatorsPostgresClickHouse(t *testing.T) { runEvaluatorsAcceptance(t, true) }

// evaluatorLab is the tracing lab (two organizations, live evaluation, both span
// engines) with evaluators: the flag is turned on after the lab made
// its rules, as an upgrade does.
type evaluatorLab struct {
	*tracingLab
	n int
}

func (l *evaluatorLab) traceID() string {
	l.n++
	return fmt.Sprintf("%032x", 0xabc000+l.n)
}

// sendIn makes one chat request in a trace, with tags and a session.
func (l *evaluatorLab) sendIn(token, requestID, trace, env, session string) {
	l.t.Helper()
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"question `+requestID+`"}]}`))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("traceparent", "00-"+trace+"-00f067aa0ba902b7-01")
	r.Header.Set("X-Request-Id", requestID)
	if env != "" {
		r.Header.Set("X-Gateway-Tags", `{"env":"`+env+`"}`)
	}
	if session != "" {
		r.Header.Set(corekit.SessionHeader, session)
	}
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		l.t.Fatal(requestID, w.Code, w.Body.String())
	}
	team := l.acmeTeam
	if token == globexToken {
		team = l.globTeam
	}
	l.waitFor("the spans of "+requestID, func() bool {
		_, _, _, err := evalsHost(l.s).TraceOfRequest(l.t.Context(), requestID, []string{team})
		return err == nil
	})
	l.waitFor("the capture of "+requestID, func() bool {
		_, err := l.db.GetCapture(l.t.Context(), team, requestID, false, []string{team})
		return err == nil
	})
}

func (l *evaluatorLab) jobs(evaluator string) []store.EvaluatorJob {
	l.t.Helper()
	jobs, err := l.db.EvaluatorJobs(l.t.Context(), true, nil, evaluator, "", 500)
	if err != nil {
		l.t.Fatal(err)
	}
	return jobs
}

func (l *evaluatorLab) waitJobs(evaluator string, n int) []store.EvaluatorJob {
	l.t.Helper()
	l.waitFor(fmt.Sprintf("%d jobs of %s", n, evaluator), func() bool { return len(l.jobs(evaluator)) >= n })
	return l.jobs(evaluator)
}

// runDue runs every pending job of an evaluator now, on the worker's own
// code path, as an old enough job (past the grace of a late capture).
func (l *evaluatorLab) runDue(evaluator string) {
	l.t.Helper()
	l.exec(`UPDATE gateway_eval_jobs SET next_at=now()+interval '1 hour' WHERE status='pending' AND evaluator_id IS NOT NULL AND evaluator_id<>$1`, evaluator)
	l.exec(`UPDATE gateway_eval_jobs SET next_at=now(),created_at=created_at-interval '5 minutes' WHERE status='pending' AND evaluator_id=$1`, evaluator)
	runDueEvaluatorJobs(l.t, l.s, l.sql)
}

func (l *evaluatorLab) call(cookie, csrf, method, path, body string, want int) map[string]any {
	l.t.Helper()
	got := l.do(cookie, csrf, method, path, body)
	if got.Code != want {
		l.t.Fatalf("%s %s = %d, want %d: %s", method, path, got.Code, want, got.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(got.Body.Bytes(), &out)
	return out
}

func (l *evaluatorLab) get(cookie, path string, want int) map[string]any {
	l.t.Helper()
	got := adminGet(l.s, "/api/v1/admin"+path, cookie)
	if got.Code != want {
		l.t.Fatalf("GET %s = %d, want %d: %s", path, got.Code, want, got.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(got.Body.Bytes(), &out)
	return out
}

func (l *evaluatorLab) evaluator(id string) store.EvalEvaluator {
	l.t.Helper()
	ev, err := l.db.GetEvaluator(l.t.Context(), id, true, nil)
	if err != nil {
		l.t.Fatal(id, err)
	}
	return ev
}

func (l *evaluatorLab) resultsOf(evaluator string) []store.EvalScore {
	l.t.Helper()
	rows, err := eehooks.Evals.ListResults(evalsHost(l.s), l.t.Context(), store.EvaluationFilter{All: true, EvaluatorID: evaluator, Limit: 500})
	if err != nil {
		l.t.Fatal(err)
	}
	return rows
}

// runEvaluatorsAcceptance is the acceptance on one span engine.
func runEvaluatorsAcceptance(t *testing.T, analyticsStore bool) {
	l := &evaluatorLab{tracingLab: newTracingLab(t, analyticsStore, true)}
	ctx := t.Context()
	admin := "/api/v1/admin"

	// Two live rules of before evaluators, as they were stored: a second
	// rule of the Acme evaluator on prod traffic alone, and the rule of a
	// definition whose prompt holds dotted braces as text.
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["usage_tags"], c.Features["session_tracking"], c.Features[corekit.TraceQueryFlag], c.Features[traceExplorerFlag] = true, true, true, true
		c.UsageTags = config.UsageTagPolicy{AllowedValues: map[string][]string{"env": {"prod", "dev"}}}
		c.Evaluation = config.EvaluationConfig{SpanDelay: "0s", TraceIdle: "5s", SessionIdle: "6s"}
	})
	legacyRuleRow(t, l.sql, "rule_prod", l.acmeTeam, "prod-sample", l.acmeEv.ID, 1, `{"tags":{"env":"prod"}}`)
	var textEv store.EvalEvaluator
	if got := l.asAdmin("POST", admin+"/evals/evaluators", `{"team_id":"`+l.acmeTeam+`","name":"placeholders","judge_model":"judge","prompt":"No placeholder such as {{session.user}} in {{output}}","output":{"data_type":"boolean"}}`); got.Code != 400 || !strings.Contains(got.Body.String(), "session") {
		t.Fatal("a path of another scope is refused when saved", got.Code, got.Body.String())
	}
	if _, err := l.db.SaveEvaluator(ctx, store.EvalEvaluator{ID: "ev_text", TeamID: l.acmeTeam, Name: "placeholders", JudgeModel: "judge", Prompt: "No placeholder such as {{session.user}} in {{output}}", Output: json.RawMessage(`{"data_type":"boolean"}`)}, store.EvaluatorSave{}, "test", ""); err != nil {
		t.Fatal(err)
	}
	textEv.ID = "ev_text"
	legacyRuleRow(t, l.sql, "rule_text", l.acmeTeam, "text", textEv.ID, 1, `{"tags":{"env":"dev"}}`)

	// --- the rules are converted into evaluators, once ---
	// An administrator asks for the conversion now instead of waiting for
	// the refresh worker's next pass.
	fold := func() int {
		t.Helper()
		got := l.asAdmin("POST", "/api/v1/admin/evals/evaluators/fold-rules", "")
		var out struct {
			Folded int `json:"folded"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
			t.Fatal("fold", got.Code, got.Body.String())
		}
		return out.Folded
	}
	if n := fold(); n != 2 {
		t.Fatalf("folded %d rules, want 2", n)
	}
	// A definition that cannot run as it is folds paused, with why,
	// instead of pausing itself on its first run.
	if got := l.evaluator(textEv.ID); got.Status != store.EvaluatorPaused || !strings.Contains(got.PausedReason, "could not be migrated") || !strings.Contains(got.PausedReason, "session") {
		t.Fatalf("the fold of a definition with dotted braces: %+v", got.EvaluatorLive)
	}
	if n := fold(); n != 0 {
		t.Fatalf("a second fold moved %d rules", n)
	}
	prodRule := struct{ ID string }{"rule_prod"}
	acme := l.evaluator(l.acmeEv.ID)
	if acme.Status != store.EvaluatorActive || acme.PublishedVersion == nil || *acme.PublishedVersion != acme.Version || acme.Filter != "span.kind:request" || acme.Scope != "span" || acme.SampleRate != 1 {
		t.Fatalf("folded evaluator: %+v", acme.EvaluatorLive)
	}
	var cloneID string
	if err := l.sql.QueryRow(ctx, `SELECT migrated_to FROM gateway_eval_rules WHERE id=$1`, prodRule.ID).Scan(&cloneID); err != nil || cloneID == "" || cloneID == l.acmeEv.ID {
		t.Fatal("the second rule did not become a clone", cloneID, err)
	}
	clone := l.evaluator(cloneID)
	if clone.Name != "helpful (prod-sample)" || clone.Filter != "span.kind:request tag.env:prod" || clone.Status != store.EvaluatorActive || clone.Version != 1 {
		t.Fatalf("clone: %s %+v", clone.Name, clone.EvaluatorLive)
	}
	// --- live traffic: span scope, the published version, the filter ---
	l.s.refreshLiveEvaluators(ctx)
	qctx, stop := context.WithCancel(context.Background())
	defer stop()
	go evalsLoop(t, l.s, "evaluatorQueueLoop")(qctx)
	l.sendIn(testToken, "v2-prod-1", l.traceID(), "prod", "")
	l.sendIn(testToken, "v2-dev-1", l.traceID(), "dev", "")
	l.sendIn(globexToken, "v2-globex-1", l.traceID(), "prod", "")
	if jobs := l.waitJobs(l.acmeEv.ID, 2); len(jobs) != 2 || jobs[0].Scope != "span" || jobs[0].Kind != "live" || jobs[0].EvaluatorVersion != acme.Version || jobs[0].SpanID == "" {
		t.Fatalf("jobs of the folded evaluator: %+v", jobs)
	}
	// The migrated prod rule keeps its behaviour: prod judged, dev not.
	if jobs := l.waitJobs(cloneID, 1); len(jobs) != 1 || jobs[0].RequestID != "v2-prod-1" {
		t.Fatalf("jobs of the prod clone: %+v", jobs)
	}
	if jobs := l.waitJobs(l.globEv.ID, 1); len(jobs) != 1 || jobs[0].RequestID != "v2-globex-1" || jobs[0].TeamID != l.globTeam {
		t.Fatalf("jobs of the other organization: %+v", jobs)
	}
	l.runDue(l.acmeEv.ID)
	l.runDue(cloneID)
	results := l.resultsOf(l.acmeEv.ID)
	if len(results) != 2 {
		t.Fatalf("results of the folded evaluator: %d", len(results))
	}
	for _, res := range results {
		if res.Scope != "span" || res.Status != "ok" || res.Assessment != "pass" || res.SpanID == "" || res.TraceID == "" || res.EvaluatorVersion == nil || *res.EvaluatorVersion != acme.Version ||
			!strings.HasPrefix(res.JudgeRequestID, "evaluator."+l.acmeEv.ID+".v"+fmt.Sprint(acme.Version)+".") || res.JudgeTraceID == "" || res.TeamID != l.acmeTeam {
			t.Fatalf("result: %+v", res)
		}
	}
	if got := l.resultsOf(cloneID); len(got) != 1 || got[0].RequestID != "v2-prod-1" {
		t.Fatalf("results of the prod clone: %+v", got)
	}
	for _, job := range l.jobs(l.acmeEv.ID) {
		if job.Status != "done" || job.Outcome != "ok" || job.ResultID == "" {
			t.Fatalf("finished job: %+v", job)
		}
	}
	// The judge request is evaluation traffic of the evaluator's own
	// principal.
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE principal=$1 AND origin='evaluation' AND team=$2`, "eval:evaluator:"+l.acmeEv.ID, l.acmeTeam); n != 2 {
		t.Fatalf("judge requests of the evaluator: %d", n)
	}
	// Another organization cannot open, publish or test it.
	for _, c := range [][2]string{{"GET", "/evals/evaluators/" + l.acmeEv.ID}, {"GET", "/evals/evaluators/" + l.acmeEv.ID + "/versions"}, {"POST", "/evals/evaluators/" + l.acmeEv.ID + "/publish"}, {"POST", "/evals/evaluators/" + l.acmeEv.ID + "/status"}} {
		body := ""
		if c[0] == "POST" {
			body = `{"status":"paused"}`
		}
		if got := l.do(l.globexUser, l.globexUserCSRF, c[0], admin+c[1], body); got.Code != 404 {
			t.Fatal("cross-organization", c, got.Code, got.Body.String())
		}
	}

	// --- versions: draft, publish, compare, restore ---
	draft := `{"team_id":"` + l.acmeTeam + `","name":"helpful","judge_model":"judge","prompt":"Judge strictly {{input}} and {{output}}","output":{"data_type":"boolean","pass":{"op":"eq","value":1}},"scope":"span","filter":"span.kind:request","sample_rate":1,"temperature":0.2,"max_tokens":300}`
	saved := l.call(l.acmeUser, l.acmeUserCSRF, "PUT", admin+"/evals/evaluators/"+l.acmeEv.ID, draft, 200)
	draftVersion := int64(saved["version"].(float64))
	if draftVersion != acme.Version+1 || saved["draft_ahead"] != true || int64(saved["published_version"].(float64)) != acme.Version || saved["status"] != "active" {
		t.Fatalf("draft save: %v", saved)
	}
	// Live traffic keeps the published version until Publish.
	l.s.refreshLiveEvaluators(ctx)
	l.sendIn(testToken, "v2-prod-2", l.traceID(), "prod", "")
	if jobs := l.waitJobs(l.acmeEv.ID, 3); jobs[0].EvaluatorVersion != acme.Version {
		t.Fatalf("a draft reached live traffic: %+v", jobs[0])
	}
	l.runDue(l.acmeEv.ID)
	versions := l.get(l.acmeUser, "/evals/evaluators/"+l.acmeEv.ID+"/versions", 200)
	if data := versions["data"].([]any); len(data) != int(draftVersion) || data[0].(map[string]any)["version"].(float64) != float64(draftVersion) || data[len(data)-1].(map[string]any)["source"] != "save" || data[1].(map[string]any)["published"] != true || data[1].(map[string]any)["source"] != "save" {
		t.Fatalf("versions: %v", data)
	}
	one := l.get(l.acmeUser, fmt.Sprintf("/evals/evaluators/%s/versions/%d", l.acmeEv.ID, draftVersion), 200)
	text, _ := one["spec_text"].(string)
	for _, want := range []string{"Name: helpful\n", "Type: llm_judge\n", "Judge route: judge (gateway alias)\n", "Temperature: 0.2\n", "Max tokens: 300\n", "Scope: span\n", "Runs on: live\n", "Sampling: 100%\n", "Filter: span.kind:request\n", "Tracing: enabled\n", "Output: boolean\n", "Pass criteria: true passes\n", "Daily cost ceiling: none\n", "## User prompt\nJudge strictly {{input}} and {{output}}\n"} {
		if !strings.Contains(text, want) {
			t.Fatalf("spec text lacks %q:\n%s", want, text)
		}
	}
	if spec, _ := one["spec"].(map[string]any); spec["temperature"] != 0.2 || spec["max_tokens"] != float64(300) || spec["status"] != nil {
		t.Fatalf("spec: %v", one["spec"])
	}
	// A version saved before the flag gets its readable spec on first read.
	if first := l.get(l.acmeUser, "/evals/evaluators/"+l.acmeEv.ID+"/versions/1", 200); !strings.Contains(first["spec_text"].(string), "## User prompt\nJudge {{input}} and {{output}}\n") {
		t.Fatalf("migrated spec text: %v", first["spec_text"])
	}
	// Publish: the team administrator may; live traffic follows.
	published := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+l.acmeEv.ID+"/publish", `{}`, 200)
	if int64(published["published_version"].(float64)) != draftVersion || published["draft_ahead"] != false {
		t.Fatalf("publish: %v", published)
	}
	l.s.refreshLiveEvaluators(ctx)
	l.sendIn(testToken, "v2-prod-3", l.traceID(), "prod", "")
	if jobs := l.waitJobs(l.acmeEv.ID, 4); jobs[0].EvaluatorVersion != draftVersion {
		t.Fatalf("the published version did not reach live traffic: %+v", jobs[0])
	}
	judgesBefore := len(l.up.bodies)
	l.runDue(l.acmeEv.ID)
	l.up.mu.Lock()
	lastJudge := l.up.bodies[len(l.up.bodies)-1]
	l.up.mu.Unlock()
	if len(l.up.bodies) != judgesBefore+1 || !strings.Contains(lastJudge, `"temperature":0.2`) || !strings.Contains(lastJudge, `"max_tokens":300`) || !strings.Contains(lastJudge, "Judge strictly") {
		t.Fatalf("the judge request does not carry the version's parameters: %s", lastJudge)
	}
	// Compare: the diff of the two specs, and per version the figures an
	// independent SQL recomputation gives.
	cmp := l.get(l.acmeUser, fmt.Sprintf("/evals/evaluators/%s/compare?a=%d&b=%d", l.acmeEv.ID, acme.Version, draftVersion), 200)
	var removed, added bool
	for _, raw := range cmp["diff"].([]any) {
		d := raw.(map[string]any)
		removed = removed || d["op"] == "delete" && d["text"] == "Judge {{input}} and {{output}}"
		added = added || d["op"] == "insert" && d["text"] == "Judge strictly {{input}} and {{output}}"
	}
	if !removed || !added {
		t.Fatalf("diff: %v", cmp["diff"])
	}
	for side, version := range map[string]int64{"a": acme.Version, "b": draftVersion} {
		stats := cmp[side].(map[string]any)["stats"].(map[string]any)
		wantResults := 0
		for _, res := range l.resultsOf(l.acmeEv.ID) {
			if res.EvaluatorVersion != nil && *res.EvaluatorVersion == version && res.Status == "ok" {
				wantResults++
			}
		}
		var requests int
		var cost string
		var tokens int64
		if err := l.sql.QueryRow(ctx, `SELECT count(*),COALESCE(sum(v.amount_usd),0)::text,COALESCE(sum(e.input_tokens+e.output_tokens),0)::bigint FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.principal=$1 AND e.request_id LIKE $2`,
			"eval:evaluator:"+l.acmeEv.ID, fmt.Sprintf("evaluator.%s.v%d.%%", l.acmeEv.ID, version)).Scan(&requests, &cost, &tokens); err != nil {
			t.Fatal(err)
		}
		got := stats["cost"].(map[string]any)
		if int(stats["results"].(float64)) != wantResults || wantResults == 0 || int(got["requests"].(float64)) != requests || !sameRatText(got["known_usd"].(string), cost) || int64(stats["input_tokens"].(float64)+stats["output_tokens"].(float64)) != tokens || stats["pass_rate"].(float64) != 1 {
			t.Fatalf("version %d stats %v, SQL says results=%d requests=%d cost=%s tokens=%d", version, stats, wantResults, requests, cost, tokens)
		}
	}
	// Results are filterable by version.
	byVersion := l.get(l.acmeUser, fmt.Sprintf("/evals/evaluators/%s/results?version=%d", l.acmeEv.ID, draftVersion), 200)
	if data := byVersion["data"].([]any); len(data) != 1 || byVersion["summary"].(map[string]any)["results"].(float64) != 1 || byVersion["traces_query"] != "evaluation.helpful:*" || len(byVersion["version_markers"].([]any)) != 1 {
		t.Fatalf("results by version: %v", byVersion)
	}
	// Restore writes version 1's spec as a new version; nothing is
	// published by it.
	restored := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+l.acmeEv.ID+"/restore/1", ``, 201)
	if int64(restored["version"].(float64)) != draftVersion+1 || restored["prompt"] != "Judge {{input}} and {{output}}" || int64(restored["published_version"].(float64)) != draftVersion || restored["temperature"] != nil {
		t.Fatalf("restore: %v", restored)
	}
	if v := l.get(l.acmeUser, fmt.Sprintf("/evals/evaluators/%s/versions/%d", l.acmeEv.ID, draftVersion+1), 200); v["source"] != "restore" || v["restored_from"].(float64) != 1 {
		t.Fatalf("restored version: %v", v)
	}
	// The name is the team's alone; a judge is never published without a
	// filter.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators", draft); got.Code != 409 || !strings.Contains(got.Body.String(), "duplicate_name") {
		t.Fatal("duplicate name", got.Code, got.Body.String())
	}
	newEvaluator := func(cookie, csrf, team, body string) string {
		t.Helper()
		out := l.call(cookie, csrf, "POST", admin+"/evals/evaluators", `{"team_id":"`+team+`",`+body+`}`, 201)
		if out["status"] != "draft" || out["published_version"] != nil {
			t.Fatalf("a new evaluator is not a draft: %v", out)
		}
		return out["id"].(string)
	}
	judge := `"judge_model":"judge","output":{"data_type":"boolean","pass":{"op":"eq","value":1}}`
	unfiltered := newEvaluator(l.acmeUser, l.acmeUserCSRF, l.acmeTeam, `"name":"unfiltered","prompt":"Judge {{input}} and {{output}}",`+judge)
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+unfiltered+"/publish", `{}`); got.Code != 422 || !strings.Contains(got.Body.String(), "filter_required") {
		t.Fatal("publish without a filter", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+unfiltered+"/status", `{"status":"active"}`); got.Code != 409 || !strings.Contains(got.Body.String(), "not_published") {
		t.Fatal("activate without a version", got.Code, got.Body.String())
	}
	for body, want := range map[string]string{
		`"name":"bad1","prompt":"Judge {{input}} and {{output}}","filter":"nope:1",` + judge:                                 "filter",
		`"name":"bad2","prompt":"Judge {{input}} and {{output}}","filter":"evaluation.helpful:*",` + judge:                   "evaluation results",
		`"name":"bad3","prompt":"Judge {{input}} and {{output}}","scope":"span","trace_idle_seconds":30,` + judge:            "trace_idle_seconds",
		`"name":"bad4","prompt":"Judge {{output}} {{spans[*].name}}","scope":"span",` + judge:                                "spans[...]",
		`"name":"bad5","prompt":"Judge {{output}} {{span.nope}}",` + judge:                                                   "span fields",
		`"name":"bad6","prompt":"Judge {{input}} and {{output}}","max_daily_cost_usd":"-1",` + judge:                         "max_daily_cost_usd",
		`"name":"bad7","prompt":"Judge the conversation please","scope":"session",` + judge:                                  "prompt must read",
		`"name":"bad8","prompt":"Judge {{input}} and {{output}}","sample_rate":2,` + judge:                                   "sample_rate",
		`"name":"bad9","prompt":"Judge {{input}} and {{output}}","filter":"span.kind:request child.span.kind:tool",` + judge: "child.",
	} {
		if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators", `{"team_id":"`+l.acmeTeam+`",`+body+`}`); got.Code != 400 || !strings.Contains(got.Body.String(), want) {
			t.Fatalf("%s: %d %s (want %q)", body, got.Code, got.Body.String(), want)
		}
	}
	// Pause the first evaluators: the rest of the test reads its own.
	for _, id := range []string{l.acmeEv.ID, cloneID} {
		paused := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+id+"/status", `{"status":"paused"}`, 200)
		if paused["status"] != "paused" || paused["paused_reason"] != "paused by an administrator" {
			t.Fatalf("pause: %v", paused)
		}
	}

	// --- trace scope: the idle window, a late span, a span after the run ---
	traceEv := newEvaluator(l.acmeUser, l.acmeUserCSRF, l.acmeTeam, `"name":"goal","prompt":"Did it answer? {{input}} {{output}} spans={{trace.spans}} kinds={{spans[*].kind}} root={{span.name}}","scope":"trace","filter":"tag.env:prod","trace_idle_seconds":5,`+judge)
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+traceEv+"/publish", `{}`, 200)
	l.s.refreshLiveEvaluators(ctx)
	prodTrace, devTrace := l.traceID(), l.traceID()
	l.sendIn(testToken, "v2-trace-1", prodTrace, "prod", "")
	l.sendIn(testToken, "v2-trace-dev", devTrace, "dev", "")
	jobs := l.waitJobs(traceEv, 2)
	var job store.EvaluatorJob
	for _, j := range jobs {
		if j.Target == prodTrace {
			job = j
		}
	}
	if job.Scope != "trace" || job.TraceID != prodTrace || job.IdleSeconds != 5 || job.Status != "pending" || job.DueAt.Sub(job.CreatedAt) < 3*time.Second {
		t.Fatalf("trace job: %+v", job)
	}
	// Not due yet: nothing to claim, and the trace says it is pending.
	l.exec(`UPDATE gateway_eval_jobs SET next_at=now()+interval '1 hour' WHERE evaluator_id IS NOT NULL AND evaluator_id<>$1`, traceEv)
	if claimed, err := l.db.ClaimEvaluatorJobs(ctx, evalsHost(l.s).WorkOwner(), 10); err != nil || len(claimed) != 0 {
		t.Fatalf("a trace job ran before its idle window: %v %v", claimed, err)
	}
	if view := l.get(l.acmeUser, "/traces/"+prodTrace, 200); len(view["pending_evaluations"].([]any)) != 1 || view["pending_evaluations"].([]any)[0].(map[string]any)["name"] != "goal" {
		t.Fatalf("pending evaluations: %v", view["pending_evaluations"])
	}
	// A late span pushes the run.
	time.Sleep(1100 * time.Millisecond)
	l.sendIn(testToken, "v2-trace-2", prodTrace, "prod", "")
	l.waitFor("the pushed trace job", func() bool {
		for _, j := range l.jobs(traceEv) {
			if j.Target == prodTrace {
				return j.DueAt.After(job.DueAt.Add(500 * time.Millisecond))
			}
		}
		return false
	})
	if n := len(l.jobs(traceEv)); n != 2 {
		t.Fatalf("a second span made another trace job: %d", n)
	}
	l.runDue(traceEv)
	traceResults := l.resultsOf(traceEv)
	if len(traceResults) != 1 || traceResults[0].Scope != "trace" || traceResults[0].TraceID != prodTrace || traceResults[0].TargetType != "trace" || traceResults[0].Status != "ok" {
		t.Fatalf("trace results: %+v", traceResults)
	}
	l.up.mu.Lock()
	lastJudge = l.up.bodies[len(l.up.bodies)-1]
	l.up.mu.Unlock()
	if !strings.Contains(lastJudge, "question v2-trace-1") || !strings.Contains(lastJudge, "spans=") || strings.Contains(lastJudge, "{{") || !strings.Contains(lastJudge, `request\",\"`) && !strings.Contains(lastJudge, "request") {
		t.Fatalf("the trace judge prompt: %s", lastJudge)
	}
	// The dev trace is outside the filter: no result exists for it.
	for _, j := range l.jobs(traceEv) {
		if j.Target == devTrace && (j.Status != "done" || j.Outcome != "not_in_scope" || j.ResultID != "") {
			t.Fatalf("the out-of-scope trace job: %+v", j)
		}
	}
	// A span that arrives after the run is not judged again.
	l.sendIn(testToken, "v2-trace-3", prodTrace, "prod", "")
	time.Sleep(300 * time.Millisecond)
	l.runDue(traceEv)
	if n, r := len(l.jobs(traceEv)), len(l.resultsOf(traceEv)); n != 2 || r != 1 {
		t.Fatalf("a span after the run was judged again: jobs=%d results=%d", n, r)
	}
	if view := l.get(l.acmeUser, "/traces/"+prodTrace, 200); view["pending_evaluations"] != nil {
		t.Fatalf("pending after the run: %v", view["pending_evaluations"])
	}

	// --- session scope ---
	sessionEv := newEvaluator(l.acmeUser, l.acmeUserCSRF, l.acmeTeam, `"name":"conversation","prompt":"Was the user helped?\n{{session.transcript}}\nturns={{session.turns}}","scope":"session","filter":"tag.env:prod",`+judge)
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+sessionEv+"/publish", `{}`, 200)
	l.s.refreshLiveEvaluators(ctx)
	l.sendIn(testToken, "v2-session-1", l.traceID(), "prod", "sess-v2-a")
	first := l.waitJobs(sessionEv, 1)[0]
	if first.Scope != "session" || first.SessionID != "sess-v2-a" || first.Target != "sess-v2-a" || first.IdleSeconds != 6 {
		t.Fatalf("session job: %+v", first)
	}
	time.Sleep(1100 * time.Millisecond)
	l.sendIn(testToken, "v2-session-2", l.traceID(), "prod", "sess-v2-a")
	l.waitFor("the pushed session job", func() bool { return l.jobs(sessionEv)[0].DueAt.After(first.DueAt.Add(500 * time.Millisecond)) })
	if n := len(l.jobs(sessionEv)); n != 1 {
		t.Fatalf("session jobs: %d", n)
	}
	l.runDue(sessionEv)
	sessionResults := l.resultsOf(sessionEv)
	if len(sessionResults) != 1 || sessionResults[0].Scope != "session" || sessionResults[0].SessionID != "sess-v2-a" || sessionResults[0].Status != "ok" {
		t.Fatalf("session results: %+v", sessionResults)
	}
	l.up.mu.Lock()
	lastJudge = l.up.bodies[len(l.up.bodies)-1]
	l.up.mu.Unlock()
	if !strings.Contains(lastJudge, "question v2-session-1") || !strings.Contains(lastJudge, "question v2-session-2") || !strings.Contains(lastJudge, "turns=2") {
		t.Fatalf("the session judge prompt: %s", lastJudge)
	}

	// --- content that is not there: a skipped result, no judge call ---
	spanEv := newEvaluator(l.acmeUser, l.acmeUserCSRF, l.acmeTeam, `"name":"polite","prompt":"Polite? {{input}} {{output}} model={{span.model}} env={{metadata.env}} tspans={{trace.spans}}","scope":"span","filter":"span.kind:request tag.env:prod","max_daily_cost_usd":"0.000001",`+judge)
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+spanEv+"/publish", `{}`, 200)
	l.s.refreshLiveEvaluators(ctx)
	l.sendIn(testToken, "v2-skip-1", l.traceID(), "prod", "")
	l.waitJobs(spanEv, 1)
	l.exec(`DELETE FROM gateway_eval_team_captures WHERE request_id='v2-skip-1'`)
	l.exec(`DELETE FROM gateway_content_captures WHERE request_id='v2-skip-1'`)
	judgesBefore = len(l.up.bodies)
	l.runDue(spanEv)
	if got := l.resultsOf(spanEv); len(got) != 1 || got[0].Status != "skipped" || got[0].StatusReason != "content_not_captured" || got[0].Value != nil || len(l.up.bodies) != judgesBefore {
		t.Fatalf("a run without content: %+v (judges %d -> %d)", got, judgesBefore, len(l.up.bodies))
	}

	// --- the daily cost ceiling ---
	l.sendIn(testToken, "v2-cost-1", l.traceID(), "prod", "")
	l.waitJobs(spanEv, 2)
	l.runDue(spanEv)
	l.up.mu.Lock()
	lastJudge = l.up.bodies[len(l.up.bodies)-1]
	l.up.mu.Unlock()
	if !strings.Contains(lastJudge, "model=public env=prod tspans=") || strings.Contains(lastJudge, "tspans=0") {
		t.Fatalf("span path variables: %s", lastJudge)
	}
	l.sendIn(testToken, "v2-cost-2", l.traceID(), "prod", "")
	l.waitJobs(spanEv, 3)
	judgesBefore = len(l.up.bodies)
	l.runDue(spanEv)
	var refused *store.EvalScore
	for _, res := range l.resultsOf(spanEv) {
		if res.RequestID == "v2-cost-2" {
			refused = &res
		}
	}
	capped := l.evaluator(spanEv)
	if refused == nil || refused.Status != "skipped" || refused.StatusReason != "judge_budget_refused" || len(l.up.bodies) != judgesBefore || capped.Status != store.EvaluatorPaused || capped.PausedReason != "cost_ceiling_reached" || capped.UpdatedBy != "worker" {
		t.Fatalf("the cost ceiling: result %+v, evaluator %+v", refused, capped.EvaluatorLive)
	}
	health := l.get(l.acmeUser, "/evals/evaluators/"+spanEv+"/health", 200)
	if h := health["health"].(map[string]any); h["state"] != "blocked" || h["reason"] != "cost_ceiling_reached" {
		t.Fatalf("health after the ceiling: %v", health["health"])
	}
	var autoPaused bool
	for _, raw := range health["events"].([]any) {
		e := raw.(map[string]any)
		autoPaused = autoPaused || e["action"] == "auto_pause" && e["reason"] == "cost_ceiling_reached" && e["from_status"] == "active" && e["to_status"] == "paused"
	}
	reasons := fmt.Sprint(health["by_reason"])
	if !autoPaused || !strings.Contains(reasons, "judge_budget_refused") || !strings.Contains(reasons, "content_not_captured") {
		t.Fatalf("health detail: events=%v by_reason=%v", health["events"], health["by_reason"])
	}
	// A paused evaluator's pending jobs end without a result, and a
	// resumed one runs again.
	if got := l.get(l.acmeUser, "/evals/evaluators/"+spanEv+"/jobs?status=done", 200); len(got["data"].([]any)) != 3 || got["status"] != "paused" {
		t.Fatalf("jobs: %v", got)
	}

	// --- preview: what the filter matches, and what it would cost ---
	preview := l.get(l.acmeUser, "/evals/evaluators/"+spanEv+"/preview", 200)
	wantSpans := l.count(`SELECT count(*) FROM gateway_usage_events WHERE team=$1 AND tags->>'env'='prod' AND COALESCE(origin,'app')='app'`, l.acmeTeam)
	if m := preview["matches"].(map[string]any); int(m["7d"].(float64)) != wantSpans || int(m["24h"].(float64)) != wantSpans || int(preview["sampled_weekly"].(float64)) != wantSpans || preview["query_scope"] != "spans" || preview["matching_query"] != "origin:app span.kind:request tag.env:prod" || len(preview["targets"].([]any)) == 0 {
		t.Fatalf("preview (want %d): %v", wantSpans, preview)
	}
	if cost := preview["cost"].(map[string]any); cost["basis"] != "estimated" && cost["basis"] != "measured" || cost["weekly_usd"] == "" {
		t.Fatalf("preview cost: %v", cost)
	}
	// The same query on the Traces screen selects the same spans.
	if got := l.get(l.acmeUser, "/traces?scope=spans&from="+time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)+"&to="+time.Now().Add(time.Minute).UTC().Format(time.RFC3339)+"&limit=200&q="+strings.ReplaceAll(preview["matching_query"].(string), " ", "+"), 200); len(got["data"].([]any)) != wantSpans {
		t.Fatalf("the Traces screen lists %d spans for the preview's query, want %d", len(got["data"].([]any)), wantSpans)
	}
	draftPreview := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/preview", `{"evaluator":{"team_id":"`+l.acmeTeam+`","scope":"session","filter":"tag.env:prod","judge_model":"judge","prompt":"x"}}`, 200)
	if m := draftPreview["matches"].(map[string]any); int(m["7d"].(float64)) != 1 || draftPreview["unit"] != "sessions" {
		t.Fatalf("session preview: %v", draftPreview)
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/preview", `{"evaluator":{"team_id":"`+l.acmeTeam+`","filter":"nope:1"}}`); got.Code != 400 {
		t.Fatal("preview of a bad filter", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/preview", `{"evaluator":{"team_id":"`+l.globTeam+`","filter":""}}`); got.Code != 403 {
		t.Fatal("preview of another organization's team", got.Code, got.Body.String())
	}

	// --- the test pane: real traffic, origin=playground, nothing stored ---
	scoresBefore := len(l.resultsOf(spanEv))
	playgroundBefore := l.count(`SELECT count(*) FROM gateway_usage_events WHERE origin='playground' AND team=$1`, l.acmeTeam)
	auto := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+spanEv+"/test", `{"mode":"auto","n":2}`, 200)
	rows := auto["rows"].([]any)
	if len(rows) != 2 || auto["origin"] != "playground" || auto["pass_rate"].(float64) != 1 || auto["counts"].(map[string]any)["pass"].(float64) != 2 || auto["cost"].(map[string]any)["state"] != "known" {
		t.Fatalf("auto test: %v", auto)
	}
	for _, raw := range rows {
		row := raw.(map[string]any)
		if row["status"] != "ok" || row["assessment"] != "pass" || row["judge_trace_id"] == nil || row["cost_usd"] == nil || row["content_shown"] != true || row["explanation"] != "looks right" || !strings.Contains(row["input_preview"].(string), "question v2-") {
			t.Fatalf("auto test row: %v", row)
		}
	}
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE origin='playground' AND team=$1 AND principal LIKE 'evaltest:%'`, l.acmeTeam); n != playgroundBefore+2 || len(l.resultsOf(spanEv)) != scoresBefore {
		t.Fatalf("test traffic: %d playground requests (before %d), results %d -> %d", n, playgroundBefore, scoresBefore, len(l.resultsOf(spanEv)))
	}
	target := rows[0].(map[string]any)["target"].(map[string]any)
	manualBody := func(extra string) string {
		return `{"mode":"manual","target":{"trace_id":"` + target["trace_id"].(string) + `","span_id":"` + target["span_id"].(string) + `"}` + extra + `}`
	}
	dry := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+spanEv+"/test", manualBody(`,"dry_run":true`), 200)
	judgesBefore = len(l.up.bodies)
	if vars := dry["rows"].([]any)[0].(map[string]any)["variables"].(map[string]any); vars["span.model"] != "public" || vars["metadata.env"] != "prod" || !strings.Contains(vars["input"].(string), "question v2-") || vars["output"] != "an answer" {
		t.Fatalf("resolved variables: %v", vars)
	}
	manual := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+spanEv+"/test", manualBody(`,"variables":{"output":"TYPED ANSWER","span.model":"typed-model"},"evaluator":{"team_id":"`+l.acmeTeam+`","name":"polite","judge_model":"judge","prompt":"Draft prompt {{output}} {{span.model}}","output":{"data_type":"boolean"},"scope":"span","filter":"span.kind:request"}`), 200)
	l.up.mu.Lock()
	lastJudge = l.up.bodies[len(l.up.bodies)-1]
	l.up.mu.Unlock()
	if row := manual["rows"].([]any)[0].(map[string]any); row["status"] != "ok" || !strings.Contains(row["raw"].(string), "looks right") || !strings.Contains(lastJudge, "Draft prompt TYPED ANSWER typed-model") || len(l.up.bodies) != judgesBefore+1 {
		t.Fatalf("manual test: %v / %s", row, lastJudge)
	}
	// A definition that is not saved yet is tested the same way.
	if got := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/draft/test", `{"mode":"auto","n":1,"evaluator":{"team_id":"`+l.acmeTeam+`","name":"unsaved","judge_model":"judge","prompt":"New {{output}}","output":{"data_type":"boolean"},"scope":"trace","filter":"tag.env:prod"}}`, 200); len(got["rows"].([]any)) != 1 || got["rows"].([]any)[0].(map[string]any)["status"] != "ok" {
		t.Fatalf("draft test: %v", got)
	}
	// A member who may not test, and another organization, are refused.
	_, secret := l.user(`{"name":"Acme reader","role":"team_viewer","organization_id":"` + l.acme + `","team_ids":["` + l.acmeTeam + `"]}`)
	reader, readerCSRF := l.login(secret)
	for _, path := range []string{"/test", "/publish", "/status", "/backfill"} {
		if got := l.do(reader, readerCSRF, "POST", admin+"/evals/evaluators/"+spanEv+path, `{"mode":"auto","status":"active"}`); got.Code != 403 {
			t.Fatal("a reader could POST", path, got.Code, got.Body.String())
		}
	}
	if got := l.get(reader, "/evals/evaluators/"+spanEv+"/versions", 200); len(got["data"].([]any)) != 1 {
		t.Fatalf("a reader's versions: %v", got)
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "POST", admin+"/evals/evaluators/"+spanEv+"/test", `{"mode":"auto"}`); got.Code != 404 {
		t.Fatal("another organization tested the evaluator", got.Code)
	}

	// --- backfill: explicit, counted, capped ---
	backEv := newEvaluator(l.acmeUser, l.acmeUserCSRF, l.acmeTeam, `"name":"late","prompt":"Late {{input}} {{output}}","scope":"span","filter":"span.kind:request tag.env:dev",`+judge)
	since := `"since":"` + time.Now().Add(-time.Hour).UTC().Format(time.RFC3339) + `"`
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+backEv+"/backfill", `{`+since+`}`); got.Code != 409 {
		t.Fatal("backfill of a draft", got.Code, got.Body.String())
	}
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+backEv+"/publish", `{}`, 200)
	// Publishing never backfills by itself.
	if n := len(l.jobs(backEv)); n != 0 {
		t.Fatalf("publishing queued %d jobs", n)
	}
	wantDev := l.count(`SELECT count(*) FROM gateway_usage_events WHERE team=$1 AND tags->>'env'='dev' AND COALESCE(origin,'app')='app'`, l.acmeTeam)
	if got := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+backEv+"/backfill", `{`+since+`,"dry_run":true}`, 200); int(got["matched"].(float64)) != wantDev || got["queued"].(float64) != 0 || got["cost"] == nil {
		t.Fatalf("backfill dry run (want %d): %v", wantDev, got)
	}
	if got := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+backEv+"/backfill", `{`+since+`}`, 202); int(got["queued"].(float64)) != wantDev || wantDev == 0 {
		t.Fatalf("backfill: %v", got)
	}
	if got := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+backEv+"/backfill", `{`+since+`}`, 202); got["queued"].(float64) != 0 {
		t.Fatalf("a second backfill queued the same targets: %v", got)
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+backEv+"/backfill", `{`+since+`,"limit":1001}`); got.Code != 400 {
		t.Fatal("backfill over the cap", got.Code)
	}
	l.runDue(backEv)
	if got := l.resultsOf(backEv); len(got) != wantDev || l.jobs(backEv)[0].Kind != "backfill" {
		t.Fatalf("backfill results: %d, want %d", len(got), wantDev)
	}

	// A backfill reaches traces older than a day: the filter check is not
	// bound to the day before the job was queued.
	oldEv := newEvaluator(l.acmeUser, l.acmeUserCSRF, l.acmeTeam, `"name":"old-traces","prompt":"Old {{input}} {{output}}","scope":"trace","filter":"tag.env:dev",`+judge)
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+oldEv+"/publish", `{}`, 200)
	queued := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+oldEv+"/backfill", `{`+since+`}`, 202)
	if queued["queued"].(float64) < 1 {
		t.Fatalf("trace backfill: %v", queued)
	}
	l.exec(`UPDATE gateway_eval_jobs SET created_at=created_at+interval '25 hours' WHERE evaluator_id=$1`, oldEv)
	l.runDue(oldEv)
	if got := l.resultsOf(oldEv); len(got) != int(queued["queued"].(float64)) || got[0].Status != "ok" || got[0].Scope != "trace" {
		t.Fatalf("a backfilled trace older than a day was not judged: %d results of %v queued, jobs %+v", len(got), queued["queued"], l.jobs(oldEv))
	}
	// Publishing a version of another scope drops the runs that waited
	// for the old one: a trace matched for a trace definition is never
	// judged as a span.
	scopeEv := newEvaluator(l.acmeUser, l.acmeUserCSRF, l.acmeTeam, `"name":"rescoped","prompt":"Scope {{input}} {{output}}","scope":"trace","filter":"tag.env:prod","trace_idle_seconds":600,`+judge)
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+scopeEv+"/publish", `{}`, 200)
	l.s.refreshLiveEvaluators(ctx)
	l.sendIn(testToken, "v2-rescope-1", l.traceID(), "dev", "")
	l.sendIn(testToken, "v2-rescope-2", l.traceID(), "prod", "")
	l.waitJobs(scopeEv, 2)
	l.call(l.acmeUser, l.acmeUserCSRF, "PUT", admin+"/evals/evaluators/"+scopeEv, `{"team_id":"`+l.acmeTeam+`","name":"rescoped","prompt":"Scope {{input}} {{output}}","scope":"trace","filter":"tag.env:prod","trace_idle_seconds":900,`+judge+`}`, 200)
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+scopeEv+"/publish", `{}`, 200)
	if jobs := l.jobs(scopeEv); len(jobs) != 2 || jobs[0].EvaluatorVersion != 2 || jobs[1].EvaluatorVersion != 2 {
		t.Fatalf("waiting runs were not handed to the new version of the same scope: %+v", jobs)
	}
	l.call(l.acmeUser, l.acmeUserCSRF, "PUT", admin+"/evals/evaluators/"+scopeEv, `{"team_id":"`+l.acmeTeam+`","name":"rescoped","prompt":"Scope {{input}} {{output}}","scope":"span","filter":"span.kind:request tag.env:prod",`+judge+`}`, 200)
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+scopeEv+"/publish", `{}`, 200)
	if jobs := l.jobs(scopeEv); len(jobs) != 0 {
		t.Fatalf("runs of the old scope survived a publish of another scope: %+v", jobs)
	}
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+scopeEv+"/status", `{"status":"disabled"}`, 200)
	// A page of results ends at to: an earlier to is not an empty page.
	if all := l.resultsOf(backEv); len(all) >= 2 {
		mid := all[len(all)-1].CreatedAt.Add(time.Microsecond).UTC().Format(time.RFC3339Nano)
		page := l.get(l.acmeUser, "/evals/evaluators/"+backEv+"/results?limit=1&to="+mid+"&from="+time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), 200)
		if len(page["data"].([]any)) != 1 || page["summary"].(map[string]any)["results"].(float64) != 1 {
			t.Fatalf("results before to: %v", page["summary"])
		}
	}
	// A run that ended because its evaluator was paused is gone: the next
	// span of the session queues it again after a resume.
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+sessionEv+"/status", `{"status":"active"}`, 200)
	l.s.refreshLiveEvaluators(ctx)
	l.sendIn(testToken, "v2-session-b1", l.traceID(), "prod", "sess-v2-b")
	l.waitFor("the second session's job", func() bool { return len(l.jobs(sessionEv)) == 2 })
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+sessionEv+"/status", `{"status":"paused"}`, 200)
	l.runDue(sessionEv)
	if n := len(l.jobs(sessionEv)); n != 1 {
		t.Fatalf("a paused evaluator's run stayed in the way: %d jobs", n)
	}
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+sessionEv+"/status", `{"status":"active"}`, 200)
	l.s.refreshLiveEvaluators(ctx)
	l.sendIn(testToken, "v2-session-b2", l.traceID(), "prod", "sess-v2-b")
	l.waitFor("the session's job after the resume", func() bool { return len(l.jobs(sessionEv)) == 2 })
	l.runDue(sessionEv)
	if got := l.resultsOf(sessionEv); len(got) != 2 {
		t.Fatalf("the resumed evaluator did not judge the session: %d results", len(got))
	}
	// The execution log follows the current-organization rule: a run
	// recorded under another organization is not a team reader's to see.
	before := len(l.get(l.acmeUser, "/evals/evaluators/"+backEv+"/jobs", 200)["data"].([]any))
	l.exec(`UPDATE gateway_eval_jobs SET organization_id='org_left_behind' WHERE id=(SELECT max(id) FROM gateway_eval_jobs WHERE evaluator_id=$1)`, backEv)
	if after := len(l.get(l.acmeUser, "/evals/evaluators/"+backEv+"/jobs", 200)["data"].([]any)); after != before-1 || len(l.get(l.admin, "/evals/evaluators/"+backEv+"/jobs", 200)["data"].([]any)) != before {
		t.Fatalf("jobs of a former organization: a team reader sees %d of %d", after, before)
	}
	if n := l.count(`SELECT count(*) FROM gateway_eval_jobs WHERE evaluator_id IS NOT NULL AND kind='live' AND COALESCE(organization_id,'')=''`); n != 0 {
		t.Fatalf("%d live jobs record no organization", n)
	}

	// --- a rule evaluator, a judge without tracing, a provider attempt as the target ---
	ruleEv := newEvaluator(l.acmeUser, l.acmeUserCSRF, l.acmeTeam, `"name":"has-answer","rule":{"type":"contains","value":"answer"},"output":{"data_type":"boolean","pass":{"op":"eq","value":1}},"scope":"span","filter":"span.kind:request tag.env:dev"`)
	if got := l.evaluator(ruleEv); got.Type != store.EvaluatorTypeRule {
		t.Fatalf("rule evaluator type: %s", got.Type)
	}
	// A rule calls no model: it may be published with any filter, and its
	// runs cost nothing.
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+ruleEv+"/publish", `{}`, 200)
	quietEv := newEvaluator(l.acmeUser, l.acmeUserCSRF, l.acmeTeam, `"name":"quiet","prompt":"Quiet {{input}} {{output}}","scope":"span","filter":"span.kind:request tag.env:dev","tracing":false,`+judge)
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+quietEv+"/publish", `{}`, 200)
	attemptEv := newEvaluator(l.acmeUser, l.acmeUserCSRF, l.acmeTeam, `"name":"attempts","prompt":"Attempt {{input}} {{output}} kind={{span.kind}} provider={{span.provider}}","scope":"span","filter":"span.kind:provider_attempt span.final:true",`+judge)
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+attemptEv+"/publish", `{}`, 200)
	l.s.refreshLiveEvaluators(ctx)
	judgesBefore = len(l.up.bodies)
	l.sendIn(testToken, "v2-kinds-1", l.traceID(), "dev", "")
	for _, id := range []string{ruleEv, quietEv, attemptEv} {
		l.waitJobs(id, 1)
		l.runDue(id)
	}
	if got := l.resultsOf(ruleEv); len(got) != 1 || got[0].Status != "ok" || got[0].Assessment != "pass" || got[0].Source != "code" || got[0].JudgeRequestID != "" {
		t.Fatalf("rule evaluator result: %+v", got)
	}
	if got := l.resultsOf(quietEv); len(got) != 1 || got[0].Status != "ok" || got[0].JudgeTraceID != "" || !strings.HasPrefix(got[0].JudgeRequestID, "evaluator."+quietEv+".v1.") {
		t.Fatalf("a judge without tracing: %+v", got)
	}
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE principal=$1`, "eval:evaluator:"+quietEv); n != 1 {
		t.Fatalf("the untraced judge request is not in the ledger: %d", n)
	}
	attempt := l.resultsOf(attemptEv)
	l.up.mu.Lock()
	var attemptPrompt string
	for _, body := range l.up.bodies[judgesBefore:] {
		if strings.Contains(body, "kind=provider_attempt") {
			attemptPrompt = body
		}
	}
	l.up.mu.Unlock()
	if len(attempt) != 1 || attempt[0].Status != "ok" || attempt[0].TargetType != "span" || attempt[0].SpanID == "" || attempt[0].RequestID != "v2-kinds-1" || !strings.Contains(attemptPrompt, "question v2-kinds-1") {
		t.Fatalf("a provider attempt as the target: %+v / %s", attempt, attemptPrompt)
	}
	if requestTrace, requestSpan, _, err := evalsHost(l.s).TraceOfRequest(ctx, "v2-kinds-1", []string{l.acmeTeam}); err != nil || attempt[0].TraceID != requestTrace || attempt[0].SpanID == requestSpan {
		t.Fatalf("the result is not on the attempt's own span: %v %s %s", err, attempt[0].SpanID, requestSpan)
	}

	// --- the list, the settings, the audit trail ---
	list := l.get(l.acmeUser, "/evals/evaluators", 200)
	figures := list["figures"].(map[string]any)
	for _, raw := range list["data"].([]any) {
		ev := raw.(map[string]any)
		if ev["team_id"] != l.acmeTeam {
			t.Fatalf("the list shows another organization's evaluator: %v", ev)
		}
		if ev["status"] == nil || ev["scope"] == nil || ev["type"] == nil || figures[ev["id"].(string)] == nil {
			t.Fatalf("list row without v2 fields or figures: %v", ev)
		}
	}
	// The list answers what the published version runs beside the latest
	// definition: version 1 was restored with no filter, as a draft.
	if live := list["live"].(map[string]any)[l.acmeEv.ID].(map[string]any); live["filter"] != "span.kind:request" || int64(live["version"].(float64)) != draftVersion || l.evaluator(l.acmeEv.ID).Filter != "" {
		t.Fatalf("live configuration on the list: %v", live)
	}
	if f := figures[backEv].(map[string]any); int(f["results_7d"].(float64)) != wantDev || len(f["daily"].([]any)) != 7 {
		t.Fatalf("list figures: %v", f)
	}
	settings := l.get(l.acmeUser, "/evaluation/settings", 200)
	if e, secs := settings["evaluation"].(map[string]any), settings["seconds"].(map[string]any); e["trace_idle"] != "5s" || secs["trace_idle"].(float64) != 5 || secs["session_idle"].(float64) != 6 || secs["span_delay"].(float64) != 0 || e["worker_concurrency"].(float64) != 4 || settings["sources"].(map[string]any)["trace_idle"] != "configuration" || settings["sources"].(map[string]any)["worker_concurrency"] != "default" {
		t.Fatalf("settings: %v", settings)
	}
	for _, action := range []string{"eval.evaluator.publish", "eval.evaluator.pause", "eval.evaluator.put", "eval.evaluator.auto_pause", "eval.evaluator.backfill"} {
		if n := l.count(`SELECT count(*) FROM gateway_identity_audit WHERE action=$1`, action); n == 0 {
			t.Fatalf("no audit line for %s", action)
		}
	}
	// --- the worker's own loop: a span result within one cycle ---
	loopEv := newEvaluator(l.acmeUser, l.acmeUserCSRF, l.acmeTeam, `"name":"loop","prompt":"Loop {{input}} {{output}}","scope":"span","filter":"span.kind:request tag.env:dev","sample_rate":1,`+judge)
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+loopEv+"/publish", `{}`, 200)
	l.exec(`UPDATE gateway_eval_jobs SET next_at=now()+interval '1 hour' WHERE status='pending'`)
	// The publish answered, so the evaluator is live on this replica; the
	// loops keep the set current and run the job the span queues.
	go evalsLoop(t, l.s, "evaluatorRefreshLoop")(qctx)
	go evalsLoop(t, l.s, "evaluatorJobLoop")(qctx)
	l.sendIn(testToken, "v2-loop-1", l.traceID(), "dev", "")
	l.waitFor("the loop's result", func() bool {
		got := l.resultsOf(loopEv)
		return len(got) == 1 && got[0].Status == "ok" && got[0].RequestID == "v2-loop-1"
	})
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "DELETE", admin+"/evals/evaluators/"+backEv, ``); got.Code != 204 {
		t.Fatal("delete", got.Code, got.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_eval_evaluator_events WHERE evaluator_id=$1 AND action='delete'`, backEv); n != 1 {
		t.Fatal("no delete event")
	}
}

func sameRatText(a, b string) bool { return sameRatValue(a) == sameRatValue(b) }

func sameRatValue(v string) string {
	v = strings.TrimRight(strings.TrimRight(v, "0"), ".")
	if v == "" {
		return "0"
	}
	return v
}
