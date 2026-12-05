package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// The trace explorer's API (trace_explorer): the trace list and
// the span list over one query, their facets, the query's field catalogue
// and the Logs tab of a span or trace. Reads follow the trace reads of the
// span store: logs:read and, for team-scoped roles, live membership applied
// in SQL before any bound, count or page, on whichever engine holds the
// spans. What a reader may not see on a span (tags, session, end user,
// cost) is hidden from the rows and refused as a filter, so a filter never
// answers what a column would not. Captured content appears only through
// contentAccessFor.

const traceExplorerFlag = "trace_explorer"

func (s *Server) traceExplorerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/traces", s.listTraces)
	mux.HandleFunc("GET /api/admin/traces/facets", s.traceFacets)
	mux.HandleFunc("GET /api/admin/traces/fields", s.traceFields)
	mux.HandleFunc("GET /api/admin/traces/chart", s.traceChart)
	mux.HandleFunc("GET /api/admin/traces/tools", s.traceTools)
	mux.HandleFunc("GET /api/admin/traces/{trace_id}/configuration", s.traceConfiguration)
	for _, route := range eehooks.ReplayRoutes {
		mux.HandleFunc(route.Pattern, route.Handler(serverHost{s}))
	}
	mux.HandleFunc("GET /api/admin/traces/{trace_id}/records", s.traceRecords)
}

// explorerReady gates the explorer: the trace reads' gate and its own flag.
func (s *Server) explorerReady(w http.ResponseWriter, r *http.Request) (adminSession, []string, bool) {
	session, teams, ok := s.spanReadReady(w, r)
	if !ok {
		return session, nil, false
	}
	if !s.current(r).Features[traceExplorerFlag] {
		problem(w, 404, "feature_disabled", "Trace explorer is disabled")
		return session, nil, false
	}
	return session, teams, true
}

// explorerQuery is a parsed list or facet request.
type explorerQuery struct {
	query     store.TraceQuery
	lens      string
	raw       string
	truncated bool
	vis       queryVisibility
	// full: the whole language is on (trace_query).
	full bool
	// resolved says what resolving the query's terms left out.
	resolved queryResolution
}

const (
	explorerDefaultRange = 24 * time.Hour
	explorerMaxRange     = 92 * 24 * time.Hour
)

// explorerRequest reads scope, q, from, to, cursor and limit, resolves the
// evaluation terms and answers 400 itself.
func (s *Server) explorerRequest(w http.ResponseWriter, r *http.Request, session adminSession, teams []string) (explorerQuery, bool) {
	scope := r.URL.Query().Get("scope")
	if scope == "" {
		scope = store.TraceScopeTraces
	}
	if scope != store.TraceScopeTraces && scope != store.TraceScopeSpans {
		problem(w, 400, "invalid_request", "scope must be traces or spans")
		return explorerQuery{}, false
	}
	return s.explorerRequestIn(w, r, session, teams, scope)
}

// explorerRequestIn is explorerRequest for a scope the route fixes (the
// sessions and end users lists).
func (s *Server) explorerRequestIn(w http.ResponseWriter, r *http.Request, session adminSession, teams []string, scope string) (explorerQuery, bool) {
	var out explorerQuery
	v := r.URL.Query()
	out.lens = v.Get("lens")
	if out.lens == "" {
		out.lens = "overview"
	}
	if out.lens != "overview" && out.lens != "evaluations" && out.lens != "feedback" {
		problem(w, 400, "invalid_request", "lens must be overview, evaluations or feedback")
		return out, false
	}
	to := time.Now().UTC()
	if raw := v.Get("to"); raw != "" {
		t, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			problem(w, 400, "invalid_range", "to must be an RFC 3339 time")
			return out, false
		}
		to = t.UTC()
	}
	from := to.Add(-explorerDefaultRange)
	if raw := v.Get("from"); raw != "" {
		t, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			problem(w, 400, "invalid_range", "from must be an RFC 3339 time")
			return out, false
		}
		from = t.UTC()
	}
	if !from.Before(to) || to.Sub(from) > explorerMaxRange {
		problem(w, 400, "invalid_range", "from must be before to, at most 92 days apart")
		return out, false
	}
	limit := 50
	if raw := v.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			problem(w, 400, "invalid_request", "limit must be 1 to 200")
			return out, false
		}
		limit = n
	}
	out.full = s.current(r).Features[corekit.TraceQueryFlag]
	var resultTeams []string
	out.vis, resultTeams = s.queryVisibilityFor(r, session, scope, teams)
	out.raw = v.Get("q")
	parsed, err := corekit.ParseTraceQuery(scope, out.raw, out.vis, out.full)
	if err != nil {
		problem(w, 400, "invalid_query", err.Error())
		return out, false
	}
	switch v.Get("internal") {
	case "", "true":
	case "false":
		// The console's list leaves the gateway's own calls out (judges,
		// helpers) as a separate filter: the reader's query is parsed and
		// bounded as written, never rewritten.
		if scope == store.TraceScopeTraces || scope == store.TraceScopeSpans {
			hide, err := corekit.ParseTraceQuery(scope, internalCallsExclusion, out.vis, false)
			if err != nil {
				s.failAs(w, r, "trace_explorer_failed", 500, "internal_error", "The internal-calls filter could not be applied", err)
				return out, false
			}
			parsed = querylang.And(parsed, hide)
		}
	default:
		problem(w, 400, "invalid_request", "internal must be true or false")
		return out, false
	}
	out.query = store.TraceQuery{Scope: scope, Teams: teams, From: from, To: to, Limit: limit}
	if raw := v.Get("cursor"); raw != "" {
		c, err := store.ParseTraceCursor(raw)
		if err != nil {
			problem(w, 400, "invalid_request", "cursor is not one this endpoint returned")
			return out, false
		}
		out.query.After = c
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	out.query.Expr, out.resolved, err = s.resolveQuery(ctx, scope, parsed, queryReader{request: r, session: session, teams: teams, resultTeams: resultTeams}, from, to)
	if err != nil {
		s.explorerFailure(w, r, err)
		return out, false
	}
	out.truncated = out.resolved.EvaluationTruncated
	return out, true
}

