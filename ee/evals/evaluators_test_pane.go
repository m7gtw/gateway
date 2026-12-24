package evals

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// The evaluator editor's preview and test pane, and the backfill:
// what a filter matches on real traffic, what publishing it
// would cost per week, and the judge run on real targets before anything
// is published. A test is origin=playground traffic of the team, costed
// like any other request.

// matchedTarget is a span, trace or session an evaluator's filter selects.
type matchedTarget struct {
	Scope     string    `json:"scope"`
	TraceID   string    `json:"trace_id,omitempty"`
	SpanID    string    `json:"span_id,omitempty"`
	SessionID string    `json:"session_id,omitempty"`
	RequestID string    `json:"request_id,omitempty"`
	Name      string    `json:"name,omitempty"`
	Model     string    `json:"model,omitempty"`
	Status    string    `json:"status,omitempty"`
	StartedAt time.Time `json:"started_at"`
	// Capture is none, audit_only or evaluation, for a span.
	Capture string `json:"capture,omitempty"`
	// Spans counts a trace's spans.
	Spans int `json:"spans,omitempty"`
}

// liveTrafficExpr is the evaluator's filter joined to what the matcher
// itself requires: the origins its runs_on judges and, for spans, never a
// judge span. The Traces screen with this query lists what the evaluator
// would judge.
func liveTrafficExpr(def store.EvalEvaluator) (*querylang.Expr, error) {
	filter, err := parseEvaluatorFilter(def.Scope, def.Filter)
	if err != nil {
		return nil, err
	}
	origin := func(v string) *querylang.Expr {
		return querylang.TermExpr(querylang.Term{Field: "origin", Op: querylang.TermEq, Value: v})
	}
	parts := []*querylang.Expr{}
	switch def.RunsOn {
	case "experiments":
		parts = append(parts, origin("experiment"))
	case "both":
		parts = append(parts, querylang.Or(origin("app"), origin("experiment")))
	default:
		parts = append(parts, origin("app"))
	}
	if def.Scope == store.EvaluatorScopeSession {
		parts = append(parts, querylang.TermExpr(querylang.Term{Field: "session", Op: querylang.TermExists}))
	}
	parts = append(parts, filter)
	return querylang.And(parts...), nil
}

// matchingTargets lists the newest targets of a definition's filter in a
// window, at most limit. Sessions are the distinct sessions of the newest
// matching traces; truncated says more traces matched than were read.
func (s *module) matchingTargets(ctx context.Context, def store.EvalEvaluator, from, to time.Time, limit int) (out []matchedTarget, truncated bool, err error) {
	expr, err := liveTrafficExpr(def)
	if err != nil {
		return nil, false, err
	}
	if expr, err = s.resolveEvaluatorTopics(ctx, def.TeamID, expr); err != nil {
		return nil, false, err
	}
	q := store.TraceQuery{Scope: store.TraceScopeTraces, Teams: []string{def.TeamID}, From: from, To: to, Expr: expr}
	if def.Scope == store.EvaluatorScopeSpan {
		q.Scope, q.Attributes = store.TraceScopeSpans, true
		for len(out) < limit {
			q.Limit = min(limit-len(out), 200)
			rows, err := s.ExplorerSpans(ctx, q)
			if err != nil {
				return nil, false, err
			}
			for i := range rows {
				r := &rows[i]
				capture := "none"
				var attrs struct {
					State string `json:"capture_state"`
				}
				if len(r.Attributes) > 0 && json.Unmarshal(r.Attributes, &attrs) == nil && attrs.State != "" && attrs.State != evaltypes.CaptureStateNone {
					capture = attrs.State
				}
				if r.Kind == store.SpanKindJudge {
					continue
				}
				out = append(out, matchedTarget{Scope: def.Scope, TraceID: r.TraceID, SpanID: r.SpanID, SessionID: r.SessionID, RequestID: r.RequestID, Name: r.Name, Model: r.Model, Status: r.Status, StartedAt: r.StartedAt.UTC(), Capture: capture})
			}
			if len(rows) < q.Limit {
				break
			}
			last := rows[len(rows)-1]
			after := store.SpanCursor(last)
			q.After = &after
		}
		return out, false, nil
	}
	sessions := map[string]bool{}
	read, maxRead := 0, max(limit, 1000)
	if def.Scope == store.EvaluatorScopeTrace {
		maxRead = limit
	}
	for len(out) < limit && read < maxRead {
		q.Limit = min(maxRead-read, 200)
		rows, err := s.ExplorerTraces(ctx, q)
		if err != nil {
			return nil, false, err
		}
		read += len(rows)
		for _, row := range rows {
			if len(out) == limit {
				break
			}
			model := ""
			if len(row.Models) > 0 {
				model = row.Models[0]
			}
			status := "ok"
			if row.Errors > 0 {
				status = "error"
			}
			t := matchedTarget{Scope: def.Scope, TraceID: row.TraceID, SpanID: row.RootSpanID, SessionID: row.SessionID, RequestID: row.RootRequestID, Name: row.RootName, Model: model, Status: status, StartedAt: row.FirstAt.UTC(), Spans: row.Spans}
			if def.Scope == store.EvaluatorScopeSession {
				if row.SessionID == "" || sessions[row.SessionID] {
					continue
				}
				sessions[row.SessionID] = true
				t.TraceID, t.SpanID, t.RequestID, t.Spans = "", "", "", 0
			}
			out = append(out, t)
		}
		if len(rows) < q.Limit {
			return out, false, nil
		}
		last := rows[len(rows)-1]
		q.After = &store.TraceCursor{At: last.FirstAt, ID: last.TraceID, Team: last.TeamID}
	}
	return out, def.Scope == store.EvaluatorScopeSession && read >= maxRead, nil
}

