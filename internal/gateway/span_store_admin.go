package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// The span store's admin API: one trace, one span, the trace of
// a request (the journey's bridge), the store's status, the summary
// rebuild and the runtime settings. Reads follow the request log's
// authorization: logs:read and, for team-scoped roles, live membership
// applied in SQL before any bound, so a W3C trace that crosses teams shows
// each reader only their own spans. A missing and a foreign id answer the
// same 404.

var spanIDPattern = lazyregexp.New(`^[0-9a-f]{16}$`)

func (s *Server) spanStoreRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/traces/{trace_id}", s.getTrace)
	mux.HandleFunc("GET /api/admin/traces/{trace_id}/spans/{span_id}", s.getTraceSpan)
	mux.HandleFunc("GET /api/admin/requests/{id}/trace", s.getRequestTrace)
	mux.HandleFunc("GET /api/admin/span-store", s.spanStoreStatus)
	mux.HandleFunc("POST /api/admin/traces/summaries/rebuild", s.rebuildTraceSummaries)
	mux.HandleFunc("GET /api/admin/span-store/settings", s.getSpanStoreSettings)
	mux.HandleFunc("PUT /api/admin/span-store/settings", s.putSpanStoreSettings)
	mux.HandleFunc("DELETE /api/admin/span-store/settings", s.revertSpanStoreSettings)
}

// spanReadReady gates the trace reads: the session, the flags and storage.
func (s *Server) spanReadReady(w http.ResponseWriter, r *http.Request) (adminSession, []string, bool) {
	if !s.requireSession(w, r, false) {
		return adminSession{}, nil, false
	}
	session, _ := s.readSession(r)
	c := s.current(r)
	if !c.Features["span_store"] || !c.Features["usage_analytics"] {
		problem(w, 404, "feature_disabled", "Span store is disabled")
		return session, nil, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Span storage unavailable", errNoStorage)
		return session, nil, false
	}
	teams := readerScope(session)
	w.Header().Set("Cache-Control", "private, no-store")
	return session, teams, true
}

// traceView is a trace as the console reads it.
type traceView struct {
	TraceID      string                 `json:"trace_id"`
	Summary      *store.TraceSummary    `json:"summary,omitempty"`
	RootIdentity *store.RequestIdentity `json:"root_identity,omitempty"`
	// Experiment names the run item the trace is.
	Experiment     *store.ExperimentOfTrace `json:"experiment,omitempty"`
	Spans          []store.SpanRow          `json:"spans"`
	Truncated      bool                     `json:"truncated"`
	Retained       bool                     `json:"retained"`
	ValuationShown bool                     `json:"valuation_shown"`
	Links          map[string]string        `json:"links"`
	// Source is where the spans came from: the database, or the analytics
	// store copy for a trace the database's retention already dropped.
	Source string `json:"source"`
	// Evaluations are the trace's evaluation results (evaluation_results),
	// also shown as events on the spans they judged.
	Evaluations []evaltypes.EvaluationView `json:"evaluations,omitempty"`
	// TeamID is the team of the spans when one team owns them all: what a
	// human result or a comment written from the trace detail is filed
	// under.
	TeamID string `json:"team_id,omitempty"`
	// Replays are the replay links of the trace's requests, both ways
	// (request_replay).
	Replays []store.RequestReplay `json:"replays,omitempty"`
	// Queues are the review queues the trace's requests are in.
	Queues []store.RequestQueue `json:"queues,omitempty"`
	// JudgeOf, on a judge run's trace (evaluation_tracing), is what the
	// run judged: the evaluator and the evaluated span or trace.
	JudgeOf *evaltypes.JudgeOfView `json:"judge_of,omitempty"`
	// PendingEvaluations are the evaluator runs the trace still waits for
	// (evaluators): a trace evaluator runs once the trace
	// stayed idle for its window.
	PendingEvaluations []store.PendingEvaluation `json:"pending_evaluations,omitempty"`
}