// explorerFailure answers a failed read: the analytics store's own class,
// a deadline as a request to narrow the range, else storage.
func (s *Server) explorerFailure(w http.ResponseWriter, r *http.Request, err error) {
	var qerr *traceQueryError
	switch {
	case errors.As(err, &qerr), errors.Is(err, store.ErrTraceQuery):
		problem(w, 400, "invalid_query", strings.TrimPrefix(err.Error(), store.ErrTraceQuery.Error()+": "))
	case errors.Is(err, context.DeadlineExceeded) && r.Context().Err() == nil:
		s.failAs(w, r, "trace_explorer_timeout", 503, "query_timeout", "The query took too long; choose a shorter time range or add a filter", err)
	case evaltypes.IsCopyReadError(err):
		s.failAs(w, r, "trace_explorer_failed", 503, "analytics_store_unavailable", "Traces unavailable: the analytics store could not be read", err)
	default:
		s.failAs(w, r, "trace_explorer_failed", 503, "storage_unavailable", "Traces unavailable", err)
	}
}

// rowEvaluation is a result on a list row: what the badge and its popover
// show, never the reasoning.
type rowEvaluation struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Source     string   `json:"source"`
	Scope      string   `json:"scope,omitempty"`
	SpanID     string   `json:"span_id,omitempty"`
	Assessment string   `json:"assessment,omitempty"`
	Status     string   `json:"status,omitempty"`
	MetricType string   `json:"metric_type,omitempty"`
	Value      *float64 `json:"value,omitempty"`
	Label      string   `json:"string_value,omitempty"`
}

// rowEvaluations counts a row's results and lists the first of them.
type rowEvaluations struct {
	Failed  int `json:"failed"`
	Passed  int `json:"passed"`
	Neutral int `json:"neutral"`
	Pending int `json:"pending"`
	Errors  int `json:"errors"`
	// Skipped counts results that could not judge (no captured content),
	// so a badge can say so even past the listed results.
	Skipped int             `json:"skipped,omitempty"`
	Results []rowEvaluation `json:"results"`
	More    int             `json:"more,omitempty"`
}

const rowEvaluationLimit = 24

func (e *rowEvaluations) add(res store.EvalScore) {
	switch {
	case res.Status == "pending":
		e.Pending++
	case res.Status == "error":
		e.Errors++
	case res.Status == "skipped":
		e.Skipped++
	case res.Assessment == "fail":
		e.Failed++
	case res.Assessment == "pass":
		e.Passed++
	default:
		e.Neutral++
	}
	if len(e.Results) >= rowEvaluationLimit {
		e.More++
		return
	}
	e.Results = append(e.Results, rowEvaluation{ID: res.ID, Name: res.Name, Source: res.Source, Scope: res.Scope, SpanID: res.SpanID, Assessment: res.Assessment, Status: res.Status, MetricType: res.MetricType, Value: res.Value, Label: res.StringVal})
}

// internalCallsExclusion leaves out the gateway's own calls: its judges
// (origin evaluation) and its helpers (origin helper).
const internalCallsExclusion = "-origin:evaluation -origin:helper"

// rowContent is the first input and the answer of a row's request, cut to
// two lines' worth, for a reader of the sent view of its team.
type rowContent struct {
	Input  string `json:"input,omitempty"`
	Output string `json:"output,omitempty"`
	// State is shown, not_captured, or withheld (captured, and the
	// reader's permissions cover its metadata only).
	State string `json:"state"`
}

type traceListItem struct {
	store.TraceListRow
	DurationUS  int64           `json:"duration_us"`
	Comments    int             `json:"comments,omitempty"`
	Evaluations *rowEvaluations `json:"evaluations,omitempty"`
	Content     *rowContent     `json:"content,omitempty"`
}

type spanListItem struct {
	store.SpanRow
	TeamID      string          `json:"team_id"`
	Comments    int             `json:"comments,omitempty"`
	Evaluations *rowEvaluations `json:"evaluations,omitempty"`
	Content     *rowContent     `json:"content,omitempty"`
}