// costEstimate is what one run and one week of an evaluator are expected
// to cost.
type costEstimate struct {
	// Basis is measured (the evaluator's own judge calls of the last 7
	// days), estimated (the judge route's price and the size of the
	// matching traffic), none (a rule calls no model) or unknown (the
	// route has no price).
	Basis              string  `json:"basis"`
	PerRunUSD          string  `json:"per_run_usd,omitempty"`
	WeeklyUSD          string  `json:"weekly_usd,omitempty"`
	InputTokensPerRun  int64   `json:"input_tokens_per_run,omitempty"`
	OutputTokensPerRun int64   `json:"output_tokens_per_run,omitempty"`
	InputPerMillion    float64 `json:"input_per_million_usd,omitempty"`
	OutputPerMillion   float64 `json:"output_per_million_usd,omitempty"`
	Runs               int     `json:"measured_runs,omitempty"`
}

func usd(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return "0"
	}
	return strconv.FormatFloat(v, 'f', 6, 64)
}

// measuredRunsFloor is the fewest judge calls of the last week a measured
// cost per run is taken from.
const measuredRunsFloor = 5

// estimateCost prices one run and the weekly volume. targetTokens is the
// mean size, in tokens, of what one run reads of its target.
func (s *module) estimateCost(ctx context.Context, c *config.Config, def store.EvalEvaluator, weeklyRuns float64, targetTokens float64) costEstimate {
	if len(def.Rule) > 0 && string(def.Rule) != "null" {
		return costEstimate{Basis: "none", PerRunUSD: "0", WeeklyUSD: "0"}
	}
	if def.ID != "" {
		if costs, err := s.Store().EvaluatorVersionLedger(ctx, def.TeamID, def.ID, time.Now().Add(-evaluatorCostWindow), true); err == nil {
			requests, total := 0, new(big.Rat)
			var in, out int64
			valued := true
			for _, v := range costs {
				requests += v.Requests
				valued = valued && v.State == "known"
				if n, ok := new(big.Rat).SetString(v.KnownUSD); ok {
					total.Add(total, n)
				}
				if v.InputTokens != nil {
					in += *v.InputTokens
				}
				if v.OutputTokens != nil {
					out += *v.OutputTokens
				}
			}
			if requests >= measuredRunsFloor && valued {
				per, _ := new(big.Rat).Quo(total, big.NewRat(int64(requests), 1)).Float64()
				return costEstimate{Basis: "measured", PerRunUSD: usd(per), WeeklyUSD: usd(per * weeklyRuns), InputTokensPerRun: in / int64(requests), OutputTokensPerRun: out / int64(requests), Runs: requests}
			}
		}
	}
	messages, _ := decodeJudgeMessages(def.Messages)
	// About four bytes of prompt per token, plus what the run reads of its
	// target; the judge answers a short explanation and a score.
	in := int64(len(judgeText(def.Prompt, messages))/4) + int64(targetTokens) + 60
	out := int64(150)
	if def.MaxTokens != nil && int64(*def.MaxTokens) < out {
		out = int64(*def.MaxTokens)
	}
	est := costEstimate{Basis: "unknown", InputTokensPerRun: in, OutputTokensPerRun: out}
	rateInput, rateOutput, known := s.AliasTokenRate(ctx, c, def.JudgeModel, in)
	if !known {
		return est
	}
	per := float64(in)*rateInput/1e6 + float64(out)*rateOutput/1e6
	est.Basis, est.PerRunUSD, est.WeeklyUSD, est.InputPerMillion, est.OutputPerMillion = "estimated", usd(per), usd(per*weeklyRuns), rateInput, rateOutput
	return est
}

