package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// tracingUpstream answers chat completions; a judge call (response_format
// set) gets a passing verdict, or, while broken, a reply that is not the
// requested JSON (a judge error the gateway retries without waiting).
type tracingUpstream struct {
	mu     sync.Mutex
	broken bool
	judges int
	// bodies are the judge requests as the upstream received them.
	bodies []string
	// statuses are answered, in order, to the next judge calls instead of
	// a verdict (which judge answers pause an evaluator).
	statuses []int
	// decisions are the decision-model requests (/v1/systemone) as
	// received; each gets a "yes" with probability 0.9.
	decisions []string
	url       string
	// failInput makes judge calls whose body holds it fail the verdict
	// (score 0) two times out of three.
	failInput string
	failCount int
	// chats are the non-judge chat bodies as received.
	chats []string
}

func (u *tracingUpstream) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/systemone") {
			u.mu.Lock()
			u.decisions = append(u.decisions, string(raw))
			u.mu.Unlock()
			_, _ = io.WriteString(w, `{"model":"jev","answers":{"verdict":{"type":"noul","noul":0.9}},"usage":{"input_tokens":7,"output_tokens":1}}`)
			return
		}
		var in struct {
			Model          string          `json:"model"`
			ResponseFormat json.RawMessage `json:"response_format"`
		}
		_ = json.Unmarshal(raw, &in)
		content := "an answer"
		if len(in.ResponseFormat) == 0 {
			u.mu.Lock()
			u.chats = append(u.chats, string(raw))
			u.mu.Unlock()
		}
		if len(in.ResponseFormat) > 0 {
			u.mu.Lock()
			u.judges++
			u.bodies = append(u.bodies, string(raw))
			if len(u.statuses) > 0 {
				status := u.statuses[0]
				u.statuses = u.statuses[1:]
				u.mu.Unlock()
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"error":{"message":"stand-in answer","type":"stand_in","code":"stand_in_`+strconv.Itoa(status)+`"}}`)
				return
			}
			content = `{"explanation":"looks right","score":1}`
			if u.failInput != "" && strings.Contains(string(raw), u.failInput) {
				u.failCount++
				if u.failCount%3 != 0 {
					content = `{"explanation":"not this time","score":0}`
				}
			}
			if u.broken {
				content = "no verdict here"
			}
			u.mu.Unlock()
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "c1", "object": "chat.completion", "model": in.Model, "choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": content}, "finish_reason": "stop"}}, "usage": map[string]int{"prompt_tokens": 5, "completion_tokens": 3, "total_tokens": 8}})
	}))
	t.Cleanup(srv.Close)
	u.url = srv.URL
	return srv.URL
}

// answer queues statuses for the next judge calls.
func (u *tracingUpstream) answer(statuses ...int) {
	u.mu.Lock()
	u.statuses = append(u.statuses, statuses...)
	u.mu.Unlock()
}

func (u *tracingUpstream) setBroken(v bool) {
	u.mu.Lock()
	u.broken = v
	u.mu.Unlock()
}

// tracingLab is the two-organization lab with live
// evaluation, evaluation results, the span store and priced models; each
// organization has its own evaluator, live on the requests of its team
// when tracing is on (evaluators require evaluation_tracing).
type tracingLab struct {
	*tenantLab
	up             *tracingUpstream
	acmeEv, globEv store.EvalEvaluator
}

func newTracingLab(t *testing.T, analyticsStore, tracing bool) *tracingLab {
	t.Helper()
	up := &tracingUpstream{}
	l := &tracingLab{tenantLab: newTenantLab(t, up.serve(t)), up: up}
	t.Setenv("TEST_TRACING_KEY", strings.Repeat("ab", 32))
	if analyticsStore {
		withClickHouse(t, l.s, clickhouseTestConfig(t))
		l.s.base.Spans.Engine = config.SpanEngineAnalyticsStore
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Storage.ProviderEncryptionKeyEnv = "TEST_TRACING_KEY"
		for _, f := range []string{"evals", "eval_capture", "durable_usage", evaltypes.EvaluationResultsFlag, "span_store", "request_journey", "usage_valuation", "manual_price_catalog", "usage_analytics", "request_logs", "alert_channels"} {
			c.Features[f] = true
		}
		c.Features[evaltypes.EvaluationTracingFlag] = tracing
		if tracing {
			evaluatorsLive(c)
		}
		c.Alerting.Channels = []config.AlertChannel{{ID: "evals", Name: "Evals", Kind: "webhook", URLEnv: "TEST_TRACING_ALERT_URL", Events: []string{"evaluator_health_changed"}}}
		c.Models = append(c.Models, config.Model{ID: "judge", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "judge-model"}}})
		c.PriceBook = []config.ManualPrice{
			{ProviderID: "a", ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"},
			{ProviderID: "a", ModelID: "judge-model", InputPerMillion: "10", OutputPerMillion: "20", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
	})
	l.s.spans = newSpanWriter(l.s, l.s.newSpanSink(l.db), config.SpanStoreWriter{QueueSize: 1024, BatchSize: 100, Flush: 20 * time.Millisecond, MaxConnections: 2})
	l.s.spans.start()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = l.s.spans.shutdown(ctx)
	})
	for team, session := range map[string][2]string{l.acmeTeam: {l.acmeUser, l.acmeUserCSRF}, l.globTeam: {l.globexUser, l.globexUserCSRF}} {
		if got := l.do(session[0], session[1], "PUT", "/api/v1/admin/evals/capture-policies/"+team, `{"enabled":true,"sample_rate":1,"retention_days":7}`); got.Code != 200 {
			t.Fatal("capture policy", got.Code, got.Body.String())
		}
	}
	make1 := func(team, name string, ev *store.EvalEvaluator) {
		t.Helper()
		if got := l.asAdmin("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+team+`","name":"`+name+`","judge_model":"judge","prompt":"Judge {{input}} and {{output}}","output":{"data_type":"boolean","pass":{"op":"eq","value":1}}}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), ev) != nil {
			t.Fatal("evaluator", got.Code, got.Body.String())
		}
		if tracing {
			*ev = goLive(t, l.s, l.db, ev.ID, "span.kind:request", 1)
		}
	}
	make1(l.acmeTeam, "helpful", &l.acmeEv)
	make1(l.globTeam, "helpful", &l.globEv)
	if tracing {
		startEvaluatorQueue(t, l.s)
	}
	return l
}