// pageResultLimit bounds the results read for one page's rows; a page
// that reaches it says so (evaluations_truncated).
const pageResultLimit = 1000

// pageResults reads the results of a page's traces from both engines, at
// most pageResultLimit (the newest), for a reader who may see results.
func (s *Server) pageResults(r *http.Request, session adminSession, teams, traceIDs []string) ([]store.EvalScore, error) {
	teams, ok := s.resultReaderTeams(r, session, teams)
	if !ok || len(traceIDs) == 0 {
		return nil, nil
	}
	rows, err := s.listResults(r.Context(), store.EvaluationFilter{All: teams == nil, Teams: teams, TraceIDs: traceIDs, Limit: pageResultLimit})
	if err != nil {
		return nil, err
	}
	hide := s.judgeFieldHider(r, session)
	for i := range rows {
		hide(&rows[i])
	}
	return rows, nil
}

func (s *Server) listTraces(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.explorerReady(w, r)
	if !ok {
		return
	}
	eq, ok := s.explorerRequest(w, r, session, teams)
	if !ok {
		return
	}
	withContent := r.URL.Query().Get("content") == "true"
	// fields chooses what each row carries beside its core:
	// cost, evaluations (the badge and the first results), content (the
	// preview, as content=true). Without it a row has cost and
	// evaluations, as before. A lighter page skips the read it leaves out.
	wantCost, wantEvaluations := true, true
	if raw := r.URL.Query().Get("fields"); raw != "" {
		wantCost, wantEvaluations = false, false
		for _, name := range strings.Split(raw, ",") {
			switch strings.TrimSpace(name) {
			case "core":
			case "cost":
				wantCost = true
			case "evaluations":
				wantEvaluations = true
			case "content":
				withContent = true
			default:
				problem(w, 400, "invalid_request", "fields takes a comma-separated list of: core, cost, evaluations, content")
				return
			}
		}
	}
	q := eq.query
	if withContent && q.Limit > 50 {
		// Each preview is an audited read of a record.
		q.Limit = 50
	}
	limit := q.Limit
	q.Limit = limit + 1
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	c := s.current(r)
	_, sessionShown, endUser, valuation := s.spanVisibility(r, session)
	valuation = valuation && wantCost
	engine := spanSourceDatabase
	if s.base.Spans.AnalyticsStoreEngine() {
		engine = spanSourceAnalyticsStore
	}
	body := map[string]any{"scope": q.Scope, "lens": eq.lens, "from": q.From, "to": q.To, "query": eq.raw, "engine": engine, "valuation_shown": valuation, "evaluation_filter_truncated": eq.truncated}
	traceIDs := []string{}
	var next string
	more := false
	var traceItems []traceListItem
	var spanItems []spanListItem
	if q.Scope == store.TraceScopeSpans {
		rows, err := s.explorerSpans(ctx, q)
		if err != nil {
			s.explorerFailure(w, r, err)
			return
		}
		if more = len(rows) > limit; more {
			rows = rows[:limit]
		}
		tags, _, _, _ := s.spanVisibility(r, session)
		spanItems = make([]spanListItem, len(rows))
		for i := range rows {
			redactSpan(&rows[i], tags, sessionShown, endUser, valuation)
			spanItems[i] = spanListItem{SpanRow: rows[i], TeamID: rows[i].TeamID}
			traceIDs = append(traceIDs, rows[i].TraceID)
		}
		if more {
			last := rows[len(rows)-1]
			next = store.EncodeTraceCursor(store.SpanCursor(last))
		}
	} else {
		rows, err := s.explorerTraces(ctx, q)
		if err != nil {
			s.explorerFailure(w, r, err)
			return
		}
		if more = len(rows) > limit; more {
			rows = rows[:limit]
		}
		traceItems = make([]traceListItem, len(rows))
		for i, row := range rows {
			if !valuation {
				row.CostUSD, row.CostState = nil, ""
			}
			if !sessionShown {
				row.SessionID = ""
			}
			if !endUser {
				row.EndUser = ""
			}
			if row.Models == nil {
				row.Models = []string{}
			}
			traceItems[i] = traceListItem{TraceListRow: row, DurationUS: max(0, row.LastAt.Sub(row.FirstAt).Microseconds())}
			traceIDs = append(traceIDs, row.TraceID)
		}
		if more {
			last := rows[len(rows)-1]
			next = store.EncodeTraceCursor(store.TraceCursor{At: last.FirstAt, ID: last.TraceID, Team: last.TeamID})
		}
	}
	// The results of the page's traces: the badge, the popover and the
	// per-evaluator columns. Optional: the list still answers without.
	var results []store.EvalScore
	var err error
	if wantEvaluations {
		results, err = s.pageResults(r, session, teams, uniqueStrings(traceIDs))
	}
	if err != nil {
		s.log.WarnContext(r.Context(), "trace_explorer_evaluations_unavailable", "request_id", requestIDOf(r), "error", err)
		body["evaluations_unavailable"] = true
	}
	body["evaluations_shown"] = wantEvaluations && (results != nil || err == nil && eq.vis.Results)
	body["evaluations_truncated"] = len(results) >= pageResultLimit
	if len(results) > 0 {
		// Oldest first, so the popover reads in the order they were made.
		sort.SliceStable(results, func(i, j int) bool { return results[i].CreatedAt.Before(results[j].CreatedAt) })
		for i := range traceItems {
			for _, res := range results {
				if res.TraceID == traceItems[i].TraceID && res.TeamID == traceItems[i].TeamID {
					if traceItems[i].Evaluations == nil {
						traceItems[i].Evaluations = &rowEvaluations{Results: []rowEvaluation{}}
					}
					traceItems[i].Evaluations.add(res)
				}
			}
		}
		for i := range spanItems {
			sp := &spanItems[i]
			for _, res := range results {
				if res.TraceID != sp.TraceID || res.TeamID != sp.TeamID || res.Scope == "trace" || res.Scope == "session" {
					continue
				}
				if res.SpanID == sp.SpanID || res.SpanID == "" && res.RequestID != "" && res.RequestID == sp.RequestID && sp.Kind == store.SpanKindRequest {
					if sp.Evaluations == nil {
						sp.Evaluations = &rowEvaluations{Results: []rowEvaluation{}}
					}
					sp.Evaluations.add(res)
				}
			}
		}
	}
	// How many comments each row's request carries.
	requests := []string{}
	for _, it := range traceItems {
		requests = append(requests, it.RootRequestID)
	}
	for _, it := range spanItems {
		if it.Kind == store.SpanKindRequest {
			requests = append(requests, it.RequestID)
		}
	}
	if counts := s.rowComments(r, session, teams, requests); len(counts) > 0 {
		for i := range traceItems {
			traceItems[i].Comments = counts[[2]string{traceItems[i].TeamID, traceItems[i].RootRequestID}]
		}
		for i := range spanItems {
			if spanItems[i].Kind == store.SpanKindRequest {
				spanItems[i].Comments = counts[[2]string{spanItems[i].TeamID, spanItems[i].RequestID}]
			}
		}
	}
	if eq.lens != "overview" && eq.vis.Results {
		figures, err := s.evaluationFigures(ctx, r, session, teams, q.From, q.To)
		if err != nil {
			s.log.WarnContext(r.Context(), "trace_explorer_evaluations_unavailable", "request_id", requestIDOf(r), "error", err)
			body["evaluations_unavailable"] = true
		}
		body["cards"] = lensFigures(figures, eq.lens)
	}
	body["content_shown"] = false
	if withContent && c.Features["content_capture"] {
		if grant, err := s.contentGrant(r.Context(), session); err == nil {
			// Shown only to a reader of some team's records; the rows still
			// decide team by team.
			all, readable := contentTeams(c, session, grant, func(a contentAccess) bool { return a.Structure })
			body["content_shown"] = all || len(readable) > 0
			for i := range traceItems {
				traceItems[i].Content = s.contentPreview(r, session, grant, traceItems[i].TeamID, traceItems[i].RootRequestID)
			}
			for i := range spanItems {
				if spanItems[i].Kind == store.SpanKindRequest {
					spanItems[i].Content = s.contentPreview(r, session, grant, spanItems[i].TeamID, spanItems[i].RequestID)
				}
			}
		}
	}
	if q.Scope == store.TraceScopeSpans {
		body["data"] = spanItems
	} else {
		body["data"] = traceItems
	}
	body["has_more"] = more
	if more {
		body["next_cursor"] = next
	}
	corekit.WriteJSON(w, 200, body)
}

