package evals

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Judge calls as linked, labelled traffic (flag
// evaluation_tracing, tenant). With the flag on: every request log row is
// stamped with its origin (app, evaluation, experiment, playground,
// helper, shadow), a judge run is its own trace with a judge span linked
// both ways to what it judged, a result carries its judge trace, judge
// request and judge cost from the ledger, and evaluators report health
// and 7-day cost. With the flag off nothing of this is computed or
// stored.

// teamTracingOn reports whether a team's judge runs are traced: the flag,
// the licence and, with plan entitlements, the team's plan. A failed plan
// lookup is "off" for this run: the judgement itself must not fail for it.
func (s *module) teamTracingOn(ctx context.Context, team string) bool {
	c := s.Running()
	if !evaltypes.TracingOn(c) || !s.LicenseAvailable(c, evaltypes.EvaluationTracingFlag) {
		return false
	}
	// The judge fields live on evaluation results: a team without them
	// has nothing to carry the link.
	if on, err := s.teamResultsOn(ctx, team); err != nil || !on {
		return false
	}
	if !c.Features["feature_plan_entitlements"] {
		return true
	}
	reader, ok := s.IdentityRepository().(corekit.ScopedFeatureReader)
	if !ok {
		return false
	}
	rights, err := reader.TeamFeatureAccess(ctx, c.EntitlementPolicy(), []string{team})
	if err != nil {
		s.Log().WarnContext(ctx, "evaluation_tracing_plan_lookup_failed", "team", team, "error", err)
		return false
	}
	return corekit.ContainsString(rights[team], evaltypes.EvaluationTracingFlag)
}

// sessionTracing reports whether a console session may see what the flag
// adds for a team (origin, judge links, health and cost).
func (s *module) sessionTracing(r *http.Request, team string) bool {
	c := s.Config(r)
	if !evaltypes.TracingOn(c) {
		return false
	}
	if team == "" || !c.Features["feature_plan_entitlements"] {
		return s.LicenseAvailable(c, evaltypes.EvaluationTracingFlag)
	}
	return s.KeyTeamFeature(r, team, evaltypes.EvaluationTracingFlag)
}

// --- backfill of older request log rows ---

const (
	// originBackfillSpan is how many request log identifiers one pass
	// covers; originBackfillPasses bounds the passes of one tick.
	originBackfillSpan   = 20000
	originBackfillPasses = 25
	originBackfillEvery  = 2 * time.Second
)

// originBackfillLoop classifies the request log rows written before the
// flag (or by a replica with it off) as evaluation, experiment or
// playground traffic, from the identifiers the gateway minted for its own
// calls. Resumable: the cursor is stored with each pass, and the pass of a
// process stops at the newest row it found when the flag came on, because
// later rows are stamped as they are written.
func (s *module) originBackfillLoop(ctx context.Context) {
	tick := time.NewTicker(originBackfillEvery)
	defer tick.Stop()
	target, done := int64(-1), false
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if s.Panicked() || s.Stopping() {
			continue
		}
		if !evaltypes.TracingOn(s.Running()) {
			// The flag went off: rows written from now have no origin, so
			// the next time it comes on the pass resumes up to a new target.
			target, done = -1, false
			continue
		}
		if done {
			continue
		}
		if target < 0 {
			t, err := s.Store().UsageOriginTarget(ctx)
			if err != nil {
				if ctx.Err() == nil {
					s.Log().WarnContext(ctx, "usage_origin_backfill_failed", "error", err)
				}
				continue
			}
			target = t
		}
		for i := 0; i < originBackfillPasses && ctx.Err() == nil; i++ {
			_, finished, err := s.Store().BackfillUsageOrigin(ctx, originBackfillSpan, target)
			if errors.Is(err, store.ErrBackfillBusy) {
				break
			}
			if err != nil {
				if ctx.Err() == nil {
					s.Log().WarnContext(ctx, "usage_origin_backfill_failed", "error", err)
					_ = s.Store().UsageOriginBackfillFailed(context.WithoutCancel(ctx), err.Error())
				}
				break
			}
			if finished {
				done = true
				s.Log().InfoContext(ctx, "usage_origin_backfill_done", "through_id", target)
				break
			}
		}
	}
}

// originBackfillStatus answers GET /usage/origin-backfill: the progress of
// the request log's origin backfill, for global roles.
func (s *module) originBackfillStatus(w http.ResponseWriter, r *http.Request) {
	if !evaltypes.TracingOn(s.Config(r)) {
		s.Problem(w, 404, "feature_disabled", "Evaluation tracing is disabled")
		return
	}
	_, scope, ok := s.EvalSession(w, r, false)
	if !ok {
		return
	}
	if !scope.All {
		s.Problem(w, 403, "global_role_required", "The backfill's progress counts every team; a global role reads it")
		return
	}
	st, err := s.Store().UsageOriginBackfill(r.Context())
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, st)
}

