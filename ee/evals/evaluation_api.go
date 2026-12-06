package evals

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"time"
)

// The evaluation results API: GET/POST /evaluations, GET/PATCH
// /evaluations/{id}, GET /evaluations/{id}/revisions and the backfill's
// progress, for console sessions (evals:read reads, evals:manage writes,
// filtered by the session's teams before anything is counted or paged);
// POST /v1/scores accepts the same results from keys with scores:write.

const (
	maxResultBatch       = 1000
	maxResultValueJSON   = 8192
	maxResultReasoning   = 8000
	maxResultListLimit   = 200
	maxResultFilterItems = 200
	resultBatchBodyLimit = 4 << 20
)

var (
	hexTraceID = lazyregexp.New(`^[0-9a-f]{32}$`)
	hexSpanID  = lazyregexp.New(`^[0-9a-f]{16}$`)
	reasonCode = lazyregexp.New(`^[a-z][a-z0-9_]{0,63}$`)
)

func (s *module) evaluationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/evaluations", s.listEvaluations)
	mux.HandleFunc("POST /api/admin/evaluations", s.createEvaluation)
	mux.HandleFunc("GET /api/admin/evaluations/backfill", s.evaluationBackfillStatus)
	mux.HandleFunc("POST /api/admin/evaluations/backfill", s.runEvaluationBackfill)
	mux.HandleFunc("GET /api/admin/usage/origin-backfill", s.originBackfillStatus)
	mux.HandleFunc("GET /api/admin/evaluations/{id}", s.getEvaluation)
	mux.HandleFunc("PATCH /api/admin/evaluations/{id}", s.patchEvaluation)
	mux.HandleFunc("GET /api/admin/evaluations/{id}/revisions", s.evaluationRevisions)
}

// evaluationsReady is evalReady plus the flag and the plan: a team-scoped
// session keeps only its teams whose plan includes evaluation_results.
func (s *module) evaluationsReady(w http.ResponseWriter, r *http.Request, write bool) (consolesession.Session, evaltypes.Scope, bool) {
	if !evaltypes.ResultsOn(s.Config(r)) {
		s.Problem(w, 404, "feature_disabled", "Evaluation results are disabled")
		return consolesession.Session{}, evaltypes.Scope{}, false
	}
	session, scope, ok := s.EvalSession(w, r, write)
	if !ok {
		return session, scope, false
	}
	if !scope.All && s.Config(r).Features["feature_plan_entitlements"] {
		scope.Teams = s.ScopeWithFeature(r, scope.Teams, evaltypes.EvaluationResultsFlag)
	}
	return session, scope, true
}

// resultInput is one result of POST /evaluations and POST /v1/scores: the
// score fields of before plus the evaluation result's.
type resultInput struct {
	scoreInput
	TeamID           string          `json:"team_id,omitempty"`
	MetricType       string          `json:"metric_type,omitempty"`
	ValueJSON        json.RawMessage `json:"value_json,omitempty"`
	Assessment       string          `json:"assessment,omitempty"`
	Status           string          `json:"status,omitempty"`
	StatusReason     string          `json:"status_reason,omitempty"`
	Error            *resultError    `json:"error,omitempty"`
	Source           string          `json:"source,omitempty"`
	Submitter        string          `json:"submitter,omitempty"`
	JoinKey          string          `json:"join_key,omitempty"`
	TraceID          string          `json:"trace_id,omitempty"`
	SpanID           string          `json:"span_id,omitempty"`
	SessionID        string          `json:"session_id,omitempty"`
	RequestID        string          `json:"request_id,omitempty"`
	EvaluatorID      string          `json:"evaluator_id,omitempty"`
	EvaluatorVersion *int64          `json:"evaluator_version,omitempty"`
	Reasoning        string          `json:"reasoning,omitempty"`
}

type resultError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// usesV2 reports whether a POST /v1/scores body uses a field the flag adds.
func (in resultInput) usesV2() bool {
	return in.MetricType != "" || len(in.ValueJSON) > 0 || in.Assessment != "" || in.Status != "" || in.StatusReason != "" || in.Error != nil || in.Source != "" || in.Submitter != "" ||
		in.JoinKey != "" || in.TraceID != "" || in.SpanID != "" || in.SessionID != "" || in.RequestID != "" || in.EvaluatorID != "" || in.EvaluatorVersion != nil || in.Reasoning != "" || in.TeamID != "" ||
		in.Target.Type == "span" || in.Target.Type == "trace"
}

