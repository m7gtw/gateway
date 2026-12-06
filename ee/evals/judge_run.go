package evals

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// A traced judge run (evaluation_tracing). Each run of an
// evaluator on one target is its own trace: a root judge span, and under
// it the request span of every model call the judge made (the ordinary
// internal request, with its usage row, ledger line and attempt spans).
// The judge span links to the span it judged (relation evaluates); the
// result row carries the judge trace's ID, from which the judged span's
// evaluated_by link is derived on read and on export. The judged trace is
// never touched: its duration and totals stay its own.
//
// The judge span's ID is the first half of its trace ID, so a result's
// judge_trace_id alone names the judge span (stored links and OTLP links
// need both IDs) without another column on the result.

// judgeRun is one traced run.
type judgeRun struct {
	root            telemetry.SpanContext
	team, principal string
	organization    string
	started, ended  time.Time
	mu              sync.Mutex
	requests        []string
	cost            store.JudgeRunCost
	// nested marks a judge run inside an experiment item's trace
	// (experiment_traces): its span is a child of the item's
	// request span, and its cost is read from its own requests, the trace
	// holding the item call and the other judges too.
	nested bool
}

// judgeRunFrom is the traced judge run a context belongs to, if any.
func judgeRunFrom(ctx context.Context) *judgeRun {
	run, _ := evaltypes.JudgeRun(ctx).(*judgeRun)
	return run
}

// noteJudgeRequest records a request ID the judge is about to call with.
func noteJudgeRequest(ctx context.Context, requestID string) {
	if run := judgeRunFrom(ctx); run != nil {
		run.mu.Lock()
		run.requests = append(run.requests, requestID)
		run.mu.Unlock()
	}
}

// startJudgeRun opens a traced run for a team whose plan has
// evaluation_tracing; otherwise it returns ctx unchanged and nil, and the
// judge runs exactly as before. The returned context carries the run's
// span, so the judge's internal calls continue its trace.
func (s *module) startJudgeRun(ctx context.Context, team, principal string) (context.Context, *judgeRun) {
	if !s.teamTracingOn(ctx, team) {
		return ctx, nil
	}
	root := telemetry.NewRoot("")
	for strings.Trim(root.TraceID[:16], "0") == "" {
		root = telemetry.NewRoot("")
	}
	root.SpanID, root.ParentID = evaltypes.JudgeSpanID(root.TraceID), ""
	run := &judgeRun{root: root, team: team, principal: principal, started: time.Now()}
	if s.Store() != nil {
		// The organization completes the identity hierarchy on the span,
		// recorded as a request's span records it.
		run.organization, _ = s.RecordedOrganization(ctx, team)
	}
	run.root.Identity = &telemetry.Identity{KeyID: principal, Principal: principal, Team: team, Organization: run.organization}
	ctx = evaltypes.WithJudgeRun(telemetry.ContextWithSpan(ctx, run.root), run)
	return ctx, run
}

// startNestedJudgeRun opens a traced judge run inside an experiment item's
// trace: the judge span is a child of the item's request span,
// and the judge's calls continue that trace. Without a trace to nest in it
// is startJudgeRun.
func (s *module) startNestedJudgeRun(ctx context.Context, team, principal, traceID, parentSpanID string) (context.Context, *judgeRun) {
	if !telemetry.ValidTraceID(traceID) || len(parentSpanID) != 16 {
		return s.startJudgeRun(ctx, team, principal)
	}
	ctx, run := s.startJudgeRun(ctx, team, principal)
	if run == nil {
		return ctx, nil
	}
	child := telemetry.SpanContext{TraceID: traceID, SpanID: telemetry.SpanContext{TraceID: traceID, SpanID: parentSpanID, Flags: "01"}.Child().SpanID, ParentID: parentSpanID, Flags: "01", Identity: run.root.Identity}
	run.root, run.nested = child, true
	return evaltypes.WithJudgeRun(telemetry.ContextWithSpan(ctx, run.root), run), run
}