func uniqueStrings(in []string) []string {
	seen, out := map[string]bool{}, make([]string, 0, len(in))
	for _, v := range in {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// explorerTraces lists traces from the engine that holds the spans.
func (s *Server) explorerTraces(ctx context.Context, q store.TraceQuery) ([]store.TraceListRow, error) {
	if !s.base.Spans.AnalyticsStoreEngine() {
		return s.store.ListTraces(ctx, q)
	}
	ch, err := s.engineSpansFor(ctx, q.Teams)
	if err != nil {
		return nil, err
	}
	rows, err := ch.ListTraces(ctx, q)
	if err != nil && !errors.Is(err, store.ErrTraceQuery) {
		return nil, &copyReadError{Err: err}
	}
	return rows, err
}

func (s *Server) explorerSpans(ctx context.Context, q store.TraceQuery) ([]store.SpanRow, error) {
	if !s.base.Spans.AnalyticsStoreEngine() {
		return s.store.ListSpans(ctx, q)
	}
	ch, err := s.engineSpansFor(ctx, q.Teams)
	if err != nil {
		return nil, err
	}
	rows, err := ch.ListSpans(ctx, q)
	if err != nil && !errors.Is(err, store.ErrTraceQuery) {
		return nil, &copyReadError{Err: err}
	}
	return rows, err
}

func (s *Server) explorerFacets(ctx context.Context, q store.TraceQuery, only string) (store.TraceFacets, error) {
	if !s.base.Spans.AnalyticsStoreEngine() {
		return s.store.Facets(ctx, q, only)
	}
	ch, err := s.engineSpansFor(ctx, q.Teams)
	if err != nil {
		return store.TraceFacets{}, err
	}
	out, err := ch.Facets(ctx, q, only)
	if err != nil && !errors.Is(err, store.ErrTraceQuery) {
		return out, &copyReadError{Err: err}
	}
	return out, err
}

func (s *Server) explorerHistogram(ctx context.Context, q store.TraceQuery) ([]store.TraceBucket, error) {
	if !s.base.Spans.AnalyticsStoreEngine() {
		return s.store.Histogram(ctx, q)
	}
	ch, err := s.engineSpansFor(ctx, q.Teams)
	if err != nil {
		return nil, err
	}
	out, err := ch.Histogram(ctx, q)
	if err != nil && !errors.Is(err, store.ErrTraceQuery) {
		return nil, &copyReadError{Err: err}
	}
	return out, err
}

// evaluationFigures counts the results of a time range by evaluator and
// label, from both engines, in the teams whose results the reader sees.
func (s *Server) evaluationFigures(ctx context.Context, r *http.Request, session adminSession, teams []string, from, to time.Time) ([]store.EvaluationFigure, error) {
	teams, ok := s.resultReaderTeams(r, session, teams)
	if !ok {
		return nil, nil
	}
	// A judge finishes after the request it judged: results written up to
	// a day after the range still belong to its traces.
	to = to.Add(24 * time.Hour)
	rows, err := s.store.EvaluationFigureRows(ctx, teams, from, to)
	if err != nil {
		return nil, err
	}
	if s.resultsInAnalyticsStore() {
		ch, err := s.resultSinkFor(ctx, teams)
		if err != nil {
			return nil, err
		}
		more, err := ch.FigureRows(ctx, teams, from, to)
		if err != nil {
			return nil, &copyReadError{Err: err}
		}
		rows = append(rows, more...)
	}
	return store.FoldEvaluationFigures(rows), nil
}

func feedbackSource(source string) bool { return source == "feedback" || source == "human" }

// lensFigures keeps a lens's figures: evaluators for evaluations, human
// and end-user labels for feedback; at most 24.
func lensFigures(figures []store.EvaluationFigure, lens string) []store.EvaluationFigure {
	out := []store.EvaluationFigure{}
	for _, f := range figures {
		if (lens == "feedback") == feedbackSource(f.Source) && len(out) < 24 {
			out = append(out, f)
		}
	}
	return out
}

func (s *Server) traceFacets(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.explorerReady(w, r)
	if !ok {
		return
	}
	eq, ok := s.explorerRequest(w, r, session, teams)
	if !ok {
		return
	}
	field := r.URL.Query().Get("field")
	// A facet of any field: beyond the default facets, the
	// values of any text, enum, boolean or keyed field the reader sees.
	custom := false
	if field != "" && field != "evaluation" && !corekit.ContainsString(store.FacetFields(eq.query.Scope), field) {
		f, _, found := querylang.FieldOf(eq.query.Scope, field)
		if field == store.FacetTagNames {
			// The tag names in use, for a scope that has tags.
			f, _, found = querylang.FieldOf(eq.query.Scope, "tag.x")
		}
		if !eq.full || !found || !eq.vis.Sees(f) || !querylang.Countable(f) && f.Type != querylang.FieldTag {
			allowed := append(store.FacetFields(eq.query.Scope), "evaluation")
			if eq.full {
				allowed = append(countableNames(eq.query.Scope, eq.vis), "evaluation")
			}
			problem(w, 400, "invalid_request", "field must be one of: "+strings.Join(allowed, ", "))
			return
		}
		custom = true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	out := store.TraceFacets{Facets: map[string][]store.FacetCount{}, Max: map[string]int64{}}
	if field != "evaluation" {
		only := field
		if custom {
			// The total alone from the default read; the values follow.
			only = facetNone
		}
		var err error
		if out, err = s.explorerFacets(ctx, eq.query, only); err != nil {
			s.explorerFailure(w, r, err)
			return
		}
		if custom {
			values, err := s.explorerFacetValues(ctx, eq.query, field)
			if err != nil {
				s.explorerFailure(w, r, err)
				return
			}
			out.Facets[field] = values
		}
	}
	body := map[string]any{"scope": eq.query.Scope, "from": eq.query.From, "to": eq.query.To, "query": eq.raw, "total": out.Total, "facets": out.Facets, "max": out.Max, "fields": store.FacetFields(eq.query.Scope), "evaluation_filter_truncated": eq.truncated}
	if eq.resolved.Text != nil {
		body["text_search"] = eq.resolved.Text
	}
	// The figures of the rows: percentiles of duration, cost and tokens
	// (stats=true). The cost is left out for a reader who does not see it.
	if r.URL.Query().Get("stats") == "true" {
		stats, err := s.explorerStats(ctx, eq.query)
		if err != nil {
			s.explorerFailure(w, r, err)
			return
		}
		if !eq.vis.Cost {
			stats.CostUSD = nil
		}
		body["stats"] = stats
	}
	// The count over time that follows the query (histogram=true).
	if r.URL.Query().Get("histogram") == "true" {
		buckets, err := s.explorerHistogram(ctx, eq.query)
		if err != nil {
			s.explorerFailure(w, r, err)
			return
		}
		body["histogram"] = buckets
		body["histogram_step_seconds"] = int64(store.HistogramStep(eq.query.From, eq.query.To) / time.Second)
	}
	// One facet per evaluator and per feedback label: the results written
	// in the time range, in the reader's teams (the query does not narrow
	// them: results live with their team's telemetry, not with the spans).
	if (field == "" || field == "evaluation") && eq.vis.Results {
		figures, err := s.evaluationFigures(ctx, r, session, teams, eq.query.From, eq.query.To)
		if err != nil {
			s.log.WarnContext(r.Context(), "trace_explorer_evaluations_unavailable", "request_id", requestIDOf(r), "error", err)
			body["evaluations_unavailable"] = true
		} else {
			if len(figures) > 50 {
				figures = figures[:50]
			}
			body["evaluators"] = figures
		}
	}
	corekit.WriteJSON(w, 200, body)
}

// facetNone names no facet: a facets read that only counts the rows.
const facetNone = "-"

// explorerFacetValues counts a query's rows by one field on the engine
// that holds the spans.
func (s *Server) explorerFacetValues(ctx context.Context, q store.TraceQuery, field string) ([]store.FacetCount, error) {
	if !s.base.Spans.AnalyticsStoreEngine() {
		return s.store.FacetValues(ctx, q, field)
	}
	ch, err := s.engineSpansFor(ctx, q.Teams)
	if err != nil {
		return nil, err
	}
	values, err := ch.FacetValues(ctx, q, field)
	if err != nil && !corekit.IsTraceQueryError(err) {
		return nil, &copyReadError{Err: err}
	}
	return values, err
}

// traceFields is the query's field catalogue for the bar's help and
// autocomplete: the fields this reader may use, by scope. With trace_query
// on it says the whole language is read (GET /query/fields has each scope
// in full, request logs and rules included).
func (s *Server) traceFields(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.explorerReady(w, r)
	if !ok {
		return
	}
	full := s.current(r).Features[corekit.TraceQueryFlag]
	vis, _ := s.queryVisibilityFor(r, session, querylang.ScopeTraces, teams)
	body := s.queryCatalogue(r, querylang.ScopeTraces, vis, full)
	// One list for both scopes of the explorer; each field names its own.
	fields := []store.TraceField{}
	for _, f := range store.TraceFields("") {
		if vis.Sees(f) && (corekit.ContainsString(f.Scopes, store.TraceScopeTraces) || corekit.ContainsString(f.Scopes, store.TraceScopeSpans)) {
			fields = append(fields, f)
		}
	}
	body["fields"] = fields
	delete(body, "scope")
	delete(body, "span_fields")
	if !full {
		body["examples"] = []string{"status:error", "fell_back:true -cache:hit", "model:chat* duration>2s", "trace.errors>=1 origin:app", "evaluation.any.assessment:fail"}
	}
	corekit.WriteJSON(w, 200, body)
}

// contentPreview reads the first input and the answer of a request's
// captured record for a reader of the sent view of its team. It asks
// contentAccessFor for the team, and the read is audited like a reveal.
func (s *Server) contentPreview(r *http.Request, session adminSession, grant *store.ContentReader, team, requestID string) *rowContent {
	return s.contentTexts(r, session, grant, team, requestID, previewText)
}

// contentTexts is contentPreview with the cut of each text chosen by the
// caller: a list row's two lines, or a session transcript's turn.
func (s *Server) contentTexts(r *http.Request, session adminSession, grant *store.ContentReader, team, requestID string, cut func(string) string) *rowContent {
	if requestID == "" || team == "" {
		return &rowContent{State: "not_captured"}
	}
	c := s.current(r)
	access := contentAccessFor(c, session, grant, team)
	if !access.Structure {
		// Not even the record's existence is this reader's to know.
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	records, err := s.store.ListContentCaptures(ctx, store.ContentCaptureFilter{Teams: recordScope(session, team), Team: team, RequestID: requestID, Limit: 1})
	if err != nil || len(records) == 0 {
		return &rowContent{State: "not_captured"}
	}
	if !access.Sent {
		return &rowContent{State: "withheld"}
	}
	f := store.ContentCaptureFilter{Teams: recordScope(session, team), ID: records[0].ID}
	rec, err := s.store.RevealContentCapture(store.WithAuditActor(ctx, corekit.ConsoleActor(session)), f, requestIDOf(r), func(recordTeam string) string {
		// The record's own team decides, as in a reveal; a preview shows
		// the sent view as text.
		if !contentAccessFor(c, session, grant, recordTeam).Sent {
			return ""
		}
		return "sent"
	})
	if err != nil {
		return &rowContent{State: "withheld"}
	}
	keys, err := config.ContentEncryptionKeys(c.Storage)
	if err != nil {
		return &rowContent{State: "withheld"}
	}
	plain, err := openContent(keys, rec)
	if err != nil {
		return &rowContent{State: "withheld"}
	}
	defer clear(plain)
	var doc contentPlain
	if json.Unmarshal(plain, &doc) != nil {
		return &rowContent{State: "withheld"}
	}
	out := &rowContent{State: "shown"}
	sent := doc.Sent
	if sent != nil && sent.SameAsReceived && doc.Request != nil {
		same := *doc.Request
		same.Dialect = sent.Dialect
		sent = &same
	}
	if sent != nil && !sent.Truncated {
		if raw, err := sideBytes(sent); err == nil {
			if input, ok := evaluationInput(sent.Dialect, raw); ok {
				// The text-only projection: media and reasoning are never in
				// a preview, whatever the reader holds.
				out.Input = cut(corekit.PreviewUserText(projectMessages(input, contentAccess{Structure: true, Sent: true})))
			}
		}
	}
	if doc.Response != nil {
		if answer, err := sideBytes(doc.Response); err == nil {
			text := string(answer)
			if doc.Response.Format != "stream_text" {
				text = answerText(rec.Operation, answer)
				if strings.TrimSpace(text) == "" {
					// An answer that only calls tools has no text; a
					// preview shows its calls, one per line, as the
					// references' session views do, instead of an empty
					// turn.
					text = answerToolCalls(rec.Operation, answer)
				}
			}
			out.Output = cut(text)
		}
	}
	return out
}

// previewText cuts a text to 240 characters on one line.
func previewText(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(text) <= 240 {
		return text
	}
	return string([]rune(text)[:240]) + "…"
}

// traceRecords is the Logs tab: the gateway's own records of a span's
// request or of the whole trace, each with its time, its kind and the
// screen that holds it. Both counts answer together, so the Span | Trace
// switch shows them without a second read.
func (s *Server) traceRecords(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.explorerReady(w, r)
	if !ok {
		return
	}
	traceID := r.PathValue("trace_id")
	v := r.URL.Query()
	scope, spanID := v.Get("scope"), v.Get("span_id")
	if scope == "" {
		scope = "trace"
		if spanID != "" {
			scope = "span"
		}
	}
	if !telemetry.ValidTraceID(traceID) || spanID != "" && !spanIDPattern.MatchString(spanID) {
		problem(w, 400, "invalid_span_id", "Invalid trace or span ID")
		return
	}
	if scope != "span" && scope != "trace" || scope == "span" && spanID == "" {
		problem(w, 400, "invalid_request", "scope must be span (with span_id) or trace")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	c := s.current(r)
	trace, _, err := s.readStoredTrace(ctx, traceID, teams)
	if errors.Is(err, pgx.ErrNoRows) {
		problem(w, 404, "trace_not_found", "Trace not found")
		return
	}
	if err != nil {
		s.explorerFailure(w, r, err)
		return
	}
	var selected *store.SpanRow
	for i := range trace.Spans {
		if trace.Spans[i].SpanID == spanID {
			selected = &trace.Spans[i]
		}
	}
	if spanID != "" && selected == nil {
		problem(w, 404, "span_not_found", "Span not found")
		return
	}
	perms := effectiveConsolePermissions(session)
	_, _, _, valuation := s.spanVisibility(r, session)
	options := store.TraceRecordOptions{
		ChargeLines:  c.Features["attempt_charge_lines"] && valuation,
		Receipts:     c.Features["durable_usage"] && perms["analytics:read"],
		Reservations: perms["quotas:read"],
		// Audit rows carry no team: only a reader of every team's audit.
		Audit: perms["audit:read"] && teams == nil,
	}
	// The teams of the spans this reader sees bound every record.
	spanTeams := []string{}
	requests := []string{}
	for _, sp := range trace.Spans {
		if !corekit.ContainsString(spanTeams, sp.TeamID) {
			spanTeams = append(spanTeams, sp.TeamID)
		}
		if sp.RequestID != "" && !corekit.ContainsString(requests, sp.RequestID) {
			requests = append(requests, sp.RequestID)
		}
	}
	records, truncated, err := s.store.TraceRecords(ctx, traceID, nil, spanTeams, options)
	if err != nil {
		s.explorerFailure(w, r, err)
		return
	}
	if !valuation {
		for i := range records {
			records[i].Amount = nil
		}
	}
	if c.Features["alert_rules"] && perms["alert_rules:read"] {
		alerts, err := s.store.TraceAlerts(ctx, traceID, requests, teams)
		if err != nil {
			s.explorerFailure(w, r, err)
			return
		}
		records = append(records, alerts...)
	}
	// What the spans themselves recorded: events and guardrail outcomes.
	for _, sp := range trace.Spans {
		if sp.Kind == store.SpanKindGuardrail {
			var a struct {
				Guardrail string `json:"guardrail"`
				Stage     string `json:"stage"`
				Outcome   string `json:"outcome"`
				Findings  int    `json:"findings"`
			}
			_ = json.Unmarshal(sp.Attributes, &a)
			rec := store.TraceRecord{Time: sp.StartedAt, Kind: "guardrail", Title: "Guardrail: " + a.Guardrail + " (" + a.Stage + ")", Detail: a.Outcome + ", " + strconv.Itoa(a.Findings) + " findings", RequestID: sp.RequestID, SpanID: sp.SpanID, Status: "ok", TeamID: sp.TeamID}
			if store.GuardrailFlagged(a.Outcome) {
				rec.Status = "error"
			}
			records = append(records, rec)
		}
		var events []spanEvent
		if len(sp.Events) > 0 && json.Unmarshal(sp.Events, &events) == nil {
			for _, ev := range events {
				detail := []string{}
				keys := make([]string, 0, len(ev.Attributes))
				for k := range ev.Attributes {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					detail = append(detail, k+": "+strings.Trim(jsonText(ev.Attributes[k]), `"`))
				}
				status := "ok"
				if ev.Name == "attempt_failed" || ev.Name == "refused" || ev.Name == "quota_refused" {
					status = "error"
				}
				records = append(records, store.TraceRecord{Time: ev.Time, Kind: "span_event", Title: "Span event: " + ev.Name, Detail: strings.Join(detail, ", "), RequestID: sp.RequestID, SpanID: sp.SpanID, Status: status, TeamID: sp.TeamID})
			}
		}
	}
	// The captured content record of each request, as metadata, for a
	// reader of its team's structure (contentAccessFor decides).
	if c.Features["content_capture"] {
		if grant, err := s.contentGrant(ctx, session); err == nil {
			for _, sp := range trace.Spans {
				if sp.Kind != store.SpanKindRequest || sp.RequestID == "" || !contentAccessFor(c, session, grant, sp.TeamID).Structure {
					continue
				}
				captures, err := s.store.ListContentCaptures(ctx, store.ContentCaptureFilter{Teams: recordScope(session, sp.TeamID), Team: sp.TeamID, RequestID: sp.RequestID, Limit: 5})
				if err != nil {
					continue
				}
				for _, kept := range captures {
					kept = shownCapture(kept)
					records = append(records, store.TraceRecord{Time: kept.OccurredAt, Kind: "content_capture", Title: "Captured content: " + kept.Captured, Detail: "purposes " + strings.Join(kept.Purposes, ", ") + ", kept until " + kept.ExpiresAt.UTC().Format("2006-01-02"), RequestID: sp.RequestID, SpanID: sp.SpanID, Status: "ok", Link: "content", LinkID: kept.ID, TeamID: sp.TeamID})
				}
			}
		}
	}
	// The evaluation results of the trace, where the reader sees them.
	if results, err := s.pageResults(r, session, teams, []string{traceID}); err == nil {
		for _, res := range results {
			status := "ok"
			if res.Assessment == "fail" || res.Status == "error" {
				status = "error"
			}
			detail := res.Assessment
			if res.Status != "" && res.Status != "ok" {
				detail = res.Status
			}
			records = append(records, store.TraceRecord{Time: res.CreatedAt, Kind: "evaluation", Title: "Evaluation: " + res.Name, Detail: strings.TrimSpace(detail + " (" + res.Source + ")"), RequestID: res.RequestID, SpanID: res.SpanID, Status: status, Link: "evaluations", LinkID: res.ID, TeamID: res.TeamID})
		}
	}
	sort.SliceStable(records, func(i, j int) bool { return records[i].Time.Before(records[j].Time) })
	// A record belongs to the selected span when it names the span, or
	// names its request and no span (the request's own records).
	ofSpan := func(rec store.TraceRecord) bool {
		if selected == nil {
			return false
		}
		if rec.SpanID != "" {
			return rec.SpanID == selected.SpanID
		}
		return rec.RequestID != "" && rec.RequestID == selected.RequestID && (selected.Kind == store.SpanKindRequest || rec.Kind == "charge_line" && selected.Kind == store.SpanKindProviderAttempt)
	}
	spanCount := 0
	shown := make([]store.TraceRecord, 0, len(records))
	for _, rec := range records {
		mine := ofSpan(rec)
		if mine {
			spanCount++
		}
		if scope == "trace" || mine {
			shown = append(shown, rec)
		}
	}
	body := map[string]any{"trace_id": traceID, "scope": scope, "records": shown, "counts": map[string]int{"trace": len(records)}, "truncated": truncated,
		"kinds": []string{"request_log", "charge_line", "delivery_receipt", "quota_reservation", "guardrail", "span_event", "content_capture", "evaluation", "alert", "audit"}}
	if selected != nil {
		body["span_id"] = spanID
		body["counts"] = map[string]int{"trace": len(records), "span": spanCount}
	}
	if link := s.traceLinks(r, trace)["logs"]; link != "" {
		body["log_link"] = link
	}
	corekit.WriteJSON(w, 200, body)
}

func jsonText(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}