// spanVisibility hides what the request log would hide: tags, sessions and
// end users follow their flags, money follows usage_valuation plus
// analytics:read, as in the journey.
func (s *Server) spanVisibility(r *http.Request, session adminSession) (tags, sessionShown, endUser, valuation bool) {
	c := s.current(r)
	return c.Features["usage_tags"], c.Features["session_tracking"], c.Features["end_user_tracking"], c.Features["usage_valuation"] && effectiveConsolePermissions(session)["analytics:read"]
}

// pricesReadable: the price entry a span names is price book data, shown
// only to a reader who may read prices (prices:read), as the price book is.
func (s *Server) pricesReadable(session adminSession) bool {
	return effectiveConsolePermissions(session)["prices:read"]
}

// redactPriceAttributes drops the price entry (price.*) and the valuation
// reason from a span's attributes unless the reader may see both the cost
// and the prices: rates times visible tokens would disclose the cost.
func redactPriceAttributes(sp *store.SpanRow, shown bool) {
	if shown || len(sp.Attributes) == 0 || !strings.Contains(string(sp.Attributes), `"price.`) && !strings.Contains(string(sp.Attributes), `"valuation_reason"`) {
		return
	}
	var attrs map[string]any
	if json.Unmarshal(sp.Attributes, &attrs) != nil {
		sp.Attributes = nil
		return
	}
	for k := range attrs {
		if strings.HasPrefix(k, "price.") || k == "valuation_reason" {
			delete(attrs, k)
		}
	}
	sp.Attributes, _ = json.Marshal(attrs)
}

// structureReadable: the structural items of a span are the
// lowest rung of the content ladder, content_structure:read of the span's
// team.
func (s *Server) structureReadable(r *http.Request, session adminSession, team string) bool {
	if team == "" {
		// A key without a team: only a gateway-wide role reads its spans.
		team = "*"
	}
	return contentAccessFor(s.current(r), session, nil, team).Structure
}

// redactStructure drops the structural items from a span's attributes for
// a reader without content_structure:read of its team.
func redactStructure(sp *store.SpanRow, shown bool) {
	if shown || len(sp.Attributes) == 0 {
		return
	}
	// The tool a client ran or a transcript named is structure too:
	// its name and call ID go with it.
	if sp.Subkind == spanSubkindClientTool || sp.Subkind == spanSubkindTranscriptTool || sp.Kind == store.SpanKindApp && sp.Subkind == appSubkindTool {
		dropAttributes(sp, func(k string) bool { return k == "tool" || k == "call_id" })
		return
	}
	if !strings.Contains(string(sp.Attributes), `"structure"`) {
		return
	}
	dropAttributes(sp, func(k string) bool { return k == "structure" })
}

func redactSpan(sp *store.SpanRow, tags, sessionShown, endUser, valuation bool) {
	if !tags {
		sp.Tags = nil
	}
	if !sessionShown {
		sp.SessionID = ""
	}
	if !endUser {
		sp.EndUser = ""
	}
	if !valuation {
		sp.CostUSD = nil
		if sp.CostState != "none" {
			sp.CostState = ""
		}
	}
	// A judge span carries its run's cost and what it judged as
	// attributes: they follow the same visibility as the columns.
	if sp.Kind == store.SpanKindJudge && (!valuation || !sessionShown) {
		dropAttributes(sp, func(k string) bool {
			return !valuation && strings.HasPrefix(k, "gateway.evaluation.judge.cost_") || !sessionShown && k == "gateway.evaluation.target.session_id"
		})
	}
}

// judgeTraceSpans reports a trace that may be a judge run's: a judge span
// or evaluation traffic in it.
func judgeTraceSpans(spans []store.SpanRow) bool {
	for _, sp := range spans {
		if sp.Kind == store.SpanKindJudge || sp.Origin == "evaluation" {
			return true
		}
	}
	return false
}