// checkResult validates one result of team before anything is stored and
// returns it stamped. source is api, feedback (keys) or human (console).
func (s *module) checkResult(ctx context.Context, team, source string, in *resultInput) (store.EvalScore, error) {
	if in.MetricType != "" {
		dt := dataTypeOf(in.MetricType)
		if dt == "" {
			return store.EvalScore{}, invalid("metric_type must be boolean, score, categorical, json or text")
		}
		if in.DataType != "" && in.DataType != dt {
			return store.EvalScore{}, invalid("data_type and metric_type disagree")
		}
		in.DataType = dt
	}
	switch in.Assessment {
	case "", "pass", "fail", "none":
	default:
		return store.EvalScore{}, invalid("assessment must be pass, fail or none")
	}
	status := in.Status
	if status == "" {
		status = "ok"
	}
	switch status {
	case "ok", "error", "skipped":
	default:
		return store.EvalScore{}, invalid("status must be ok, error or skipped (pending results come from the gateway's own evaluators)")
	}
	if in.StatusReason != "" && !reasonCode.MatchString(in.StatusReason) {
		return store.EvalScore{}, invalid("status_reason is a lowercase code of letters, digits and underscores")
	}
	if utf8.RuneCountInString(in.Reasoning) > maxResultReasoning || utf8.RuneCountInString(in.Submitter) > 200 || utf8.RuneCountInString(in.JoinKey) > 200 || strings.ContainsAny(in.Submitter+in.JoinKey, "\r\n\x00") {
		return store.EvalScore{}, invalid("reasoning is limited to 8000 characters, submitter and join_key to 200")
	}
	if source == "feedback" && strings.TrimSpace(in.Submitter) == "" {
		return store.EvalScore{}, invalid("feedback names its submitter (the end user or label who gave it)")
	}
	if source != "feedback" && in.Submitter != "" {
		return store.EvalScore{}, invalid("submitter belongs to feedback (source feedback)")
	}
	if err := s.resolveResultTarget(ctx, team, in); err != nil {
		return store.EvalScore{}, err
	}
	var sc store.EvalScore
	var err error
	switch {
	case status != "ok":
		sc, err = s.checkFailedResult(ctx, team, status, in)
	case in.DataType == "json":
		sc, err = s.checkJSONResult(ctx, team, in)
	default:
		sc, err = s.checkScore(ctx, team, &in.scoreInput)
	}
	if err != nil {
		return sc, err
	}
	sc.Source, sc.Status, sc.StatusReason, sc.Assessment = source, status, in.StatusReason, in.Assessment
	sc.Submitter, sc.JoinKey, sc.EvaluatorID, sc.EvaluatorVersion = in.Submitter, in.JoinKey, in.EvaluatorID, in.EvaluatorVersion
	sc.TraceID, sc.SpanID = in.TraceID, in.SpanID
	if sc.TargetType == "span" {
		sc.TraceID, sc.SpanID = in.TraceID, in.SpanID
	}
	if status != "ok" && sc.StatusReason == "" {
		sc.StatusReason = "reported"
		if status == "skipped" {
			sc.StatusReason = "not_evaluated"
		}
	}
	if in.Error != nil {
		sc.Error, _ = json.Marshal(map[string]string{"type": in.Error.Type, "message": sanitizeResultError(in.Error.Message)})
	}
	if err := s.stampResult(ctx, &sc); err != nil {
		return sc, err
	}
	return sc, nil
}

