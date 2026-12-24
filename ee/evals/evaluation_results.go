package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Evaluation results (flag evaluation_results, tenant): every
// score becomes an evaluation result attached to the span, trace or
// session it judged, with a normalized assessment, a typed value, a run
// status and the evaluator version, stamped with the judged traffic's
// identity. With the flag off every writer stores exactly what it stored
// before (old source names, no new columns); with it on, writers stamp the
// new columns and older rows are migrated by a background backfill.

// teamsWithResults keeps the teams whose plan includes evaluation results
// (every team without feature_plan_entitlements); nil when the flag is
// off. A team without the right keeps the scores of before, untouched.
func (s *module) teamsWithResults(ctx context.Context, teams []string) ([]string, error) {
	c := s.Running()
	if !evaltypes.ResultsOn(c) {
		return nil, nil
	}
	if !s.LicenseAvailable(c, evaltypes.EvaluationResultsFlag) {
		return []string{}, nil
	}
	if !c.Features["feature_plan_entitlements"] || len(teams) == 0 {
		return teams, nil
	}
	reader, ok := s.IdentityRepository().(corekit.ScopedFeatureReader)
	if !ok {
		return nil, errors.New("feature entitlement storage unavailable")
	}
	rights, err := reader.TeamFeatureAccess(ctx, c.EntitlementPolicy(), teams)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, team := range teams {
		if corekit.ContainsString(rights[team], evaltypes.EvaluationResultsFlag) {
			out = append(out, team)
		}
	}
	return out, nil
}

// teamResultsOn reports whether a team's writes are evaluation results. A
// failed plan lookup is an error: writers fail closed (retry or 503)
// rather than guess, so a result is never rewritten the old way.
func (s *module) teamResultsOn(ctx context.Context, team string) (bool, error) {
	teams, err := s.teamsWithResults(ctx, []string{team})
	if err != nil {
		s.Log().WarnContext(ctx, "evaluation_plan_lookup_failed", "team", team, "error", err)
		return false, err
	}
	return len(teams) == 1, nil
}

func validatePass(out evaltypes.EvaluatorOutput) error {
	p := out.Pass
	if p == nil {
		return nil
	}
	switch out.DataType {
	case "numeric", "boolean":
		if p.Value == nil || math.IsNaN(*p.Value) || math.IsInf(*p.Value, 0) || len(p.Labels) > 0 {
			return errors.New("pass takes op and a finite value for numeric and boolean outputs")
		}
		switch p.Op {
		case "gte", "gt", "lte", "lt", "eq":
		default:
			return errors.New("pass.op must be gte, gt, lte, lt or eq")
		}
		if out.DataType == "boolean" && (p.Op != "eq" || *p.Value != 0 && *p.Value != 1) {
			return errors.New("a boolean pass is op eq with value 0 or 1")
		}
	case "categorical":
		if p.Op != "" || p.Value != nil || len(p.Labels) == 0 {
			return errors.New("a categorical pass names the passing labels")
		}
		for _, l := range p.Labels {
			if !corekit.ContainsString(out.Categories, l) {
				return fmt.Errorf("pass label %q is not one of the categories", l)
			}
		}
	default:
		return errors.New("pass applies to numeric, boolean and categorical outputs")
	}
	return nil
}

// metricTypeOf maps a stored data type to the result's metric type.
func metricTypeOf(dataType string) string {
	switch dataType {
	case "numeric":
		return "score"
	case "boolean", "categorical", "json":
		return dataType
	case "text", "correction":
		return "text"
	}
	return ""
}

// dataTypeOf maps a metric type of the API to a stored data type.
func dataTypeOf(metricType string) string {
	switch metricType {
	case "score":
		return "numeric"
	case "boolean", "categorical", "json", "text":
		return metricType
	}
	return ""
}

// resultSourceOf maps the old source names to the result's: eval is llm (a
// judge) or code (an evaluator with a rule), annotation is human.
func resultSourceOf(old string, code bool) string {
	switch old {
	case "eval":
		if code {
			return "code"
		}
		return "llm"
	case "annotation":
		return "human"
	}
	return old
}