// finish closes the run and reads what its model calls cost from the
// ledger: the usage rows are written before each internal call returns,
// unless a slow database made the first write outlast its bound and left
// the row to the retry; the run then waits for that retry, within
// judgeCostWait. A failed read leaves the cost unknown, never zero.
func (s *module) finishJudgeRun(ctx context.Context, run *judgeRun) {
	if run == nil {
		return
	}
	run.ended = time.Now()
	run.mu.Lock()
	requests := append([]string(nil), run.requests...)
	run.mu.Unlock()
	calls := len(requests)
	if calls == 0 || s.Store() == nil {
		return
	}
	read := func() (store.JudgeRunCost, error) {
		rctx, cancel := s.BackgroundStoreContext(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if run.nested {
			return s.Store().JudgeRequestsLedgerCost(rctx, run.team, run.root.TraceID, requests, run.started)
		}
		return s.Store().JudgeRunLedgerCost(rctx, run.team, run.root.TraceID)
	}
	cost, err := read()
	// timeout-policy:local an in-process wait for the usage retry queue; each retry has its own database bound
	if err == nil && cost.Requests < calls && s.awaitJudgeUsage(ctx, requests, judgeCostWait) {
		cost, err = read()
	}
	if err != nil {
		s.Log().WarnContext(ctx, "judge_cost_read_failed", "team", run.team, "judge_trace_id", run.root.TraceID, "error", err)
		run.cost = store.JudgeRunCost{LedgerCost: store.LedgerCost{State: "unknown", Requests: calls, UnvaluedRequests: calls}}
		return
	}
	run.cost = completeRunCost(cost, calls)
}

// judgeCostWait bounds how long a judge run's cost waits for the usage rows
// of its calls that are queued for a retry; judgeGuardCostWait bounds a
// judge guardrail's, which holds one of the guardrail's write slots while
// it waits.
const (
	judgeCostWait      = 30 * time.Second
	judgeGuardCostWait = 10 * time.Second
)

// awaitJudgeUsage waits until no usage row of the judge's requests is
// queued for a retry, within ctx and limit. True when none is queued any
// more: a second read of the ledger then sees every row the database took.
// A row still queued when the wait ends leaves the cost unknown or
// partial, as the ledger then holds it.
func (s *module) awaitJudgeUsage(ctx context.Context, requests []string, limit time.Duration) bool {
	wctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return s.AwaitUsageRetries(wctx, requests)
}

// completeRunCost accounts for the judge's calls the ledger has no row for
// (usage writes off or failed): their cost is unknown, so the run's is at
// best partial, never a complete amount.
func completeRunCost(cost store.JudgeRunCost, calls int) store.JudgeRunCost {
	if cost.Requests >= calls {
		return cost
	}
	known := cost.Requests > 0 && cost.State != "unknown"
	cost.UnvaluedRequests += calls - cost.Requests
	cost.Requests, cost.State = calls, "unknown"
	if known {
		cost.State = "partial"
	}
	return cost
}

// stamp writes the run on a result: its trace, the request that produced
// the verdict (the last one tried when there is no verdict) and the cost
// of all its requests.
func (run *judgeRun) stamp(sc *store.EvalScore) {
	if run == nil {
		return
	}
	sc.JudgeTraceID = run.root.TraceID
	run.mu.Lock()
	if sc.JudgeRequestID == "" && len(run.requests) > 0 {
		sc.JudgeRequestID = run.requests[len(run.requests)-1]
	}
	run.mu.Unlock()
	if run.cost.Requests == 0 {
		return
	}
	sc.JudgeCostState = run.cost.State
	if run.cost.State != "unknown" {
		usd := run.cost.KnownUSD
		sc.JudgeCostUSD = &usd
	}
}

// evaluatorType names how an evaluator judges.
func (s *module) evaluatorType(ev store.EvalEvaluator) string {
	switch {
	case isJSEvaluator(ev), len(ev.Rule) > 0 && string(ev.Rule) != "null":
		return "code"
	case s.decisionJudge(ev.JudgeModel):
		return "decision"
	}
	return "llm_judge"
}

// judgeSpanName is the judge span's display name.
func judgeSpanName(ev store.EvalEvaluator) string {
	return corekit.BoundText("judge "+ev.Name+" v"+strconv.FormatInt(ev.Version, 10), 200)
}

// recordJudgeSpan stores and exports the run's judge span, after the
// result it produced was written (sc holds the result's stamped target).
// The span carries identifiers, status and numbers only: never the
// prompt, the judged content or the reasoning.
func (s *module) recordJudgeSpan(ctx context.Context, run *judgeRun, ev store.EvalEvaluator, sc store.EvalScore, origin string) {
	if run == nil {
		return
	}
	if run.ended.IsZero() {
		run.ended = time.Now()
	}
	c := s.Running()
	failed := sc.Status == "error"
	attrs := map[string]any{
		"gen_ai.evaluation.name":               ev.Name,
		"gateway.evaluation.evaluator.id":      ev.ID,
		"gateway.evaluation.evaluator.version": ev.Version,
		"gateway.evaluation.evaluator.type":    s.evaluatorType(ev),
	}
	set := func(k, v string) {
		if v != "" {
			attrs[k] = v
		}
	}
	set("gateway.evaluation.id", sc.ID)
	set("gateway.evaluation.scope", sc.Scope)
	set("gateway.evaluation.status", sc.Status)
	set("gateway.evaluation.status_reason", sc.StatusReason)
	set("gateway.evaluation.assessment", sc.Assessment)
	set("gateway.evaluation.target.trace_id", sc.TraceID)
	set("gateway.evaluation.target.span_id", sc.SpanID)
	set("gateway.evaluation.target.request_id", sc.RequestID)
	set("gateway.evaluation.target.session_id", sc.SessionID)
	set("gateway.evaluation.run_id", sc.RunID)
	set("gateway.evaluation.judge.request_id", sc.JudgeRequestID)
	set("gateway.evaluation.judge.cost_state", run.cost.State)
	if run.cost.Requests > 0 {
		attrs["gateway.evaluation.judge.requests"] = run.cost.Requests
		if run.cost.State != "unknown" {
			attrs["gateway.evaluation.judge.cost_usd"] = run.cost.KnownUSD
		}
	}
	if ev.JudgeModel != "" && s.evaluatorType(ev) != "code" {
		attrs["gen_ai.request.model"] = ev.JudgeModel
	}
	if run.cost.InputTokens != nil {
		attrs["gen_ai.usage.input_tokens"] = *run.cost.InputTokens
	}
	if run.cost.OutputTokens != nil {
		attrs["gen_ai.usage.output_tokens"] = *run.cost.OutputTokens
	}
	// The verdict as a number or a label; text and JSON values may be
	// content and stay on the result.
	switch sc.MetricType {
	case "score", "boolean":
		if sc.Value != nil {
			attrs["gen_ai.evaluation.score.value"] = *sc.Value
		}
	case "categorical":
		label := sc.StringVal
		if utf8.RuneCountInString(label) > evaltypes.MaxResultLabelRunes {
			label = string([]rune(label)[:evaltypes.MaxResultLabelRunes])
		}
		set("gen_ai.evaluation.score.label", label)
	}
	var links []telemetry.SpanLink
	var stored []map[string]string
	if sc.TraceID != "" {
		link := map[string]string{"trace_id": sc.TraceID, "relation": "evaluates"}
		if sc.SpanID != "" {
			link["span_id"] = sc.SpanID
			links = append(links, telemetry.SpanLink{TraceID: sc.TraceID, SpanID: sc.SpanID, Relation: "evaluates"})
		}
		stored = append(stored, link)
	}
	if c.Features["span_store"] && s.SpanWriterOn() {
		row := store.SpanRow{TeamID: run.team, OrganizationID: corekit.BoundText(run.organization, 256), TraceID: run.root.TraceID, SpanID: run.root.SpanID, ParentSpanID: run.root.ParentID, TraceSource: "gateway",
			Kind: store.SpanKindJudge, Subkind: s.evaluatorType(ev), Name: judgeSpanName(ev), Origin: origin, StartedAt: run.started.UTC(), DurationUS: max(run.ended.Sub(run.started).Microseconds(), 0),
			Status: corekit.SpanStatus(failed), ErrorCode: corekit.BoundText(sc.StatusReason, 64), Model: corekit.BoundText(ev.JudgeModel, 256), CostState: "none", KeyID: corekit.BoundText(run.principal, 256), Principal: corekit.BoundText(run.principal, 256),
			SessionID: "", Attributes: corekit.BoundAttributes(attrs, c.Spans.Effective().MaxAttributeBytes), WrittenAt: time.Now().UTC(), CostResolved: true}
		if sc.Status == "skipped" {
			row.Status = "unset"
		}
		if len(stored) > 0 {
			row.Links, _ = json.Marshal(stored)
		}
		s.OfferSpanRow(row)
	}
	if s.Tracer() != nil {
		status := 200
		if failed {
			status = 500
		}
		s.Tracer().Record(telemetry.Span{Context: run.root, Name: judgeSpanName(ev), Kind: 1, Started: run.started, Ended: run.ended, StatusCode: status, Attributes: attrs, Links: links})
	}
}

// resolveJudgedSpan fills the trace and span a result judged when the
// result's stamping could not (a run item is not a span target, or the
// judged request's spans were still in the writer's queue): the judge
// span's link needs them. It waits at most wait for the span to land, and
// only when the trace is one the sampling keeps.
func (s *module) resolveJudgedSpan(ctx context.Context, sc *store.EvalScore, wait time.Duration) {
	c := s.Running()
	if sc.SpanID != "" || sc.RequestID == "" || !c.Features["span_store"] {
		return
	}
	deadline := time.Now().Add(wait)
	for {
		if trace, span, _, err := s.TraceOfRequest(ctx, sc.RequestID, []string{sc.TeamID}); err == nil && (sc.TraceID == "" || trace == sc.TraceID) {
			sc.TraceID, sc.SpanID = trace, span
			return
		}
		if sc.TraceID != "" && !s.SpanHeadKept(sc.TraceID, c.Spans.Effective().SampleRate) || !time.Now().Before(deadline) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
}