// costFilterReadable refuses to count or list by a cost field for a reader
// who may not see costs: the count would answer what the column hides.
func costFilterReadable(def store.EvalEvaluator, costShown bool) error {
	if costShown {
		return nil
	}
	filter, _ := parseEvaluatorFilter(def.Scope, def.Filter)
	if filter == nil {
		return nil
	}
	for _, name := range filter.FieldsUsed() {
		if f, _, ok := querylang.FieldOf(evaluatorFilterScope(def.Scope), name); ok && f.Needs == "cost" {
			return invalid("filter: reading the traffic of a filter on " + name + " needs analytics:read")
		}
	}
	return nil
}

// evaluatorPreview answers what a definition matches and would cost. Only
// the scope, the filter, the sampling and runs_on must be valid: the
// editor asks while the rest is still being written.
func (s *module) evaluatorPreview(ctx context.Context, r *http.Request, session consolesession.Session, def store.EvalEvaluator) (map[string]any, error) {
	c := s.Config(r)
	if def.Scope == "" {
		def.Scope = store.EvaluatorScopeSpan
	}
	if def.SampleRate == 0 {
		def.SampleRate = 1
	}
	if def.RunsOn == "" {
		def.RunsOn = "live"
	}
	switch {
	case def.Scope != store.EvaluatorScopeSpan && def.Scope != store.EvaluatorScopeTrace && def.Scope != store.EvaluatorScopeSession:
		return nil, invalid("scope must be span, trace or session")
	case !(def.SampleRate > 0 && def.SampleRate <= 1):
		return nil, invalid("sample_rate must be greater than 0 and at most 1")
	case def.RunsOn != "live" && def.RunsOn != "experiments" && def.RunsOn != "both":
		return nil, invalid("runs_on must be live, experiments or both")
	}
	def.Filter = strings.TrimSpace(def.Filter)
	expr, err := liveTrafficExpr(def)
	if err != nil {
		return nil, invalid("filter: " + err.Error())
	}
	if expr, err = s.resolveEvaluatorTopics(ctx, def.TeamID, expr); err != nil {
		var qe *querylang.Error
		if errors.As(err, &qe) {
			return nil, invalid("filter: " + err.Error())
		}
		return nil, err
	}
	costShown := s.EvalCostVisibleTo(r, session)
	if err := costFilterReadable(def, costShown); err != nil {
		return nil, err
	}
	now := time.Now()
	to := now.Add(time.Minute)
	scope := evaluatorFilterScope(def.Scope)
	count := func(from time.Time, extra ...*querylang.Expr) (store.TraceStats, error) {
		return s.ExplorerStats(ctx, store.TraceQuery{Scope: scope, Teams: []string{def.TeamID}, From: from, To: to, Expr: querylang.And(append([]*querylang.Expr{expr}, extra...)...)})
	}
	day, err := count(now.Add(-24 * time.Hour))
	if err != nil {
		return nil, err
	}
	week, err := count(now.Add(-7 * 24 * time.Hour))
	if err != nil {
		return nil, err
	}
	targets, truncated, err := s.matchingTargets(ctx, def, now.Add(-7*24*time.Hour), to, 10)
	if err != nil {
		return nil, err
	}
	if !s.EffectivePermissions(session)["logs:read"] {
		// The rows of the traffic are the request log's to show: a reader
		// without it gets the counts alone.
		targets = []matchedTarget{}
	}
	matches := map[string]int64{"24h": day.Rows, "7d": week.Rows}
	unit := def.Scope + "s"
	weekly := float64(week.Rows)
	tokens := 0.0
	if week.Rows > 0 {
		tokens = float64(week.InputTokens+week.OutputTokens) / float64(week.Rows)
	}
	body := map[string]any{"scope": def.Scope, "filter": def.Filter, "unit": unit, "matches": matches, "targets": targets, "query_scope": scope, "matching_query": expr.String()}
	if def.Scope == store.EvaluatorScopeSession {
		// A session is judged once: the distinct sessions of the matching
		// traces, counted over the newest thousand.
		all, more, err := s.matchingTargets(ctx, def, now.Add(-7*24*time.Hour), to, 1000)
		if err != nil {
			return nil, err
		}
		recent := int64(0)
		for _, t := range all {
			if t.StartedAt.After(now.Add(-24 * time.Hour)) {
				recent++
			}
		}
		matches["24h"], matches["7d"] = recent, int64(len(all))
		body["matching_traces"] = map[string]int64{"24h": day.Rows, "7d": week.Rows}
		if len(all) > 0 {
			// A session run reads every trace of the session.
			tokens *= float64(week.Rows) / float64(len(all))
		}
		weekly, truncated = float64(len(all)), truncated || more
	}
	if truncated {
		body["truncated"] = true
	}
	sampled := math.Round(weekly * def.SampleRate)
	body["sampled_weekly"] = int64(sampled)
	if def.Scope == store.EvaluatorScopeSpan {
		// How many of the matching spans have content a judge can read:
		// the others produce skipped results.
		captured, err := count(now.Add(-7*24*time.Hour), querylang.TermExpr(querylang.Term{Field: "capture", Op: querylang.TermEq, Value: evaltypes.CaptureStateEvaluation}))
		if err != nil {
			return nil, err
		}
		body["captured_7d"] = captured.Rows
	}
	if costShown {
		body["cost"] = s.estimateCost(ctx, c, def, sampled, tokens)
	}
	warnings := []string{}
	rule := len(def.Rule) > 0 && string(def.Rule) != "null"
	if !rule && def.Filter == "" {
		warnings = append(warnings, "Without a filter the evaluator would judge every "+def.Scope+": set one before publishing.")
	}
	if def.MaxTokens != nil && *def.MaxTokens < 64 {
		warnings = append(warnings, "max_tokens below 64 can cut the judge's answer before the score: such a run ends as an error (output_unparseable).")
	}
	if captured, ok := body["captured_7d"].(int64); ok && week.Rows > 0 && captured < week.Rows {
		warnings = append(warnings, strconv.FormatInt(week.Rows-captured, 10)+" of the "+strconv.FormatInt(week.Rows, 10)+" matching spans of the last 7 days have no content captured for evaluation: they produce skipped results (content_not_captured). Add capture:evaluation to the filter to leave them out.")
	}
	body["warnings"] = warnings
	return body, nil
}

