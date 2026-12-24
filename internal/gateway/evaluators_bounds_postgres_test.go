package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"github.com/m7gtw/gateway/internal/store"
)

func TestEvaluatorsBoundsPostgres(t *testing.T)           { runEvaluatorsBounds(t, false) }
func TestEvaluatorsBoundsPostgresClickHouse(t *testing.T) { runEvaluatorsBounds(t, true) }

// runEvaluatorsBounds closes three limits of the first delivery, on
// one span engine (the fourth, the fold that reaches every rule however
// many before it cannot be folded yet, is
// TestEvaluatorRuleFoldBoundsPostgres in ee/evals): a span the per-trace
// bound leaves out queues no run; only a judge answer that will not change by itself pauses the
// evaluator (401, 403, 404 and invalid requests), while 408, 409 and 429
// are retried; and a decision-model evaluator judges live traffic.
func runEvaluatorsBounds(t *testing.T, analyticsStore bool) {
	l := &evaluatorLab{tracingLab: newTracingLab(t, analyticsStore, true)}
	ctx := t.Context()
	admin := "/api/v1/admin"
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["usage_tags"], c.Features[corekit.TraceQueryFlag], c.Features[traceExplorerFlag], c.Features["systemone_decisions"] = true, true, true, true
		c.UsageTags = config.UsageTagPolicy{AllowedValues: map[string][]string{"env": {"prod", "dev"}}}
		c.Evaluation = config.EvaluationConfig{SpanDelay: "0s"}
		c.Providers = append(c.Providers, config.Provider{ID: "dec", Protocol: "systemone", BaseURL: l.up.url + "/v1", APIKeyEnv: c.Providers[0].APIKeyEnv})
		c.Models = append(c.Models, config.Model{ID: "decider", Capabilities: []string{"systemone"}, Targets: []config.Target{{Provider: "dec", Model: "jev"}}})
		addTestTextPrices(c, "dec", "jev")
	})

	// (The conversion of the rules of before evaluators, under its page and
	// pass bounds, is TestEvaluatorRuleFoldBoundsPostgres in ee/evals.)
	// Only Acme's traffic runs below.
	for _, id := range []string{l.globEv.ID} {
		l.call(l.globexUser, l.globexUserCSRF, "POST", admin+"/evals/evaluators/"+id+"/status", `{"status":"paused"}`, 200)
	}
	l.s.refreshLiveEvaluators(ctx)
	qctx, stop := context.WithCancel(context.Background())
	defer stop()
	go evalsLoop(t, l.s, "evaluatorQueueLoop")(qctx)

	// --- a span the per-trace bound leaves out queues no run ---
	editLiveConfig(l.s, func(c *config.Config) { c.Spans.MaxSpansPerTrace = 1 })
	full := l.traceID()
	l.sendIn(testToken, "bound-1", full, "", "")
	l.waitFor("the run of bound-1", func() bool { return l.jobOf(l.acmeEv.ID, "bound-1") != nil })
	// The same trace again: the store holds a span of it already, so the
	// request's spans are left out.
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"question bound-2"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("traceparent", "00-"+full+"-00f067aa0ba902b7-01")
	r.Header.Set("X-Request-Id", "bound-2")
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal("bound-2", w.Code, w.Body.String())
	}
	// A request in another trace after it: once its run is queued, the
	// writer and the queue have handled bound-2's batch too.
	l.sendIn(testToken, "bound-3", l.traceID(), "", "")
	l.waitFor("the run of bound-3", func() bool { return l.jobOf(l.acmeEv.ID, "bound-3") != nil })
	if _, _, _, err := evalsHost(l.s).TraceOfRequest(ctx, "bound-2", []string{l.acmeTeam}); err == nil {
		t.Fatal("the spans of bound-2 were stored past the per-trace bound")
	}
	if job := l.jobOf(l.acmeEv.ID, "bound-2"); job != nil {
		t.Fatalf("a run queued for a span the store does not hold: %+v", job)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Spans.MaxSpansPerTrace = 0 })
	l.runDue(l.acmeEv.ID)

	// --- which judge answers pause the evaluator ---
	l.sendIn(testToken, "answer-1", l.traceID(), "", "")
	l.waitFor("the run of answer-1", func() bool { return l.jobOf(l.acmeEv.ID, "answer-1") != nil })
	// 409: an error the run retries with its own backoff; no pause, no
	// result yet.
	l.up.answer(409)
	l.runDue(l.acmeEv.ID)
	if job := l.jobOf(l.acmeEv.ID, "answer-1"); job.Status != "pending" || job.Attempts != 1 || !strings.Contains(job.Error, "answered 409") {
		t.Fatalf("after a 409: %+v", job)
	}
	if ev := l.evaluator(l.acmeEv.ID); ev.Status != store.EvaluatorActive {
		t.Fatalf("a 409 paused the evaluator: %+v", ev.EvaluatorLive)
	}
	// 408 then a verdict: retried within the run, judged.
	l.up.answer(408)
	l.runDue(l.acmeEv.ID)
	if job := l.jobOf(l.acmeEv.ID, "answer-1"); job.Status != "done" || job.Outcome != "ok" {
		t.Fatalf("after a 408 and a verdict: %+v", job)
	}
	// 429 then a verdict: retried within the run, judged.
	l.sendIn(testToken, "answer-429", l.traceID(), "", "")
	l.waitFor("the run of answer-429", func() bool { return l.jobOf(l.acmeEv.ID, "answer-429") != nil })
	l.up.answer(429)
	l.runDue(l.acmeEv.ID)
	if job := l.jobOf(l.acmeEv.ID, "answer-429"); job.Status != "done" || job.Outcome != "ok" {
		t.Fatalf("after a 429 and a verdict: %+v", job)
	}
	// 409 on the last attempt: the run fails with an error result and the
	// evaluator keeps running.
	l.sendIn(testToken, "answer-2", l.traceID(), "", "")
	l.waitFor("the run of answer-2", func() bool { return l.jobOf(l.acmeEv.ID, "answer-2") != nil })
	l.exec(`UPDATE gateway_eval_jobs SET attempts=$2 WHERE evaluator_id=$1 AND request_id='answer-2'`, l.acmeEv.ID, evaluatorJobMaxAttempts-1)
	l.up.answer(409)
	l.runDue(l.acmeEv.ID)
	if job := l.jobOf(l.acmeEv.ID, "answer-2"); job.Status != "failed" {
		t.Fatalf("a 409 on the last attempt: %+v", job)
	}
	if res := l.resultOf(l.acmeEv.ID, "answer-2"); res == nil || res.Status != "error" || res.StatusReason != "judge_failed" {
		t.Fatalf("the result of a 409 on the last attempt: %+v", res)
	}
	if ev := l.evaluator(l.acmeEv.ID); ev.Status != store.EvaluatorActive {
		t.Fatalf("a failed run paused the evaluator: %+v", ev.EvaluatorLive)
	}
	// 403 and 422 will not change by themselves: the evaluator pauses with
	// the reason and the run ends skipped, judge_refused.
	for _, status := range []int{400, 401, 403, 404, 405, 413, 415, 422} {
		id := fmt.Sprintf("answer-%d", status)
		l.sendIn(testToken, id, l.traceID(), "", "")
		l.waitFor("the run of "+id, func() bool { return l.jobOf(l.acmeEv.ID, id) != nil })
		l.up.answer(status)
		l.runDue(l.acmeEv.ID)
		ev := l.evaluator(l.acmeEv.ID)
		if ev.Status != store.EvaluatorPaused || !strings.Contains(ev.PausedReason, fmt.Sprintf("refused (%d)", status)) || ev.UpdatedBy != "worker" {
			t.Fatalf("after a %d: %+v", status, ev.EvaluatorLive)
		}
		if res := l.resultOf(l.acmeEv.ID, id); res == nil || res.Status != "skipped" || res.StatusReason != "judge_refused" {
			t.Fatalf("the result of a %d: %+v", status, res)
		}
		l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+l.acmeEv.ID+"/status", `{"status":"active"}`, 200)
		l.s.refreshLiveEvaluators(ctx)
	}

	// --- a decision-model evaluator on live traffic ---
	decider := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators", `{"team_id":"`+l.acmeTeam+`","name":"decides","judge_model":"decider","prompt":"Is {{output}} a good answer to {{input}}?","output":{"data_type":"boolean","pass":{"op":"eq","value":1}},"scope":"span","filter":"span.kind:request tag.env:dev","sample_rate":1}`, 201)["id"].(string)
	if ev := l.evaluator(decider); ev.Type != store.EvaluatorTypeDecision {
		t.Fatalf("the decision evaluator's type: %q", ev.Type)
	}
	l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+decider+"/publish", `{}`, 200)
	l.s.refreshLiveEvaluators(ctx)
	l.up.mu.Lock()
	before := len(l.up.decisions)
	l.up.mu.Unlock()
	l.sendIn(testToken, "decide-live-1", l.traceID(), "dev", "")
	l.sendIn(testToken, "decide-live-2", l.traceID(), "prod", "")
	l.waitFor("the run of decide-live-1", func() bool { return l.jobOf(decider, "decide-live-1") != nil })
	l.runDue(decider)
	res := l.resultOf(decider, "decide-live-1")
	if res == nil || res.Status != "ok" || res.Assessment != "pass" || res.Scope != "span" || res.EvaluatorVersion == nil || !strings.HasPrefix(res.JudgeRequestID, "evaluator."+decider+".v") || res.ReasoningRef == "" {
		t.Fatalf("the decision result: %+v", res)
	}
	if job := l.jobOf(decider, "decide-live-2"); job != nil {
		t.Fatalf("the filter let prod traffic through: %+v", job)
	}
	l.up.mu.Lock()
	calls := append([]string(nil), l.up.decisions[before:]...)
	l.up.mu.Unlock()
	if len(calls) != 1 {
		t.Fatalf("%d decision calls, want 1", len(calls))
	}
	var body struct {
		Model     string                     `json:"model"`
		State     string                     `json:"state"`
		Questions map[string]json.RawMessage `json:"questions"`
	}
	if err := json.Unmarshal([]byte(calls[0]), &body); err != nil || body.Model != "jev" || !strings.Contains(body.State, "question decide-live-1") || !strings.Contains(string(body.Questions["verdict"]), `"noul"`) {
		t.Fatalf("the decision request: %s", calls[0])
	}
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id=$1 AND principal=$2 AND origin='evaluation' AND team=$3`, res.JudgeRequestID, "eval:evaluator:"+decider, l.acmeTeam); n != 1 {
		t.Fatalf("the decision judge request in the ledger: %d rows", n)
	}

	// A budget quota on the decision model: the decision route takes no
	// budget quota, so the gateway refuses the call (422
	// quota_profile_unsupported) before the provider. That will not change
	// by itself: the run ends skipped with judge_refused and the evaluator
	// pauses, with no decision call. (The budget refusal itself,
	// quota_exceeded, is read the same way for both judges: see
	// TestRefusalReason.)
	l.sendIn(testToken, "decide-live-3", l.traceID(), "dev", "")
	l.waitFor("the run of decide-live-3", func() bool { return l.jobOf(decider, "decide-live-3") != nil })
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["budget_limits"] = true
		c.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "judge-spent", Subject: "model", SubjectID: "decider", BudgetUSD: "1", BudgetPeriod: "day"}}}
		c.Quotas.Rates = []config.QuotaRate{{ProviderID: "dec", Model: "jev", Connection: config.QuotaConnection(c.Providers[len(c.Providers)-1]), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "judge-v1"}}
	})
	if err := config.ValidateQuotaConfig(l.s.base.Quotas); err != nil {
		t.Fatal(err)
	}
	if err := l.s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	limit, err := config.QuotaDecimalUnits("1")
	if err != nil {
		t.Fatal(err)
	}
	var now time.Time
	if err := l.sql.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	start, end := quotarepo.Window(now, "day")
	for _, w := range []time.Time{start, end} {
		l.exec(`INSERT INTO gateway_quota_counters(subject,subject_id,dimension,window_start,used) VALUES('model','decider','day',$1,$2)`, w, limit)
	}
	l.up.mu.Lock()
	before = len(l.up.decisions)
	l.up.mu.Unlock()
	l.runDue(decider)
	ev := l.evaluator(decider)
	if ev.Status != store.EvaluatorPaused || !strings.Contains(ev.PausedReason, "refused (422): quota_profile_unsupported") {
		t.Fatalf("a decision judge under a budget quota: %+v job %+v calls %d", ev.EvaluatorLive, l.jobOf(decider, "decide-live-3"), len(l.up.decisions)-before)
	}
	if res := l.resultOf(decider, "decide-live-3"); res == nil || res.Status != "skipped" || res.StatusReason != "judge_refused" {
		t.Fatalf("the result of a decision judge under a budget quota: %+v", res)
	}
	l.up.mu.Lock()
	after := len(l.up.decisions)
	l.up.mu.Unlock()
	if after != before {
		t.Fatalf("%d decision calls under a budget quota", after-before)
	}

	// --- evaluators targeted at a topic ---
	topicFilter := func(scope, filter string) string {
		return `{"team_id":"` + l.acmeTeam + `","name":"topic-` + scope + `","judge_model":"judge","prompt":"Judge {{input}} and {{output}}","output":{"data_type":"boolean","pass":{"op":"eq","value":1}},"scope":"` + scope + `","filter":` + strconv.Quote(filter) + `,"sample_rate":1}`
	}
	// Without Topics a topic term is refused when saved.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators", topicFilter("span", `span.kind:request topic.intent:"Refunds"`)); got.Code != 400 || !strings.Contains(got.Body.String(), "topics feature") {
		t.Fatal("a topic term with Topics off", got.Code, got.Body.String())
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[topicsFlag] = true })
	spanTopic := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators", topicFilter("span", `span.kind:request topic.intent:"Refunds"`), 201)["id"].(string)
	traceTopic := l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators", topicFilter("trace", `topic.intent:"Refunds"`), 201)["id"].(string)
	for _, id := range []string{spanTopic, traceTopic} {
		l.call(l.acmeUser, l.acmeUserCSRF, "POST", admin+"/evals/evaluators/"+id+"/publish", `{}`, 200)
	}
	l.s.refreshLiveEvaluators(ctx)
	refunds, other := l.traceID(), l.traceID()
	l.sendIn(testToken, "topic-refund", refunds, "", "")
	l.sendIn(testToken, "topic-other", other, "", "")
	l.waitFor("the runs of the unfiltered evaluator", func() bool {
		return l.jobOf(l.acmeEv.ID, "topic-refund") != nil && l.jobOf(l.acmeEv.ID, "topic-other") != nil
	})
	// Stored spans queue nothing for them: their unit has no topic yet.
	if n := len(l.jobs(spanTopic)) + len(l.jobs(traceTopic)); n != 0 {
		t.Fatalf("%d runs of topic evaluators before an assignment", n)
	}
	// A live map of the team assigns the first trace to "Refunds" and the
	// second to no topic.
	mapID, topicID := "tm_"+strings.Repeat("a", 16), "tp_"+strings.Repeat("b", 16)
	l.exec(`INSERT INTO gateway_topic_maps(id,scope,organization_id,team_id,name,kind,unit,facets) VALUES($1,'team',$2,$3,'Support','live','trace','{intent}')`, mapID, l.acme, l.acmeTeam)
	l.exec(`INSERT INTO gateway_topics(id,map_id,facet,facet_version,kind,name,run_id,member_count) VALUES($1,$2,'intent',1,'cluster','Refunds','tr_0000000000000001',1)`, topicID, mapID)
	now = time.Now()
	assignments := []store.TopicAssignment{
		{MapID: mapID, Facet: "intent", TeamID: l.acmeTeam, UnitID: refunds, UnitType: store.TopicUnitTrace, OrganizationID: l.acme, TopicID: topicID, Origin: "online", UnitStart: now},
		{MapID: mapID, Facet: "intent", TeamID: l.acmeTeam, UnitID: other, UnitType: store.TopicUnitTrace, OrganizationID: l.acme, Origin: "online", UnitStart: now},
	}
	for _, a := range assignments {
		l.exec(`INSERT INTO gateway_topic_assignments(map_id,facet,team_id,unit_id,unit_type,organization_id,topic_id,origin,unit_start) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, a.MapID, a.Facet, a.TeamID, a.UnitID, a.UnitType, a.OrganizationID, a.TopicID, a.Origin, a.UnitStart)
	}
	if analyticsStore {
		// A worker pass now copies the assignments to the analytics store.
		if got := l.asAdmin("POST", admin+"/topics/run", ""); got.Code != 200 {
			t.Fatal("topics run", got.Code, got.Body.String())
		}
	}
	// What Topics does after it assigned a unit of a live map: the
	// evaluators targeted at a topic are queued for it.
	topicMap := store.TopicMap{ID: mapID, Scope: "team", OrganizationID: l.acme, TeamID: l.acmeTeam, Kind: store.TopicMapLive, Unit: store.TopicUnitTrace, Facets: []string{"intent"}}
	for _, a := range assignments {
		eehooks.Evals.QueueTopicEvaluators(evalsHost(l.s), ctx, topicMap, a.TeamID, a.UnitID)
	}
	// The span evaluator: the request span of the Refunds trace alone.
	if jobs := l.jobs(spanTopic); len(jobs) != 1 || jobs[0].RequestID != "topic-refund" || jobs[0].Scope != "span" || jobs[0].TraceID != refunds {
		t.Fatalf("runs of the span evaluator targeted at a topic: %+v", jobs)
	}
	// The trace evaluator: a run per assigned trace, its filter (with the
	// topic) checked when it starts.
	if jobs := l.jobs(traceTopic); len(jobs) != 2 {
		t.Fatalf("runs of the trace evaluator targeted at a topic: %+v", jobs)
	}
	l.runDue(spanTopic)
	l.runDue(traceTopic)
	if res := l.resultOf(spanTopic, "topic-refund"); res == nil || res.Status != "ok" {
		t.Fatalf("the span evaluator's result: %+v", res)
	}
	traceRuns := map[string]store.EvaluatorJob{}
	for _, job := range l.jobs(traceTopic) {
		traceRuns[job.Target] = job
	}
	if traceRuns[refunds].Status != "done" || traceRuns[refunds].Outcome != "ok" || traceRuns[other].Outcome != "not_in_scope" {
		t.Fatalf("the trace evaluator's runs: %+v", traceRuns)
	}
	// The preview counts with the same resolved term.
	preview := l.get(l.acmeUser, "/evals/evaluators/"+traceTopic+"/preview", 200)
	if m := preview["matches"].(map[string]any); m["24h"].(float64) != 1 {
		t.Fatalf("the preview of a trace evaluator targeted at a topic: %v", preview)
	}
}

// jobOf is an evaluator's run for one request, nil when there is none.
func (l *evaluatorLab) jobOf(evaluator, requestID string) *store.EvaluatorJob {
	l.t.Helper()
	for _, job := range l.jobs(evaluator) {
		if job.RequestID == requestID {
			return &job
		}
	}
	return nil
}

// resultOf is an evaluator's result for one request, nil when there is
// none.
func (l *evaluatorLab) resultOf(evaluator, requestID string) *store.EvalScore {
	l.t.Helper()
	for _, res := range l.resultsOf(evaluator) {
		if res.RequestID == requestID {
			return &res
		}
	}
	return nil
}
