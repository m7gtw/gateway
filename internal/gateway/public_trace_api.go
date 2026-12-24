package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// The public trace, evaluation and evaluator API
// (public_trace_api, a tenant flag). A key of a team reads that team's
// traces and spans (traces:read), its evaluation results
// (evaluations:read) and its evaluators (evaluators:read), and keeps its
// evaluators as code from CI (evaluators:write). The key never names a
// team: every read is bound to the key's team (and that team's current
// organization) before it is counted, paged or built into a tree, so
// another team's objects answer 404 or are simply absent. A key is never a
// content reader: no message content, judge reasoning, tool names or price
// entries leave through this API. Every call counts in the key's
// requests-per-minute policies.

func (s *Server) publicTraceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/traces", s.publicListTraces)
	mux.HandleFunc("GET /v1/traces/{trace_id}", s.publicGetTrace)
	mux.HandleFunc("GET /v1/evaluations", s.publicListEvaluations)
	mux.HandleFunc("GET /v1/evaluators", s.publicListEvaluators)
	mux.HandleFunc("POST /v1/evaluators", s.publicCreateEvaluator)
	mux.HandleFunc("GET /v1/evaluators/{name}", s.publicGetEvaluator)
	mux.HandleFunc("PUT /v1/evaluators/{name}", s.publicPutEvaluator)
	mux.HandleFunc("POST /v1/evaluators/{name}/publish", s.publicPublishEvaluator)
}

// publicKey checks the flags, then authenticates a key with one of scopes
// (the first is the one a refusal names).
func (s *Server) publicKey(w http.ResponseWriter, r *http.Request, scopes ...string) (*config.Key, *config.Config, bool) {
	return s.publicKeyFor(w, r, true, scopes...)
}