func (s *module) previewEvaluator(w http.ResponseWriter, r *http.Request) {
	session, _, ev, ok := s.scopedEvaluator(w, r, false)
	if !ok {
		return
	}
	def := ev
	if v := r.URL.Query().Get("version"); v != "" {
		n, ok := s.pathVersion(w, v)
		if !ok {
			return
		}
		version, err := s.Store().EvaluatorVersionOf(r.Context(), ev.ID, n)
		if err == nil {
			def, err = version.Evaluator()
		}
		if err != nil {
			s.EvalProblem(w, r, err)
			return
		}
	}
	body, err := s.evaluatorPreview(r.Context(), r, session, def)
	if err != nil {
		s.previewProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, body)
}

func (s *module) previewProblem(w http.ResponseWriter, r *http.Request, err error) {
	var bad eehooks.EvalInvalidInput
	switch {
	case errors.As(err, &bad):
		s.Problem(w, 400, "invalid_evaluator", bad.Msg)
	case corekit.IsTraceQueryError(err):
		s.Problem(w, 400, "invalid_query", err.Error())
	default:
		s.ExplorerFailure(w, r, err)
	}
}

// previewEvaluatorDraft previews a definition that is not saved yet.
func (s *module) previewEvaluatorDraft(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.evaluatorsReady(w, r, false)
	if !ok {
		return
	}
	var in struct {
		Evaluator store.EvalEvaluator `json:"evaluator"`
	}
	if !s.DecodeIdentity(w, r, &in) || !s.ScopeWritable(scope, w, in.Evaluator.TeamID) {
		return
	}
	if !s.sessionEvaluators(r, in.Evaluator.TeamID) {
		s.Problem(w, 404, "feature_disabled", "The team's plan does not include evaluators")
		return
	}
	if !s.codeEvaluatorAllowed(w, r, in.Evaluator) {
		return
	}
	body, err := s.evaluatorPreview(r.Context(), r, session, in.Evaluator)
	if err != nil {
		s.previewProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, body)
}

// --- the test pane ---

// testRow is one target of a test with what the judge said of it.
type testRow struct {
	Target matchedTarget `json:"target"`
	// Status is ok, error or skipped, as a live run's result would be.
	Status       string   `json:"status"`
	StatusReason string   `json:"status_reason,omitempty"`
	Message      string   `json:"message,omitempty"`
	Value        *float64 `json:"value,omitempty"`
	StringValue  string   `json:"string_value,omitempty"`
	Assessment   string   `json:"assessment,omitempty"`
	// The judge's explanation, its raw answer, the previews and the
	// resolved variables are content: shown only to a reader of the
	// team's captured content (content_shown).
	Explanation    string            `json:"explanation,omitempty"`
	Raw            string            `json:"raw,omitempty"`
	InputPreview   string            `json:"input_preview,omitempty"`
	OutputPreview  string            `json:"output_preview,omitempty"`
	Variables      map[string]string `json:"variables,omitempty"`
	LongVariables  []string          `json:"long_variables,omitempty"`
	ContentShown   bool              `json:"content_shown"`
	CostUSD        *string           `json:"cost_usd,omitempty"`
	CostState      string            `json:"cost_state,omitempty"`
	LatencyMS      int64             `json:"latency_ms,omitempty"`
	JudgeRequestID string            `json:"judge_request_id,omitempty"`
	JudgeTraceID   string            `json:"judge_trace_id,omitempty"`
	// A code evaluator's run: what evaluate(data) read, what it
	// printed and its metadata, shown to a content reader only; never
	// stored.
	Data      json.RawMessage `json:"data,omitempty"`
	Logs      []string        `json:"logs,omitempty"`
	Metadata  json.RawMessage `json:"metadata,omitempty"`
	ValueJSON json.RawMessage `json:"value_json,omitempty"`
}