// chat sends one request and waits for its capture and its judge job.
func (l *tracingLab) chat(token, team, requestID string) {
	l.t.Helper()
	if got := l.send(token, "POST", "/v1/chat/completions", requestID, `{"model":"public","messages":[{"role":"user","content":"question `+requestID+`"}]}`); got.Code != 200 {
		l.t.Fatal(requestID, got.Code, got.Body.String())
	}
	l.waitFor("the judge job of "+requestID, func() bool { return requestJobs(l.t, l.sql, team, requestID) == 1 })
	l.waitFor("the spans of "+requestID, func() bool {
		_, _, _, err := evalsHost(l.s).TraceOfRequest(l.t.Context(), requestID, []string{team})
		return err == nil
	})
	l.waitFor("the capture of "+requestID, func() bool {
		_, err := l.db.GetCapture(l.t.Context(), team, requestID, false, []string{team})
		return err == nil
	})
}

// judgeRequestID is the first judge request of an evaluator's run on the
// request span of requestID.
func (l *tracingLab) judgeRequestID(ev store.EvalEvaluator, team, requestID string) string {
	l.t.Helper()
	trace, span, _, err := evalsHost(l.s).TraceOfRequest(l.t.Context(), requestID, []string{team})
	if err != nil {
		l.t.Fatal(err)
	}
	return evaluatorRequestID(ev.ID, ev.Version, store.EvaluatorScopeSpan, store.SpanTarget(trace, span)) + ".0"
}

// judgeNow runs the pending job of a request on the worker's own code
// path, as its last attempt when final (a failure then leaves an error
// result instead of a retry).
func (l *tracingLab) judgeNow(requestID string, final bool) {
	l.t.Helper()
	l.exec(`UPDATE gateway_eval_jobs SET next_at=now() + interval '1 hour' WHERE status='pending'`)
	attempts := 0
	if final {
		attempts = evaluatorJobMaxAttempts - 1
	}
	l.exec(`UPDATE gateway_eval_jobs SET next_at=now(),attempts=$2,created_at=created_at-interval '5 minutes' WHERE request_id=$1 AND status='pending' AND evaluator_id IS NOT NULL`, requestID, attempts)
	if runDueEvaluatorJobs(l.t, l.s, l.sql) == 0 {
		l.t.Fatal("no job is due for", requestID)
	}
}

func (l *tracingLab) evaluatorStatus(id string) string {
	l.t.Helper()
	ev, err := l.db.GetEvaluator(l.t.Context(), id, true, nil)
	if err != nil {
		l.t.Fatal(err)
	}
	return ev.Status
}

func (l *tracingLab) results(cookie, query string) []evaltypes.EvaluationView {
	l.t.Helper()
	return listPage(l.t, l.s, cookie, query).Data
}

func (l *tracingLab) trace(cookie, id string) (int, traceView) {
	l.t.Helper()
	got := adminGet(l.s, "/api/v1/admin/traces/"+id, cookie)
	var v traceView
	_ = json.Unmarshal(got.Body.Bytes(), &v)
	return got.Code, v
}

func spanLinks(t *testing.T, sp store.SpanRow) []map[string]string {
	t.Helper()
	var links []map[string]string
	if len(sp.Links) > 0 {
		if err := json.Unmarshal(sp.Links, &links); err != nil {
			t.Fatal(err, string(sp.Links))
		}
	}
	return links
}

func TestEvaluationTracingPostgres(t *testing.T)           { runEvaluationTracing(t, false) }
func TestEvaluationTracingPostgresClickHouse(t *testing.T) { runEvaluationTracing(t, true) }