// publicKeyFor is publicKey; spans false admits a route that reads no
// span (the review queues and comments).
func (s *Server) publicKeyFor(w http.ResponseWriter, r *http.Request, spans bool, scopes ...string) (*config.Key, *config.Config, bool) {
	// The flags first, as the other flagged public routes answer
	// (datasets, prompts, vector stores, agents): with the API off every
	// caller reads 404 feature_disabled.
	if c := s.current(r); !c.Features[publicTraceAPIFlag] || spans && !c.Features["span_store"] {
		problem(w, 404, "feature_disabled", "The public trace API is disabled")
		return nil, nil, false
	}
	k := s.caller(w, r)
	if k == nil {
		return nil, nil, false
	}
	scope := scopes[0]
	for _, sc := range scopes {
		if hasScope(k, sc) {
			scope = sc
			break
		}
	}
	if !hasScope(k, scope) {
		problem(w, 403, "scope_forbidden", "Key does not allow this route: it needs "+strings.Join(scopes, " or "))
		return nil, nil, false
	}
	// The scope the key holds is admitted as callerFor admits it: the
	// team's plan, then one request in the key's concurrency caps and RPM
	// counters.
	if !s.admitScope(w, r, k, scope, false) {
		return nil, nil, false
	}
	c := s.current(r)
	if !c.Features[publicTraceAPIFlag] || spans && !c.Features["span_store"] {
		problem(w, 404, "feature_disabled", "The public trace API is disabled")
		return nil, nil, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Trace storage unavailable", errNoStorage)
		return nil, nil, false
	}
	if k.Team == "" {
		problem(w, 403, "team_required", "Traces and evaluations belong to a team; use a key of a team")
		return nil, nil, false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return k, c, true
}

// publicFields reads fields= against the groups an endpoint offers;
// empty takes the defaults.
func publicFields(w http.ResponseWriter, r *http.Request, offered, defaults []string) (map[string]bool, bool) {
	out := map[string]bool{"core": true}
	raw := r.URL.Query().Get("fields")
	if raw == "" {
		for _, d := range defaults {
			out[d] = true
		}
		return out, true
	}
	for _, name := range strings.Split(raw, ",") {
		name = strings.TrimSpace(name)
		if !corekit.ContainsString(offered, name) {
			problem(w, 400, "invalid_request", "fields takes a comma-separated list of: "+strings.Join(offered, ", "))
			return nil, false
		}
		out[name] = true
	}
	return out, true
}

// publicVisibility is what a key's query may name: tags, sessions, end
// users and cost with their features, results with evaluations:read and
// evaluation_results; never content.
func (s *Server) publicVisibility(c *config.Config, k *config.Key) queryVisibility {
	vis := queryVisibility{Tags: c.Features["usage_tags"], Session: c.Features["session_tracking"], EndUser: c.Features["end_user_tracking"], Cost: c.Features["usage_valuation"],
		Results: evaltypes.ResultsOn(c) && hasScope(k, "evaluations:read"), Hidden: map[string]bool{}}
	vis.Hidden["tools.available"] = !c.Features[queryToolFieldsFlag]
	vis.Hidden["tools.called"] = !c.Features[queryToolFieldsFlag]
	vis.Hidden[querylang.FieldOrganization] = !c.Features["organizations"]
	vis.Hidden["prompt.source"] = !c.Features[config.PromptTrackingFlag]
	vis.Hidden[querylang.FieldReviewQueue] = true
	return vis
}

// publicSpan is a span as a key reads it.
func publicSpan(sp store.SpanRow, fields map[string]bool, vis queryVisibility) store.SpanRow {
	redactSpan(&sp, vis.Tags, vis.Session, vis.EndUser, vis.Cost && fields["cost"])
	// Price entries and structure (tool names) are for console readers
	// with prices:read and content_structure:read.
	redactPriceAttributes(&sp, false)
	if sp.Kind == store.SpanKindApp && sp.Subkind == appSubkindTool {
		dropAttributes(&sp, func(k string) bool { return k == "tool" || k == "call_id" })
	}
	redactStructure(&sp, false)
	if fields["attributes"] && strings.Contains(string(sp.Attributes), `"request_identity"`) {
		dropAttributes(&sp, func(k string) bool { return k == "request_identity" })
	}
	if !fields["attributes"] {
		sp.Attributes, sp.Events, sp.Links = nil, nil, nil
	}
	sp.CaptureID = ""
	return sp
}

// publicListTraces answers GET /v1/traces: the team's traces (or spans,
// scope=spans) matching q in [from, to), newest first, by cursor.
func (s *Server) publicListTraces(w http.ResponseWriter, r *http.Request) {
	k, c, ok := s.publicKey(w, r, "traces:read")
	if !ok {
		return
	}
	v := r.URL.Query()
	scope := v.Get("scope")
	if scope == "" {
		scope = store.TraceScopeTraces
	}
	if scope != store.TraceScopeTraces && scope != store.TraceScopeSpans {
		problem(w, 400, "invalid_request", "scope must be traces or spans")
		return
	}
	offered := []string{"core", "cost", "evaluations"}
	if scope == store.TraceScopeSpans {
		offered = append(offered, "attributes")
	}
	fields, ok := publicFields(w, r, offered, []string{"cost"})
	if !ok {
		return
	}
	if fields["evaluations"] && !hasScope(k, "evaluations:read") {
		problem(w, 403, "scope_forbidden", "fields=evaluations needs a key that also holds evaluations:read")
		return
	}
	from, to, ok := publicRange(w, r, explorerDefaultRange, explorerMaxRange)
	if !ok {
		return
	}
	limit, ok := publicLimit(w, r, 50, 200)
	if !ok {
		return
	}
	vis := s.publicVisibility(c, k)
	teams := []string{k.Team}
	parsed, err := corekit.ParseTraceQuery(scope, v.Get("q"), vis, c.Features[corekit.TraceQueryFlag])
	if err != nil {
		problem(w, 400, "invalid_query", err.Error())
		return
	}
	q := store.TraceQuery{Scope: scope, Teams: teams, From: from, To: to, Limit: limit + 1, Attributes: fields["attributes"]}
	if raw := v.Get("cursor"); raw != "" {
		cur, err := store.ParseTraceCursor(raw)
		if err != nil {
			problem(w, 400, "invalid_request", "cursor is not one this endpoint returned")
			return
		}
		q.After = cur
	}
	ctx, cancel := s.requestStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	var resultTeams []string
	if vis.Results {
		resultTeams = teams
	}
	q.Expr, _, err = s.resolveQuery(ctx, scope, parsed, queryReader{request: r, teams: teams, resultTeams: resultTeams}, from, to)
	if err != nil {
		s.explorerFailure(w, r, err)
		return
	}
	body := map[string]any{"scope": scope, "from": from, "to": to, "query": v.Get("q"), "cost_shown": vis.Cost && fields["cost"]}
	var ids []string
	more, next := false, ""
	if scope == store.TraceScopeSpans {
		rows, err := s.explorerSpans(ctx, q)
		if err != nil {
			s.explorerFailure(w, r, err)
			return
		}
		if more = len(rows) > limit; more {
			rows = rows[:limit]
			last := rows[len(rows)-1]
			next = store.EncodeTraceCursor(store.SpanCursor(last))
		}
		out := make([]publicSpanItem, len(rows))
		for i := range rows {
			out[i] = publicSpanItem{SpanRow: publicSpan(rows[i], fields, vis)}
			ids = append(ids, rows[i].TraceID)
		}
		if fields["evaluations"] {
			results := s.publicResultsOf(ctx, c, teams, uniqueStrings(ids))
			for i := range out {
				for _, res := range results {
					if res.TraceID == out[i].TraceID && (res.SpanID == out[i].SpanID || res.SpanID == "" && res.RequestID != "" && res.RequestID == out[i].RequestID && out[i].Kind == store.SpanKindRequest) {
						out[i].Evaluations = append(out[i].Evaluations, res)
					}
				}
			}
		}
		body["data"] = out
	} else {
		rows, err := s.explorerTraces(ctx, q)
		if err != nil {
			s.explorerFailure(w, r, err)
			return
		}
		if more = len(rows) > limit; more {
			rows = rows[:limit]
			last := rows[len(rows)-1]
			next = store.EncodeTraceCursor(store.TraceCursor{At: last.FirstAt, ID: last.TraceID, Team: last.TeamID})
		}
		out := make([]publicTraceItem, len(rows))
		for i, row := range rows {
			if !vis.Cost || !fields["cost"] {
				row.CostUSD, row.CostState = nil, ""
			}
			if !vis.Session {
				row.SessionID = ""
			}
			if !vis.EndUser {
				row.EndUser = ""
			}
			if row.Models == nil {
				row.Models = []string{}
			}
			out[i] = publicTraceItem{TraceSummary: row.TraceSummary, DurationUS: max(0, row.LastAt.Sub(row.FirstAt).Microseconds())}
			ids = append(ids, row.TraceID)
		}
		if fields["evaluations"] {
			results := s.publicResultsOf(ctx, c, teams, ids)
			for i := range out {
				for _, res := range results {
					if res.TraceID == out[i].TraceID {
						out[i].Evaluations = append(out[i].Evaluations, res)
					}
				}
			}
		}
		body["data"] = out
	}
	body["has_more"] = more
	if more {
		body["next_cursor"] = next
	}
	corekit.WriteJSON(w, 200, body)
}

type publicTraceItem struct {
	store.TraceSummary
	DurationUS  int64              `json:"duration_us"`
	Evaluations []publicEvaluation `json:"evaluations,omitempty"`
}

type publicSpanItem struct {
	store.SpanRow
	Evaluations []publicEvaluation `json:"evaluations,omitempty"`
}

// appTotals are what the application's own model spans add beside the
// gateway's: the tokens and estimated cost of the app model calls the
// gateway did not serve (a call it served is its request span's, so it is
// counted once).
type appTotals struct {
	ModelSpans      int     `json:"model_spans"`
	InputTokens     *int64  `json:"input_tokens"`
	OutputTokens    *int64  `json:"output_tokens"`
	TotalTokens     *int64  `json:"total_tokens"`
	CostUSD         *string `json:"cost_usd,omitempty"`
	CostState       string  `json:"cost_state,omitempty"`
	ServedByGateway int     `json:"served_by_gateway"`
}

// computeAppTotals folds a trace's app model spans.
func computeAppTotals(spans []store.SpanRow, withCost bool) *appTotals {
	served := store.ServedAppSpans(spans)
	t := &appTotals{CostState: "none"}
	cost := new(big.Rat)
	for _, sp := range spans {
		if sp.Kind != store.SpanKindApp || sp.Subkind != corekit.AppSubkindLLM && sp.Subkind != appSubkindEmbedding {
			continue
		}
		if _, ok := served[[3]string{sp.TeamID, sp.TraceID, sp.SpanID}]; ok {
			t.ServedByGateway++
			continue
		}
		t.ModelSpans++
		t.InputTokens, t.OutputTokens = addInt64(t.InputTokens, sp.InputTokens), addInt64(t.OutputTokens, sp.OutputTokens)
		switch {
		case (sp.CostState == "known" || sp.CostState == "estimated") && sp.CostUSD != nil:
			if v, ok := new(big.Rat).SetString(*sp.CostUSD); ok {
				cost.Add(cost, v)
			}
			if t.CostState == "none" {
				t.CostState = sp.CostState
			} else if t.CostState == "known" && sp.CostState == "estimated" {
				t.CostState = "estimated"
			} else if t.CostState == "unknown" {
				t.CostState = "partial"
			}
		default:
			if t.CostState == "none" {
				t.CostState = "unknown"
			} else if t.CostState == "known" || t.CostState == "estimated" {
				t.CostState = "partial"
			}
		}
	}
	if t.ModelSpans == 0 && t.ServedByGateway == 0 {
		return nil
	}
	if t.InputTokens != nil || t.OutputTokens != nil {
		var total int64
		if t.InputTokens != nil {
			total += *t.InputTokens
		}
		if t.OutputTokens != nil {
			total += *t.OutputTokens
		}
		t.TotalTokens = &total
	}
	if withCost && t.CostState != "none" && t.CostState != "unknown" {
		text := strings.TrimRight(strings.TrimRight(cost.FloatString(12), "0"), ".")
		t.CostUSD = &text
	}
	if !withCost {
		t.CostState = ""
	}
	return t
}

func addInt64(a, b *int64) *int64 {
	if b == nil {
		return a
	}
	if a == nil {
		v := *b
		return &v
	}
	v := *a + *b
	return &v
}

// publicGetTrace answers GET /v1/traces/{trace_id}: the team's spans of
// the trace in tree order, with the summary.
func (s *Server) publicGetTrace(w http.ResponseWriter, r *http.Request) {
	k, c, ok := s.publicKey(w, r, "traces:read")
	if !ok {
		return
	}
	id := r.PathValue("trace_id")
	if !telemetry.ValidTraceID(id) {
		problem(w, 400, "invalid_trace_id", "Invalid trace ID: 32 lowercase hex characters")
		return
	}
	fields, ok := publicFields(w, r, []string{"core", "cost", "attributes", "evaluations"}, []string{"cost", "attributes"})
	if !ok {
		return
	}
	if fields["evaluations"] && !hasScope(k, "evaluations:read") {
		problem(w, 403, "scope_forbidden", "fields=evaluations needs a key that also holds evaluations:read")
		return
	}
	ctx, cancel := s.requestStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	teams := []string{k.Team}
	trace, _, err := s.readStoredTrace(ctx, id, teams)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && len(trace.Spans) == 0 {
		problem(w, 404, "trace_not_found", "No trace of the key's team has this ID")
		return
	}
	if err != nil {
		s.failAs(w, r, "trace_read_failed", 503, "storage_unavailable", "Trace unavailable", err)
		return
	}
	vis := s.publicVisibility(c, k)
	withCost := vis.Cost && fields["cost"]
	totals := computeAppTotals(trace.Spans, withCost)
	spans := make([]publicSpanItem, len(trace.Spans))
	for i, sp := range trace.Spans {
		spans[i] = publicSpanItem{SpanRow: publicSpan(sp, fields, vis)}
	}
	sort.SliceStable(spans, func(i, j int) bool { return spans[i].StartedAt.Before(spans[j].StartedAt) })
	if trace.Summary != nil {
		if !withCost {
			trace.Summary.CostUSD, trace.Summary.CostState = nil, ""
		}
		if !vis.Session {
			trace.Summary.SessionID = ""
		}
		if !vis.EndUser {
			trace.Summary.EndUser = ""
		}
	}
	body := map[string]any{"trace_id": id, "summary": trace.Summary, "spans": spans, "truncated": trace.Truncated, "cost_shown": withCost}
	if totals != nil {
		body["app_totals"] = totals
	}
	if fields["evaluations"] {
		results := s.publicResultsOf(ctx, c, teams, []string{id})
		for i := range spans {
			for _, res := range results {
				if res.SpanID == spans[i].SpanID || res.SpanID == "" && res.RequestID != "" && res.RequestID == spans[i].RequestID && spans[i].Kind == store.SpanKindRequest {
					spans[i].Evaluations = append(spans[i].Evaluations, res)
				}
			}
		}
		body["evaluations"] = results
	}
	corekit.WriteJSON(w, 200, body)
}

// publicEvaluation is a result as a key reads it: no judge reasoning, no
// console identity, no comment text (a person's words).
type publicEvaluation struct {
	ID               string          `json:"id"`
	Name             string          `json:"name"`
	DataType         string          `json:"data_type"`
	MetricType       string          `json:"metric_type,omitempty"`
	Value            *float64        `json:"value,omitempty"`
	StringValue      string          `json:"string_value,omitempty"`
	ValueJSON        json.RawMessage `json:"value_json,omitempty"`
	Assessment       string          `json:"assessment,omitempty"`
	Status           string          `json:"status,omitempty"`
	StatusReason     string          `json:"status_reason,omitempty"`
	Error            json.RawMessage `json:"error,omitempty"`
	Source           string          `json:"source"`
	Scope            string          `json:"scope,omitempty"`
	TraceID          string          `json:"trace_id,omitempty"`
	SpanID           string          `json:"span_id,omitempty"`
	RequestID        string          `json:"request_id,omitempty"`
	SessionID        string          `json:"session_id,omitempty"`
	RunID            string          `json:"run_id,omitempty"`
	EvaluatorID      string          `json:"evaluator_id,omitempty"`
	EvaluatorVersion *int64          `json:"evaluator_version,omitempty"`
	JudgeTraceID     string          `json:"judge_trace_id,omitempty"`
	JudgeCostUSD     *string         `json:"judge_cost_usd,omitempty"`
	JudgeCostState   string          `json:"judge_cost_state,omitempty"`
	ReasoningState   string          `json:"reasoning_state,omitempty"`
	CreatedAt        time.Time       `json:"created_at"`
}

func toPublicEvaluation(sc store.EvalScore) publicEvaluation {
	p := publicEvaluation{ID: sc.ID, Name: sc.Name, DataType: sc.DataType, MetricType: sc.MetricType, Value: sc.Value, StringValue: sc.StringVal, ValueJSON: sc.ValueJSON, Assessment: sc.Assessment, Status: sc.Status,
		StatusReason: sc.StatusReason, Error: sc.Error, Source: sc.Source, Scope: sc.Scope, TraceID: sc.TraceID, SpanID: sc.SpanID, RequestID: sc.RequestID, SessionID: sc.SessionID, RunID: sc.RunID,
		EvaluatorID: sc.EvaluatorID, EvaluatorVersion: sc.EvaluatorVersion, JudgeTraceID: sc.JudgeTraceID, JudgeCostUSD: sc.JudgeCostUSD, JudgeCostState: sc.JudgeCostState, CreatedAt: sc.CreatedAt}
	if sc.ReasoningRef != "" {
		p.ReasoningState = "withheld"
	}
	return p
}

// publicResultsOf reads the team's results of some traces; a failed read
// leaves them out (they are an enrichment of a trace read).
func (s *Server) publicResultsOf(ctx context.Context, c *config.Config, teams, traceIDs []string) []publicEvaluation {
	if len(traceIDs) == 0 || !evaltypes.ResultsOn(c) {
		return nil
	}
	rows, err := s.listResults(ctx, store.EvaluationFilter{Teams: teams, TraceIDs: traceIDs, Limit: pageResultLimit})
	if err != nil {
		s.log.WarnContext(ctx, "public_trace_evaluations_unavailable", "error", err)
		return nil
	}
	out := make([]publicEvaluation, 0, len(rows))
	for _, sc := range rows {
		out = append(out, toPublicEvaluation(sc))
	}
	return out
}

func publicRange(w http.ResponseWriter, r *http.Request, def, maxRange time.Duration) (time.Time, time.Time, bool) {
	v := r.URL.Query()
	to := time.Now().UTC()
	if raw := v.Get("to"); raw != "" {
		t, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			problem(w, 400, "invalid_range", "to must be an RFC 3339 time")
			return to, to, false
		}
		to = t.UTC()
	}
	from := to.Add(-def)
	if raw := v.Get("from"); raw != "" {
		if d, err := time.ParseDuration(strings.TrimPrefix(raw, "-")); err == nil && strings.HasPrefix(raw, "-") {
			from = to.Add(-d)
		} else if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			from = t.UTC()
		} else {
			problem(w, 400, "invalid_range", "from must be an RFC 3339 time or a negative duration such as -15m")
			return from, to, false
		}
	}
	if !from.Before(to) || to.Sub(from) > maxRange {
		problem(w, 400, "invalid_range", "from must be before to, at most 92 days apart")
		return from, to, false
	}
	return from, to, true
}

