package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
)

// Experiments as traces (flag
// experiment_traces, tenant). With the flag on for a dataset's team:
//
//   - a new run is traced: each item is one trace, its request span the
//     root and every judge a child judge span with its judge requests
//     nested; the run item keeps its trace, span and the dataset item
//     version it ran, and the item's request span carries the run,
//     dataset, item and version as attributes;
//   - a dataset write is one version, with who made it, how and a note;
//     the versions are listed, compared item by item and restored, and a
//     run may pin an older version;
//   - an item keeps its source and, added from a span, that trace and
//     span;
//   - a past run is judged again by more evaluators, with a cost estimate
//     first;
//   - a finished run records the experiment_finished alert event;
//   - an alias lists the experiments whose target or judge it is.
//
// With the flag off nothing of this is computed or stored, and runs stay
// one trace per call.

// teamExperimentTraces reports whether a team's runs are traced: the flag,
// evaluation tracing for the team and, with plan entitlements, its plan.
func (s *module) teamExperimentTraces(ctx context.Context, team string) bool {
	c := s.Running()
	if !evaltypes.ExperimentTracesOn(c) || !s.teamTracingOn(ctx, team) {
		return false
	}
	return s.teamFeatureOn(ctx, c, evaltypes.ExperimentTracesFlag, team)
}

// sessionExperimentTraces reports whether a console session sees what the
// flag adds for a team.
func (s *module) sessionExperimentTraces(r *http.Request, team string) bool {
	c := s.Config(r)
	if !evaltypes.ExperimentTracesOn(c) || !s.sessionTracing(r, team) {
		return false
	}
	if team == "" {
		return s.LicenseAvailable(c, evaltypes.ExperimentTracesFlag)
	}
	return s.KeyTeamFeature(r, team, evaltypes.ExperimentTracesFlag)
}

func (s *module) experimentTraceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/evals/datasets/{id}/versions", s.datasetVersions)
	mux.HandleFunc("POST /api/admin/evals/datasets/{id}/version-notes", s.datasetVersionNote)
	mux.HandleFunc("GET /api/admin/evals/datasets/{id}/diff", s.datasetDiff)
	mux.HandleFunc("GET /api/admin/evals/datasets/{id}/items/{item}/history", s.datasetItemHistory)
	mux.HandleFunc("POST /api/admin/evals/datasets/{id}/items/{item}/restore", s.restoreDatasetItem)
	mux.HandleFunc("POST /api/admin/evals/datasets/{id}/items/from-spans", s.datasetItemsFromSpans)
	mux.HandleFunc("GET /api/admin/evals/runs/{id}/traces", s.runTraces)
	mux.HandleFunc("GET /api/admin/evals/runs/{id}/evaluations", s.listRunEvaluations)
	mux.HandleFunc("POST /api/admin/evals/runs/{id}/evaluations", s.createRunEvaluation)
	mux.HandleFunc("POST /api/admin/evals/runs/{id}/evaluations/{evaluation}/cancel", s.cancelRunEvaluation)
	mux.HandleFunc("GET /api/admin/models/{id}/experiments", s.aliasExperiments)
}

// tracedDataset reads a dataset the session may read and checks the flag
// for its team; it answers the refusal itself.
func (s *module) tracedDataset(w http.ResponseWriter, r *http.Request, write bool) (store.EvalDataset, consolesession.Session, evaltypes.Scope, bool) {
	if !evaltypes.ExperimentTracesOn(s.Config(r)) {
		s.Problem(w, 404, "feature_disabled", "Experiments as traces (experiment_traces) are disabled")
		return store.EvalDataset{}, consolesession.Session{}, evaltypes.Scope{}, false
	}
	session, scope, ok := s.EvalSession(w, r, write)
	if !ok {
		return store.EvalDataset{}, session, scope, false
	}
	d, err := s.Store().GetDataset(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err == nil && write && !scope.All && !corekit.ContainsString(scope.Teams, d.TeamID) {
		err = store.ErrIdentityNotFound
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return d, session, scope, false
	}
	if !s.sessionExperimentTraces(r, d.TeamID) {
		s.Problem(w, 404, "feature_disabled", "The team's plan does not include experiment_traces")
		return d, session, scope, false
	}
	return d, session, scope, true
}

// datasetWrite is the version a console write of a dataset records: with
// the flag on for its team, who made it, through what and its note.
func (s *module) datasetWrite(r *http.Request, session consolesession.Session, team, source, note string) store.DatasetWrite {
	if !s.sessionExperimentTraces(r, team) {
		return store.DatasetWrite{}
	}
	return store.DatasetWrite{Record: true, Actor: corekit.ConsoleActor(session), Source: source, Note: note}
}

// stampItems sets the provenance a recorded write gives each item.
func stampItems(w store.DatasetWrite, items []store.EvalDatasetItem) {
	if !w.Record {
		return
	}
	for i := range items {
		if items[i].Source == "" {
			items[i].Source = w.Source
		}
		items[i].CreatedBy = corekit.BoundText(w.Actor, 256)
	}
}

func parseInstant(raw string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, raw)
	return t, err == nil
}

func (s *module) datasetVersions(w http.ResponseWriter, r *http.Request) {
	d, _, _, ok := s.tracedDataset(w, r, false)
	if !ok {
		return
	}
	limit := store.MaxDatasetVersions
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > store.MaxDatasetVersions {
			s.Problem(w, 400, "invalid_request", "limit is 1-500")
			return
		}
		limit = n
	}
	versions, total, err := s.Store().DatasetVersions(r.Context(), d.ID, limit)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"dataset_id": d.ID, "versions": versions, "total": total})
}