// sourceFilter widens a source filter to the old and new names of it, so
// a reader filtering by either sees rows written before and after.
func sourceFilter(source string) []string {
	switch source {
	case "":
		return nil
	case "eval":
		return []string{"eval", "llm", "code"}
	case "llm", "code":
		return []string{source, "eval"}
	case "annotation", "human":
		return []string{"annotation", "human"}
	}
	return []string{source}
}

// stampResult fills a result's new columns from its target: scope, the
// request, trace, span and session it judged, origin, metric type, and
// the identity of the judged traffic from the request log. Lookups that
// find nothing leave the field empty (a request older than the span store
// has no span); a storage failure is returned.
func (s *module) stampResult(ctx context.Context, sc *store.EvalScore) error {
	if sc.MetricType == "" {
		sc.MetricType = metricTypeOf(sc.DataType)
	}
	if sc.Assessment == "" {
		sc.Assessment = "none"
	}
	if sc.Status == "" {
		sc.Status = "ok"
	}
	sc.Origin = "app"
	switch sc.TargetType {
	case "request":
		sc.Scope, sc.RequestID = "span", sc.TargetID
	case "session":
		sc.Scope, sc.SessionID = "session", sc.TargetID
	case "run_item":
		sc.Scope, sc.Origin = "run_item", "experiment"
		if run, item, ok := strings.Cut(sc.TargetID, "/"); ok {
			sc.RequestID = "eval." + run + "." + item
		}
	case "run":
		sc.Scope, sc.Origin = "run", "experiment"
	case "trace":
		sc.Scope, sc.TraceID = "trace", sc.TargetID
	case "span":
		sc.Scope = "span"
	}
	if sc.Scope == "trace" && sc.RequestID == "" && sc.TraceID != "" {
		first, err := s.Store().TraceRequestOf(ctx, sc.TeamID, sc.TraceID)
		if err != nil && !errors.Is(err, store.ErrIdentityNotFound) {
			return err
		}
		sc.RequestID = first
	}
	if sc.RequestID != "" {
		facts, err := s.Store().RequestFactsOf(ctx, sc.TeamID, sc.RequestID)
		switch {
		case err == nil:
			if sc.TraceID == "" {
				sc.TraceID = facts.TraceID
			}
			if sc.SessionID == "" {
				sc.SessionID = facts.SessionID
			}
			sc.KeyID, sc.Principal, sc.OrganizationID, sc.EndUser, sc.Model, sc.Customer = facts.KeyID, facts.Principal, facts.OrganizationID, facts.EndUser, facts.Model, facts.Customer
		case errors.Is(err, store.ErrIdentityNotFound):
			if sc.Scope == "run_item" {
				sc.RequestID = ""
			}
		default:
			return err
		}
	}
	if sc.SpanID == "" && sc.RequestID != "" && sc.Scope == "span" && s.Running().Features["span_store"] {
		// The request's own span, when the span store holds it.
		if trace, span, _, err := s.TraceOfRequest(ctx, sc.RequestID, []string{sc.TeamID}); err == nil && (sc.TraceID == "" || trace == sc.TraceID) {
			sc.TraceID, sc.SpanID = trace, span
		}
	}
	if sc.Scope == "run" || sc.Scope == "run_item" {
		// A result of an experiment belongs with its run: the run names
		// the organization it was created in, and a result written after
		// the team moved (a run still executing, a late score) would
		// otherwise be recorded in an organization that cannot open the run.
		runID, _, _ := strings.Cut(sc.TargetID, "/")
		if sc.RunID != "" {
			runID = sc.RunID
		}
		org, found, err := s.Store().RunOrganization(ctx, sc.TeamID, runID)
		if err != nil {
			return err
		}
		if found {
			sc.OrganizationID = org
			return nil
		}
	}
	if sc.OrganizationID == "" {
		// Use the team tenant when no request or run supplied one.
		org, err := s.RecordedOrganization(ctx, sc.TeamID)
		if err != nil {
			return err
		}
		sc.OrganizationID = org
	}
	return nil
}

// reasoningRetention keeps encrypted judge reasoning of results that have
// no capture retention of their own (experiments, API results).
const reasoningRetention = 90 * 24 * time.Hour