// --- reads: judge links and "Judge of" ---

// judgeFieldHider removes from the results of a response what
// evaluation_tracing adds, for a reader whose team lacks it; the judge cost
// also follows the cost visibility of the request log (usage_valuation and
// analytics:read). Each team's plan is looked up once per response,
// whatever the number of rows.
func (s *module) judgeFieldHider(r *http.Request, session consolesession.Session) func(*store.EvalScore) {
	teams, cost := map[string]bool{}, s.EvalCostVisibleTo(r, session)
	return func(res *store.EvalScore) {
		if res.JudgeTraceID == "" && res.JudgeCostUSD == nil && res.JudgeCostState == "" {
			return
		}
		shown, ok := teams[res.TeamID]
		if !ok {
			shown = s.sessionTracing(r, res.TeamID)
			teams[res.TeamID] = shown
		}
		if !shown {
			res.JudgeTraceID, res.JudgeCostUSD, res.JudgeCostState = "", nil, ""
			return
		}
		if !cost {
			res.JudgeCostUSD, res.JudgeCostState = nil, ""
		}
	}
}

// hideRunItemJudgeFields applies the same rule to the scores embedded in
// experiment run items (the experiment and compare reads).
func (s *module) hideRunItemJudgeFields(r *http.Request, session consolesession.Session, items []store.EvalRunItem) {
	hide := s.judgeFieldHider(r, session)
	for i := range items {
		for j := range items[i].Scores {
			hide(&items[i].Scores[j])
		}
	}
}

// judgeOf resolves what the judge run of a trace judged, in the reader's
// teams: from the result that carries the judge trace, else (a failed run
// that will be retried has no result) from the stored judge span. Nil
// when the trace is not a judge run the reader may see.
func (s *module) judgeOf(r *http.Request, session consolesession.Session, teams []string, traceID string, spans []store.SpanRow) (*evaltypes.JudgeOfView, []evaltypes.EvaluationView) {
	if traceID == "" || !evaltypes.TracingOn(s.Config(r)) {
		return nil, nil
	}
	results, err := s.resultsFor(r, session, teams, store.EvaluationFilter{JudgeTraceIDs: []string{traceID}})
	if err != nil {
		s.Log().WarnContext(r.Context(), "judge_of_unavailable", "trace_id", traceID, "error", err)
	}
	for _, res := range results {
		// A result whose judge trace was hidden from this reader is not a
		// link the reader may follow; a judge nested in the trace it judged
		// (an experiment item) makes the trace no judge run.
		if res.JudgeTraceID != traceID || res.TraceID == traceID {
			continue
		}
		v := &evaltypes.JudgeOfView{EvaluationID: res.ID, EvaluatorID: res.EvaluatorID, EvaluatorName: res.Name, EvaluatorVersion: res.EvaluatorVersion, Scope: res.Scope,
			TraceID: res.TraceID, SpanID: res.SpanID, RequestID: res.RequestID, SessionID: res.SessionID, RunID: res.RunID, Status: res.Status}
		if v.SpanID == "" {
			// A run item is not a span target: the judge span's own link
			// names the item's request span.
			for _, sp := range spans {
				var links []map[string]string
				if sp.Kind == store.SpanKindJudge && json.Unmarshal(sp.Links, &links) == nil && len(links) > 0 && (v.TraceID == "" || links[0]["trace_id"] == v.TraceID) {
					v.TraceID, v.SpanID = links[0]["trace_id"], links[0]["span_id"]
				}
			}
		}
		return v, results
	}
	for _, sp := range spans {
		if sp.Kind != store.SpanKindJudge || sp.ParentSpanID != "" || !s.sessionTracing(r, sp.TeamID) {
			continue
		}
		var a map[string]any
		if json.Unmarshal(sp.Attributes, &a) != nil {
			return nil, nil
		}
		text := func(k string) string { v, _ := a[k].(string); return v }
		v := &evaltypes.JudgeOfView{EvaluationID: text("gateway.evaluation.id"), EvaluatorID: text("gateway.evaluation.evaluator.id"), EvaluatorName: text("gen_ai.evaluation.name"), Scope: text("gateway.evaluation.scope"),
			TraceID: text("gateway.evaluation.target.trace_id"), SpanID: text("gateway.evaluation.target.span_id"), RequestID: text("gateway.evaluation.target.request_id"), SessionID: text("gateway.evaluation.target.session_id"),
			RunID: text("gateway.evaluation.run_id"), Status: text("gateway.evaluation.status")}
		if n, ok := a["gateway.evaluation.evaluator.version"].(float64); ok {
			version := int64(n)
			v.EvaluatorVersion = &version
		}
		return v, nil
	}
	return nil, nil
}