// resolveResultTarget turns the result's target fields into the one
// target it judges: target{type,id}, span_id with trace_id, trace_id,
// session_id, request_id or join_key (a request tagged feedback_key).
func (s *module) resolveResultTarget(ctx context.Context, team string, in *resultInput) error {
	in.TraceID, in.SpanID = strings.ToLower(in.TraceID), strings.ToLower(in.SpanID)
	forms := 0
	for _, set := range []bool{in.Target.Type != "", in.TraceID != "" || in.SpanID != "", in.SessionID != "", in.RequestID != "", in.JoinKey != "" && in.Target.Type == "" && in.TraceID == "" && in.RequestID == "" && in.SessionID == ""} {
		if set {
			forms++
		}
	}
	if forms != 1 {
		return invalid("name exactly one target: target, span_id with trace_id, trace_id, session_id, request_id or join_key")
	}
	switch {
	case in.Target.Type == "span" || in.Target.Type == "trace":
		if in.Target.Type == "trace" {
			in.TraceID = strings.ToLower(in.Target.ID)
		} else {
			trace, span, ok := strings.Cut(strings.ToLower(in.Target.ID), "/")
			if !ok {
				return invalid("a span target id is <trace_id>/<span_id>")
			}
			in.TraceID, in.SpanID = trace, span
		}
		in.Target.Type, in.Target.ID = "", ""
		return s.resolveResultTarget(ctx, team, in)
	case in.Target.Type != "":
		return nil
	case in.SpanID != "":
		if !hexTraceID.MatchString(in.TraceID) || !hexSpanID.MatchString(in.SpanID) {
			return invalid("a span target is span_id (16 hex) with its trace_id (32 hex), as OpenTelemetry writes them")
		}
		sp, err := s.ReadStoredSpan(ctx, in.TraceID, in.SpanID, []string{team})
		switch {
		case err == nil:
			if sp.Kind == "request" && sp.RequestID != "" {
				// A request's own span: the request target older readers know.
				in.Target.Type, in.Target.ID = "request", sp.RequestID
				return nil
			}
			in.RequestID = sp.RequestID
		case isNoRows(err):
			// A span the span store holds for another team is never
			// judged by this one.
			if _, ferr := s.ReadStoredSpan(ctx, in.TraceID, in.SpanID, nil); ferr == nil {
				return invalid("target span not found for this team")
			} else if !isNoRows(ferr) {
				return ferr
			}
			if _, err := s.Store().TraceRequestOf(ctx, team, in.TraceID); errors.Is(err, store.ErrIdentityNotFound) {
				return invalid("target span not found for this team")
			} else if err != nil {
				return err
			}
		default:
			return err
		}
		in.Target.Type, in.Target.ID, in.targetChecked = "span", in.TraceID+"/"+in.SpanID, true
	case in.TraceID != "":
		if !hexTraceID.MatchString(in.TraceID) {
			return invalid("trace_id is 32 lowercase hex characters")
		}
		if _, err := s.Store().TraceRequestOf(ctx, team, in.TraceID); errors.Is(err, store.ErrIdentityNotFound) {
			return invalid("target trace not found for this team")
		} else if err != nil {
			return err
		}
		in.Target.Type, in.Target.ID, in.targetChecked = "trace", in.TraceID, true
	case in.SessionID != "":
		in.Target.Type, in.Target.ID = "session", in.SessionID
	case in.RequestID != "":
		in.Target.Type, in.Target.ID = "request", in.RequestID
	default:
		// expandJoinKeys gave every join key its request first.
		return invalid("join_key matches no request of this team")
	}
	return nil
}

// isNoRows reports a read that found nothing.
func isNoRows(err error) bool {
	return err != nil && (errors.Is(err, store.ErrIdentityNotFound) || strings.Contains(err.Error(), "no rows"))
}

// checkFailedResult validates an error or skipped result: no value, an
// error object for errors, the name's config type when one exists.
func (s *module) checkFailedResult(ctx context.Context, team, status string, in *resultInput) (store.EvalScore, error) {
	if in.Value != nil || in.StringValue != "" || len(in.ValueJSON) > 0 {
		return store.EvalScore{}, invalid("an error or skipped result has no value")
	}
	if status == "error" && (in.Error == nil || !reasonCode.MatchString(strings.ToLower(in.Error.Type)) || utf8.RuneCountInString(in.Error.Message) > 1000) {
		return store.EvalScore{}, invalid("an error result has error {type: a code, message: up to 1000 characters}")
	}
	// The name, ID and target, as for a value, without a value: the
	// probe's text type only passes the value checks, and the target is
	// checked here whatever the name's label says.
	probe := in.scoreInput
	probe.DataType, probe.Value, probe.StringValue, probe.targetChecked = "text", nil, "x", true
	sc, err := s.checkScore(ctx, team, &probe)
	if err != nil {
		var bad eehooks.EvalInvalidInput
		if !errors.As(err, &bad) || !strings.Contains(bad.Msg, "by its config") {
			return sc, err
		}
		sc = store.EvalScore{ID: probe.ID, TeamID: team, Name: in.Name, Comment: in.Comment, Metadata: in.Metadata, TargetType: in.Target.Type, TargetID: in.Target.ID}
		if sc.ID == "" {
			sc.ID = evaltypes.EvalID("score")
		}
	}
	if !in.targetChecked {
		run, err := s.checkTarget(ctx, team, in.Target.Type, in.Target.ID)
		if err != nil {
			return sc, err
		}
		sc.RunID = run
	}
	cfg, cerr := s.Store().ScoreConfigByName(ctx, team, in.Name)
	switch {
	case cerr == nil:
		sc.DataType, sc.ConfigID = cfg.DataType, cfg.ID
	case errors.Is(cerr, store.ErrIdentityNotFound):
		sc.DataType, sc.ConfigID = in.DataType, ""
	default:
		return sc, cerr
	}
	if sc.DataType == "" {
		return sc, invalid("an error or skipped result names its metric_type")
	}
	sc.Value, sc.StringVal = nil, ""
	return sc, nil
}