// sealReasoning encrypts a result's reasoning (judge explanations and API
// reasoning are content, so they are encrypted) into gateway_eval_reasoning and keeps
// only its reference on the result. An empty text stores nothing.
func (s *module) sealReasoning(ctx context.Context, sc *store.EvalScore, text string, expires *time.Time) error {
	if text == "" {
		return nil
	}
	ref := sc.ID
	ct, err := s.EncryptProviderSecret(s.Base(), store.ReasoningAAD(sc.TeamID, ref), text)
	if err != nil {
		return fmt.Errorf("reasoning encryption unavailable: %w", err)
	}
	if expires == nil {
		at := time.Now().Add(reasoningRetention)
		expires = &at
	}
	if err := s.Store().PutReasoning(ctx, ref, sc.TeamID, sc.RequestID, ct, expires); err != nil {
		return err
	}
	sc.ReasoningRef = ref
	return nil
}

// openReasoning decrypts the reasoning of results the reader may read:
// only with a content reader grant that covers each result's team.
func (s *module) openReasoning(ctx context.Context, reads func(team string) bool, results []store.EvalScore) map[string]string {
	out := map[string]string{}
	byTeam := map[string][]string{}
	for _, r := range results {
		if r.ReasoningRef != "" && reads(r.TeamID) {
			byTeam[r.TeamID] = append(byTeam[r.TeamID], r.ReasoningRef)
		}
	}
	for team, refs := range byTeam {
		rows, err := s.Store().Reasoning(ctx, team, refs)
		if err != nil {
			s.Log().WarnContext(ctx, "evaluation_reasoning_unavailable", "team", team, "error", err)
			continue
		}
		for ref, ct := range rows {
			plain, err := s.DecryptProviderSecret(s.Base(), store.ReasoningAAD(team, ref), ct)
			if err != nil {
				s.Log().WarnContext(ctx, "evaluation_reasoning_unreadable", "team", team, "error", err)
				continue
			}
			out[team+"\x00"+ref] = plain
		}
	}
	return out
}

// applyVerdict stamps a judge verdict's v2 fields on a result: source llm
// or code, the evaluator and its version, the assessment from its pass
// criteria and the judge request.
func applyVerdict(sc *store.EvalScore, ev store.EvalEvaluator, out evaltypes.EvaluatorOutput, verdict judgeVerdict) {
	version := ev.Version
	code := len(ev.Rule) > 0 && string(ev.Rule) != "null" || isJSEvaluator(ev)
	sc.Source = resultSourceOf("eval", code)
	sc.EvaluatorID, sc.EvaluatorVersion, sc.JudgeRequestID = ev.ID, &version, verdict.RequestID
	sc.Assessment, sc.MetricType, sc.Status = out.Assess(verdict.Value, verdict.StringValue), metricTypeOf(out.DataType), "ok"
	if verdict.Assessment != "" {
		sc.Assessment = verdict.Assessment
	}
	if len(verdict.ValueJSON) > 0 {
		sc.ValueJSON = verdict.ValueJSON
	}
}

// applyFailure makes a result the error or skipped result of an evaluator
// that could not judge its target: no value, the reason code and a
// sanitized cause.
func applyFailure(sc *store.EvalScore, ev store.EvalEvaluator, out evaltypes.EvaluatorOutput, status, reason, cause string) {
	version := ev.Version
	code := len(ev.Rule) > 0 && string(ev.Rule) != "null" || isJSEvaluator(ev)
	errJSON, _ := json.Marshal(map[string]string{"type": reason, "message": sanitizeResultError(cause)})
	sc.Source = resultSourceOf("eval", code)
	sc.EvaluatorID, sc.EvaluatorVersion = ev.ID, &version
	sc.Value, sc.StringVal, sc.Comment = nil, "", ""
	sc.Assessment, sc.MetricType, sc.Status, sc.StatusReason, sc.Error = "none", metricTypeOf(out.DataType), status, reason, errJSON
}

// sanitizeResultError keeps a failure cause short and printable; causes
// come from the gateway's own error texts, never provider bodies.
func sanitizeResultError(msg string) string {
	msg = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, msg)
	if len([]rune(msg)) > 300 {
		msg = string([]rune(msg)[:300])
	}
	return msg
}