const (
	testTimeout     = 3 * time.Minute
	testParallel    = 4
	testPreviewSize = 400
)

func clipText(v string, n int) string {
	if utf8.RuneCountInString(v) <= n {
		return v
	}
	return string([]rune(v)[:n]) + "…"
}

// testTarget runs a definition on one target as a test: the judge reads
// the target as a live run would, under a playground principal, and
// nothing is written as a result. dryRun resolves the variables and stops.
func (s *module) testTarget(ctx context.Context, r *http.Request, c *config.Config, def store.EvalEvaluator, out evaltypes.EvaluatorOutput, m matchedTarget, overrides map[string]string, dryRun bool, access consolesession.ContentAccess, actor string, n int) testRow {
	row := testRow{Target: m, ContentShown: access.Sent}
	fail := func(status, reason, msg string) testRow {
		row.Status, row.StatusReason, row.Message = status, reason, sanitizeResultError(msg)
		return row
	}
	content := needsContent(def)
	target, err := s.loadTarget(ctx, def.TeamID, def.Scope, m.TraceID, m.SpanID, m.SessionID, content)
	switch {
	case errors.Is(err, errTargetGone):
		return fail("skipped", "target_gone", "the target is no longer in the span store")
	case err != nil:
		s.Log().WarnContext(ctx, "evaluator_test_target_unavailable", "request_id", s.RequestID(r), "error", err)
		return fail("error", "target_unavailable", "the target could not be read")
	}
	if target.Span != nil {
		row.Target.Name, row.Target.Model, row.Target.RequestID, row.Target.StartedAt = target.Span.Name, target.Span.Model, target.RequestID, target.Span.StartedAt.UTC()
	}
	messages, _ := decodeJudgeMessages(def.Messages)
	text := judgeText(def.Prompt, messages)
	if err := s.loadTraceFacts(ctx, target, text); err != nil && !errors.Is(err, errTargetGone) {
		s.Log().WarnContext(ctx, "evaluator_test_trace_unavailable", "request_id", s.RequestID(r), "error", err)
		return fail("error", "target_unavailable", "the target's trace could not be read")
	}
	paths, long := target.resolvePaths(text, c.Evaluation.VariableBytes())
	src := judgeSources{Input: target.Input, Output: target.Output, Tools: target.Tools, Paths: paths, Overrides: overrides, Target: target}
	if def.IncludeReasoning {
		src.Reasoning = target.Reasoning
	} else if evaltypes.MayHoldReasoning(src.Input) {
		src.Input = s.ProjectMessages(src.Input, consolesession.ContentAccess{Sent: true, Media: true})
	}
	if access.Sent {
		// A person is shown content: each record is audited first, as a
		// reveal is, for the views this reader holds; the received view is
		// never part of an evaluation surface.
		shown := access
		shown.Received = false
		for i := range target.Captures {
			if err := s.AuditEvaluationRead(ctx, actor, s.RequestID(r), target.Captures[i], shown.Names()); err != nil {
				return fail("error", "read_not_audited", "the read could not be recorded in the audit log")
			}
		}
		row.InputPreview, row.OutputPreview = clipText(turnUserText(target.Input), testPreviewSize), clipText(target.Output, testPreviewSize)
		vars, _ := decodeJudgeVariables(def.Variables)
		// The variables as this reader may see them: reasoning and media
		// parts of the input are withheld from a reader without theirs.
		display := src
		display.Input = s.ProjectMessages(target.Input, shown)
		pairs := judgeReplacements(text, vars, display)
		row.Variables = map[string]string{}
		for i := 0; i+1 < len(pairs); i += 2 {
			name := strings.TrimSpace(strings.Trim(pairs[i], "{}"))
			row.Variables[name] = clipText(pairs[i+1], 4000)
		}
		row.LongVariables = long
	}
	if isJSEvaluator(def) && access.Sent {
		if data, err := json.Marshal(codeData(src)); err == nil && len(data) <= 64<<10 {
			row.Data = data
		}
	}
	if content && target.ContentReason != "" {
		return fail(statusOfReason(target.ContentReason), target.ContentReason, target.ContentCause)
	}
	if len(long) > 0 {
		return fail("skipped", "content_truncated", "variable {{"+long[0]+"}} is longer than evaluation.max_variable_bytes")
	}
	if missing := target.promptMissing(text); missing != "" {
		return fail("skipped", "prompt_variables_unavailable", missing)
	}
	if dryRun {
		row.Status = "ok"
		return row
	}
	// timeout-policy:outbound a test run waits for the judge model's answer; its database steps take their own bounds
	jctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	principal := "evaltest:" + corekit.RandomHex(6)
	jctx, judged := s.startJudgeRun(jctx, def.TeamID, principal)
	if def.Multimodal && target.Capture != nil {
		src.Input = s.InlineCaptureMedia(jctx, *target.Capture, src.Input)
	}
	verdict, err := s.judge(jctx, def, out, src, principal, s.RequestID(r)+".evaltest."+strconv.Itoa(n))
	s.finishJudgeRun(ctx, judged)
	var sc store.EvalScore
	sc.TeamID, sc.Name, sc.DataType, sc.Scope, sc.TraceID, sc.SpanID, sc.RequestID, sc.SessionID = def.TeamID, def.Name, out.DataType, def.Scope, target.TraceID, target.SpanID, target.RequestID, target.SessionID
	if def.Scope == store.EvaluatorScopeSession {
		sc.RequestID = ""
	}
	if err != nil {
		status, reason := judgeFailureReason(err)
		if reason == "judge_refused" {
			reason = refusalReason(err)
		}
		applyFailure(&sc, def, out, status, reason, err.Error())
		row.Status, row.StatusReason, row.Message = status, reason, sanitizeResultError(err.Error())
		var co *codeOutcome
		if errors.As(err, &co) {
			row.LatencyMS = co.duration.Milliseconds()
			if access.Sent {
				row.Logs = co.logs
				if co.detail != "" {
					row.Message += ": " + clipText(co.detail, 500)
				}
			}
		}
	} else {
		applyVerdict(&sc, def, out, verdict)
		sc.Value, sc.StringVal = verdict.Value, verdict.StringValue
		row.Status, row.Value, row.StringValue, row.Assessment, row.LatencyMS, row.JudgeRequestID = "ok", verdict.Value, verdict.StringValue, sc.Assessment, verdict.LatencyMS, verdict.RequestID
		row.ValueJSON = verdict.ValueJSON
		if access.Sent {
			row.Explanation, row.Raw = verdict.Explanation, clipText(verdict.Raw, 8000)
			row.Logs, row.Metadata = verdict.Logs, verdict.Metadata
		}
	}
	if judged != nil {
		judged.stamp(&sc)
		row.JudgeTraceID, row.CostState, row.CostUSD = sc.JudgeTraceID, sc.JudgeCostState, sc.JudgeCostUSD
		if row.JudgeRequestID == "" {
			row.JudgeRequestID = sc.JudgeRequestID
		}
		// The test's judge span: playground traffic that names the
		// evaluator and links to what it read; it names no result.
		sc.ID = ""
		s.recordJudgeSpan(ctx, judged, def, sc, "playground")
	}
	return row
}