// checkJSONResult validates a JSON result: a JSON value up to 8 KiB.
func (s *module) checkJSONResult(ctx context.Context, team string, in *resultInput) (store.EvalScore, error) {
	if in.Value != nil || in.StringValue != "" || len(in.ValueJSON) == 0 || len(in.ValueJSON) > maxResultValueJSON || !json.Valid(in.ValueJSON) || string(in.ValueJSON) == "null" {
		return store.EvalScore{}, invalid("a json result has value_json: a JSON value up to 8 KiB, and no value or string_value")
	}
	probe := in.scoreInput
	probe.DataType, probe.StringValue = "text", "x"
	sc, err := s.checkScore(ctx, team, &probe)
	if err != nil {
		return sc, err
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, in.ValueJSON); err != nil {
		return sc, invalid("value_json is not valid JSON")
	}
	sc.DataType, sc.StringVal, sc.ValueJSON = "json", "", compact.Bytes()
	return sc, nil
}

func (s *module) evaluationViews(r *http.Request, session consolesession.Session, results []store.EvalScore) []evaltypes.EvaluationView {
	// A judge's explanation is written from the sent view of what it
	// judged, so it follows the ladder like the sent view:
	// content_sent:read of the result's team.
	hasReasoning := false
	for _, res := range results {
		if res.ReasoningRef != "" {
			hasReasoning = true
			break
		}
	}
	reads := func(string) bool { return false }
	if hasReasoning {
		if grant, err := s.ContentGrant(r.Context(), session); err == nil {
			c, memo := s.Config(r), map[string]bool{}
			// One audit row per team of this answer, committed before any
			// explanation is decrypted; a team whose row cannot be written
			// shows none.
			shown := map[string]int{}
			for _, res := range results {
				if res.ReasoningRef != "" {
					shown[res.TeamID]++
				}
			}
			for team, n := range shown {
				ok := s.ContentAccessFor(c, session, grant, team).Sent
				if ok {
					actx, cancel := s.AdminStoreContext(context.WithoutCancel(r.Context()), 3*time.Second)
					if err := s.Store().AuditReasoningRead(store.WithAuditActor(actx, corekit.ConsoleActor(session)), team, n, s.RequestID(r)); err != nil {
						s.Log().ErrorContext(r.Context(), "evaluation_reasoning_read_not_audited", "request_id", s.RequestID(r), "team", team, "error", err)
						ok = false
					}
					cancel()
				}
				memo[team] = ok
			}
			reads = func(team string) bool { return memo[team] }
		}
	}
	plain := s.openReasoning(r.Context(), reads, results)
	out := make([]evaltypes.EvaluationView, len(results))
	hide := s.judgeFieldHider(r, session)
	for i, res := range results {
		hide(&res)
		v := evaltypes.EvaluationView{EvalScore: res, Edited: res.Revision > 0 && res.UpdatedBy != ""}
		if res.ReasoningRef != "" {
			text, ok := plain[res.TeamID+"\x00"+res.ReasoningRef]
			switch {
			case ok:
				v.Reasoning, v.ReasoningState = text, "shown"
			case reads(res.TeamID):
				v.ReasoningState = "expired"
			default:
				v.ReasoningState = "reader_grant_required"
			}
		}
		out[i] = v
	}
	return out
}