// judgeFailureReason classifies a judge error for the result's status.
func judgeFailureReason(err error) (status, reason string) {
	// A judge's own answer is classed by its status, never by its text:
	// the text holds the provider's error code.
	var co *codeOutcome
	if errors.As(err, &co) {
		return co.status, co.reason
	}
	var je *judgeError
	if errors.As(err, &je) {
		if je.refused {
			return "skipped", "judge_refused"
		}
		return "error", "judge_failed"
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "not the requested JSON") || strings.Contains(msg, "unparseable") || strings.Contains(msg, "parse") || strings.Contains(msg, "verdict"):
		return "error", "output_unparseable"
	}
	return "error", "judge_failed"
}

// --- backfill ---

// evaluationBackfillBatch is how many older scores one backfill pass
// migrates; passes run every evaluationBackfillEvery while rows remain.
const (
	evaluationBackfillBatch = 500
	evaluationBackfillEvery = 2 * time.Second
)

// evaluationBackfillLoop migrates scores written before the flag (or by an
// older replica) to evaluation results, a batch at a time, resumable: the
// unmigrated rows are those with no scope yet, and a pass updates only
// rows still unmigrated, so replicas running it together never conflict.
// It also removes expired encrypted reasoning.
func (s *module) evaluationBackfillLoop(ctx context.Context) {
	tick := time.NewTicker(evaluationBackfillEvery)
	defer tick.Stop()
	nextPurge := time.Time{}
	indexed := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if s.Panicked() || s.Stopping() {
			continue
		}
		// Expired reasoning goes whether the flag is on or not.
		if time.Now().After(nextPurge) {
			if _, err := s.Store().PurgeExpiredReasoning(ctx, 1000); err != nil && ctx.Err() == nil {
				s.Log().WarnContext(ctx, "evaluation_reasoning_purge_failed", "error", err)
			}
			nextPurge = time.Now().Add(time.Hour)
		}
		if !evaltypes.ResultsOn(s.Running()) {
			continue
		}
		if !indexed {
			if err := s.Store().EnsureEvaluationIndexes(ctx); err != nil {
				// Another replica holding the build lock is not a failure.
				if ctx.Err() == nil && !errors.Is(err, store.ErrEvalState) {
					s.Log().WarnContext(ctx, "evaluation_indexes_failed", "error", err)
				}
				continue
			}
			indexed = true
		}
		if _, err := s.backfillEvaluations(ctx, evaluationBackfillBatch); err != nil && ctx.Err() == nil {
			s.Log().WarnContext(ctx, "evaluation_backfill_failed", "error", err)
			_ = s.Store().BackfillFailed(context.WithoutCancel(ctx), err.Error())
		}
	}
}