func publicLimit(w http.ResponseWriter, r *http.Request, def, maxLimit int) (int, bool) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > maxLimit {
		problem(w, 400, "invalid_request", "limit must be 1 to "+strconv.Itoa(maxLimit))
		return 0, false
	}
	return n, true
}

// publicEvaluationTerms are the keys q of GET /v1/evaluations takes.
var publicEvaluationTerms = []string{"name", "source", "assessment", "status", "evaluator", "metric_type", "trace_id", "span_id", "request_id", "session", "run"}

// publicListEvaluations answers GET /v1/evaluations: the team's results,
// newest first, by cursor, narrowed by q (space-separated key:value terms)
// or the same keys as parameters.
func (s *Server) publicListEvaluations(w http.ResponseWriter, r *http.Request) {
	k, c, ok := s.publicKey(w, r, "evaluations:read")
	if !ok {
		return
	}
	if !evaltypes.ResultsOn(c) {
		problem(w, 404, "feature_disabled", "Evaluation results are disabled")
		return
	}
	terms := map[string]string{}
	for _, key := range publicEvaluationTerms {
		if v := r.URL.Query().Get(key); v != "" {
			terms[key] = v
		}
	}
	for _, part := range strings.Fields(r.URL.Query().Get("q")) {
		key, value, found := strings.Cut(part, ":")
		if !found || value == "" || !corekit.ContainsString(publicEvaluationTerms, key) {
			problem(w, 400, "invalid_query", "q takes space-separated key:value terms of: "+strings.Join(publicEvaluationTerms, ", "))
			return
		}
		terms[key] = value
	}
	for _, v := range terms {
		if len(v) > 256 {
			problem(w, 400, "invalid_query", "A term's value is at most 256 characters")
			return
		}
	}
	limit, ok := publicLimit(w, r, 50, 200)
	if !ok {
		return
	}
	f := store.EvaluationFilter{Teams: []string{k.Team}, Name: terms["name"], Assessment: terms["assessment"], Status: terms["status"], EvaluatorID: terms["evaluator"], MetricType: terms["metric_type"],
		TraceID: terms["trace_id"], SpanID: terms["span_id"], SessionID: terms["session"], RunID: terms["run"], Limit: limit + 1}
	if src := terms["source"]; src != "" {
		f.Source = []string{src}
	}
	if id := terms["request_id"]; id != "" {
		f.RequestIDs = []string{id}
	}
	if r.URL.Query().Get("from") != "" || r.URL.Query().Get("to") != "" {
		from, to, ok := publicRange(w, r, 30*24*time.Hour, 3650*24*time.Hour)
		if !ok {
			return
		}
		f.CreatedFrom, f.CreatedTo = from, to
	}
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		at, id, err := store.ParseEvaluationCursor(raw)
		if err != nil {
			problem(w, 400, "invalid_request", "cursor is not one this endpoint returned")
			return
		}
		f.AfterAt, f.AfterID = at, id
	}
	ctx, cancel := s.requestStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	rows, err := s.listResults(ctx, f)
	if err != nil {
		s.failAs(w, r, "public_evaluations_failed", 503, "storage_unavailable", "Evaluation results unavailable", err)
		return
	}
	body := map[string]any{"has_more": len(rows) > limit}
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		body["next_cursor"] = store.EvaluationCursor(last.CreatedAt, last.ID)
	}
	out := make([]publicEvaluation, 0, len(rows))
	for _, sc := range rows {
		out = append(out, toPublicEvaluation(sc))
	}
	body["data"] = out
	corekit.WriteJSON(w, 200, body)
}