func (s *module) listEvaluations(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.evaluationsReady(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	limit := 50
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxResultListLimit {
			s.Problem(w, 400, "invalid_request", "limit must be from 1 to 200")
			return
		}
		limit = n
	}
	// A value outside a filter's set used to read as "no result", which
	// looks like an empty answer to a good question. It is refused with the
	// set, like an unknown field of a query.
	for _, c := range []struct {
		name    string
		allowed []string
	}{
		{"scope", []string{"span", "trace", "session", "run_item", "run"}},
		{"source", []string{"llm", "code", "human", "api", "feedback", "eval", "annotation"}},
		{"assessment", []string{"pass", "fail", "none"}},
		{"status", []string{"ok", "error", "skipped", "pending"}},
		{"metric_type", []string{"boolean", "score", "categorical", "json", "text"}},
	} {
		if v := q.Get(c.name); v != "" && !corekit.ContainsString(c.allowed, v) {
			s.Problem(w, 400, "invalid_request", c.name+" must be one of: "+strings.Join(c.allowed, ", "))
			return
		}
	}
	f := store.EvaluationFilter{All: scope.All, Teams: scope.Teams, IDs: corekit.SplitList(q.Get("ids")), Scope: q.Get("scope"), TraceID: strings.ToLower(q.Get("trace_id")), SpanID: strings.ToLower(q.Get("span_id")),
		RequestIDs: corekit.SplitList(q.Get("request_id")), SessionID: q.Get("session_id"), Name: q.Get("name"), Source: sourceFilter(q.Get("source")), Assessment: q.Get("assessment"), Status: q.Get("status"),
		EvaluatorID: q.Get("evaluator_id"), MetricType: q.Get("metric_type"), JoinKey: q.Get("join_key"), RunID: q.Get("run_id"), IncludeInvalid: q.Get("include_invalid") == "true", Limit: limit + 1}
	if eu := q.Get("end_user"); eu != "" {
		// An end user's results, for a reader who may see end
		// users (the end user page's Evaluations tab).
		if !s.Config(r).Features[corekit.EndUserPagesFlag] || !s.Config(r).Features["end_user_tracking"] || !corekit.ValidEndUser(eu) {
			s.Problem(w, 400, "invalid_request", "end_user needs end_user_pages and end_user_tracking, and 1–128 printable characters")
			return
		}
		f.EndUsers = []string{eu}
		// And the results recorded on the end user's sessions.
		ctx, cancel := s.AdminStoreContext(r.Context(), 5*time.Second)
		owned, err := s.SessionsOfEndUsers(ctx, scopedTeams(scope.All, scope.Teams), f.EndUsers)
		cancel()
		if err != nil {
			// The results live in their own store: without the span
			// engine the tab keeps the end user's request results.
			s.Log().WarnContext(r.Context(), "end_user_sessions_unavailable", "error", err)
		} else {
			f.EndUserSessions = corekit.SessionPairs(owned)
		}
	}
	if len(f.IDs) > maxResultFilterItems || len(f.RequestIDs) > maxResultFilterItems {
		s.Problem(w, 400, "invalid_request", "ids and request_id take up to 200 values")
		return
	}
	if ids := corekit.SplitList(strings.ToLower(q.Get("judge_trace_id"))); len(ids) > 0 {
		// The results the judge runs of these traces produced;
		// the request log reads a page's judge rows in one call.
		bad := !evaltypes.TracingOn(s.Config(r)) || len(ids) > maxResultFilterItems
		for _, id := range ids {
			bad = bad || !telemetry.ValidTraceID(id)
		}
		if bad {
			s.Problem(w, 400, "invalid_request", "judge_trace_id requires evaluation_tracing and takes up to 200 32-character trace IDs")
			return
		}
		f.JudgeTraceIDs = ids
	}
	switch q.Get("mine") {
	case "", "false":
	case "true":
		// The session's own results, such as its thumbs on session turns.
		f.CreatedBy = corekit.ConsoleActor(session)
	default:
		s.Problem(w, 400, "invalid_request", "mine must be true or false")
		return
	}
	switch q.Get("lens") {
	case "":
	case "feedback":
		f.Source = []string{"feedback"}
	default:
		s.Problem(w, 400, "invalid_request", "lens must be feedback")
		return
	}
	if team := q.Get("team_id"); team != "" {
		// One of the session's teams, or for an organization
		// administrator a team that left: its rows of that organization.
		named, admitted := s.ScopeNamed(scope, session, team)
		if !admitted {
			s.Problem(w, 403, "team_forbidden", "This team is outside the session's teams")
			return
		}
		f.All, f.Teams = false, named
	}
	if raw := q.Get("cursor"); raw != "" {
		at, id, err := store.ParseEvaluationCursor(raw)
		if err != nil {
			s.Problem(w, 400, "invalid_request", "cursor is not one this endpoint returned")
			return
		}
		f.AfterAt, f.AfterID = at, id
	}
	rows, err := s.listResults(r.Context(), f)
	if err != nil {
		s.resultProblem(w, r, err)
		return
	}
	body := map[string]any{"limit": limit}
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		body["next_cursor"] = store.EvaluationCursor(last.CreatedAt, last.ID)
	}
	views := s.evaluationViews(r, session, rows)
	if len(f.JudgeTraceIDs) > 0 {
		// A result whose judge fields are hidden from this reader (its
		// team's plan lacks evaluation_tracing) is not one it may find by
		// its judge trace.
		kept := views[:0]
		for _, v := range views {
			if v.JudgeTraceID != "" {
				kept = append(kept, v)
			}
		}
		views = kept
	}
	body["data"] = views
	corekit.WriteManagedJSON(w, 200, body)
}