func (s *module) testEvaluatorOnTraffic(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.evaluatorsReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Mode      string               `json:"mode"`
		N         int                  `json:"n"`
		Evaluator *store.EvalEvaluator `json:"evaluator"`
		Target    *struct {
			TraceID   string `json:"trace_id"`
			SpanID    string `json:"span_id"`
			SessionID string `json:"session_id"`
		} `json:"target"`
		Variables map[string]string `json:"variables"`
		DryRun    bool              `json:"dry_run"`
	}
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	c := s.Config(r)
	var def store.EvalEvaluator
	if id := r.PathValue("id"); id == "draft" {
		// A definition that is not saved yet.
		if in.Evaluator == nil {
			s.Problem(w, 400, "invalid_request", "Send the evaluator to test")
			return
		}
		def = *in.Evaluator
		def.ID = ""
		if !s.ScopeWritableTeam(scope, w, def.TeamID) {
			return
		}
	} else {
		ev, err := s.Store().GetEvaluator(r.Context(), id, scope.All, scope.Teams)
		if err != nil {
			s.EvalProblem(w, r, err)
			return
		}
		def = ev
		if in.Evaluator != nil {
			// The editor's unsaved changes, tested as the same evaluator.
			def = *in.Evaluator
			def.ID, def.TeamID, def.Version = ev.ID, ev.TeamID, ev.Version
		}
	}
	if !s.sessionEvaluators(r, def.TeamID) {
		s.Problem(w, 404, "feature_disabled", "The team's plan does not include evaluators")
		return
	}
	if !s.codeEvaluatorAllowed(w, r, def) {
		return
	}
	out, err := s.checkEvaluatorDefinition(c, &def)
	if err != nil {
		s.Problem(w, 400, "invalid_evaluator", err.Error())
		return
	}
	if def.ID == "" {
		def.ID = "draft"
	}
	if len(in.Variables) > 40 {
		s.Problem(w, 400, "invalid_request", "At most 40 variables are overridden")
		return
	}
	for name, value := range in.Variables {
		if len(name) > 256 || len(value) > c.Evaluation.VariableBytes() {
			s.Problem(w, 400, "invalid_request", "A variable's value is at most evaluation.max_variable_bytes")
			return
		}
	}
	grant, err := s.ContentGrant(r.Context(), session)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	access := s.ContentAccessFor(c, session, grant, def.TeamID)
	// What the judge is given comes back to the tester in its verdict: a
	// judge that reads reasoning or images is tested by a reader of them.
	if access.Sent && (def.IncludeReasoning && !access.Reasoning || def.Multimodal && !access.Media) {
		s.Problem(w, 403, "content_read_forbidden", "Testing an evaluator that reads the model's reasoning or the images of the input needs content_reasoning:read or content_media:read of the team")
		return
	}
	// timeout-policy:outbound the test pane waits for the judge model on each target; its database steps take their own bounds
	ctx, cancel := context.WithTimeout(context.WithValue(r.Context(), quotaRefusesKey{}, true), testTimeout)
	defer cancel()
	var targets []matchedTarget
	switch in.Mode {
	case "auto":
		limit := c.Evaluation.TestTargets()
		if in.N == 0 {
			in.N = limit
		}
		if in.N < 1 || in.N > limit || in.Target != nil || len(in.Variables) > 0 || in.DryRun {
			s.Problem(w, 400, "invalid_request", "An automatic test takes n from 1 to "+strconv.Itoa(limit)+" (evaluation.test_max_targets) and no target or variables")
			return
		}
		if err := costFilterReadable(def, s.EvalCostVisibleTo(r, session)); err != nil {
			s.previewProblem(w, r, err)
			return
		}
		now := time.Now()
		if targets, _, err = s.matchingTargets(ctx, def, now.Add(-7*24*time.Hour), now.Add(time.Minute), in.N); err != nil {
			s.previewProblem(w, r, err)
			return
		}
	case "manual":
		if in.Target == nil {
			s.Problem(w, 400, "invalid_request", "A manual test names its target")
			return
		}
		t := matchedTarget{Scope: def.Scope, TraceID: in.Target.TraceID, SpanID: in.Target.SpanID, SessionID: in.Target.SessionID}
		valid := false
		switch def.Scope {
		case store.EvaluatorScopeSpan:
			valid = corekit.HexID(t.TraceID, 32) && corekit.HexID(t.SpanID, 16)
			t.SessionID = ""
		case store.EvaluatorScopeTrace:
			valid = corekit.HexID(t.TraceID, 32)
			t.SpanID, t.SessionID = "", ""
		case store.EvaluatorScopeSession:
			valid = t.SessionID != "" && len(t.SessionID) <= 256
			t.TraceID, t.SpanID = "", ""
		}
		if !valid {
			s.Problem(w, 400, "invalid_request", "target: a span evaluator takes trace_id and span_id, a trace evaluator trace_id, a session evaluator session_id")
			return
		}
		targets = []matchedTarget{t}
	default:
		s.Problem(w, 400, "invalid_request", "mode is auto or manual")
		return
	}
	rows := make([]testRow, len(targets))
	var wg sync.WaitGroup
	sem := make(chan struct{}, testParallel)
	actor := corekit.ConsoleActor(session)
	for i := range targets {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer corekit.RecoverWorker(s.Log(), "testEvaluatorOnTraffic")
			defer wg.Done()
			defer func() { <-sem }()
			rows[i] = s.testTarget(ctx, r, c, def, out, targets[i], in.Variables, in.DryRun, access, actor, i)
		}(i)
	}
	wg.Wait()
	if in.Mode == "auto" && !s.EffectivePermissions(session)["logs:read"] {
		// Which requests matched is the request log's to show: a tester
		// without it gets the verdicts alone.
		for i := range rows {
			rows[i].Target = matchedTarget{Scope: def.Scope}
			rows[i].JudgeTraceID, rows[i].JudgeRequestID = "", ""
		}
	}
	counts := map[string]int{"pass": 0, "fail": 0, "none": 0, "error": 0, "skipped": 0}
	categories := map[string]int{}
	total, known, unknown := new(big.Rat), 0, 0
	for _, row := range rows {
		switch row.Status {
		case "ok":
			if in.DryRun {
				continue
			}
			counts[row.Assessment]++
			if row.StringValue != "" {
				categories[row.StringValue]++
			}
		case "error", "skipped":
			counts[row.Status]++
		}
		if row.CostUSD != nil {
			if n, ok := new(big.Rat).SetString(*row.CostUSD); ok {
				total.Add(total, n)
				known++
			}
		} else if row.JudgeRequestID != "" {
			unknown++
		}
	}
	body := map[string]any{"mode": in.Mode, "dry_run": in.DryRun, "rows": rows, "counts": counts, "categories": categories, "origin": "playground", "content_shown": access.Sent}
	if assessed := counts["pass"] + counts["fail"]; assessed > 0 {
		body["pass_rate"] = float64(counts["pass"]) / float64(assessed)
	}
	if s.EvalCostVisibleTo(r, session) && known+unknown > 0 {
		state := "known"
		if unknown > 0 {
			state = "partial"
			if known == 0 {
				state = "unknown"
			}
		}
		body["cost"] = map[string]any{"state": state, "known_usd": total.FloatString(8), "requests": known + unknown}
	} else {
		for i := range rows {
			rows[i].CostUSD, rows[i].CostState = nil, ""
		}
	}
	corekit.WriteManagedJSON(w, 200, body)
}