// --- evaluators as code ---

// publicEvaluatorReady adds the evaluator flags to the key checks.
func (s *Server) publicEvaluatorReady(w http.ResponseWriter, r *http.Request, write bool) (*config.Key, *config.Config, bool) {
	scopes := []string{"evaluators:read", "evaluators:write"}
	if write {
		scopes = []string{"evaluators:write"}
	}
	k, c, ok := s.publicKey(w, r, scopes...)
	if !ok {
		return nil, nil, false
	}
	// Without the evaluation module the routes answer as with the flag off.
	if eehooks.Evals == nil || !c.Features["evals"] || write && !evaltypes.EvaluatorsOn(c) {
		problem(w, 404, "feature_disabled", "Evaluators are disabled")
		return nil, nil, false
	}
	return k, c, true
}

// teamEvaluatorByName finds the team's evaluator with that name.
func (s *Server) teamEvaluatorByName(ctx context.Context, team, name string) (store.EvalEvaluator, bool, error) {
	items, err := s.store.ListEvaluators(ctx, false, []string{team})
	if err != nil {
		return store.EvalEvaluator{}, false, err
	}
	for _, ev := range items {
		if ev.TeamID == team && ev.Name == name {
			return ev, true, nil
		}
	}
	return store.EvalEvaluator{}, false, nil
}