// dropAttributes removes the span attributes drop selects.
func dropAttributes(sp *store.SpanRow, drop func(string) bool) {
	if len(sp.Attributes) == 0 {
		return
	}
	var attrs map[string]any
	if json.Unmarshal(sp.Attributes, &attrs) != nil {
		sp.Attributes = nil
		return
	}
	changed := false
	for k := range attrs {
		if drop(k) {
			delete(attrs, k)
			changed = true
		}
	}
	if changed {
		sp.Attributes, _ = json.Marshal(attrs)
	}
}

func (s *Server) getTrace(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.spanReadReady(w, r)
	if !ok {
		return
	}
	id := r.PathValue("trace_id")
	if !telemetry.ValidTraceID(id) {
		problem(w, 400, "invalid_trace_id", "Invalid trace ID")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	c := s.current(r)
	trace, source, err := s.readStoredTrace(ctx, id, teams)
	if cerr := (*copyReadError)(nil); errors.As(err, &cerr) {
		s.failAs(w, r, "trace_read_failed", 503, "analytics_store_unavailable", "Trace unavailable: the analytics store could not be read", err)
		return
	}
	if errors.Is(err, pgx.ErrNoRows) {
		// Past the database's retention the analytics store copy may still
		// hold the trace; otherwise the request log says why it has none.
		rows, truncated, cerr := s.copiedTrace(ctx, c, id, teams)
		if cerr != nil {
			// The copy may hold the trace: never answer that it has none.
			s.failAs(w, r, "trace_copy_read_failed", 503, "analytics_store_unavailable", "Trace unavailable: the analytics store copy could not be read", cerr)
			return
		}
		if len(rows) == 0 {
			anchor, aerr := s.store.TraceAnchorOf(ctx, id, teams)
			if aerr != nil && !errors.Is(aerr, pgx.ErrNoRows) {
				s.failAs(w, r, "trace_read_failed", 503, "storage_unavailable", "Trace unavailable", aerr)
				return
			}
			state := spanStateNotStored
			if aerr == nil {
				state = s.spanAbsence(c, anchor, time.Now())
			}
			spanAbsenceProblem(w, c, state)
			return
		}
		trace, err, source = store.TraceRead{TraceID: id, Spans: rows, Truncated: truncated}, nil, spanSourceAnalyticsStore
	}
	if err != nil {
		s.failAs(w, r, "trace_read_failed", 503, "storage_unavailable", "Trace unavailable", err)
		return
	}
	tags, sessionShown, endUser, valuation := s.spanVisibility(r, session)
	for i := range trace.Spans {
		redactSpan(&trace.Spans[i], tags, sessionShown, endUser, valuation)
		redactPriceAttributes(&trace.Spans[i], valuation && s.pricesReadable(session))
		redactStructure(&trace.Spans[i], s.structureReadable(r, session, trace.Spans[i].TeamID))
	}
	if trace.Summary != nil {
		if !valuation {
			trace.Summary.CostUSD, trace.Summary.CostState = nil, ""
		}
		if !sessionShown {
			trace.Summary.SessionID = ""
		}
		if !endUser {
			trace.Summary.EndUser = ""
		}
	}
	view := traceView{TraceID: trace.TraceID, Summary: trace.Summary, Spans: trace.Spans, Truncated: trace.Truncated, Retained: trace.Retained, ValuationShown: valuation, Links: s.traceLinks(r, trace), Source: source}
	if len(trace.Spans) > 0 {
		view.TeamID = trace.Spans[0].TeamID
		for _, sp := range trace.Spans {
			if sp.TeamID != view.TeamID {
				view.TeamID = ""
				break
			}
		}
	}
	if root := traceIdentitySpan(trace); root != nil {
		var attrs struct {
			Identity store.RequestIdentity `json:"request_identity"`
		}
		if root.Kind == store.SpanKindRequest {
			_ = json.Unmarshal(root.Attributes, &attrs)
		}
		var usageID int64
		if root.UsageID != nil {
			usageID = *root.UsageID
		}
		identity := attrs.Identity
		identity.Organization, identity.Team = root.OrganizationID, root.TeamID
		identity.KeyID, identity.Principal = root.KeyID, root.Principal
		ref := store.RequestLogReference{RequestIdentity: identity, UsageID: usageID, RequestID: root.RequestID, TraceID: root.TraceID}
		if usageID == 0 && root.Kind == store.SpanKindRequest && root.RequestID != "" {
			ref.StartedAt = &root.StartedAt
		}
		identity = s.requestIdentity(ctx, r, ref)
		if identity != (store.RequestIdentity{}) {
			view.RootIdentity = &identity
		}
	}
	view.Queues = s.traceQueues(r, session, teams, trace.Spans)
	view.Replays = s.traceReplays(r, trace.Spans)
	results, err := s.resultsFor(r, session, teams, store.EvaluationFilter{TraceID: id})
	if err != nil {
		// Optional enrichment: the trace still answers, without results.
		s.log.WarnContext(r.Context(), "trace_evaluations_unavailable", "trace_id", id, "error", err)
	}
	attachResults(view.Spans, results)
	attachJudgeLinks(view.Spans, results)
	view.Evaluations = results
	view.PendingEvaluations = s.pendingEvaluationsOf(r, session, teams, id, "")
	view.Experiment = s.experimentOfTrace(r, teams, view.TraceID, view.TeamID, view.Spans)
	// A judge run's trace says what it judged and shows its own result;
	// only a trace with evaluation spans is looked up.
	if !judgeTraceSpans(view.Spans) {
		corekit.WriteJSON(w, 200, view)
		return
	}
	if judgeOf, produced := s.judgeOf(r, session, teams, id, view.Spans); judgeOf != nil {
		view.JudgeOf = judgeOf
		attachResults(view.Spans, produced)
		view.Evaluations = append(view.Evaluations, produced...)
	}
	corekit.WriteJSON(w, 200, view)
}

// Use the visible summary's root where possible. In a partial or multi-team
// trace, use the first visible request and label its identity as the root's.
func traceIdentitySpan(trace store.TraceRead) *store.SpanRow {
	var request *store.SpanRow
	for i := range trace.Spans {
		span := &trace.Spans[i]
		if trace.Summary != nil && span.SpanID == trace.Summary.RootSpanID {
			return span
		}
		if request == nil && span.Kind == store.SpanKindRequest {
			request = span
		}
	}
	if request != nil {
		return request
	}
	if len(trace.Spans) > 0 {
		return &trace.Spans[0]
	}
	return nil
}

// traceLinks fills the operator's link templates with the trace's ids,
// each URL-escaped; the templates were validated as https URLs.
func (s *Server) traceLinks(r *http.Request, trace store.TraceRead) map[string]string {
	out := map[string]string{}
	p := s.current(r).Spans.Effective()
	if len(trace.Spans) == 0 {
		return out
	}
	root := trace.Spans[0]
	for _, sp := range trace.Spans {
		if sp.Kind == store.SpanKindRequest {
			root = sp
			break
		}
	}
	caller := root.CallerTraceID
	if caller == "" && root.TraceSource == "caller" {
		caller = root.TraceID
	}
	fill := func(t string) string {
		return strings.NewReplacer("{trace_id}", url.QueryEscape(trace.TraceID), "{span_id}", url.QueryEscape(root.SpanID), "{request_id}", url.QueryEscape(root.RequestID), "{caller_trace_id}", url.QueryEscape(caller)).Replace(t)
	}
	if p.LogLinkTemplate != "" {
		out["logs"] = fill(p.LogLinkTemplate)
	}
	if p.APMLinkTemplate != "" {
		out["apm"] = fill(p.APMLinkTemplate)
	}
	return out
}

func (s *Server) getTraceSpan(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.spanReadReady(w, r)
	if !ok {
		return
	}
	traceID, spanID := r.PathValue("trace_id"), r.PathValue("span_id")
	if !telemetry.ValidTraceID(traceID) || !spanIDPattern.MatchString(spanID) {
		problem(w, 400, "invalid_span_id", "Invalid trace or span ID")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	sp, err := s.readStoredSpan(ctx, traceID, spanID, teams)
	if cerr := (*copyReadError)(nil); errors.As(err, &cerr) {
		s.failAs(w, r, "trace_read_failed", 503, "analytics_store_unavailable", "Span unavailable: the analytics store could not be read", err)
		return
	}
	if errors.Is(err, pgx.ErrNoRows) {
		problem(w, 404, "span_not_found", "Span not found")
		return
	}
	if err != nil {
		s.failAs(w, r, "trace_read_failed", 503, "storage_unavailable", "Span unavailable", err)
		return
	}
	tags, sessionShown, endUser, valuation := s.spanVisibility(r, session)
	redactSpan(&sp, tags, sessionShown, endUser, valuation)
	redactPriceAttributes(&sp, valuation && s.pricesReadable(session))
	redactStructure(&sp, s.structureReadable(r, session, sp.TeamID))
	// Content is never stored on a span; the capture state says whether
	// the request's bodies were captured under content capture.
	// The request span carries it in its attributes on both engines:
	// audit_only, or evaluation when judges may read it.
	capture := evaltypes.CaptureStateNone
	var captured struct {
		ID    string `json:"capture_id"`
		State string `json:"capture_state"`
	}
	if len(sp.Attributes) > 0 && json.Unmarshal(sp.Attributes, &captured) == nil && (captured.State == captureStateAuditOnly || captured.State == evaltypes.CaptureStateEvaluation) {
		capture = captured.State
		if sp.CaptureID == "" {
			sp.CaptureID = captured.ID
		}
	}
	body := map[string]any{"span": sp, "capture_state": capture, "valuation_shown": valuation}
	results, err := s.resultsFor(r, session, teams, store.EvaluationFilter{TraceID: traceID})
	if err != nil {
		s.log.WarnContext(r.Context(), "trace_evaluations_unavailable", "trace_id", traceID, "error", err)
	}
	if results != nil {
		mine := []evaltypes.EvaluationView{}
		for _, res := range results {
			if res.Scope != "trace" && (res.SpanID == spanID || res.SpanID == "" && res.RequestID != "" && res.RequestID == sp.RequestID && sp.Kind == store.SpanKindRequest) || res.Scope == "trace" && sp.ParentSpanID == "" {
				mine = append(mine, res)
			}
		}
		spans := []store.SpanRow{sp}
		attachResults(spans, mine)
		body["span"], body["evaluations"] = spans[0], mine
	}
	corekit.WriteJSON(w, 200, body)
}

// getRequestTrace is the journey's bridge: the trace of a request, or 404
// when the request has no stored spans (older than the span store, sampled
// out, or another team's).
func (s *Server) getRequestTrace(w http.ResponseWriter, r *http.Request) {
	_, teams, ok := s.spanReadReady(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !safeRequestID.MatchString(id) {
		problem(w, 400, "invalid_request_id", "Invalid request ID")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	traceID, spanID, source, err := s.traceOfRequest(ctx, id, teams)
	if cerr := (*copyReadError)(nil); errors.As(err, &cerr) {
		s.failAs(w, r, "trace_read_failed", 503, "analytics_store_unavailable", "Trace unavailable: the analytics store could not be read", err)
		return
	}
	if errors.Is(err, pgx.ErrNoRows) {
		c := s.current(r)
		state, copiedTrace, copiedSpan, serr := s.requestSpanState(ctx, c, id, teams)
		if cerr := (*copyReadError)(nil); errors.As(serr, &cerr) {
			s.failAs(w, r, "trace_copy_read_failed", 503, "analytics_store_unavailable", "Trace unavailable: the analytics store copy could not be read", serr)
			return
		}
		if serr != nil {
			s.failAs(w, r, "trace_read_failed", 503, "storage_unavailable", "Trace unavailable", serr)
			return
		}
		if state != spanStateAnalyticsStore {
			spanAbsenceProblem(w, c, state)
			return
		}
		traceID, spanID, err, source = copiedTrace, copiedSpan, nil, spanSourceAnalyticsStore
	}
	if err != nil {
		s.failAs(w, r, "trace_read_failed", 503, "storage_unavailable", "Trace unavailable", err)
		return
	}
	corekit.WriteJSON(w, 200, map[string]string{"request_id": id, "trace_id": traceID, "span_id": spanID, "source": source})
}

// spanStoreStatus is the writer's counters and the storage state. It
// describes the whole deployment: config:read, not per team.
func (s *Server) spanStoreStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	c := s.current(r)
	if !c.Features["span_store"] {
		problem(w, 404, "feature_disabled", "Span store is disabled")
		return
	}
	if s.store == nil || s.spans == nil {
		s.fail(w, r, 503, "storage_unavailable", "Span storage unavailable", errNoStorage)
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	var state store.SpanStoreStatus
	var err error
	if s.base.Spans.AnalyticsStoreEngine() {
		state, err = s.engineStoreState(ctx)
	} else {
		state, err = s.store.SpanStoreState(ctx)
	}
	if cerr := (*copyReadError)(nil); errors.As(err, &cerr) {
		// During an analytics store outage the writer's counters (its drops
		// above all) are what an operator needs: they still answer, and the
		// storage half says why it is missing.
		s.log.WarnContext(r.Context(), "span_store_status_storage_unavailable", "request_id", requestIDOf(r), "error_class", clickhousestore.ErrorClass(errors.Unwrap(err)))
		state, err = store.SpanStoreStatus{Partitions: []store.SpanPartition{}, Unavailable: "analytics_store_unavailable"}, nil
	}
	if err != nil {
		s.failAs(w, r, "span_store_status_failed", 503, "storage_unavailable", "Span store status unavailable", err)
		return
	}
	writer := s.spans.snapshot()
	state.WriteLagSeconds = writer.WriteLagSeconds
	out := map[string]any{"engine": s.base.Spans.Writer().Engine, "writer": writer, "storage": state, "retention_days": spanRetentionDays(c), "policy": c.Spans.Effective(), "writer_settings": s.base.Spans.Writer()}
	if s.analyticsStore != nil && s.spanCopyWanted(c.Features) {
		copyState, err := s.store.SpanCopyStatus(ctx)
		if err == nil {
			out["analytics_copy"] = copyState
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, 200, out)
}

// spanRetentionDays is the retention in force: spans.retention_days, never
// longer than an active metadata retention.
func spanRetentionDays(c *config.Config) int {
	days := c.Spans.Effective().RetentionDays
	if limit := toolRetainDays(c); limit > 0 && limit < days {
		return limit
	}
	return days
}

// rebuildTraceSummaries recomputes the summaries of a day range from the
// stored spans (global admin, like the rollup rebuild).
func (s *Server) rebuildTraceSummaries(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, true) {
		return
	}
	if !s.current(r).Features["span_store"] {
		problem(w, 404, "feature_disabled", "Span store is disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Span storage unavailable", errNoStorage)
		return
	}
	from, to, ok := parseRollupDays(r)
	if !ok || !to.After(from.Add(-time.Nanosecond)) || to.Sub(from) > 31*24*time.Hour {
		problem(w, 400, "invalid_range", "from and to must be YYYY-MM-DD, at most 31 days apart")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 2*time.Minute)
	defer cancel()
	var res store.SpanRebuildResult
	var err error
	if s.base.Spans.AnalyticsStoreEngine() {
		var ch clickhousestore.SpanSink
		if ch, err = s.engineSpans(); err == nil {
			res.Traces, res.Sessions, err = ch.RebuildSummaries(ctx, from, to.AddDate(0, 0, 1))
		}
	} else {
		res, err = s.store.RebuildSpanSummaries(ctx, from, to.AddDate(0, 0, 1))
	}
	if cerr := (*copyReadError)(nil); errors.As(err, &cerr) || err != nil && s.base.Spans.AnalyticsStoreEngine() {
		s.failAs(w, r, "trace_summary_rebuild_failed", 503, "analytics_store_unavailable", "Trace summaries could not be rebuilt: the analytics store could not be read", err)
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Trace summaries could not be rebuilt", err)
		return
	}
	s.log.InfoContext(r.Context(), "trace_summary_rebuild", "request_id", requestIDOf(r), "from", from.Format("2006-01-02"), "to", to.Format("2006-01-02"), "traces", res.Traces, "sessions", res.Sessions)
	corekit.WriteJSON(w, 200, res)
}

func (s *Server) spanSettingsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["span_store"] {
		problem(w, 404, "feature_disabled", "Span store is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

func (s *Server) getSpanStoreSettings(w http.ResponseWriter, r *http.Request) {
	if !s.spanSettingsReady(w, r, false) {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.controlMu.Lock()
	c, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	adminJSONResponse(w, map[string]any{"version": version, "spans": c.Spans.Effective(), "override": c.Spans.Override(), "yaml": s.base.Spans.Base(), "sources": c.Spans.Sources(),
		"writer": s.base.Spans.Writer(), "writer_sources": s.base.Spans.WriterSources(), "retention_days_applied": spanRetentionDays(c), "restart_required": false, "writer_restart_required": true, "applies_to": "next_request"})
}

func (s *Server) putSpanStoreSettings(w http.ResponseWriter, r *http.Request) {
	s.writeSpanStoreSettings(w, r, false)
}

func (s *Server) revertSpanStoreSettings(w http.ResponseWriter, r *http.Request) {
	s.writeSpanStoreSettings(w, r, true)
}

// writeSpanStoreSettings stores the whole runtime policy (PUT) or removes
// the override (DELETE), at the configuration version the editor read.
func (s *Server) writeSpanStoreSettings(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.spanSettingsReady(w, r, true) {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 16<<10)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for name := range fields {
		if name != "version" && (revert || name != "spans") {
			problem(w, 400, "invalid_span_store_settings", "Span store settings take version and, for PUT, the whole spans policy")
			return
		}
	}
	var input struct {
		Version *int64                  `json:"version"`
		Spans   *config.SpanStorePolicy `json:"spans"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		problem(w, 400, "invalid_span_store_settings", "Invalid span store settings: "+spanSettingsError(err))
		return
	}
	if input.Version == nil || *input.Version < 0 || !revert && input.Spans == nil {
		problem(w, 400, "invalid_span_store_settings", "Version required; PUT requires the whole spans policy; DELETE accepts version only")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.controlMu.Lock()
	base, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	if version != *input.Version {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	candidate, err := cloneConfig(base)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	if candidate.Spans, err = s.base.Spans.WithPolicy(input.Spans); err != nil {
		problem(w, 400, "invalid_span_store_settings", "Invalid span store settings: "+err.Error())
		return
	}
	if err = candidate.ValidateCandidate(); err != nil {
		problem(w, 400, "invalid_span_store_settings", "Span store settings are not valid within the configuration")
		return
	}
	actor, _ := s.readSession(r)
	_, err = s.store.SetSpanStorePolicy(store.WithAuditActor(ctx, actor.UserID), input.Spans, *input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if errors.Is(err, store.ErrSpanStorePolicyNotFound) {
		problem(w, 404, "not_found", "No span store settings override exists")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration update unavailable", err)
		return
	}
	if err = s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_sync_pending", "Update committed; refresh configuration before retrying", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// spanSettingsError keeps a validation message (it names only settings
// and bounds) and hides decoder internals.
func spanSettingsError(err error) string {
	msg := err.Error()
	if strings.HasPrefix(msg, "spans.") || strings.HasPrefix(msg, "span store") || strings.HasPrefix(msg, "unknown span store") {
		return msg
	}
	return "spans must be one object with every setting"
}

// StartSpanStore builds the writer, starts it and runs the partition and
// retention maintenance (hourly) and the analytics store copy of the spans
// until ctx ends. The writer itself stops in FlushSpanStore, after the
// last request, so its queue is drained.
func (s *Server) StartSpanStore(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	if s.store == nil {
		close(done)
		return done
	}
	if s.spans == nil {
		// SetStore builds it; a test server may not have.
		close(done)
		return done
	}
	s.spans.start()
	copyDone := s.startSpanCopy(ctx)
	go func() {
		defer close(done)
		defer func() { <-copyDone }()
		defer corekit.RecoverWorker(s.log, "StartSpanStore")
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		// With the analytics store engine, completed end-user erasures are
		// applied there within about half a minute, as the copy would.
		erasures := time.NewTicker(30 * time.Second)
		defer erasures.Stop()
		if !s.base.Spans.AnalyticsStoreEngine() {
			erasures.Stop()
		} else {
			w := s.base.Spans.Writer()
			s.log.Info("span_store_engine", "engine", w.Engine, "batch_size", w.BatchSize, "flush_interval", w.FlushInterval, "queue_size", w.QueueSize)
		}
		maintain := func() {
			if c := s.config.Load(); c.Features["span_store"] && !s.Panicked() {
				s.runSpanMaintenance(ctx, c)
			}
		}
		maintain()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				maintain()
			case <-erasures.C:
				// Whatever the span_store flag: spans already written keep
				// the label until an erasure reaches them.
				if !s.Panicked() {
					s.applyEngineErasures(ctx)
				}
			}
		}
	}()
	return done
}

// runSpanMaintenance creates the partitions of today and the next two days
// ahead of the writer, and drops the ones older than the retention.
func (s *Server) runSpanMaintenance(ctx context.Context, c *config.Config) {
	now := time.Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	mctx, cancel := s.backgroundStoreContext(ctx, 30*time.Second)
	defer cancel()
	if s.base.Spans.AnalyticsStoreEngine() {
		s.runEngineSpanMaintenance(mctx, c, now)
		// Spans the database held before the switch still age out: no
		// partition is created, the old ones are dropped by the retention.
		res, err := s.store.DropSpanPartitionsBefore(mctx, today.AddDate(0, 0, -spanRetentionDays(c)), c.Spans.Effective().RetainedMaxTraces)
		if err != nil && ctx.Err() == nil {
			s.log.Warn("span_retention_failed", "engine", "database", "error", err)
		} else if len(res.DroppedPartitions) > 0 {
			s.log.Info("span_retention", "engine", "database", "dropped_partitions", len(res.DroppedPartitions))
		}
		return
	}
	if err := s.store.EnsureSpanPartitions(mctx, []time.Time{today, today.AddDate(0, 0, 1), today.AddDate(0, 0, 2)}, s.base.Spans.Writer().MaxConnections); err != nil {
		if ctx.Err() == nil {
			s.log.Warn("span_partition_create_failed", "error", err)
		}
		return
	}
	// A partition goes once its whole day is older than the retention, so
	// a span is kept at least retention_days.
	cutoff := today.AddDate(0, 0, -spanRetentionDays(c))
	res, err := s.store.DropSpanPartitionsBefore(mctx, cutoff, c.Spans.Effective().RetainedMaxTraces)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("span_retention_failed", "error", err)
		}
		return
	}
	if len(res.DroppedPartitions) > 0 || res.DeletedTraces > 0 || res.RetainedSpans > 0 {
		s.log.Info("span_retention", "dropped_partitions", len(res.DroppedPartitions), "retained_spans", res.RetainedSpans, "deleted_trace_summaries", res.DeletedTraces, "deleted_session_summaries", res.DeletedSessions)
	}
	if res.RetainedFull {
		s.log.Warn("span_retained_table_full", "retained_max_traces", c.Spans.Effective().RetainedMaxTraces)
	}
}

// FlushSpanStore stops the writer once no request can enqueue any more,
// writing what its queue still holds within ctx.
func (s *Server) FlushSpanStore(ctx context.Context) error {
	if s.spans == nil {
		return nil
	}
	return s.spans.shutdown(ctx)
}