func (s *module) datasetVersionNote(w http.ResponseWriter, r *http.Request) {
	d, session, _, ok := s.tracedDataset(w, r, true)
	if !ok {
		return
	}
	var in struct {
		At   string `json:"at"`
		Note string `json:"note"`
	}
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	at, valid := parseInstant(in.At)
	if !valid || utf8.RuneCountInString(in.Note) > 500 || strings.ContainsAny(in.Note, "\x00") {
		s.Problem(w, 400, "invalid_request", "at is a version instant (RFC 3339) and note at most 500 characters")
		return
	}
	if err := s.Store().SetDatasetVersionNote(r.Context(), d.ID, at, strings.TrimSpace(in.Note), corekit.ConsoleActor(session)); err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	w.WriteHeader(204)
}

func (s *module) datasetDiff(w http.ResponseWriter, r *http.Request) {
	d, _, _, ok := s.tracedDataset(w, r, false)
	if !ok {
		return
	}
	from, okFrom := parseInstant(r.URL.Query().Get("from"))
	to := time.Time{}
	okTo := true
	if raw := r.URL.Query().Get("to"); raw != "" {
		to, okTo = parseInstant(raw)
	}
	if !okFrom || !okTo || !to.IsZero() && !from.Before(to) {
		s.Problem(w, 400, "invalid_request", "from (RFC 3339) is required and must be before to")
		return
	}
	changes, err := s.Store().DatasetDiff(r.Context(), d.ID, from, to)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	counts := map[string]int{"added": 0, "changed": 0, "removed": 0}
	for _, c := range changes {
		counts[c.Change]++
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"dataset_id": d.ID, "from": from, "to": to, "changes": changes, "summary": counts})
}

func (s *module) datasetItemHistory(w http.ResponseWriter, r *http.Request) {
	d, _, scope, ok := s.tracedDataset(w, r, false)
	if !ok {
		return
	}
	item := r.PathValue("item")
	if !evaltypes.DatasetItemIDPattern.MatchString(item) {
		s.Problem(w, 400, "invalid_request", "item IDs are 1-64 characters: letters, digits, dash, underscore, dot")
		return
	}
	versions, err := s.Store().DatasetItemHistory(r.Context(), d.ID, item)
	if err == nil && len(versions) == 0 {
		err = store.ErrIdentityNotFound
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	runs, err := s.Store().RunsOfItem(r.Context(), d.ID, item, scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"dataset_id": d.ID, "item_id": item, "versions": versions, "runs": runs})
}

func (s *module) restoreDatasetItem(w http.ResponseWriter, r *http.Request) {
	d, session, _, ok := s.tracedDataset(w, r, true)
	if !ok {
		return
	}
	item := r.PathValue("item")
	var in struct {
		ValidFrom string `json:"valid_from"`
	}
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	at, valid := parseInstant(in.ValidFrom)
	if !valid || !evaltypes.DatasetItemIDPattern.MatchString(item) {
		s.Problem(w, 400, "invalid_request", "valid_from names a version of the item (RFC 3339)")
		return
	}
	versions, err := s.Store().DatasetItemHistory(r.Context(), d.ID, item)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	var pick *store.EvalDatasetItem
	for i := range versions {
		if versions[i].ValidFrom.Equal(at) {
			pick = &versions[i]
		}
	}
	if pick == nil {
		s.Problem(w, 404, "not_found", "No such version of this item")
		return
	}
	if pick.ValidTo == nil {
		s.Problem(w, 409, "invalid_state", "This version is the item's current version")
		return
	}
	if field := datasetSchemaViolation(d, pick.Input, pick.ExpectedOutput); field != "" {
		s.Problem(w, 400, "schema_violation", field+" of that version does not match the dataset schema of today")
		return
	}
	note := "restored the version of " + at.UTC().Format(time.RFC3339Nano)
	write := s.datasetWrite(r, session, d.TeamID, "restore", note)
	restored := []store.EvalDatasetItem{{ID: item, Input: pick.Input, ExpectedOutput: pick.ExpectedOutput, Metadata: pick.Metadata, Source: "restore", SourceTraceID: pick.SourceTraceID, SourceSpanID: pick.SourceSpanID}}
	stampItems(write, restored)
	out, err := s.Store().WriteDatasetItems(r.Context(), d.ID, restored, nil, write)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, out[0])
}

// spanRef names one span of a trace.
type spanRef struct {
	TraceID string `json:"trace_id"`
	SpanID  string `json:"span_id"`
}