func (s *Server) publicListEvaluators(w http.ResponseWriter, r *http.Request) {
	k, c, ok := s.publicEvaluatorReady(w, r, false)
	if !ok {
		return
	}
	items, err := s.store.ListEvaluators(r.Context(), false, []string{k.Team})
	if err != nil {
		s.failAs(w, r, "public_evaluators_failed", 503, "storage_unavailable", "Evaluators unavailable", err)
		return
	}
	out := make([]evaltypes.EvaluatorView, 0, len(items))
	for _, ev := range items {
		if ev.TeamID == k.Team {
			out = append(out, s.evaluatorViewOf(c, ev))
		}
	}
	corekit.WriteJSON(w, 200, map[string]any{"data": out})
}

func (s *Server) publicGetEvaluator(w http.ResponseWriter, r *http.Request) {
	k, c, ok := s.publicEvaluatorReady(w, r, false)
	if !ok {
		return
	}
	ev, found, err := s.teamEvaluatorByName(r.Context(), k.Team, r.PathValue("name"))
	if err != nil {
		s.failAs(w, r, "public_evaluators_failed", 503, "storage_unavailable", "Evaluators unavailable", err)
		return
	}
	if !found {
		problem(w, 404, "evaluator_not_found", "No evaluator of the key's team has this name")
		return
	}
	corekit.WriteJSON(w, 200, s.evaluatorViewOf(c, ev))
}