// backfillEvaluations migrates one batch and returns how many rows it
// changed: source eval→llm/code (the evaluator has a rule) and
// annotation→human, scope from the target, the request's trace from its
// latest request log row and its span from the span store, evaluator ID,
// version and judge request lifted from the metadata, the assessment from
// the evaluator's current pass criteria (none without one), marked
// assessment_backfilled; a judge's explanation moves to encrypted
// reasoning.
func (s *module) backfillEvaluations(ctx context.Context, n int) (int64, error) {
	var teams []string
	if s.Running().Features["feature_plan_entitlements"] {
		// Only the teams whose plan includes evaluation results.
		all, err := s.Store().TeamsToBackfill(ctx)
		if err != nil {
			return 0, err
		}
		if teams, err = s.teamsWithResults(ctx, all); err != nil || len(teams) == 0 {
			return 0, err
		}
	}
	rows, err := s.Store().ScoresToBackfill(ctx, n, teams)
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	ids := []string{}
	metas := make([]struct {
		Evaluator string `json:"evaluator_id"`
		Version   *int64 `json:"evaluator_version"`
		Judge     string `json:"judge_request_id"`
	}, len(rows))
	for i, r := range rows {
		// Only the gateway's own judge results name their evaluator in
		// metadata; an API score's metadata is the client's.
		if len(r.Metadata) > 0 && r.Source == "eval" {
			_ = json.Unmarshal(r.Metadata, &metas[i])
		}
		if metas[i].Evaluator != "" {
			ids = append(ids, metas[i].Evaluator)
		}
	}
	evaluators, err := s.Store().EvaluatorsByID(ctx, ids)
	if err != nil {
		return 0, err
	}
	out := make([]store.BackfilledScore, 0, len(rows))
	for i, r := range rows {
		m := metas[i]
		ev, known := evaluators[m.Evaluator]
		if known && ev.TeamID != r.TeamID {
			known, m = false, metas[i]
			m.Evaluator, m.Version = "", nil
		}
		code := known && len(ev.Rule) > 0 && string(ev.Rule) != "null"
		sc := r
		sc.EvaluatorID, sc.EvaluatorVersion, sc.JudgeRequestID = m.Evaluator, m.Version, m.Judge
		sc.Source = resultSourceOf(r.Source, code)
		sc.MetricType, sc.Assessment = "", "none"
		if known && (sc.Source == "llm" || sc.Source == "code") {
			var def evaltypes.EvaluatorOutput
			if json.Unmarshal(ev.Output, &def) == nil {
				sc.Assessment = def.Assess(r.Value, r.StringVal)
			}
		}
		if err := s.stampResult(ctx, &sc); err != nil {
			return 0, err
		}
		b := store.BackfilledScore{EvalScore: sc}
		if (sc.Source == "llm" || sc.Source == "code") && sc.Comment != "" && sc.RedactedReason == "" {
			ct, err := s.EncryptProviderSecret(s.Base(), store.ReasoningAAD(sc.TeamID, sc.ID), sc.Comment)
			if err != nil {
				return 0, fmt.Errorf("reasoning encryption unavailable: %w", err)
			}
			b.Reasoning, b.ReasoningRef = ct, sc.ID
		}
		out = append(out, b)
	}
	return s.Store().ApplyBackfill(ctx, out)
}

// writeJudgeResult stores a judge's result. With evaluation_results on the
// result is stamped with its target's facts and its explanation moves to
// encrypted reasoning (kept until reasoningExpires, or the default); with
// the flag off it is stored exactly as before.
func (s *module) writeJudgeResult(ctx context.Context, sc store.EvalScore, reasoningExpires *time.Time) (store.EvalScore, error) {
	on, err := s.teamResultsOn(ctx, sc.TeamID)
	if err != nil {
		return sc, err
	}
	if !on {
		return s.Store().UpsertScoreV1(ctx, legacyScore(sc))
	}
	if err := s.stampResult(ctx, &sc); err != nil {
		return sc, err
	}
	explanation := sc.Comment
	sc.Comment = ""
	return s.writeWithReasoning(ctx, sc, explanation, reasoningExpires)
}

// writeWithReasoning stores a result and then its encrypted reasoning
// under the result's ID: a write refused (another team's ID) stores no
// reasoning; a reasoning write that fails after it leaves the result
// with its reasoning reported expired.
func (s *module) writeWithReasoning(ctx context.Context, sc store.EvalScore, text string, expires *time.Time) (store.EvalScore, error) {
	if text != "" {
		sc.ReasoningRef = sc.ID
	}
	out, err := s.writeResult(ctx, sc)
	if err != nil || text == "" {
		return out, err
	}
	return out, s.sealReasoning(ctx, &out, text, expires)
}

// legacyScore is a result as the scores of before store it: the old
// source names, no result fields.
func legacyScore(sc store.EvalScore) store.EvalScore {
	switch sc.Source {
	case "llm", "code":
		sc.Source = "eval"
	case "human":
		sc.Source = "annotation"
	case "feedback":
		sc.Source = "api"
	}
	sc.EvaluationResult = store.EvaluationResult{}
	return sc
}

// writeHumanResult stores a reviewer's score: with evaluation_results on,
// a human result stamped with its target's facts.
func (s *module) writeHumanResult(ctx context.Context, sc store.EvalScore) (store.EvalScore, error) {
	on, err := s.teamResultsOn(ctx, sc.TeamID)
	if err != nil {
		return sc, err
	}
	if !on {
		return s.Store().UpsertScoreV1(ctx, legacyScore(sc))
	}
	sc.Source = "human"
	if err := s.stampResult(ctx, &sc); err != nil {
		return sc, err
	}
	return s.writeResult(ctx, sc)
}
