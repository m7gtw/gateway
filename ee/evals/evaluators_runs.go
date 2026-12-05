package evals

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// On-demand runs (features.code_evaluators): Evaluate selection
// on chosen traces, spans or sessions, a query over past traffic, or a run
// on one trace. A run is the evaluator's published version on each target,
// queued as jobs of kind on_demand that the worker runs like any other
// (results land on their targets with their judge traces, in the
// evaluator's results and health), with progress and cancel. A run judges
// what was chosen, whatever the evaluator's live filter and sampling say;
// a target already judged is judged again and its result replaced.

// runTarget is one chosen target.
type runTarget struct {
	TraceID   string `json:"trace_id,omitempty"`
	SpanID    string `json:"span_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

// runQueryRange bounds how far back a query run or a chosen trace reaches.
const runQueryRange = 92 * 24 * time.Hour

var sessionTargetID = func(v string) bool {
	return v != "" && len(v) <= 128 && !strings.ContainsAny(v, "\x00\r\n")
}

// runBodyBytes bounds the body of POST /evals/evaluators/{id}/run: room for
// config.MaxRunTargets targets with span IDs, and the query.
const runBodyBytes = 256 << 10

func (s *module) runEvaluator(w http.ResponseWriter, r *http.Request) {
	session, _, ev, ok := s.scopedEvaluator(w, r, true)
	if !ok {
		return
	}
	if !s.sessionCodeEvaluators(r, ev.TeamID) {
		s.Problem(w, 404, "feature_disabled", "The team's plan does not include code_evaluators")
		return
	}
	var in struct {
		Targets []runTarget `json:"targets"`
		Query   *struct {
			Scope string    `json:"scope"`
			Q     string    `json:"q"`
			From  time.Time `json:"from"`
			To    time.Time `json:"to"`
			Limit int       `json:"limit"`
		} `json:"query"`
		DryRun bool `json:"dry_run"`
	}
	// 1,000 targets with span IDs are about 90 KiB: the identity limit
	// (16 KiB) would refuse a full selection before the target cap does.
	if !s.DecodeEvalBody(w, r, &in, runBodyBytes) {
		return
	}
	c := s.Config(r)
	limit := c.Evaluation.RunTargets()
	switch {
	case len(in.Targets) > 0 && in.Query != nil, len(in.Targets) == 0 && in.Query == nil:
		s.Problem(w, 400, "invalid_request", "Send targets or a query, not both")
		return
	case len(in.Targets) > limit:
		s.Problem(w, 400, "too_many_targets", "A run takes at most "+strconv.Itoa(limit)+" targets (evaluation.max_run_targets)")
		return
	}
	if !s.EffectivePermissions(session)["logs:read"] {
		s.Problem(w, 403, "forbidden", "Running an evaluator on chosen traffic needs logs:read")
		return
	}
	if ev.PublishedVersion == nil || ev.Status != store.EvaluatorActive && ev.Status != store.EvaluatorPaused {
		s.Problem(w, 409, "not_published", "Publish the evaluator before running it; a disabled evaluator does not run")
		return
	}
	version, err := s.Store().EvaluatorVersionOf(r.Context(), ev.ID, *ev.PublishedVersion)
	var def store.EvalEvaluator
	if err == nil {
		def, err = version.Evaluator()
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	if _, err := s.checkEvaluatorDefinition(c, &def); err != nil {
		s.Problem(w, 400, "invalid_evaluator", "The published version cannot run: "+err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	source, query := "selection", ""
	var targets []matchedTarget
	if in.Query != nil {
		source, query = "query", strings.TrimSpace(in.Query.Q)
		if len(query) > 4096 {
			s.Problem(w, 400, "invalid_query", "The query is up to 4096 bytes")
			return
		}
		if in.Query.Limit == 0 {
			in.Query.Limit = limit
		}
		now := time.Now().UTC()
		if in.Query.To.IsZero() {
			in.Query.To = now
		}
		if in.Query.From.IsZero() {
			in.Query.From = in.Query.To.Add(-24 * time.Hour)
		}
		if in.Query.Scope == "" {
			in.Query.Scope = store.TraceScopeTraces
		}
		if in.Query.Scope != store.TraceScopeTraces && in.Query.Scope != store.TraceScopeSpans || !in.Query.From.Before(in.Query.To) || in.Query.To.Sub(in.Query.From) > runQueryRange || in.Query.Limit < 1 || in.Query.Limit > limit {
			s.Problem(w, 400, "invalid_request", "query.scope is traces or spans, from before to at most 92 days apart, limit 1-"+strconv.Itoa(limit))
			return
		}
		targets, err = s.queryRunTargets(ctx, r, session, def, in.Query.Scope, query, in.Query.From, in.Query.To, in.Query.Limit)
		if err != nil {
			s.runProblem(w, r, err)
			return
		}
	} else {
		if len(in.Targets) == 1 {
			source = "trace"
		}
		targets, err = s.chosenRunTargets(ctx, def, in.Targets)
		if err != nil {
			s.runProblem(w, r, err)
			return
		}
	}
	body := map[string]any{"matched": len(targets), "limit": limit, "version": def.Version, "dry_run": in.DryRun, "source": source}
	if s.EvalCostVisibleTo(r, session) {
		body["cost"] = s.estimateCost(ctx, c, def, float64(len(targets)), 0)
	}
	if in.DryRun {
		body["queued"] = 0
		corekit.WriteManagedJSON(w, 200, body)
		return
	}
	if len(targets) == 0 {
		s.Problem(w, 422, "no_targets", "Nothing to run on: no chosen target is in the team's span store")
		return
	}
	organization, err := s.RecordedOrganization(r.Context(), ev.TeamID)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	now := time.Now()
	jobs := make([]store.EvaluatorJob, 0, len(targets))
	for _, t := range targets {
		job := store.EvaluatorJob{EvaluatorID: ev.ID, EvaluatorVersion: def.Version, TeamID: ev.TeamID, OrganizationID: organization, Scope: def.Scope, DueAt: now, TraceID: t.TraceID, SpanID: t.SpanID, SessionID: t.SessionID, RequestID: t.RequestID}
		switch def.Scope {
		case store.EvaluatorScopeSpan:
			job.Target = store.SpanTarget(t.TraceID, t.SpanID)
		case store.EvaluatorScopeTrace:
			job.Target, job.SpanID, job.RequestID = t.TraceID, "", ""
		default:
			job.Target, job.TraceID, job.SpanID, job.RequestID = t.SessionID, "", "", ""
		}
		jobs = append(jobs, job)
	}
	run, err := s.Store().CreateOnDemandRun(r.Context(), store.OnDemandRun{ID: evaltypes.EvalID("odr"), EvaluatorID: ev.ID, EvaluatorVersion: def.Version, TeamID: ev.TeamID, OrganizationID: organization, Source: source, Query: query, Targets: len(targets)},
		ev, jobs, corekit.ConsoleActor(session), s.RequestID(r))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	body["queued"], body["run"] = run.Queued, run
	corekit.WriteManagedJSON(w, 202, body)
}

func (s *module) runProblem(w http.ResponseWriter, r *http.Request, err error) {
	var bad *runTargetError
	if errors.As(err, &bad) {
		s.Problem(w, 400, "invalid_target", bad.msg)
		return
	}
	s.previewProblem(w, r, err)
}

// spanKey is the key a query's matched span is counted once by; "" (no
// span, as for a trace whose root span is not stored) is not a target.
func spanKey(traceID, spanID string) string {
	if spanID == "" {
		return ""
	}
	return store.SpanTarget(traceID, spanID)
}

type runTargetError struct{ msg string }

func (e *runTargetError) Error() string { return e.msg }

// chosenRunTargets reads the chosen targets in the evaluator's team, each
// as the evaluator's scope sees it: the root span of a trace for a span
// evaluator, the trace of a span for a trace evaluator, the session of a
// trace for a session evaluator. A trace or a session that is not the
// team's (another team's, or gone) is left out.
func (s *module) chosenRunTargets(ctx context.Context, def store.EvalEvaluator, chosen []runTarget) ([]matchedTarget, error) {
	traceIDs, sessions := []string{}, []string{}
	seenTrace := map[string]bool{}
	for i, t := range chosen {
		switch {
		case t.SessionID != "":
			if !sessionTargetID(t.SessionID) || t.TraceID != "" || t.SpanID != "" {
				return nil, &runTargetError{"target " + strconv.Itoa(i) + ": a session target is session_id alone, up to 128 characters"}
			}
			if def.Scope != store.EvaluatorScopeSession {
				return nil, &runTargetError{"target " + strconv.Itoa(i) + ": a " + def.Scope + " evaluator takes traces or spans, not sessions"}
			}
			sessions = append(sessions, t.SessionID)
		case corekit.HexID(t.TraceID, 32) && (t.SpanID == "" || corekit.HexID(t.SpanID, 16)):
			if !seenTrace[t.TraceID] {
				seenTrace[t.TraceID] = true
				traceIDs = append(traceIDs, t.TraceID)
			}
		default:
			return nil, &runTargetError{"target " + strconv.Itoa(i) + ": trace_id is 32 hex digits and span_id 16"}
		}
	}
	now := time.Now().UTC()
	rows := map[string]store.TraceListRow{}
	if len(traceIDs) > 0 {
		list, err := s.ExplorerTraces(ctx, store.TraceQuery{Scope: store.TraceScopeTraces, Teams: []string{def.TeamID}, From: now.Add(-runQueryRange), To: now.Add(time.Minute), TraceIDs: traceIDs, Limit: len(traceIDs)})
		if err != nil {
			return nil, err
		}
		for _, row := range list {
			rows[row.TraceID] = row
		}
	}
	out := []matchedTarget{}
	seen := map[string]bool{}
	add := func(t matchedTarget, key string) {
		if !seen[key] {
			seen[key] = true
			out = append(out, t)
		}
	}
	// A session is the team's when the team captured a turn of it: what a
	// session evaluator reads. Another team's session, or an unknown one,
	// is left out like a trace that is not the team's.
	for _, id := range sessions {
		if seen[id] {
			continue
		}
		_, total, err := s.Store().SessionCaptures(ctx, def.TeamID, id, 1)
		if err != nil {
			return nil, err
		}
		if total > 0 {
			add(matchedTarget{Scope: def.Scope, SessionID: id}, id)
		}
	}
	for _, t := range chosen {
		if t.SessionID != "" {
			continue
		}
		row, ok := rows[t.TraceID]
		if !ok {
			continue
		}
		switch def.Scope {
		case store.EvaluatorScopeSpan:
			span, request := row.RootSpanID, row.RootRequestID
			if t.SpanID != "" {
				span, request = t.SpanID, ""
				if t.SpanID == row.RootSpanID {
					request = row.RootRequestID
				}
			}
			if span == "" {
				// A trace whose root span is not stored names no span.
				continue
			}
			add(matchedTarget{Scope: def.Scope, TraceID: row.TraceID, SpanID: span, SessionID: row.SessionID, RequestID: request}, store.SpanTarget(row.TraceID, span))
		case store.EvaluatorScopeTrace:
			add(matchedTarget{Scope: def.Scope, TraceID: row.TraceID, SessionID: row.SessionID}, row.TraceID)
		default:
			if row.SessionID != "" {
				add(matchedTarget{Scope: def.Scope, SessionID: row.SessionID}, row.SessionID)
			}
		}
	}
	return out, nil
}

// queryRunTargets runs a query of the Traces screen, as the reader may
// write it, over the evaluator's team, and takes up to limit targets of
// the evaluator's scope from it, newest first.
func (s *module) queryRunTargets(ctx context.Context, r *http.Request, session consolesession.Session, def store.EvalEvaluator, scope, q string, from, to time.Time, limit int) ([]matchedTarget, error) {
	teams := []string{def.TeamID}
	vis, resultTeams := s.QueryVisibilityFor(r, session, scope, teams)
	parsed, err := corekit.ParseTraceQuery(scope, q, vis, s.Config(r).Features[corekit.TraceQueryFlag])
	if err != nil {
		return nil, &runTargetError{err.Error()}
	}
	expr, _, _, err := s.ResolveQueryFor(ctx, scope, parsed, r, session, teams, resultTeams, from, to)
	if err != nil {
		return nil, err
	}
	query := store.TraceQuery{Scope: scope, Teams: teams, From: from, To: to, Expr: expr}
	out := []matchedTarget{}
	seen := map[string]bool{}
	add := func(t matchedTarget, key string) {
		if key != "" && !seen[key] && len(out) < limit {
			seen[key] = true
			out = append(out, t)
		}
	}
	if scope == store.TraceScopeSpans {
		for len(out) < limit {
			query.Limit = 200
			rows, err := s.ExplorerSpans(ctx, query)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				if row.Kind == store.SpanKindJudge {
					continue
				}
				switch def.Scope {
				case store.EvaluatorScopeSpan:
					add(matchedTarget{Scope: def.Scope, TraceID: row.TraceID, SpanID: row.SpanID, SessionID: row.SessionID, RequestID: row.RequestID, StartedAt: row.StartedAt.UTC()}, spanKey(row.TraceID, row.SpanID))
				case store.EvaluatorScopeTrace:
					add(matchedTarget{Scope: def.Scope, TraceID: row.TraceID, SessionID: row.SessionID, StartedAt: row.StartedAt.UTC()}, row.TraceID)
				default:
					add(matchedTarget{Scope: def.Scope, SessionID: row.SessionID, StartedAt: row.StartedAt.UTC()}, row.SessionID)
				}
			}
			if len(rows) < query.Limit {
				break
			}
			last := rows[len(rows)-1]
			after := store.SpanCursor(last)
			query.After = &after
		}
		return out, nil
	}
	for len(out) < limit {
		query.Limit = 200
		rows, err := s.ExplorerTraces(ctx, query)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			switch def.Scope {
			case store.EvaluatorScopeSpan:
				add(matchedTarget{Scope: def.Scope, TraceID: row.TraceID, SpanID: row.RootSpanID, SessionID: row.SessionID, RequestID: row.RootRequestID, StartedAt: row.FirstAt.UTC()}, spanKey(row.TraceID, row.RootSpanID))
			case store.EvaluatorScopeTrace:
				add(matchedTarget{Scope: def.Scope, TraceID: row.TraceID, SessionID: row.SessionID, StartedAt: row.FirstAt.UTC()}, row.TraceID)
			default:
				add(matchedTarget{Scope: def.Scope, SessionID: row.SessionID, StartedAt: row.FirstAt.UTC()}, row.SessionID)
			}
		}
		if len(rows) < query.Limit {
			break
		}
		last := rows[len(rows)-1]
		query.After = &store.TraceCursor{At: last.FirstAt, ID: last.TraceID, Team: last.TeamID}
	}
	return out, nil
}

func (s *module) listEvaluatorRuns(w http.ResponseWriter, r *http.Request) {
	_, scope, ev, ok := s.scopedEvaluator(w, r, false)
	if !ok {
		return
	}
	if !s.sessionCodeEvaluators(r, ev.TeamID) {
		s.Problem(w, 404, "feature_disabled", "The team's plan does not include code_evaluators")
		return
	}
	runs, err := s.Store().OnDemandRuns(r.Context(), scope.All, scope.Teams, ev.ID, 50)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": runs})
}

func (s *module) getEvaluatorRun(w http.ResponseWriter, r *http.Request) {
	_, scope, ev, ok := s.scopedEvaluator(w, r, false)
	if !ok {
		return
	}
	if !s.sessionCodeEvaluators(r, ev.TeamID) {
		s.Problem(w, 404, "feature_disabled", "The team's plan does not include code_evaluators")
		return
	}
	run, err := s.Store().OnDemandRunOf(r.Context(), scope.All, scope.Teams, ev.ID, r.PathValue("run"))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, run)
}

func (s *module) cancelEvaluatorRun(w http.ResponseWriter, r *http.Request) {
	session, scope, ev, ok := s.scopedEvaluator(w, r, true)
	if !ok {
		return
	}
	if !s.sessionCodeEvaluators(r, ev.TeamID) {
		s.Problem(w, 404, "feature_disabled", "The team's plan does not include code_evaluators")
		return
	}
	run, err := s.Store().CancelOnDemandRun(r.Context(), scope.All, scope.Teams, ev, r.PathValue("run"), corekit.ConsoleActor(session), s.RequestID(r))
	if errors.Is(err, store.ErrRunFinished) {
		s.Problem(w, 409, "run_finished", "Every target of the run has started or finished; nothing is left to cancel")
		return
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, run)
}

// codeBuiltins is what the editor shows of the code evaluator runtime.
func (s *module) codeBuiltins(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.evaluatorsReady(w, r, false); !ok {
		return
	}
	if !s.sessionCodeEvaluators(r, "") {
		s.Problem(w, 404, "feature_disabled", "Code evaluators are disabled (code_evaluators)")
		return
	}
	l := s.Config(r).Evaluation.Code.Effective()
	corekit.WriteManagedJSON(w, 200, map[string]any{
		"signature": "function evaluate(data) { return {value, assessment, reasoning, metadata} }",
		"returns": []map[string]string{
			{"type": "boolean", "meaning": "a boolean evaluator's value; a numeric one scores its max (true) or min (false)"},
			{"type": "number", "meaning": "a numeric evaluator's value, within min and max; a boolean one takes 0 or 1"},
			{"type": "string", "meaning": "one of a categorical evaluator's categories"},
			{"type": "null or undefined", "meaning": "no result: the target is skipped (code_no_result)"},
			{"type": "object", "meaning": "{value, assessment: pass|fail|none, reasoning: string, metadata: object}; assessment overrides the pass criteria, reasoning is stored as encrypted judge reasoning, metadata is shown by the test pane only"},
		},
		"builtins": []map[string]string{
			{"name": "similarity(a, b)", "returns": "number 0..1", "description": "token similarity: 1 - token edit distance / longer length, or Jaccard over token sets above 500 tokens; at most 50 calls per run and 32,768 characters per string"},
			{"name": "jsonPath(value, path)", "returns": "any", "description": "reads a.b[0].c (or $.a.b) from an object or a JSON string; undefined when missing"},
			{"name": "countTokensApprox(text)", "returns": "number", "description": "about one token per 4 characters"},
			{"name": "console.log(...)", "returns": "undefined", "description": "up to 20 lines of 200 characters (4 KiB) shown in the test pane; never stored"},
		},
		"data": map[string]any{
			"span":        []string{"scope", "trace_id", "span_id", "request_id", "session_id", "span", "input", "input_text", "output", "tools", "expected", "metadata"},
			"trace":       []string{"scope", "trace_id", "session_id", "root", "spans", "input", "input_text", "output", "tools"},
			"session":     []string{"scope", "session_id", "traces[].request_id", "traces[].input", "traces[].input_text", "traces[].output", "input", "input_text", "output"},
			"item":        []string{"scope", "input", "input_text", "output", "expected", "metadata"},
			"span_fields": append(spanPathFieldNames(), "attributes", "tags"),
		},
		"limits":  map[string]int{"timeout_ms": l.TimeoutMS, "memory_pages": l.MemoryPages, "heap_bytes": l.HeapBytes, "max_program_bytes": l.MaxProgramBytes, "max_input_bytes": l.MaxInputBytes, "max_result_bytes": l.MaxResultBytes, "team_concurrency": l.TeamConcurrency},
		"sandbox": "QuickJS-ng in WebAssembly, a fresh instance per run, no host operation: no network, file system, environment, real clock or randomness",
	})
}