// --- backfill ---

// backfillMaxTargets bounds the targets one backfill call queues.
const backfillMaxTargets = 1000

// backfillEvaluator runs the published version of an active evaluator over
// the past: the targets its filter selects in [since, until), newest
// first, up to limit. Sampling is not applied (a backfill is an explicit
// request for every match); a target the version already judged is
// skipped. dry_run answers the count and the cost and queues nothing.
func (s *module) backfillEvaluator(w http.ResponseWriter, r *http.Request) {
	session, _, ev, ok := s.scopedEvaluator(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Since  time.Time `json:"since"`
		Until  time.Time `json:"until"`
		Limit  int       `json:"limit"`
		DryRun bool      `json:"dry_run"`
	}
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	now := time.Now()
	if in.Until.IsZero() {
		in.Until = now
	}
	if in.Limit == 0 {
		in.Limit = 500
	}
	if in.Since.IsZero() || !in.Since.Before(in.Until) || in.Until.Sub(in.Since) > 31*24*time.Hour || in.Limit < 1 || in.Limit > backfillMaxTargets {
		s.Problem(w, 400, "invalid_request", "since must be before until, at most 31 days apart, and limit 1-"+strconv.Itoa(backfillMaxTargets))
		return
	}
	if ev.Status != store.EvaluatorActive || ev.PublishedVersion == nil {
		s.Problem(w, 409, "not_active", "Publish and activate the evaluator before a backfill")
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
	c := s.Config(r)
	if _, err := s.checkEvaluatorDefinition(c, &def); err != nil {
		s.Problem(w, 400, "invalid_evaluator", err.Error())
		return
	}
	if err := costFilterReadable(def, s.EvalCostVisibleTo(r, session)); err != nil {
		s.previewProblem(w, r, err)
		return
	}
	ctx, cancel := s.AdminStoreContext(r.Context(), 30*time.Second)
	defer cancel()
	targets, _, err := s.matchingTargets(ctx, def, in.Since, in.Until, in.Limit)
	if err != nil {
		s.previewProblem(w, r, err)
		return
	}
	body := map[string]any{"matched": len(targets), "limit": in.Limit, "version": def.Version, "dry_run": in.DryRun}
	if s.EvalCostVisibleTo(r, session) {
		body["cost"] = s.estimateCost(ctx, c, def, float64(len(targets)), 0)
	}
	if in.DryRun {
		body["queued"] = 0
		corekit.WriteManagedJSON(w, 200, body)
		return
	}
	organization, err := s.RecordedOrganization(r.Context(), ev.TeamID)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	jobs := make([]store.EvaluatorJob, 0, len(targets))
	for _, t := range targets {
		job := store.EvaluatorJob{EvaluatorID: ev.ID, EvaluatorVersion: def.Version, TeamID: ev.TeamID, OrganizationID: organization, Scope: def.Scope, Kind: store.EvaluatorJobBackfill, DueAt: now, TraceID: t.TraceID, SpanID: t.SpanID, SessionID: t.SessionID, RequestID: t.RequestID}
		switch def.Scope {
		case store.EvaluatorScopeSpan:
			job.Target = store.SpanTarget(t.TraceID, t.SpanID)
		case store.EvaluatorScopeTrace:
			job.Target, job.SpanID, job.RequestID = t.TraceID, "", ""
		default:
			job.Target = t.SessionID
		}
		jobs = append(jobs, job)
	}
	queued, err := s.Store().QueueEvaluatorJobs(r.Context(), jobs)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	if err := s.Store().AuditEvaluatorAction(r.Context(), ev, "backfill", corekit.ConsoleActor(session), s.RequestID(r), strconv.FormatInt(queued, 10)+" targets"); err != nil {
		s.Log().WarnContext(r.Context(), "evaluator_backfill_not_audited", "evaluator", ev.ID, "request_id", s.RequestID(r), "error", err)
	}
	body["queued"] = queued
	corekit.WriteManagedJSON(w, 202, body)
}