func (s *Server) publicCreateEvaluator(w http.ResponseWriter, r *http.Request) {
	s.publicSaveEvaluator(w, r, "", true)
}

func (s *Server) publicPutEvaluator(w http.ResponseWriter, r *http.Request) {
	s.publicSaveEvaluator(w, r, r.PathValue("name"), false)
}

// publicSaveEvaluator stores a definition as a new draft version of the
// team's evaluator with that name (created when there is none): live
// traffic keeps the published version until publish. The key's team is
// the evaluator's; a team field in the body must name it.
func (s *Server) publicSaveEvaluator(w http.ResponseWriter, r *http.Request, name string, create bool) {
	k, c, ok := s.publicEvaluatorReady(w, r, true)
	if !ok {
		return
	}
	var in store.EvalEvaluator
	if !decodeIdentity(w, r, &in) {
		return
	}
	if in.TeamID != "" && in.TeamID != k.Team {
		problem(w, 403, "team_forbidden", "An evaluator of the key belongs to the key's team")
		return
	}
	if create {
		name = in.Name
	}
	if !corekit.ValidName(name, 80) {
		problem(w, 400, "invalid_evaluator", "The evaluator's name is 1 to 80 characters without line breaks")
		return
	}
	if in.Name != "" && in.Name != name {
		problem(w, 400, "invalid_evaluator", "The name in the body differs from the name in the path")
		return
	}
	existing, found, err := s.teamEvaluatorByName(r.Context(), k.Team, name)
	if err != nil {
		s.failAs(w, r, "public_evaluators_failed", 503, "storage_unavailable", "Evaluators unavailable", err)
		return
	}
	if create && found {
		problem(w, 409, "evaluator_exists", "The team already has an evaluator with this name; PUT /v1/evaluators/{name} saves a new version")
		return
	}
	in.ID, in.TeamID, in.Name = evaltypes.EvalID("ev"), k.Team, name
	if found {
		in.ID = existing.ID
	}
	in.Status, in.PausedReason, in.PublishedVersion, in.ManagedBy, in.UpdatedAt, in.UpdatedBy, in.Version = "", "", nil, "", nil, "", 0
	if !s.codeEvaluatorAllowed(w, r, in) {
		return
	}
	if _, err := s.checkEvaluatorDefinition(c, &in); err != nil {
		problem(w, 400, "invalid_evaluator", err.Error())
		return
	}
	if err := s.checkPromptPaths(c, in); err != nil {
		problem(w, 400, "invalid_evaluator", err.Error())
		return
	}
	out, err := s.store.SaveEvaluator(r.Context(), in, store.EvaluatorSave{UniqueName: true, SpecText: s.evaluatorSpecText(c, in)}, keyActor(k), requestIDOf(r))
	if err != nil {
		s.evaluatorWriteProblem(w, r, err)
		return
	}
	status := http.StatusOK
	if !found {
		status = http.StatusCreated
	}
	// gateway:problem-client the local found flag selects only success status 200 or 201
	corekit.WriteManagedJSON(w, status, s.evaluatorViewOf(c, out))
}