// On both span engines: a live judgement and an experiment judge
// each run in their own trace with a judge span linked both ways to the
// judged span; the result carries the judge trace, request and ledger
// cost; the judged trace's totals exclude the judge's cost; request log
// rows carry their origin; evaluator health turns degraded on judge
// errors and blocked on auto-pause, with the 7-day cost from the ledger;
// and each organization reads only its own.
func runEvaluationTracing(t *testing.T, analyticsStore bool) {
	l := newTracingLab(t, analyticsStore, true)
	ctx := t.Context()

	// --- a live judgement in each organization ---
	l.chat(testToken, l.acmeTeam, "live-acme-1")
	l.chat(globexToken, l.globTeam, "live-globex-1")
	judgedTrace, judgedSpan, _, err := evalsHost(l.s).TraceOfRequest(ctx, "live-acme-1", []string{l.acmeTeam})
	if err != nil {
		t.Fatal(err)
	}
	_, before := l.trace(l.acmeUser, judgedTrace)
	if before.Summary == nil || before.Summary.CostUSD == nil {
		t.Fatalf("the judged trace has no cost before the judgement: %+v", before.Summary)
	}
	l.judgeNow("live-acme-1", false)
	l.judgeNow("live-globex-1", false)

	res := l.results(l.acmeUser, "request_id=live-acme-1")
	if len(res) != 1 {
		t.Fatalf("results of live-acme-1: %+v", res)
	}
	r := res[0]
	wantJudgeRequest := l.judgeRequestID(l.acmeEv, l.acmeTeam, "live-acme-1")
	if !telemetry.ValidTraceID(r.JudgeTraceID) || r.JudgeTraceID == judgedTrace || r.JudgeRequestID != wantJudgeRequest || r.Status != "ok" || r.Assessment != "pass" {
		t.Fatalf("judge fields: trace %q request %q status %q assessment %q", r.JudgeTraceID, r.JudgeRequestID, r.Status, r.Assessment)
	}
	if r.TraceID != judgedTrace || r.SpanID != judgedSpan {
		t.Fatalf("judged target %s/%s, want %s/%s", r.TraceID, r.SpanID, judgedTrace, judgedSpan)
	}
	// The cost is the ledger line of the judge request: 5 input and 3
	// output tokens at 10 and 20 per million.
	var ledger string
	if err := l.sql.QueryRow(ctx, `SELECT sum(v.amount_usd)::text FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id=$1 AND e.team=$2 AND v.state='known'`, wantJudgeRequest, l.acmeTeam).Scan(&ledger); err != nil {
		t.Fatal(err)
	}
	if r.JudgeCostUSD == nil || r.JudgeCostState != "known" || !sameDecimal(*r.JudgeCostUSD, ledger) || !sameDecimal(ledger, "0.00011") {
		t.Fatalf("judge cost %v (%s), ledger %s", r.JudgeCostUSD, r.JudgeCostState, ledger)
	}

	// Request log rows: the product request is app, the judge's is
	// evaluation and belongs to the judge trace, with the whole identity.
	var origin, trace, key, org string
	if err := l.sql.QueryRow(ctx, `SELECT coalesce(origin,''),trace_id,key_id,coalesce(organization_id,'') FROM gateway_usage_events WHERE request_id=$1 AND team=$2`, wantJudgeRequest, l.acmeTeam).Scan(&origin, &trace, &key, &org); err != nil {
		t.Fatal(err)
	}
	if origin != "evaluation" || trace != r.JudgeTraceID || key != evaluatorPrincipal(l.acmeEv.ID) || org != l.acme {
		t.Fatalf("judge request row: origin %q trace %q key %q organization %q", origin, trace, key, org)
	}
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='live-acme-1' AND origin='app'`); n != 1 {
		t.Fatal("the product request is not origin app")
	}

	// --- the judge trace: root judge span, the judge's request under it ---
	var judgeTrace traceView
	l.waitFor("the judge trace", func() bool {
		var code int
		code, judgeTrace = l.trace(l.acmeUser, r.JudgeTraceID)
		kinds := map[string]int{}
		for _, sp := range judgeTrace.Spans {
			kinds[sp.Kind]++
		}
		return code == 200 && kinds[store.SpanKindJudge] == 1 && kinds[store.SpanKindRequest] == 1 && kinds[store.SpanKindProviderAttempt] >= 1
	})
	var judgeSpan, judgeRequest store.SpanRow
	for _, sp := range judgeTrace.Spans {
		switch sp.Kind {
		case store.SpanKindJudge:
			judgeSpan = sp
		case store.SpanKindRequest:
			judgeRequest = sp
		}
	}
	if judgeSpan.SpanID != evaltypes.JudgeSpanID(r.JudgeTraceID) || judgeSpan.ParentSpanID != "" || judgeSpan.Origin != "evaluation" || judgeSpan.Status != "ok" || judgeSpan.OrganizationID != l.acme || judgeSpan.Principal != evaluatorPrincipal(l.acmeEv.ID) || judgeSpan.CostUSD != nil {
		t.Fatalf("judge span %+v", judgeSpan)
	}
	if judgeRequest.ParentSpanID != judgeSpan.SpanID || judgeRequest.RequestID != wantJudgeRequest || judgeRequest.Origin != "evaluation" {
		t.Fatalf("judge request span %+v", judgeRequest)
	}
	links := spanLinks(t, judgeSpan)
	if len(links) != 1 || links[0]["relation"] != "evaluates" || links[0]["trace_id"] != judgedTrace || links[0]["span_id"] != judgedSpan {
		t.Fatalf("judge span links %v", links)
	}
	attrs := string(judgeSpan.Attributes)
	for _, want := range []string{`"gateway.evaluation.evaluator.id":"` + l.acmeEv.ID + `"`, `"gateway.evaluation.evaluator.version"`, `"gateway.evaluation.evaluator.type":"llm_judge"`, `"gateway.evaluation.id":"` + r.ID + `"`, `"gen_ai.usage.input_tokens":5`, `"gateway.evaluation.judge.cost_state":"known"`} {
		if !strings.Contains(attrs, want) {
			t.Fatalf("judge span attributes lack %s: %s", want, attrs)
		}
	}
	// Never content: the judged question, the prompt or the reasoning.
	if strings.Contains(attrs, "question live-acme-1") || strings.Contains(attrs, "looks right") || strings.Contains(attrs, "Judge ") {
		t.Fatal("content on the judge span", attrs)
	}
	if judgeTrace.JudgeOf == nil || judgeTrace.JudgeOf.EvaluatorID != l.acmeEv.ID || judgeTrace.JudgeOf.TraceID != judgedTrace || judgeTrace.JudgeOf.SpanID != judgedSpan || judgeTrace.JudgeOf.RequestID != "live-acme-1" || judgeTrace.JudgeOf.EvaluationID != r.ID {
		t.Fatalf("judge_of %+v", judgeTrace.JudgeOf)
	}
	if judgeTrace.Summary == nil || judgeTrace.Summary.RootSpanID != judgeSpan.SpanID || judgeTrace.Summary.Origin != "evaluation" || !strings.HasPrefix(judgeTrace.Summary.RootName, "judge helpful v") {
		t.Fatalf("judge trace summary %+v", judgeTrace.Summary)
	}
	if judgeTrace.Summary.CostUSD == nil || !sameDecimal(*judgeTrace.Summary.CostUSD, ledger) {
		t.Fatalf("judge trace cost %v, want %s", judgeTrace.Summary.CostUSD, ledger)
	}

	// --- the judged trace: evaluated_by link, totals without judge cost ---
	_, after := l.trace(l.acmeUser, judgedTrace)
	if after.Summary == nil || after.Summary.CostUSD == nil || !sameDecimal(*after.Summary.CostUSD, *before.Summary.CostUSD) || after.Summary.Requests != before.Summary.Requests || after.Summary.Spans != before.Summary.Spans {
		t.Fatalf("the judged trace's totals changed with the judgement: before %+v after %+v", before.Summary, after.Summary)
	}
	found := false
	for _, sp := range after.Spans {
		if sp.SpanID != judgedSpan {
			if strings.Contains(string(sp.Links), "evaluated_by") {
				t.Fatal("evaluated_by on a span that was not judged", sp.SpanID)
			}
			continue
		}
		for _, link := range spanLinks(t, sp) {
			if link["relation"] == "evaluated_by" && link["trace_id"] == r.JudgeTraceID && link["span_id"] == judgeSpan.SpanID {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("the judged span has no evaluated_by link to the judge span")
	}

	// --- the judge's own request says what it judged ---
	var journey requestJourneyView
	got := adminGet(l.s, "/api/v1/admin/requests/"+wantJudgeRequest+"/journey", l.acmeUser)
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &journey) != nil {
		t.Fatal("judge request journey", got.Code, got.Body.String())
	}
	if journey.JudgeOf == nil || journey.JudgeOf.RequestID != "live-acme-1" || journey.JudgeOf.EvaluatorName != "helpful" || journey.Event.Origin != "evaluation" {
		t.Fatalf("journey judge_of %+v origin %q", journey.JudgeOf, journey.Event.Origin)
	}
	if byJudge := l.results(l.acmeUser, "judge_trace_id="+r.JudgeTraceID); len(byJudge) != 1 || byJudge[0].ID != r.ID {
		t.Fatalf("results by judge trace: %+v", byJudge)
	}

	// --- organization isolation: Globex reads nothing of Acme's run ---
	if code, _ := l.trace(l.globexUser, r.JudgeTraceID); code != 404 {
		t.Fatal("Globex read Acme's judge trace", code)
	}
	if got := adminGet(l.s, "/api/v1/admin/requests/"+wantJudgeRequest+"/journey", l.globexUser); got.Code != 404 {
		t.Fatal("Globex read Acme's judge request", got.Code)
	}
	if rows := l.results(l.globexUser, "judge_trace_id="+r.JudgeTraceID); len(rows) != 0 {
		t.Fatal("Globex listed Acme's result by its judge trace")
	}
	globRes := l.results(l.globexUser, "request_id=live-globex-1")
	if len(globRes) != 1 || globRes[0].JudgeTraceID == "" || globRes[0].JudgeTraceID == r.JudgeTraceID {
		t.Fatalf("Globex's own result %+v", globRes)
	}
	// A list of judge traces (the request log's one read per page) keeps
	// only the reader's own: Acme asking for both sees its result alone.
	if rows := l.results(l.acmeUser, "judge_trace_id="+r.JudgeTraceID+","+globRes[0].JudgeTraceID); len(rows) != 1 || rows[0].ID != r.ID {
		t.Fatalf("Acme's results by both judge traces: %+v", rows)
	}
	if got := adminGet(l.s, "/api/v1/admin/evaluations?judge_trace_id="+r.JudgeTraceID+",nothex", l.acmeUser); got.Code != 400 {
		t.Fatal("an invalid judge trace in the list", got.Code)
	}
	if code, _ := l.trace(l.acmeUser, globRes[0].JudgeTraceID); code != 404 {
		t.Fatal("Acme read Globex's judge trace", code)
	}
	// The shared W3C trace holds both organizations' requests; each sees
	// only its own span's judge link.
	if _, globView := l.trace(l.globexUser, judgedTrace); strings.Contains(string(tracingJSON(t, globView)), r.JudgeTraceID) {
		t.Fatal("Globex's view of the shared trace names Acme's judge trace")
	}

	// --- evaluator health and 7-day cost ---
	type evaluatorList struct {
		Data   []store.EvalEvaluator                `json:"data"`
		Health map[string]evaltypes.EvaluatorHealth `json:"health"`
	}
	health := func(cookie string) evaluatorList {
		t.Helper()
		var v evaluatorList
		got := adminGet(l.s, "/api/v1/admin/evals/evaluators", cookie)
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &v) != nil {
			t.Fatal("evaluators", got.Code, got.Body.String())
		}
		return v
	}
	h := health(l.acmeUser)
	if len(h.Health) != 1 {
		t.Fatalf("Acme sees the health of %d evaluators, want its own", len(h.Health))
	}
	ha := h.Health[l.acmeEv.ID]
	if ha.State != "ok" || ha.Results != 1 || ha.Errors != 0 || ha.Cost7d == nil || ha.Cost7d.State != "known" || !sameDecimal(ha.Cost7d.KnownUSD, ledger) || !sameDecimal(ha.CostPerResultUSD, ledger) || ha.Cost7d.Requests != 1 {
		t.Fatalf("health %+v cost %+v", ha, ha.Cost7d)
	}
	if _, ok := health(l.globexUser).Health[l.acmeEv.ID]; ok {
		t.Fatal("Globex read the health of Acme's evaluator")
	}

	// Judge errors: the reply is not the requested JSON; the last attempt
	// leaves an error result linked to its own judge trace, and the
	// evaluator is degraded with the error rate (1 of 2 judged).
	l.up.setBroken(true)
	l.chat(testToken, l.acmeTeam, "live-acme-2")
	l.judgeNow("live-acme-2", true)
	failed := l.results(l.acmeUser, "request_id=live-acme-2")
	if len(failed) != 1 || failed[0].Status != "error" || failed[0].StatusReason != "output_unparseable" || failed[0].JudgeTraceID == "" || failed[0].JudgeCostUSD == nil {
		t.Fatalf("failed judgement %+v", failed)
	}
	// Its three attempts are all in the judge trace and in its cost.
	if !sameDecimal(*failed[0].JudgeCostUSD, "0.00033") {
		t.Fatalf("failed run cost %s, want the three attempts", *failed[0].JudgeCostUSD)
	}
	l.waitFor("the failed judge trace", func() bool {
		code, v := l.trace(l.acmeUser, failed[0].JudgeTraceID)
		requests, judge := 0, store.SpanRow{}
		for _, sp := range v.Spans {
			if sp.Kind == store.SpanKindRequest {
				requests++
			}
			if sp.Kind == store.SpanKindJudge {
				judge = sp
			}
		}
		return code == 200 && requests == 3 && judge.Status == "error" && judge.ErrorCode == "output_unparseable"
	})
	ha = health(l.acmeUser).Health[l.acmeEv.ID]
	if ha.State != "degraded" || ha.Errors != 1 || ha.ErrorRate == nil || *ha.ErrorRate != 0.5 || !sameDecimal(ha.Cost7d.KnownUSD, "0.00044") || ha.Cost7d.Requests != 4 {
		t.Fatalf("degraded health %+v cost %+v", ha, ha.Cost7d)
	}
	// A later successful run on the same request replaces the error
	// result, and the result then names the new run and its cost.
	l.up.setBroken(false)
	l.exec(`UPDATE gateway_eval_jobs SET status='pending',attempts=0 WHERE evaluator_id=$1 AND request_id='live-acme-2'`, l.acmeEv.ID)
	l.judgeNow("live-acme-2", false)
	again := l.results(l.acmeUser, "request_id=live-acme-2")
	if len(again) != 1 || again[0].Status != "ok" || again[0].JudgeTraceID == "" || again[0].JudgeTraceID == failed[0].JudgeTraceID || again[0].JudgeCostUSD == nil || !sameDecimal(*again[0].JudgeCostUSD, "0.00011") {
		t.Fatalf("re-judged result %+v (first run %s)", again, failed[0].JudgeTraceID)
	}
	l.up.setBroken(true)
	// A run that will be retried leaves no result, but its judge span.
	l.chat(testToken, l.acmeTeam, "live-acme-3")
	l.judgeNow("live-acme-3", false)
	if rows := l.results(l.acmeUser, "request_id=live-acme-3"); len(rows) != 0 {
		t.Fatalf("a retried run left a result: %+v", rows)
	}
	var retriedTrace string
	if err := l.sql.QueryRow(ctx, `SELECT trace_id FROM gateway_usage_events WHERE request_id=$1 AND team=$2`, l.judgeRequestID(l.acmeEv, l.acmeTeam, "live-acme-3"), l.acmeTeam).Scan(&retriedTrace); err != nil {
		t.Fatal(err)
	}
	l.waitFor("the retried run's judge span", func() bool {
		code, v := l.trace(l.acmeUser, retriedTrace)
		return code == 200 && v.JudgeOf != nil && v.JudgeOf.RequestID == "live-acme-3" && v.JudgeOf.Status == "error"
	})
	l.up.setBroken(false)

	// Auto-pause: the judge alias is gone, the worker pauses the evaluator
	// and it is blocked with the reason.
	editLiveConfig(l.s, func(c *config.Config) { c.Models = c.Models[:len(c.Models)-1] })
	l.chat(testToken, l.acmeTeam, "live-acme-4")
	l.judgeNow("live-acme-4", false)
	ha = health(l.acmeUser).Health[l.acmeEv.ID]
	if ha.State != "blocked" || !strings.Contains(ha.Reason, "evaluator invalid") || l.evaluatorStatus(l.acmeEv.ID) != store.EvaluatorPaused {
		t.Fatalf("blocked health %+v", ha)
	}
	if hg := health(l.globexUser).Health[l.globEv.ID]; hg.State != "ok" {
		t.Fatalf("Globex's evaluator health %+v", hg)
	}
	// Both transitions reached the subscribed channel's queue, once each,
	// naming the evaluator and never the judged content.
	l.waitFor("the evaluator health alerts", func() bool {
		return l.count(`SELECT count(*) FROM gateway_alert_events WHERE event='evaluator_health_changed' AND detail->>'evaluator_id'=$1 AND detail->>'team'=$2 AND detail->>'state' IN('degraded','blocked')`, l.acmeEv.ID, l.acmeTeam) == 2
	})
	if n := l.count(`SELECT count(*) FROM gateway_alert_events WHERE event='evaluator_health_changed' AND (detail::text LIKE '%question live%' OR detail->>'evaluator_id'=$1)`, l.globEv.ID); n != 0 {
		t.Fatal("an alert for Globex's healthy evaluator, or content in an alert", n)
	}
	// A manual pause is not a block.
	if got := l.asAdmin("POST", "/api/v1/admin/evals/evaluators/"+l.globEv.ID+"/status", `{"status":"paused"}`); got.Code != 200 {
		t.Fatal("pause", got.Code, got.Body.String())
	}
	if hg := health(l.globexUser).Health[l.globEv.ID]; hg.State != "ok" {
		t.Fatalf("a manual pause blocked the evaluator: %+v", hg)
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Models = append(c.Models, config.Model{ID: "judge", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "judge-model"}}})
	})

	// --- an experiment judge links to its item's request ---
	var ds store.EvalDataset
	if got := l.asAdmin("POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+l.acmeTeam+`","name":"capitals"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &ds) != nil {
		t.Fatal("dataset", got.Code, got.Body.String())
	}
	if got := l.asAdmin("PUT", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/fr", `{"input":"Capital of France?"}`); got.Code != 200 {
		t.Fatal("item", got.Code, got.Body.String())
	}
	var run store.EvalRun
	if got := l.asAdmin("POST", "/api/v1/admin/evals/runs", `{"name":"exp","dataset_id":"`+ds.ID+`","model":"public","evaluator_ids":["`+l.acmeEv.ID+`"]}`); got.Code >= 300 || json.Unmarshal(got.Body.Bytes(), &run) != nil {
		t.Fatal("run", got.Code, got.Body.String())
	}
	l.waitFor("the experiment run", func() bool {
		return l.count(`SELECT count(*) FROM gateway_eval_runs WHERE id=$1 AND status IN('completed','failed')`, run.ID) == 1
	})
	exp := l.results(l.acmeUser, "run_id="+run.ID)
	if len(exp) != 1 || exp[0].Status != "ok" || exp[0].JudgeTraceID == "" || exp[0].JudgeRequestID != "eval."+run.ID+".fr.judge."+l.acmeEv.ID+".0" || exp[0].JudgeCostUSD == nil || !sameDecimal(*exp[0].JudgeCostUSD, "0.00011") {
		t.Fatalf("experiment result %+v", exp)
	}
	itemTrace, itemSpan, _, err := evalsHost(l.s).TraceOfRequest(ctx, "eval."+run.ID+".fr", []string{l.acmeTeam})
	if err != nil {
		t.Fatal(err)
	}
	if itemTrace == exp[0].JudgeTraceID {
		t.Fatal("the experiment judge shares its item's trace")
	}
	l.waitFor("the experiment judge trace", func() bool {
		code, v := l.trace(l.acmeUser, exp[0].JudgeTraceID)
		if code != 200 {
			return false
		}
		for _, sp := range v.Spans {
			if sp.Kind == store.SpanKindJudge {
				ls := spanLinks(t, sp)
				return len(ls) == 1 && ls[0]["trace_id"] == itemTrace && ls[0]["span_id"] == itemSpan && v.JudgeOf != nil && v.JudgeOf.RunID == run.ID
			}
		}
		return false
	})
	for requestID, want := range map[string]string{"eval." + run.ID + ".fr": "experiment", exp[0].JudgeRequestID: "evaluation"} {
		if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id=$1 AND origin=$2 AND team=$3`, requestID, want, l.acmeTeam); n != 1 {
			t.Fatalf("%s is not origin %s", requestID, want)
		}
	}
	// The item's trace totals are the item call's own.
	_, itemView := l.trace(l.acmeUser, itemTrace)
	if itemView.Summary == nil || itemView.Summary.CostUSD == nil || !sameDecimal(*itemView.Summary.CostUSD, "0.000011") {
		t.Fatalf("the item's trace cost %+v", itemView.Summary)
	}

	// --- origin as a usage, log and cost dimension ---
	type report struct {
		Summary  store.Summary     `json:"summary"`
		ByOrigin []store.Breakdown `json:"by_origin"`
	}
	analytics := func(cookie, query string) (int, report) {
		var v report
		got := adminGet(l.s, "/api/admin/analytics?"+query, cookie)
		_ = json.Unmarshal(got.Body.Bytes(), &v)
		return got.Code, v
	}
	judgeRows := int64(l.count(`SELECT count(*) FROM gateway_usage_events WHERE origin='evaluation' AND team=$1`, l.acmeTeam))
	code, rep := analytics(l.acmeUser, "team="+l.acmeTeam+"&origin=evaluation")
	if code != 200 || rep.Summary.Requests != judgeRows || judgeRows < 5 {
		t.Fatalf("analytics origin=evaluation: %d %+v, ledger rows %d", code, rep.Summary, judgeRows)
	}
	_, rep = analytics(l.acmeUser, "team="+l.acmeTeam)
	byOrigin := map[string]int64{}
	for _, b := range rep.ByOrigin {
		byOrigin[b.Name] = b.Requests
	}
	if byOrigin["evaluation"] != judgeRows || byOrigin["experiment"] != 1 || byOrigin["app"] != 4 {
		t.Fatalf("by_origin %v", byOrigin)
	}
	if code, _ := analytics(l.acmeUser, "team="+l.acmeTeam+"&origin=judge"); code != 400 {
		t.Fatal("an unknown origin was accepted", code)
	}
	var logs store.LogPage
	if got := adminGet(l.s, "/api/admin/logs?team="+l.acmeTeam+"&origin=experiment", l.acmeUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &logs) != nil || len(logs.Items) != 1 || logs.Items[0].Origin != "experiment" || logs.Items[0].RequestID != "eval."+run.ID+".fr" {
		t.Fatal("logs origin=experiment", got.Code, got.Body.String())
	}
	var valuation store.ValuationReport
	if got := adminGet(l.s, "/api/admin/valuation?team="+l.acmeTeam, l.acmeUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &valuation) != nil {
		t.Fatal("valuations", got.Code, got.Body.String())
	}
	spend := map[string]string{}
	for _, b := range valuation.ByOrigin {
		if b.KnownAmountUSD != nil {
			spend[b.Name] = *b.KnownAmountUSD
		}
	}
	var evalLedger string
	if err := l.sql.QueryRow(ctx, `SELECT sum(v.amount_usd)::text FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.origin='evaluation' AND e.team=$1 AND v.state='known'`, l.acmeTeam).Scan(&evalLedger); err != nil {
		t.Fatal(err)
	}
	if !sameDecimal(spend["evaluation"], evalLedger) || !sameDecimal(spend["experiment"], "0.000011") || !sameDecimal(spend["app"], "0.000044") {
		t.Fatalf("spend by origin %v, evaluation ledger %s", spend, evalLedger)
	}
	// The score reads of before the results API follow the same rules:
	// with the flag off nothing of the judge run is returned.
	if got := adminGet(l.s, "/api/v1/admin/evals/scores?target_id=live-acme-1", l.acmeUser); got.Code != 200 || !strings.Contains(got.Body.String(), `"judge_trace_id"`) {
		t.Fatal("scores with the flag on", got.Code, got.Body.String())
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[evaltypes.EvaluationTracingFlag] = false })
	if got := adminGet(l.s, "/api/v1/admin/evals/scores?target_id=live-acme-1", l.acmeUser); got.Code != 200 || strings.Contains(got.Body.String(), `"judge_trace_id"`) || strings.Contains(got.Body.String(), `"judge_cost_usd"`) {
		t.Fatal("scores with the flag off", got.Code, got.Body.String())
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[evaltypes.EvaluationTracingFlag] = true })
	// The other organization's spend is its own line only.
	if got := adminGet(l.s, "/api/admin/valuation?team="+l.acmeTeam, l.globexUser); got.Code == 200 {
		t.Fatal("Globex read Acme's spend by origin")
	}
}

func tracingJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// With evaluation_tracing off a judgement is what it was before this change:
// no judge trace on the result, no judge span, no origin on the request
// log. Live evaluation needs tracing, so the judgement is an experiment's.
func TestEvaluationTracingOffPostgres(t *testing.T) {
	l := newTracingLab(t, false, false)
	var ds store.EvalDataset
	if got := l.asAdmin("POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+l.acmeTeam+`","name":"off"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &ds) != nil {
		t.Fatal("dataset", got.Code, got.Body.String())
	}
	if got := l.asAdmin("PUT", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/q", `{"input":"Capital of France?"}`); got.Code != 200 {
		t.Fatal("item", got.Code, got.Body.String())
	}
	var run store.EvalRun
	if got := l.asAdmin("POST", "/api/v1/admin/evals/runs", `{"name":"off","dataset_id":"`+ds.ID+`","model":"public","evaluator_ids":["`+l.acmeEv.ID+`"]}`); got.Code >= 300 || json.Unmarshal(got.Body.Bytes(), &run) != nil {
		t.Fatal("run", got.Code, got.Body.String())
	}
	l.waitFor("the experiment run", func() bool {
		return l.count(`SELECT count(*) FROM gateway_eval_runs WHERE id=$1 AND status IN('completed','failed')`, run.ID) == 1
	})
	res := l.results(l.acmeUser, "run_id="+run.ID)
	if len(res) != 1 || res[0].Status != "ok" || res[0].JudgeTraceID != "" || res[0].JudgeCostUSD != nil || res[0].JudgeRequestID == "" {
		t.Fatalf("result with the flag off: %+v", res)
	}
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE origin IS NOT NULL`); n != 0 {
		t.Fatal("request log rows got an origin with the flag off", n)
	}
	time.Sleep(200 * time.Millisecond)
	if n := l.count(`SELECT count(*) FROM gateway_spans WHERE kind='judge'`); n != 0 {
		t.Fatal("a judge span was stored with the flag off", n)
	}
	if got := adminGet(l.s, "/api/admin/analytics?origin=evaluation", l.admin); got.Code != 400 {
		t.Fatal("the origin filter was accepted with the flag off", got.Code)
	}
	var v struct {
		Health map[string]any `json:"health"`
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/evaluators", l.admin); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &v) != nil || v.Health != nil {
		t.Fatal("evaluator health with the flag off", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, "/api/admin/usage/origin-backfill", l.admin); got.Code != 404 {
		t.Fatal("the backfill status answered with the flag off", got.Code)
	}
}

// A judge run reaches OTLP as a judge span with an evaluates link to the
// judged span, and the result's span carries the evaluated_by link back;
// both links say their relation, and no content leaves.
func TestEvaluationTracingOTLPPostgres(t *testing.T) {
	l := newTracingLab(t, false, true)
	collector := &otlpCollector{}
	tracer, err := telemetry.NewTracer(collector.serve(t)+"/v1/traces", telemetry.ProtocolJSON)
	if err != nil {
		t.Fatal(err)
	}
	l.s.SetTelemetry(nil, tracer)
	l.chat(testToken, l.acmeTeam, "otlp-1")
	judgedTrace, judgedSpan, _, _ := evalsHost(l.s).TraceOfRequest(t.Context(), "otlp-1", []string{l.acmeTeam})
	l.judgeNow("otlp-1", false)
	res := l.results(l.acmeUser, "request_id=otlp-1")
	if len(res) != 1 || res[0].JudgeTraceID == "" {
		t.Fatalf("result %+v", res)
	}
	type link struct {
		TraceID    string `json:"traceId"`
		SpanID     string `json:"spanId"`
		Attributes []struct {
			Key   string `json:"key"`
			Value struct {
				StringValue string `json:"stringValue"`
			} `json:"value"`
		} `json:"attributes"`
	}
	var payload struct {
		ResourceSpans []struct {
			ScopeSpans []struct {
				Spans []struct {
					TraceID      string `json:"traceId"`
					SpanID       string `json:"spanId"`
					ParentSpanID string `json:"parentSpanId"`
					Name         string `json:"name"`
					Links        []link `json:"links"`
				} `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
	relation := func(l link) string {
		for _, a := range l.Attributes {
			if a.Key == "gateway.link.relation" {
				return a.Value.StringValue
			}
		}
		return ""
	}
	var judgeSeen, resultSeen, childSeen bool
	l.waitFor("the exported judge span and result span", func() bool {
		for _, body := range strings.Split(collector.text(), "\n") {
			if json.Unmarshal([]byte(body), &payload) != nil {
				continue
			}
			for _, rs := range payload.ResourceSpans {
				for _, ss := range rs.ScopeSpans {
					for _, sp := range ss.Spans {
						switch {
						case sp.TraceID == res[0].JudgeTraceID && sp.SpanID == evaltypes.JudgeSpanID(res[0].JudgeTraceID):
							judgeSeen = strings.HasPrefix(sp.Name, "judge helpful v") && sp.ParentSpanID == "" && len(sp.Links) == 1 && sp.Links[0].TraceID == judgedTrace && sp.Links[0].SpanID == judgedSpan && relation(sp.Links[0]) == "evaluates"
						case sp.TraceID == res[0].JudgeTraceID && sp.ParentSpanID == evaltypes.JudgeSpanID(res[0].JudgeTraceID):
							childSeen = true
						case sp.TraceID == judgedTrace && sp.Name == "evaluation helpful" && sp.ParentSpanID == judgedSpan:
							resultSeen = len(sp.Links) == 1 && sp.Links[0].TraceID == res[0].JudgeTraceID && sp.Links[0].SpanID == evaltypes.JudgeSpanID(res[0].JudgeTraceID) && relation(sp.Links[0]) == "evaluated_by"
						}
					}
				}
			}
		}
		return judgeSeen && resultSeen && childSeen
	})
	text := collector.text()
	for _, want := range []string{`"gateway.evaluation.evaluator.id"`, `"gateway.organization.id"`, `"gateway.team.id"`, `"gen_ai.request.model"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("the export lacks %s", want)
		}
	}
	if strings.Contains(text, "question otlp-1") || strings.Contains(text, "looks right") {
		t.Fatal("content left over OTLP")
	}
}

// A decision-model judge is traced like an LLM judge: its run
// is its own trace, a judge span of type decision linked to the judged
// span, with the decision request under it.
func TestEvaluationTracingDecisionJudgePostgres(t *testing.T) {
	l := newTracingLab(t, false, true)
	decisions := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/systemone" {
			t.Errorf("decision path %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"model":"clef","answers":{"verdict":{"type":"noul","noul":0.9}},"usage":{"input_tokens":7,"output_tokens":1}}`)
	}))
	t.Cleanup(decisions.Close)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["systemone_decisions"] = true
		c.Providers = append(c.Providers, config.Provider{ID: "dec", Protocol: "systemone", BaseURL: decisions.URL, APIKeyEnv: c.Providers[0].APIKeyEnv})
		c.Models = append(c.Models, config.Model{ID: "clef", Capabilities: []string{"systemone"}, Targets: []config.Target{{Provider: "dec", Model: "clef"}}})
		addTestTextPrices(c, "dec", "clef")
	})
	// The organization's LLM judge pauses, so only the decision judge runs.
	if got := l.asAdmin("POST", "/api/v1/admin/evals/evaluators/"+l.acmeEv.ID+"/status", `{"status":"paused"}`); got.Code != 200 {
		t.Fatal("pause", got.Code, got.Body.String())
	}
	var ev store.EvalEvaluator
	if got := l.asAdmin("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+l.acmeTeam+`","name":"decides","judge_model":"clef","prompt":"Judge {{input}} and {{output}}","output":{"data_type":"boolean","pass":{"op":"eq","value":1}}}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &ev) != nil {
		t.Fatal("decision evaluator", got.Code, got.Body.String())
	}
	ev = goLive(t, l.s, l.db, ev.ID, "span.kind:request", 1)
	l.chat(testToken, l.acmeTeam, "decide-1")
	judgedTrace, judgedSpan, _, _ := evalsHost(l.s).TraceOfRequest(t.Context(), "decide-1", []string{l.acmeTeam})
	l.judgeNow("decide-1", false)
	res := l.results(l.acmeUser, "request_id=decide-1&evaluator_id="+ev.ID)
	if len(res) != 1 || res[0].Status != "ok" || res[0].Assessment != "pass" || res[0].JudgeTraceID == "" || !strings.HasPrefix(res[0].JudgeRequestID, "evaluator."+ev.ID+".") {
		t.Fatalf("decision result %+v", res)
	}
	var judgeTrace traceView
	l.waitFor("the decision judge trace", func() bool {
		var code int
		code, judgeTrace = l.trace(l.acmeUser, res[0].JudgeTraceID)
		kinds := map[string]int{}
		for _, sp := range judgeTrace.Spans {
			kinds[sp.Kind]++
		}
		return code == 200 && kinds[store.SpanKindJudge] == 1 && kinds[store.SpanKindRequest] == 1
	})
	for _, sp := range judgeTrace.Spans {
		switch sp.Kind {
		case store.SpanKindJudge:
			links := spanLinks(t, sp)
			if !strings.Contains(string(sp.Attributes), `"gateway.evaluation.evaluator.type":"decision"`) || len(links) != 1 || links[0]["relation"] != "evaluates" || links[0]["trace_id"] != judgedTrace || links[0]["span_id"] != judgedSpan {
				t.Fatalf("decision judge span %+v links %v", sp, links)
			}
		case store.SpanKindRequest:
			if sp.ParentSpanID != evaltypes.JudgeSpanID(res[0].JudgeTraceID) || sp.RequestID != res[0].JudgeRequestID || sp.Origin != "evaluation" {
				t.Fatalf("decision request span %+v", sp)
			}
		}
	}
	if judgeTrace.JudgeOf == nil || judgeTrace.JudgeOf.EvaluatorID != ev.ID || judgeTrace.JudgeOf.RequestID != "decide-1" {
		t.Fatalf("judge_of %+v", judgeTrace.JudgeOf)
	}
}