func (s *module) getEvaluation(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.evaluationsReady(w, r, false)
	if !ok {
		return
	}
	res, err := s.getResult(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err != nil {
		s.resultProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, s.evaluationViews(r, session, []store.EvalScore{res})[0])
}

func (s *module) evaluationRevisions(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := s.evaluationsReady(w, r, false)
	if !ok {
		return
	}
	id := r.PathValue("id")
	res, err := s.getResult(r.Context(), id, scope.All, scope.Teams)
	if err != nil {
		s.resultProblem(w, r, err)
		return
	}
	revs, err := s.resultRevisions(r.Context(), res, scope.All, scope.Teams)
	if err != nil {
		s.resultProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"evaluation_id": id, "revision": res.Revision, "data": revs})
}

func (s *module) evaluationBackfillStatus(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := s.evaluationsReady(w, r, false)
	if !ok {
		return
	}
	if !scope.All {
		// Counts of every team: for global roles only.
		s.Problem(w, 403, "global_role_required", "The migration's progress counts every team; a global role reads it")
		return
	}
	st, err := s.Store().BackfillState(r.Context())
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, st)
}

// createEvaluation records a reviewer's result (source human) on a span,
// trace, session, request, run item or run of a team the session writes.
func (s *module) createEvaluation(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.evaluationsReady(w, r, true)
	if !ok {
		return
	}
	var in resultInput
	if !s.DecodeIdentity(w, r, &in) || !s.ScopeWritableTeam(scope, w, in.TeamID) {
		return
	}
	if !s.KeyTeamFeature(r, in.TeamID, evaltypes.EvaluationResultsFlag) {
		s.Problem(w, 403, "entitlement_forbidden", "Team and organization plans do not include this feature")
		return
	}
	if in.Source != "" && in.Source != "human" {
		s.Problem(w, 400, "invalid_score", "console results are human results")
		return
	}
	inputs, _, fanned, err := s.expandJoinKeys(r.Context(), in.TeamID, []resultInput{in}, false)
	if err != nil {
		s.resultInputProblem(w, r, err)
		return
	}
	checked := make([]store.EvalScore, 0, len(inputs))
	for i := range inputs {
		sc, err := s.checkResult(r.Context(), in.TeamID, "human", &inputs[i])
		if err != nil {
			s.resultInputProblem(w, r, err)
			return
		}
		sc.CreatedBy = corekit.ConsoleActor(session)
		if sc.Scope == "trace" && sc.TraceID != "" {
			// One result per reviewer, trace and name (thumbs on a session
			// turn, a reviewer's label on a trace): a second write is the
			// same result updated, whatever the client knew of the first.
			// The reviewer's existing result keeps its ID (one recorded
			// before this rule has a random one); a write without a comment
			// keeps the comment it had.
			prev, err := s.Store().ReviewerTraceResult(r.Context(), sc.TeamID, sc.CreatedBy, sc.TraceID, sc.Name)
			switch {
			case err == nil:
				sc.ID = prev.ID
				if sc.Comment == "" {
					sc.Comment = prev.Comment
				}
			case errors.Is(err, store.ErrIdentityNotFound):
				sc.ID = reviewerTraceResultID(sc.TeamID, sc.CreatedBy, sc.TraceID, sc.Name)
			default:
				s.resultProblem(w, r, err)
				return
			}
		}
		checked = append(checked, sc)
	}
	stored := make([]store.EvalScore, 0, len(checked))
	for i, sc := range checked {
		out, err := s.writeWithReasoning(r.Context(), sc, inputs[i].Reasoning, nil)
		if err != nil {
			s.resultProblem(w, r, err)
			return
		}
		// A console user's result is audited, as its later edits are: a
		// second write of the same reviewer's result that changed it is an
		// edit of that result.
		var aerr error
		switch {
		case out.Inserted:
			aerr = s.Store().AuditEvaluationCreate(r.Context(), out.ID, corekit.ConsoleActor(session), s.RequestID(r), out.OrganizationID)
		case out.Revised:
			aerr = s.Store().AuditEvaluationEdit(r.Context(), out.ID, out.Revision, corekit.ConsoleActor(session), s.RequestID(r))
		}
		if aerr != nil {
			s.Log().ErrorContext(r.Context(), "evaluation_create_not_audited", "request_id", s.RequestID(r), "result_id", out.ID, "error", aerr)
		}
		stored = append(stored, out)
	}
	views := s.evaluationViews(r, session, stored)
	if fanned {
		// A join key on several requests: one result on each.
		corekit.WriteManagedJSON(w, 201, map[string]any{"data": views})
		return
	}
	corekit.WriteManagedJSON(w, 201, views[0])
}