// keyActor names a key as the actor of a write, in the audit and in the
// evaluator's updated_by.
func keyActor(k *config.Key) string { return "key:" + k.ID }

// publicPublishEvaluator publishes a version (the latest by default) of the
// team's evaluator: live traffic runs it from the next span. Audited, with
// the key as the actor, under the same checks as the console's publish.
func (s *Server) publicPublishEvaluator(w http.ResponseWriter, r *http.Request) {
	k, c, ok := s.publicEvaluatorReady(w, r, true)
	if !ok {
		return
	}
	ev, found, err := s.teamEvaluatorByName(r.Context(), k.Team, r.PathValue("name"))
	if err != nil {
		s.failAs(w, r, "public_evaluators_failed", 503, "storage_unavailable", "Evaluators unavailable", err)
		return
	}
	if !found {
		problem(w, 404, "evaluator_not_found", "No evaluator of the key's team has this name")
		return
	}
	var in struct {
		Version int64 `json:"version"`
	}
	if r.ContentLength != 0 && !decodeIdentity(w, r, &in) {
		return
	}
	if in.Version < 0 {
		problem(w, 400, "invalid_request", "version is a positive integer; omit it to publish the latest")
		return
	}
	if in.Version == 0 {
		in.Version = ev.Version
	}
	v, err := s.readVersion(r.Context(), c, ev.ID, in.Version)
	if err != nil {
		s.evalProblem(w, r, err)
		return
	}
	def, err := v.Evaluator()
	var defOut evaltypes.EvaluatorOutput
	if err == nil {
		defOut, err = s.checkEvaluatorDefinition(c, &def)
	}
	if err == nil {
		err = s.checkPromptPaths(c, def)
	}
	if err != nil {
		problem(w, 400, "invalid_evaluator", "This version cannot run: "+err.Error())
		return
	}
	if !s.codeEvaluatorAllowed(w, r, def) {
		return
	}
	if s.publishRefusedByGuardrail(w, c, ev.ID, def, defOut) {
		return
	}
	if field := s.placeholderField(def, defOut); field != "" {
		problem(w, 422, "placeholder_unfilled", "Replace the template's <<FILL: ...>> placeholder in the "+field+" before publishing")
		return
	}
	if def.Type != store.EvaluatorTypeRule && def.Type != store.EvaluatorTypeCode && def.Filter == "" {
		problem(w, 422, "filter_required", "Give the evaluator a filter before publishing it: a judge that calls a model does not run on every span, trace or session")
		return
	}
	if def.MaxDailyCostUSD != nil && def.Type != store.EvaluatorTypeRule && !s.aliasRateKnown(r.Context(), c, def.JudgeModel) {
		problem(w, 422, "ceiling_needs_price", "The judge route "+def.JudgeModel+" has no price: a daily cost ceiling cannot be enforced on it. Price the route or remove the ceiling")
		return
	}
	out, err := s.store.PublishEvaluator(r.Context(), ev.ID, false, []string{k.Team}, in.Version, keyActor(k), requestIDOf(r))
	if err != nil {
		s.evaluatorWriteProblem(w, r, err)
		return
	}
	s.refreshLiveEvaluators(r.Context())
	corekit.WriteManagedJSON(w, 200, s.evaluatorViewOf(c, out))
}