// datasetItemsFromSpans adds the captured request of each span to the
// dataset: the span names the request; its capture is
// read exactly as Add from captures reads one (sent view, audited, content
// readers only), and the item keeps the span as its source. dry_run
// answers the items without writing them, the preview of the mapping.
func (s *module) datasetItemsFromSpans(w http.ResponseWriter, r *http.Request) {
	d, session, scope, ok := s.tracedDataset(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Spans         []spanRef `json:"spans"`
		IncludeOutput *bool     `json:"include_output"`
		Input         string    `json:"input"`
		DryRun        bool      `json:"dry_run"`
		Note          string    `json:"note"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.Spans) == 0 || len(in.Spans) > 100 {
		s.Problem(w, 400, "invalid_request", "spans takes 1 to 100 {trace_id, span_id}")
		return
	}
	if in.Input != "" && in.Input != "messages" && in.Input != "last_user" {
		s.Problem(w, 400, "invalid_request", "input is messages (the default) or last_user")
		return
	}
	if utf8.RuneCountInString(in.Note) > 500 {
		s.Problem(w, 400, "invalid_request", "note is at most 500 characters")
		return
	}
	if !s.Config(r).Features["span_store"] {
		s.Problem(w, 404, "feature_disabled", "Adding spans to a dataset needs the span store")
		return
	}
	includeOutput := in.IncludeOutput == nil || *in.IncludeOutput
	rctx, err := s.WithEvalReader(r.Context(), s.Config(r), session, s.RequestID(r))
	if err != nil {
		s.Fail(w, r, 503, "storage_unavailable", "Content reader grants unavailable", err)
		return
	}
	items := make([]store.EvalDatasetItem, 0, len(in.Spans))
	seen := map[string]bool{}
	for _, ref := range in.Spans {
		if !telemetry.ValidTraceID(ref.TraceID) || len(ref.SpanID) != 16 {
			s.Problem(w, 400, "invalid_request", "trace_id is 32 and span_id 16 hexadecimal characters")
			return
		}
		// A span ID is unique only within its trace.
		if seen[store.SpanTarget(ref.TraceID, ref.SpanID)] {
			continue
		}
		seen[store.SpanTarget(ref.TraceID, ref.SpanID)] = true
		// Only a span of the dataset's own team names a request whose
		// capture may become its item.
		sp, err := s.ReadStoredSpan(r.Context(), ref.TraceID, ref.SpanID, []string{d.TeamID})
		if errors.Is(err, pgx.ErrNoRows) || err == nil && sp.RequestID == "" {
			s.Problem(w, 404, "not_found", "span "+ref.SpanID+" of the dataset's team, with a request, not found")
			return
		}
		if err != nil {
			s.Fail(w, r, 503, "storage_unavailable", "Span unavailable", err)
			return
		}
		item, err := s.captureDatasetItem(rctx, d, sp.RequestID, includeOutput, scope.All, scope.Teams)
		if !s.captureItemProblem(w, r, sp.RequestID, err) {
			return
		}
		if in.Input == "last_user" {
			item.Input = lastUserInput(item.Input)
		}
		item.ID = "span-" + sp.SpanID
		item.Source, item.SourceTraceID, item.SourceSpanID = "span", sp.TraceID, sp.SpanID
		item.Metadata, _ = json.Marshal(map[string]string{"source": "span", "request_id": sp.RequestID, "trace_id": sp.TraceID, "span_id": sp.SpanID, "model": sp.Model})
		if field := datasetSchemaViolation(d, item.Input, item.ExpectedOutput); field != "" {
			s.Problem(w, 400, "schema_violation", "span "+sp.SpanID+": "+field+" does not match the dataset schema")
			return
		}
		items = append(items, item)
	}
	w.Header().Set("Cache-Control", "no-store")
	if in.DryRun {
		corekit.WriteManagedJSON(w, 200, map[string]any{"added": 0, "items": items, "dry_run": true})
		return
	}
	write := s.datasetWrite(r, session, d.TeamID, "span", in.Note)
	stampItems(write, items)
	saved, err := s.Store().WriteDatasetItems(r.Context(), d.ID, items, nil, write)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"added": len(saved), "items": saved})
}

// captureItemProblem answers the refusal of captureDatasetItem; true when
// there was none.
func (s *module) captureItemProblem(w http.ResponseWriter, r *http.Request, requestID string, err error) bool {
	var schema datasetSchemaError
	var lookup captureLookupError
	switch {
	case err == nil:
		return true
	case errors.Is(err, errCaptureTeam):
		s.Problem(w, 409, "capture_team_mismatch", "capture "+requestID+" belongs to another team than the dataset")
	case errors.Is(err, store.ErrIdentityNotFound), errors.As(err, &lookup):
		s.Problem(w, 404, "not_found", "capture "+requestID+" not found or expired")
	case errors.Is(err, evaltypes.ErrContentForbidden):
		s.Problem(w, 403, "content_read_forbidden", "Importing this team's captured content requires content_sent:read")
	case errors.Is(err, evaltypes.ErrReadNotAudited):
		s.Fail(w, r, 503, "storage_unavailable", "The read could not be recorded in the audit log", err)
	case errors.Is(err, evaltypes.ErrCaptureTruncated), errors.Is(err, evaltypes.ErrCaptureNotForEvaluation):
		s.Problem(w, 409, "capture_unreadable", "capture "+requestID+" cannot be read for evaluation: "+err.Error())
	case errors.As(err, &schema):
		s.Problem(w, 400, "schema_violation", "capture "+requestID+": "+schema.field+" does not match the dataset schema")
	default:
		s.Problem(w, 409, "capture_unreadable", "capture "+requestID+" can no longer be decrypted")
	}
	return false
}

// lastUserInput keeps, of an item's messages, the text of the last user
// message (the input mapping last_user); an input without one is kept.
func lastUserInput(input json.RawMessage) json.RawMessage {
	var wrapped struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(input, &wrapped) != nil {
		return input
	}
	for i := len(wrapped.Messages) - 1; i >= 0; i-- {
		m := wrapped.Messages[i]
		var text string
		if m.Role == "user" && json.Unmarshal(m.Content, &text) == nil && text != "" {
			out, _ := json.Marshal(text)
			return out
		}
	}
	return input
}

// tracedRun reads a run the session may read, with the flag on for its
// team.
func (s *module) tracedRun(w http.ResponseWriter, r *http.Request, write bool) (store.EvalRun, consolesession.Session, evaltypes.Scope, bool) {
	if !evaltypes.ExperimentTracesOn(s.Config(r)) {
		s.Problem(w, 404, "feature_disabled", "Experiments as traces (experiment_traces) are disabled")
		return store.EvalRun{}, consolesession.Session{}, evaltypes.Scope{}, false
	}
	session, scope, ok := s.EvalSession(w, r, write)
	if !ok {
		return store.EvalRun{}, session, scope, false
	}
	run, err := s.Store().GetRun(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err == nil && write && !scope.All && !corekit.ContainsString(scope.Teams, run.TeamID) {
		err = store.ErrIdentityNotFound
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return run, session, scope, false
	}
	if !s.sessionExperimentTraces(r, run.TeamID) {
		s.Problem(w, 404, "feature_disabled", "The team's plan does not include experiment_traces")
		return run, session, scope, false
	}
	return run, session, scope, true
}

// experimentTracesQuery is the trace query that lists a run's item traces.
func experimentTracesQuery(runID string) string {
	return `origin:experiment request_id:"eval.` + runID + `."*`
}

func (s *module) runTraces(w http.ResponseWriter, r *http.Request) {
	run, _, _, ok := s.tracedRun(w, r, false)
	if !ok {
		return
	}
	ids, err := s.Store().RunTraceIDs(r.Context(), run.ID)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"run_id": run.ID, "trace_ids": ids, "query": experimentTracesQuery(run.ID)})
}

func (s *module) aliasExperiments(w http.ResponseWriter, r *http.Request) {
	c := s.Config(r)
	if !c.Features[evaltypes.AliasEvaluatorUsageFlag] || !evaltypes.ExperimentTracesOn(c) {
		s.Problem(w, 404, "feature_disabled", "Experiments by alias need alias_evaluator_usage and experiment_traces")
		return
	}
	_, scope, ok := s.EvalSession(w, r, false)
	if !ok {
		return
	}
	alias := r.PathValue("id")
	if alias == "" || len(alias) > 256 {
		s.Problem(w, 400, "invalid_model", "Invalid model ID")
		return
	}
	items, err := s.Store().ExperimentsByAlias(r.Context(), scope.All, scope.Teams, alias, evaltypes.MaxAliasEvaluators)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	// Only the runs of teams whose plan has the flag; truncated is the
	// store's answer, before that filter.
	truncated := len(items) > evaltypes.MaxAliasEvaluators
	shown := items[:0]
	for _, e := range items {
		if s.sessionExperimentTraces(r, e.TeamID) {
			shown = append(shown, e)
		}
	}
	if truncated {
		shown = shown[:evaltypes.MaxAliasEvaluators]
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"model": alias, "experiments": shown, "count": len(shown), "truncated": truncated})
}

// --- run evaluations ---

const maxRunEvaluators = 10

// runEvaluationEstimate is what a run evaluation will do before it runs:
// how many items and judge calls, and an estimate of the judge spend from
// each evaluator's average judge cost of the last 7 days in the ledger
// (unknown for an evaluator without priced history).
type runEvaluationEstimate struct {
	Items        int                          `json:"items"`
	JudgeCalls   int                          `json:"judge_calls"`
	CodeChecks   int                          `json:"code_checks"`
	EstimatedUSD *string                      `json:"estimated_usd,omitempty"`
	State        string                       `json:"state"`
	Evaluators   []runEvaluationEvaluatorCost `json:"evaluators"`
}

type runEvaluationEvaluatorCost struct {
	ID              string  `json:"id"`
	Name            string  `json:"name"`
	Version         int64   `json:"version"`
	Type            string  `json:"type"`
	AverageUSD      *string `json:"average_usd,omitempty"`
	HistoryRequests int     `json:"history_requests"`
}

func (s *module) createRunEvaluation(w http.ResponseWriter, r *http.Request) {
	run, session, scope, ok := s.tracedRun(w, r, true)
	if !ok {
		return
	}
	var in struct {
		EvaluatorIDs []string `json:"evaluator_ids"`
		ItemIDs      []string `json:"item_ids"`
		DryRun       bool     `json:"dry_run"`
	}
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	if len(in.EvaluatorIDs) == 0 || len(in.EvaluatorIDs) > maxRunEvaluators || len(in.ItemIDs) > 2000 {
		s.Problem(w, 400, "invalid_request", "evaluator_ids takes 1-10 evaluators and item_ids at most 2000 items")
		return
	}
	if run.Status != "completed" && run.Status != "failed" && run.Status != "canceled" {
		s.Problem(w, 409, "invalid_state", "Evaluate a run again once it has finished")
		return
	}
	if run.SuiteID != "" {
		// A suite run's results are its verdict: run the suite again.
		s.Problem(w, 409, "invalid_state", "A suite run is not evaluated again; run the suite again")
		return
	}
	c := s.Config(r)
	snapshot := []runEvaluator{}
	seen := map[string]bool{}
	for _, id := range in.EvaluatorIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		ev, err := s.Store().GetEvaluator(r.Context(), id, scope.All, scope.Teams)
		if err == nil && ev.TeamID != run.TeamID {
			err = store.ErrIdentityNotFound
		}
		if err != nil {
			s.EvalProblem(w, r, err)
			return
		}
		out, err := validateEvaluator(c, ev)
		if err != nil {
			s.Problem(w, 400, "invalid_evaluator", ev.Name+": "+err.Error())
			return
		}
		if isJSEvaluator(ev) && !s.sessionCodeEvaluators(r, ev.TeamID) {
			s.Problem(w, 400, "invalid_evaluator", ev.Name+": the team's plan does not include code_evaluators")
			return
		}
		messages, _ := decodeJudgeMessages(ev.Messages)
		if paths := pathVariables(judgeText(ev.Prompt, messages)); len(paths) > 0 {
			s.Problem(w, 400, "invalid_evaluator", ev.Name+": the prompt reads {{"+paths[0]+"}}, which exists on live traffic only; an experiment judges dataset items")
			return
		}
		snapshot = append(snapshot, runEvaluator{EvalEvaluator: ev, OutputDef: out})
	}
	items, err := s.Store().RunItems(r.Context(), run.ID)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	wanted := map[string]bool{}
	for _, id := range in.ItemIDs {
		wanted[id] = true
	}
	judged := []string{}
	for _, it := range items {
		if it.Status == "completed" && (len(wanted) == 0 || wanted[it.ItemID]) {
			judged = append(judged, it.ItemID)
		}
	}
	if len(judged) == 0 {
		s.Problem(w, 400, "invalid_request", "the run has no completed item to judge among those chosen")
		return
	}
	estimate := s.estimateRunEvaluation(r.Context(), snapshot, len(judged))
	if in.DryRun {
		corekit.WriteManagedJSON(w, 200, map[string]any{"run_id": run.ID, "estimate": estimate})
		return
	}
	raw, _ := json.Marshal(snapshot)
	organization, err := s.RecordedOrganization(r.Context(), run.TeamID)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	itemFilter := []string(nil)
	if len(wanted) > 0 {
		itemFilter = judged
	}
	ev, err := s.Store().CreateRunEvaluation(r.Context(), store.RunEvaluation{ID: evaltypes.EvalID("reval"), RunID: run.ID, TeamID: run.TeamID, OrganizationID: organization, Evaluators: raw, Items: itemFilter, Total: len(judged), CreatedBy: corekit.ConsoleActor(session)}, corekit.ConsoleActor(session), s.RequestID(r))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	s.StartWork(s.runEvaluationWork(), ev.ID, false)
	corekit.WriteManagedJSON(w, 201, map[string]any{"evaluation": ev, "estimate": estimate})
}

// estimateRunEvaluation prices a run evaluation before it runs.
func (s *module) estimateRunEvaluation(ctx context.Context, evaluators []runEvaluator, items int) runEvaluationEstimate {
	out := runEvaluationEstimate{Items: items, State: "known", Evaluators: []runEvaluationEvaluatorCost{}}
	ids := []string{}
	for _, ev := range evaluators {
		ids = append(ids, ev.ID)
	}
	history, err := s.Store().EvaluatorLedgerCosts(ctx, ids, time.Now().Add(-7*24*time.Hour))
	if err != nil {
		s.Log().WarnContext(ctx, "run_evaluation_estimate_unavailable", "error", err)
		history = map[string]store.JudgeRunCost{}
	}
	total, priced := 0.0, false
	for _, ev := range evaluators {
		row := runEvaluationEvaluatorCost{ID: ev.ID, Name: ev.Name, Version: ev.Version, Type: s.evaluatorType(ev.EvalEvaluator)}
		if row.Type == "code" {
			out.CodeChecks += items
			out.Evaluators = append(out.Evaluators, row)
			continue
		}
		out.JudgeCalls += items
		h := history[ev.ID]
		row.HistoryRequests = h.Requests
		known, perr := strconv.ParseFloat(h.KnownUSD, 64)
		if h.Requests > 0 && h.State == "known" && perr == nil {
			avg := known / float64(h.Requests)
			text := strconv.FormatFloat(avg, 'f', 8, 64)
			row.AverageUSD = &text
			total += avg * float64(items)
			priced = true
		} else {
			out.State = "unknown"
		}
		out.Evaluators = append(out.Evaluators, row)
	}
	if out.JudgeCalls == 0 {
		zero := "0"
		out.EstimatedUSD = &zero
		return out
	}
	if priced {
		text := strconv.FormatFloat(total, 'f', 8, 64)
		out.EstimatedUSD = &text
		if out.State == "unknown" {
			out.State = "partial"
		}
	}
	return out
}

func (s *module) listRunEvaluations(w http.ResponseWriter, r *http.Request) {
	run, _, scope, ok := s.tracedRun(w, r, false)
	if !ok {
		return
	}
	list, err := s.Store().RunEvaluations(r.Context(), run.ID, scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	for i := range list {
		list[i].Evaluators = evaluatorSummaries(list[i].Evaluators)
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"run_id": run.ID, "evaluations": list})
}

// evaluatorSummaries keeps of an evaluator snapshot what a list shows: no
// judge prompt.
func evaluatorSummaries(raw json.RawMessage) json.RawMessage {
	var list []runEvaluator
	if json.Unmarshal(raw, &list) != nil {
		return json.RawMessage(`[]`)
	}
	out := make([]map[string]any, 0, len(list))
	for _, ev := range list {
		out = append(out, map[string]any{"id": ev.ID, "name": ev.Name, "version": ev.Version, "judge_model": ev.JudgeModel})
	}
	b, _ := json.Marshal(out)
	return b
}

func (s *module) cancelRunEvaluation(w http.ResponseWriter, r *http.Request) {
	run, _, scope, ok := s.tracedRun(w, r, true)
	if !ok {
		return
	}
	ev, err := s.Store().GetRunEvaluation(r.Context(), r.PathValue("evaluation"), scope.All, scope.Teams)
	if err == nil && ev.RunID != run.ID {
		err = store.ErrIdentityNotFound
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	if err := s.Store().SetRunEvaluationStatus(r.Context(), ev.ID, "canceled", ""); err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	s.CancelLocalWork(ev.ID)
	w.WriteHeader(204)
}

func (s *module) runEvaluationWork() eehooks.LeasedWork {
	return eehooks.LeasedWork{Kind: "eval_run_evaluation", Claim: s.Store().ClaimRunEvaluation, Renew: s.Store().RenewRunEvaluationLease, Release: s.Store().ReleaseRunEvaluationLease, Execute: s.executeRunEvaluation,
		Fail: func(ctx context.Context, id, reason string) error {
			return s.Store().SetRunEvaluationStatus(ctx, id, "failed", reason)
		}}
}

// executeRunEvaluation judges the chosen completed items of a past run
// with the evaluation's evaluators. A result keeps the deterministic ID of
// its run, item and evaluator: it replaces the earlier result of that
// evaluator, so the item has one valid result per evaluator afterwards. A
// traced run's judges nest in the item's trace.
func (s *module) executeRunEvaluation(ctx context.Context, id string) error {
	ev, err := s.Store().GetRunEvaluation(ctx, id, true, nil)
	if err != nil {
		return err
	}
	run, err := s.Store().GetRun(ctx, ev.RunID, true, nil)
	if err != nil {
		return err
	}
	var evaluators []runEvaluator
	if err := json.Unmarshal(ev.Evaluators, &evaluators); err != nil {
		return errors.New("run evaluation evaluators are unreadable")
	}
	if err := s.Store().SetRunEvaluationStatus(ctx, id, "running", ""); err != nil {
		return err
	}
	items, err := s.Store().RunItems(ctx, run.ID)
	if err != nil {
		return err
	}
	wanted := map[string]bool{}
	for _, it := range ev.Items {
		wanted[it] = true
	}
	// A resumed evaluation counts every chosen item again and judges only
	// the pairs no earlier attempt of it wrote: a judge call is paid once.
	if err := s.Store().ResetRunEvaluationProgress(ctx, id); err != nil {
		return err
	}
	for _, it := range items {
		if it.Status != "completed" || len(wanted) > 0 && !wanted[it.ItemID] {
			continue
		}
		if s.Stopping() {
			return evaltypes.ErrWorkInterrupted
		}
		if ctx.Err() != nil {
			return nil
		}
		failed := false
		for _, e := range evaluators {
			if judgedBy(it, run, e, ev.ID) {
				continue
			}
			if !s.judgeRunItem(ctx, run, e, it, ev.ID) {
				failed = true
			}
		}
		_ = s.Store().CountRunEvaluationItem(context.WithoutCancel(ctx), id, failed)
	}
	if ctx.Err() != nil {
		return nil
	}
	snaps := make([]json.RawMessage, 0, len(evaluators))
	for _, e := range evaluators {
		raw, _ := json.Marshal(e)
		snaps = append(snaps, raw)
	}
	if err := s.Store().MergeRunEvaluators(context.WithoutCancel(ctx), run.ID, snaps); err != nil {
		return err
	}
	return s.Store().SetRunEvaluationStatus(context.WithoutCancel(ctx), id, "completed", "")
}

// judgedBy reports whether the item already holds the evaluator's result
// from this run evaluation (an earlier attempt of it, before a restart):
// its judge request carries the evaluation's suffix.
func judgedBy(item store.EvalRunItem, run store.EvalRun, ev runEvaluator, evaluationID string) bool {
	id := runItemScore(run, item.ItemID, ev, judgeVerdict{}).ID
	marker := ".judge." + ev.ID + ".r" + evaluationSuffix(evaluationID)
	for _, sc := range item.Scores {
		if sc.ID == id && strings.Contains(sc.JudgeRequestID, marker) {
			return true
		}
	}
	return false
}

// evaluationSuffix is the part of a run evaluation's ID its judge requests
// carry (12 hexadecimal characters).
func evaluationSuffix(evaluationID string) string {
	suffix := strings.TrimPrefix(evaluationID, "reval_")
	if len(suffix) > 12 {
		suffix = suffix[:12]
	}
	return suffix
}

// judgeRunItem judges one stored run item with one evaluator and writes
// the result, as the run's own judges do; false when the judgement failed.
// Its judge requests are <item request>.judge.<evaluator>.r<evaluation>,
// apart from the run's first judge of the same evaluator.
func (s *module) judgeRunItem(ctx context.Context, run store.EvalRun, ev runEvaluator, item store.EvalRunItem, evaluationID string) bool {
	requestID := item.RequestID
	if requestID == "" {
		requestID = "eval." + run.ID + "." + item.ItemID
	}
	// A run evaluation's judges carry its suffix; a remote item's first
	// judges (no evaluation) use the plain judge request ID.
	judgeBase := requestID + ".judge." + ev.ID
	if evaluationID != "" {
		judgeBase += ".r" + evaluationSuffix(evaluationID)
	}
	callCtx := s.WithInternalCustomer(ctx, run.TeamID, store.CustomerIdentity{Org: run.CustomerOrg, Team: run.CustomerTeam, Member: run.CustomerMember}, "")
	var judgeCtx context.Context
	var judged *judgeRun
	if run.Traced && item.TraceID != "" {
		judgeCtx, judged = s.startNestedJudgeRun(callCtx, run.TeamID, "eval:"+run.ID, item.TraceID, item.SpanID)
	} else {
		judgeCtx, judged = s.startJudgeRun(callCtx, run.TeamID, "eval:"+run.ID)
	}
	verdict, err := s.judge(judgeCtx, ev.EvalEvaluator, ev.OutputDef, judgeSources{Input: item.Input, Output: item.Output, Expected: item.Expected, Metadata: item.Metadata}, "eval:"+run.ID, judgeBase)
	s.finishJudgeRun(ctx, judged)
	results, _ := s.teamResultsOn(ctx, run.TeamID)
	if err != nil {
		s.Log().WarnContext(ctx, "eval_judge_failed", "run", run.ID, "item", item.ItemID, "evaluator", ev.ID, "error", err)
		if !results {
			return false
		}
	}
	score := runItemScore(run, item.ItemID, ev, verdict)
	failedReason := ""
	if results {
		if err != nil {
			status, reason := judgeFailureReason(err)
			applyFailure(&score, ev.EvalEvaluator, ev.OutputDef, status, reason, err.Error())
			failedReason = reason
		} else {
			applyVerdict(&score, ev.EvalEvaluator, ev.OutputDef, verdict)
		}
		judged.stamp(&score)
	}
	if run.Traced && item.TraceID != "" {
		score.TraceID, score.SpanID = item.TraceID, item.SpanID
	}
	stored := score
	if werr := s.PersistResult(ctx, func(ctx context.Context) error {
		out, err := s.writeJudgeResult(ctx, score, nil)
		if err == nil {
			stored = out
		}
		return err
	}); werr != nil {
		s.Log().ErrorContext(ctx, "eval_score_failed", "run", run.ID, "item", item.ItemID, "evaluator", ev.ID, "error", werr)
		return false
	}
	if failedReason != "" {
		s.alertEvaluatorHealth(ctx, s.Running(), ev.EvalEvaluator, "degraded", failedReason)
	}
	if judged != nil {
		s.recordJudgeSpan(ctx, judged, ev.EvalEvaluator, stored, "evaluation")
	}
	return err == nil
}

// --- experiment finished ---

// experimentFinished records the experiment_finished event of a run that
// just reached a final state, once per run, for a team with the flag: the
// run, its dataset version, each evaluator's mean and pass rate, the item
// counts and the duration, with the run's team and organization. It is
// stored when an enabled channel subscribes to it and matched against the
// realtime alert rules of the experiments signal.
func (s *module) experimentFinished(ctx context.Context, runID string) {
	if s.Store() == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	run, err := s.Store().GetRun(ctx, runID, true, nil)
	if err != nil || run.FinishedAt == nil || !s.teamExperimentTraces(ctx, run.TeamID) {
		return
	}
	version, _ := s.Store().DatasetVersionNumber(ctx, run.DatasetID, run.DatasetAsOf)
	organization, _, _ := s.Store().RunOrganization(ctx, run.TeamID, run.ID)
	detail := map[string]string{
		"run_id": run.ID, "name": corekit.BoundText(run.Name, 120), "team": run.TeamID, "organization": organization, "status": run.Status,
		"dataset_id": run.DatasetID, "dataset_as_of": run.DatasetAsOf.UTC().Format(time.RFC3339Nano), "dataset_version": strconv.Itoa(version),
		"model": corekit.BoundText(run.Model, 120), "items": strconv.Itoa(run.Total), "done": strconv.Itoa(run.Done), "failed": strconv.Itoa(run.Failed),
		"duration_ms": strconv.FormatInt(run.FinishedAt.Sub(run.CreatedAt).Milliseconds(), 10),
		"scores":      runScoreText(run.ScoreAggregates),
	}
	if run.PromptID != "" {
		detail["prompt_id"], detail["prompt_revision"] = run.PromptID, strconv.Itoa(run.PromptRevision)
	}
	if run.SuiteID != "" {
		detail["suite_id"] = run.SuiteID
		if eehooks.SuiteRunVerdict != nil {
			if verdict, err := eehooks.SuiteRunVerdict(ctx, s, run); err == nil {
				detail["verdict"] = verdict
			}
		}
	}
	boundExperimentDetail(detail)
	stored := ""
	if s.experimentFinishedSubscribed() {
		id, recorded, err := s.Store().RecordExperimentFinished(ctx, run.ID, detail)
		switch {
		case err != nil:
			// The channels miss it; the rules and the log still see it.
			s.Log().WarnContext(ctx, "experiment_finished_not_recorded", "run", run.ID, "error", err)
		case !recorded:
			return
		default:
			stored = id
		}
	}
	if !s.experimentFinishedOnce(run.ID) {
		return
	}
	s.Log().InfoContext(ctx, "experiment_finished", "run", run.ID, "team_id", run.TeamID, "organization_id", organization, "status", run.Status, "alert_event_id", stored)
	s.ObserveAlertExperimentEvent(detail)
}

// maxExperimentDetail keeps an experiment_finished detail under the alert
// event's 2048-byte bound as the database measures it (jsonb text, which
// adds a space after each colon and comma).
const maxExperimentDetail = 1900

// boundExperimentDetail shortens the scores, then the name and the model,
// until the detail fits.
func boundExperimentDetail(d map[string]string) {
	size := func() int {
		b, _ := json.Marshal(d)
		return len(b) + 2*len(d)
	}
	for _, k := range []string{"scores", "name", "model", "organization"} {
		for size() > maxExperimentDetail && d[k] != "" {
			v := []rune(d[k])
			cut := len(v) - max(len(v)/4, 16)
			if cut <= 0 {
				delete(d, k)
				break
			}
			d[k] = string(v[:cut]) + "…"
		}
	}
}

// experimentFinishedOnce keeps one process from reporting a run twice when
// no channel stores the event (the stored event is deduplicated by the
// database).
func (s *module) experimentFinishedOnce(runID string) bool {
	s.st().finishedMu.Lock()
	defer s.st().finishedMu.Unlock()
	if s.st().finishedRuns == nil {
		s.st().finishedRuns = map[string]bool{}
	}
	if s.st().finishedRuns[runID] {
		return false
	}
	if len(s.st().finishedRuns) > 10000 {
		s.st().finishedRuns = map[string]bool{}
	}
	s.st().finishedRuns[runID] = true
	return true
}

func (s *module) experimentFinishedSubscribed() bool {
	c := s.Running()
	if !c.Features["alert_channels"] {
		return false
	}
	for _, ch := range c.Alerting.Channels {
		if ch.Disabled {
			continue
		}
		for _, e := range ch.Events {
			if e == store.ExperimentFinishedEvent {
				return true
			}
		}
	}
	return false
}

// runScoreText is the evaluators' figures of a finished run, bounded for
// the alert event: "name mean 0.75 pass 3/4; …".
func runScoreText(raw json.RawMessage) string {
	var aggs map[string]struct {
		Avg      *float64       `json:"avg"`
		Count    int            `json:"count"`
		Passed   int            `json:"passed"`
		Assessed int            `json:"assessed"`
		Labels   map[string]int `json:"labels"`
	}
	if json.Unmarshal(raw, &aggs) != nil {
		return ""
	}
	names := make([]string, 0, len(aggs))
	for n := range aggs {
		names = append(names, n)
	}
	sort.Strings(names)
	parts := []string{}
	for _, n := range names {
		a := aggs[n]
		p := n
		if a.Avg != nil {
			p += " mean " + strconv.FormatFloat(*a.Avg, 'f', 3, 64)
		}
		if a.Assessed > 0 {
			p += fmt.Sprintf(" pass %d/%d", a.Passed, a.Assessed)
		}
		p += fmt.Sprintf(" (%d results)", a.Count)
		parts = append(parts, p)
	}
	return corekit.BoundText(strings.Join(parts, "; "), 900)
}

// experimentMark is the join key of one run item's model call.
func experimentMark(run store.EvalRun, item store.EvalRunItem) *evaltypes.ExperimentItemMark {
	m := &evaltypes.ExperimentItemMark{Run: run.ID, Dataset: run.DatasetID, Item: datasetItemOf(item.ItemID), DatasetAsOf: run.DatasetAsOf.UTC().Format(time.RFC3339Nano), Suite: run.SuiteID}
	if item.ItemVersion != nil {
		m.ItemVersion = item.ItemVersion.UTC().Format(time.RFC3339Nano)
	}
	if _, _, _, ok := telemetry.ParseTraceparent(run.CallerTraceparent); ok {
		m.CITraceparent = run.CallerTraceparent
	}
	return m
}

// datasetItemOf is the dataset item of a run item: a suite trial is
// "<item>:t<n>" (a colon never appears in a dataset item ID).
func datasetItemOf(runItem string) string {
	if i := strings.LastIndex(runItem, ":t"); i > 0 {
		return runItem[:i]
	}
	return runItem
}

// experimentOfTrace names the run item an experiment trace is, for a
// reader of the run's team with the flag: only a trace whose
// spans include an experiment request is looked up.
func (s *module) experimentOfTrace(r *http.Request, teams []string, traceID, traceTeam string, spans []store.SpanRow) *store.ExperimentOfTrace {
	if !evaltypes.ExperimentTracesOn(s.Config(r)) {
		return nil
	}
	found := false
	for _, sp := range spans {
		found = found || (sp.Kind == store.SpanKindRequest || sp.Kind == store.SpanKindApp) && sp.Origin == "experiment"
	}
	// An agent evaluation's trial is a trace of the team's own
	// calls (origin app), recorded on its run item by the runner.
	if !found && !evaltypes.AgentEvaluationsOn(s.Config(r)) {
		return nil
	}
	x, err := s.Store().ExperimentOfTrace(r.Context(), traceID, teams == nil, teams)
	if err != nil {
		if !errors.Is(err, store.ErrIdentityNotFound) {
			s.Log().WarnContext(r.Context(), "trace_experiment_unavailable", "trace_id", traceID, "error", err)
		}
		return nil
	}
	// A trial's trace is named by the client that recorded it: it is that
	// run's item only when the trace's spans are the run team's own.
	if !found && traceTeam != x.TeamID {
		return nil
	}
	if !s.sessionExperimentTraces(r, x.TeamID) {
		return nil
	}
	// The expected output is dataset content: shown to readers of the
	// team's evaluations, as the run's items are.
	if session, _ := s.ReadSession(r); !s.EffectivePermissions(session)["evals:read"] {
		x.Expected = nil
	}
	return &x
}

// experimentPrecheck answers a run's dry run: how many
// items render with the prompt's variables, the ones that do not (they
// would fail without calling the model), and the judges' estimate.
func (s *module) experimentPrecheck(w http.ResponseWriter, r *http.Request, c *config.Config, team, promptID string, revision int, items []store.EvalDatasetItem, evaluators []runEvaluator) {
	var prompt *config.PromptDefinition
	if promptID != "" {
		p, _, err := s.teamPrompt(r.Context(), c, team, promptID, revision)
		if err != nil {
			s.Problem(w, 400, "invalid_request", "prompt not available for this team")
			return
		}
		prompt = &p
	}
	type bad struct {
		ItemID string `json:"item_id"`
		Error  string `json:"error"`
	}
	invalid := []bad{}
	valid := 0
	for _, it := range items {
		if _, err := runMessages(prompt, it.Input); err != nil {
			if len(invalid) < 50 {
				invalid = append(invalid, bad{ItemID: it.ID, Error: corekit.BoundText(err.Error(), 300)})
			}
			continue
		}
		valid++
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"items": len(items), "valid": valid, "invalid": invalid, "judge_estimate": s.estimateRunEvaluation(r.Context(), evaluators, valid)})
}