// patchEvaluation edits a result: the earlier values become a revision,
// the edit is audited, and the result reads as edited.
func (s *module) patchEvaluation(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.evaluationsReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Value       *float64        `json:"value"`
		StringValue *string         `json:"string_value"`
		ValueJSON   json.RawMessage `json:"value_json"`
		Assessment  *string         `json:"assessment"`
		Comment     *string         `json:"comment"`
		Valid       *bool           `json:"valid"`
		Reason      string          `json:"reason"`
		Revision    *int            `json:"revision"`
	}
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	if in.Value == nil && in.StringValue == nil && in.ValueJSON == nil && in.Assessment == nil && in.Comment == nil && in.Valid == nil {
		s.Problem(w, 400, "invalid_request", "send at least one of value, string_value, value_json, assessment, comment or valid")
		return
	}
	if utf8.RuneCountInString(in.Reason) > 500 || in.Comment != nil && utf8.RuneCountInString(*in.Comment) > 2000 {
		s.Problem(w, 400, "invalid_request", "reason is limited to 500 characters and comment to 2000")
		return
	}
	if in.Assessment != nil && *in.Assessment != "pass" && *in.Assessment != "fail" && *in.Assessment != "none" {
		s.Problem(w, 400, "invalid_request", "assessment must be pass, fail or none")
		return
	}
	patch := store.EvaluationPatch{Value: in.Value, StringValue: in.StringValue, ValueJSON: in.ValueJSON, Assessment: in.Assessment, Comment: in.Comment, Valid: in.Valid, Reason: in.Reason, Revision: in.Revision,
		Check: func(next store.EvalScore) error { return s.checkEditedValue(r.Context(), next) }}
	out, err := s.patchResult(r.Context(), r.PathValue("id"), scope.All, scope.Teams, patch, corekit.ConsoleActor(session), s.RequestID(r))
	if err != nil {
		s.resultInputProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, s.evaluationViews(r, session, []store.EvalScore{out})[0])
}

// checkEditedValue validates an edited result's value against its type
// and its label (score config).
func (s *module) checkEditedValue(ctx context.Context, sc store.EvalScore) error {
	if sc.Status != "ok" {
		if sc.Value != nil || sc.StringVal != "" || len(sc.ValueJSON) > 0 {
			return invalid("an error or skipped result has no value")
		}
		return nil
	}
	switch sc.DataType {
	case "json":
		if sc.Value != nil || sc.StringVal != "" || len(sc.ValueJSON) == 0 || len(sc.ValueJSON) > maxResultValueJSON || !json.Valid(sc.ValueJSON) {
			return invalid("a json result has value_json: a JSON value up to 8 KiB")
		}
		return nil
	case "numeric":
		if sc.Value == nil || math.IsNaN(*sc.Value) || math.IsInf(*sc.Value, 0) {
			return invalid("numeric results need a finite value")
		}
	case "boolean":
		if sc.Value == nil || *sc.Value != 0 && *sc.Value != 1 {
			return invalid("boolean results take value 0 or 1")
		}
	case "categorical", "text", "correction":
		if sc.StringVal == "" {
			return invalid("this result takes a string_value")
		}
	}
	cfg, err := s.Store().ScoreConfigByName(ctx, sc.TeamID, sc.Name)
	if errors.Is(err, store.ErrIdentityNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if sc.DataType == "numeric" && (cfg.Min != nil && *sc.Value < *cfg.Min || cfg.Max != nil && *sc.Value > *cfg.Max) {
		return invalid("value outside the label's range")
	}
	if sc.DataType == "categorical" && len(cfg.Categories) > 0 && !corekit.ContainsString(cfg.Categories, sc.StringVal) {
		return invalid("string_value must be one of the label's categories")
	}
	return nil
}

// resultInputProblem answers a write's error: validation 400, ambiguity
// and stale revisions 409, anything else as evalProblem.
func (s *module) resultInputProblem(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrEvalStale):
		s.Problem(w, 409, "revision_conflict", "The result changed since it was read; read it again and retry")
	case evaltypes.IsCopyReadError(err):
		s.resultProblem(w, r, err)
	default:
		s.InputProblem(w, r, err, 400, "invalid_score")
	}
}

// resultProblem answers a read or write failure: an unreadable analytics
// store is 503 analytics_store_unavailable, never an absence.
func (s *module) resultProblem(w http.ResponseWriter, r *http.Request, err error) {
	if evaltypes.IsCopyReadError(err) {
		s.FailAs(w, r, "evaluation_results_unavailable", 503, "analytics_store_unavailable", "The analytics store holding evaluation results is unavailable", err)
		return
	}
	s.EvalProblem(w, r, err)
}

// decodeScoreBody reads POST /v1/scores: one result, or {"scores": [...]}
// (up to 1000) when evaluation_results is on.
func (s *module) decodeScoreBody(w http.ResponseWriter, r *http.Request, batchAllowed bool) ([]resultInput, bool, bool) {
	limit := int64(16 << 10)
	if batchAllowed {
		limit = resultBatchBodyLimit
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		s.Problem(w, 400, "invalid_request", "Invalid JSON body")
		return nil, false, false
	}
	var probe map[string]json.RawMessage
	if json.Unmarshal(raw, &probe) == nil {
		if list, ok := probe["scores"]; ok && batchAllowed {
			if len(probe) != 1 {
				s.Problem(w, 400, "invalid_request", "a batch body is {\"scores\": [...]}")
				return nil, false, false
			}
			var items []json.RawMessage
			if json.Unmarshal(list, &items) != nil || len(items) == 0 {
				s.Problem(w, 400, "invalid_request", "scores is a non-empty array of results")
				return nil, false, false
			}
			if len(items) > maxResultBatch {
				s.Problem(w, 400, "batch_too_large", "A batch takes at most 1000 results")
				return nil, false, false
			}
			out := make([]resultInput, len(items))
			for i, item := range items {
				d := json.NewDecoder(bytes.NewReader(item))
				d.DisallowUnknownFields()
				if d.Decode(&out[i]) != nil {
					s.Problem(w, 400, "invalid_request", "scores["+strconv.Itoa(i)+"] is not a valid result")
					return nil, false, false
				}
			}
			return out, true, true
		}
	}
	var one resultInput
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&one) != nil || d.Decode(new(any)) != io.EOF {
		s.Problem(w, 400, "invalid_request", "Invalid JSON body")
		return nil, false, false
	}
	return []resultInput{one}, false, true
}

// expandJoinKeys turns each result that names only a join key into one
// result per request of team that carried the key (X-Gateway-Feedback-Key,
// or the compatibility usage tag), newest first, up to
// store.MaxJoinedRequests. With a client ID each copy gets a stable ID
// derived from it and its request, whatever the number of matches, so a
// replay never duplicates when that number changes. origin maps each
// returned input to the one it came from, for error messages; batch says
// whether those name scores[i].
func (s *module) expandJoinKeys(ctx context.Context, team string, inputs []resultInput, batch bool) ([]resultInput, []int, bool, error) {
	out := make([]resultInput, 0, len(inputs))
	origin := make([]int, 0, len(inputs))
	fanned := false
	wrap := func(i int, err error) error {
		if batch {
			return wrapBatchIndex(i, err)
		}
		return err
	}
	for i, in := range inputs {
		if in.JoinKey == "" || in.Target.Type != "" || in.TraceID != "" || in.SpanID != "" || in.SessionID != "" || in.RequestID != "" {
			out, origin = append(out, in), append(origin, i)
			continue
		}
		if !corekit.ValidFeedbackKey(in.JoinKey) {
			return nil, nil, false, wrap(i, invalid("join_key is 1-200 printable ASCII characters without spaces, as X-Gateway-Feedback-Key"))
		}
		ids, _, err := s.Store().JoinKeyRequests(ctx, team, in.JoinKey, store.MaxJoinedRequests)
		if err != nil {
			return nil, nil, false, err
		}
		if len(ids) == 0 {
			return nil, nil, false, wrap(i, invalid("join_key matches no request of this team (send it as X-Gateway-Feedback-Key on the requests)"))
		}
		for _, id := range ids {
			c := in
			c.RequestID = id
			if in.ID != "" {
				// Cut by characters, as the ID's bound counts them.
				prefix := []rune(in.ID)
				sum := sha256.Sum256([]byte(in.ID + "\x00" + id))
				c.ID = string(prefix[:min(len(prefix), 117)]) + "-" + hex.EncodeToString(sum[:5])
			}
			out, origin = append(out, c), append(origin, i)
		}
		fanned = fanned || len(ids) > 1
	}
	if len(out) > maxResultBatch {
		return nil, nil, false, invalid("the join keys name more than 1000 requests in one call")
	}
	return out, origin, fanned, nil
}

// reviewerTraceResultID is the one result a reviewer keeps per trace and
// name of a team.
func reviewerTraceResultID(team, actor, trace, name string) string {
	sum := sha256.Sum256([]byte(team + "\x00" + actor + "\x00" + trace + "\x00" + name))
	return "rev_" + hex.EncodeToString(sum[:16])
}
