package store

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/querylang"
)

// The trace explorer's reads (trace_explorer): a list of traces
// (one row per trace summary) and a list of spans over one query, their
// facet counts, and the evaluation figures of a time range. The query is a
// list of typed terms over an allowlist of fields; each engine maps a field
// to its own expression and every value is a bound parameter. The team
// predicate runs in SQL before any bound, aggregate or page.

// TraceQuery selects traces or spans.
type TraceQuery struct {
	Scope string
	// Teams bounds the rows: nil is unscoped, an empty slice nothing.
	Teams    []string
	From, To time.Time
	Terms    []TraceTerm
	// Expr is the parsed query: AND, OR and NOT over terms,
	// with every evaluation and text term already resolved to a set. It
	// is joined to Terms by AND.
	Expr *querylang.Expr
	// TraceIDs, when not nil, keeps only these traces (an evaluation or
	// feedback term the gateway resolved first; at most MaxTraceIDFilter).
	TraceIDs []string
	// ExcludeTraceIDs drops these traces (a negated evaluation term).
	ExcludeTraceIDs []string
	// After is the last row of the previous page.
	After *TraceCursor
	Limit int
	// Attributes makes a span list return each span's attributes, which a
	// list leaves out by default (the thread of an agent run reads them).
	Attributes bool
	// StepSeconds, when positive, is the histogram's step instead of
	// HistogramStep (a monitor's own steps, counted from the Unix epoch).
	StepSeconds int64
}

// HistogramStepOf is the step of a query's histogram in seconds.
func HistogramStepOf(q TraceQuery) int64 {
	if q.StepSeconds > 0 {
		return q.StepSeconds
	}
	return int64(HistogramStep(q.From, q.To) / time.Second)
}

// MaxTraceIDFilter bounds a resolved evaluation term.
const MaxTraceIDFilter = 2000

// TraceCursor is a page position: the row's time and identity. Trace is
// set for a span (see SpanCursor).
type TraceCursor struct {
	At    time.Time
	ID    string
	Team  string
	Trace string
}

// SpanCursor is the page position after a span. A span ID is unique only
// inside its trace, and a trace ID only inside its team: two spans that
// start in the same microsecond with the same span ID are told apart by
// their trace and team, so a page boundary between them loses neither.
func SpanCursor(r SpanRow) TraceCursor {
	return TraceCursor{At: r.StartedAt, ID: r.SpanID, Trace: r.TraceID, Team: r.TeamID}
}

// EncodeTraceCursor writes a cursor as an opaque string.
func EncodeTraceCursor(c TraceCursor) string {
	b, _ := json.Marshal(map[string]any{"v": 1, "t": c.At.UTC().Format(time.RFC3339Nano), "id": c.ID, "team": c.Team, "trace": c.Trace})
	return base64.RawURLEncoding.EncodeToString(b)
}

// ParseTraceCursor reads EncodeTraceCursor's output.
func ParseTraceCursor(raw string) (*TraceCursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(b) > 1024 {
		return nil, ErrTraceQuery
	}
	var c struct {
		V     int    `json:"v"`
		T     string `json:"t"`
		ID    string `json:"id"`
		Team  string `json:"team"`
		Trace string `json:"trace"`
	}
	if json.Unmarshal(b, &c) != nil || c.V != 1 || c.ID == "" || len(c.ID) > 64 || len(c.Team) > 256 || len(c.Trace) > 64 {
		return nil, ErrTraceQuery
	}
	at, err := time.Parse(time.RFC3339Nano, c.T)
	if err != nil {
		return nil, ErrTraceQuery
	}
	return &TraceCursor{At: at, ID: c.ID, Team: c.Team, Trace: c.Trace}, nil
}

// TraceListRow is one trace of the list: a team's summary of it.
type TraceListRow struct {
	TeamID string `json:"team_id"`
	TraceSummary
}

// FacetCount is one value of a facet.
type FacetCount struct {
	Value string `json:"value"`
	Count int64  `json:"count"`
}

// TraceFacets is what the facet rail shows for a query.
type TraceFacets struct {
	Total  int64                   `json:"total"`
	Facets map[string][]FacetCount `json:"facets"`
	// Max holds the largest value of a counted number (trace.errors,
	// trace.spans), for a range facet.
	Max map[string]int64 `json:"max"`
}

// ExplorerLimit bounds a page: 50 by default, at most 200 and the one more
// row a caller asks for to know whether a page follows.
func ExplorerLimit(n int) int {
	if n <= 0 {
		return 50
	}
	return min(n, 201)
}

// pgTraceWhere is the window, the team scope, the terms and the resolved
// trace sets, for either PostgreSQL table.
func pgTraceWhere(q TraceQuery, timeColumn string, columns map[string]TraceColumn, args *[]any) (string, error) {
	d := pgDialect(columns, args)
	where := timeColumn + " >= " + d.Arg(q.From) + " AND " + timeColumn + " < " + d.Arg(q.To)
	teamClause := ""
	if q.Teams != nil {
		// The reader's teams, and of each only what it recorded in its
		// current organization (both tables carry the organization).
		teams := d.Arg(q.Teams)
		teamClause = " AND " + teamRows("team_id", "organization_id", teams)
		where += teamClause
	}
	if q.TraceIDs != nil {
		where += " AND trace_id = ANY(" + d.Arg(q.TraceIDs) + "::text[])"
	}
	if len(q.ExcludeTraceIDs) > 0 {
		where += " AND NOT (trace_id = ANY(" + d.Arg(q.ExcludeTraceIDs) + "::text[]))"
	}
	d.Related = pgRelated(q, teamClause, args)
	// Topic terms join the table this statement reads.
	table := "gateway_trace_summaries"
	if timeColumn == "started_at" {
		table = "gateway_spans"
	}
	d.Units = pgUnits(d.Arg, table)
	terms, err := CompileTraceQuery(q, d)
	if err != nil {
		return "", err
	}
	if terms != "" {
		where += " AND " + terms
	}
	return where, nil
}

// RelatedWindow is how far beyond the time range the spans a related term
// reads may start: a child after the end of the range (its trace or its
// parent started inside it), a parent before its start.
const RelatedWindow = 24 * time.Hour

// pgRelated writes a related term as a semi-join on the span table,
// bounded by the time range and by the reader's own team scope (the same
// clause as the outer statement's, so a related term never reads a span
// the list would not show).
func pgRelated(q TraceQuery, teamClause string, args *[]any) func(rel string, sub *querylang.Expr) (string, error) {
	return func(rel string, sub *querylang.Expr) (string, error) {
		d := pgDialect(pgSpanColumns, args)
		from, to := q.From, q.To.Add(RelatedWindow)
		outer, inner := "(team_id, trace_id)", "team_id, trace_id"
		extra := ""
		switch {
		case q.Scope == querylang.ScopeTraces && rel == querylang.RelChild:
		case q.Scope == querylang.ScopeSpans && rel == querylang.RelChild:
			outer, inner, extra = "(team_id, trace_id, span_id)", "team_id, trace_id, parent_span_id", " AND parent_span_id IS NOT NULL"
		case q.Scope == querylang.ScopeSpans && rel == querylang.RelParent:
			outer, inner = "(team_id, trace_id, parent_span_id)", "team_id, trace_id, span_id"
			from, to = q.From.Add(-RelatedWindow), q.To
		default:
			return "", fmt.Errorf("%w: %s. terms are not read in the %s scope", ErrTraceQuery, rel, q.Scope)
		}
		window := "started_at >= " + d.Arg(from) + " AND started_at < " + d.Arg(to)
		pred, err := CompileTraceExpr(querylang.ScopeSpans, sub, d)
		if err != nil {
			return "", err
		}
		return "(" + outer + " IN (SELECT " + inner + " FROM gateway_spans WHERE " + window + teamClause + extra + " AND " + pred + "))", nil
	}
}

// recentFirst lists the lower bounds a newest-first page is tried with:
// the hour before its upper bound, then the whole range. Rows are stored
// in time order, so the newest slice is a small part of the range; when
// it already holds a full page it is the answer, and most pages stop
// there (measured at a million traces in three days: the first page of a
// day went from 142 ms to 64, of the whole range from 365 to 64, of the
// spans of a day from 409 to 74). A filter too sparse for the slice costs
// the second read; a trace or span named by its ID goes straight to it.
func recentFirst(q TraceQuery) []time.Time {
	upper := q.To
	if q.After != nil && q.After.At.Before(upper) {
		upper = q.After.At
	}
	for _, t := range append(append([]TraceTerm{}, q.Terms...), q.Expr.TopTerms()...) {
		if (t.Field == "trace_id" || t.Field == "span_id" || t.Field == "request_id") && t.Op == TermEq && !t.Negate {
			return []time.Time{q.From}
		}
	}
	if lower := upper.Add(-time.Hour); lower.After(q.From) && q.TraceIDs == nil {
		return []time.Time{lower, q.From}
	}
	return []time.Time{q.From}
}

// ListTraces pages through the trace summaries of a query, newest first.
// It returns at most Limit rows; the caller asks for one more to know
// whether a page follows.
func (s *Store) ListTraces(ctx context.Context, q TraceQuery) ([]TraceListRow, error) {
	if q.Teams != nil && len(q.Teams) == 0 || q.TraceIDs != nil && len(q.TraceIDs) == 0 {
		return []TraceListRow{}, nil
	}
	q.Scope = TraceScopeTraces
	var out []TraceListRow
	for _, lower := range recentFirst(q) {
		slice := q
		slice.From = lower
		rows, err := s.listTraces(ctx, slice)
		if err != nil {
			return nil, err
		}
		if out = rows; len(rows) >= ExplorerLimit(q.Limit) {
			break
		}
	}
	return out, nil
}

func (s *Store) listTraces(ctx context.Context, q TraceQuery) ([]TraceListRow, error) {
	out := []TraceListRow{}
	args := []any{}
	where, err := pgTraceWhere(q, "first_at", pgTraceColumns, &args)
	if err != nil {
		return nil, err
	}
	if q.After != nil {
		args = append(args, q.After.At, q.After.ID, q.After.Team)
		where += fmt.Sprintf(" AND (first_at,trace_id,team_id) < ($%d::timestamptz,$%d,$%d)", len(args)-2, len(args)-1, len(args))
	}
	rows, err := s.pool.Query(ctx, `SELECT team_id,trace_id,first_at,last_at,coalesce(root_span_id,''),coalesce(root_request_id,''),coalesce(root_name,''),spans,requests,llm_calls,tool_calls,errors,fell_back,cache_hits,guardrail_flags,dropped_spans,cost_state,cost_usd::text,input_tokens,output_tokens,models,coalesce(session_id,''),coalesce(end_user,''),origin,updated_at
 FROM gateway_trace_summaries WHERE `+where+fmt.Sprintf(` ORDER BY first_at DESC,trace_id DESC,team_id DESC LIMIT %d`, ExplorerLimit(q.Limit)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r TraceListRow
		t := &r.TraceSummary
		if err := rows.Scan(&r.TeamID, &t.TraceID, &t.FirstAt, &t.LastAt, &t.RootSpanID, &t.RootRequestID, &t.RootName, &t.Spans, &t.Requests, &t.LLMCalls, &t.ToolCalls, &t.Errors, &t.FellBack, &t.CacheHits, &t.GuardrailFlags, &t.DroppedSpans, &t.CostState, &t.CostUSD, &t.InputTokens, &t.OutputTokens, &t.Models, &t.SessionID, &t.EndUser, &t.Origin, &t.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// spanListColumns is spanSelectColumns without the attribute, event and
// link bodies: a list row never carries them.
var spanListColumns = strings.Replace(spanSelectColumns, ",attributes,events,links,", ",NULL::jsonb,NULL::jsonb,NULL::jsonb,", 1)

// ListSpans pages through the spans of a query, newest first, the newest
// slice of the range first (recentFirst: the day partitions older than a
// slice that fills the page are never read).
func (s *Store) ListSpans(ctx context.Context, q TraceQuery) ([]SpanRow, error) {
	if q.Teams != nil && len(q.Teams) == 0 || q.TraceIDs != nil && len(q.TraceIDs) == 0 {
		return []SpanRow{}, nil
	}
	q.Scope = TraceScopeSpans
	var out []SpanRow
	for _, lower := range recentFirst(q) {
		slice := q
		slice.From = lower
		rows, err := s.listSpans(ctx, slice)
		if err != nil {
			return nil, err
		}
		if out = rows; len(rows) >= ExplorerLimit(q.Limit) {
			break
		}
	}
	return out, nil
}

func (s *Store) listSpans(ctx context.Context, q TraceQuery) ([]SpanRow, error) {
	out := []SpanRow{}
	args := []any{}
	where, err := pgTraceWhere(q, "started_at", pgSpanColumns, &args)
	if err != nil {
		return nil, err
	}
	if q.After != nil {
		// A position without its trace (a cursor issued before spans
		// carried one) sorts after every span of its time and span ID, so
		// it continues where it did before.
		args = append(args, q.After.At, q.After.ID, q.After.Trace, q.After.Team)
		where += fmt.Sprintf(" AND (started_at,span_id,trace_id,team_id) < ($%d::timestamptz,$%d,$%d,$%d)", len(args)-3, len(args)-2, len(args)-1, len(args))
	}
	columns := spanListColumns
	if q.Attributes {
		columns = strings.Replace(spanSelectColumns, ",attributes,events,links,", ",attributes,NULL::jsonb,NULL::jsonb,", 1)
	}
	rows, err := s.pool.Query(ctx, `SELECT `+columns+` FROM gateway_spans WHERE `+where+fmt.Sprintf(` ORDER BY started_at DESC,span_id DESC,trace_id DESC,team_id DESC LIMIT %d`, ExplorerLimit(q.Limit)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanSpan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// facetValueLimit bounds the values one facet lists (the most frequent).
const facetValueLimit = 50

// Facets counts a query's rows by each facet value (only is one facet's
// name, or "" for all of the scope's).
func (s *Store) Facets(ctx context.Context, q TraceQuery, only string) (TraceFacets, error) {
	out := TraceFacets{Facets: map[string][]FacetCount{}, Max: map[string]int64{}}
	if q.Teams != nil && len(q.Teams) == 0 || q.TraceIDs != nil && len(q.TraceIDs) == 0 {
		return out, nil
	}
	args := []any{}
	var where, base string
	var err error
	branches := map[string]string{}
	if q.Scope == TraceScopeSpans {
		if where, err = pgTraceWhere(q, "started_at", pgSpanColumns, &args); err != nil {
			return out, err
		}
		base = `SELECT team_id,kind,status,origin,coalesce(model,'') AS model,coalesce(provider,'') AS provider,
 (kind='request' AND coalesce(attributes @> '{"fell_back":true}',false)) AS fell,(kind='cache' AND coalesce(attributes @> '{"hit":true}',false)) AS hit,
 (kind='guardrail' AND coalesce(attributes->>'outcome','') IN ('blocked','masked','would_block','would_mask')) AS flagged FROM gateway_spans WHERE ` + where
		branches = map[string]string{
			"span.kind":         `SELECT 'span.kind',kind,count(*) FROM m GROUP BY 2`,
			"status":            `SELECT 'status',status,count(*) FROM m GROUP BY 2`,
			"origin":            `SELECT 'origin',origin,count(*) FROM m GROUP BY 2`,
			"team":              `SELECT 'team',team_id,count(*) FROM m GROUP BY 2`,
			"fell_back":         `SELECT 'fell_back',fell::text,count(*) FROM m GROUP BY 2`,
			"cache":             `SELECT 'cache',CASE WHEN hit THEN 'hit' ELSE 'none' END,count(*) FROM m GROUP BY 2`,
			"guardrail.flagged": `SELECT 'guardrail.flagged',flagged::text,count(*) FROM m GROUP BY 2`,
			"model":             `(SELECT 'model',model,count(*) FROM m WHERE model<>'' GROUP BY 2 ORDER BY 3 DESC,2 LIMIT ` + fmt.Sprint(facetValueLimit) + `)`,
			"provider":          `(SELECT 'provider',provider,count(*) FROM m WHERE provider<>'' GROUP BY 2 ORDER BY 3 DESC,2 LIMIT ` + fmt.Sprint(facetValueLimit) + `)`,
		}
	} else {
		q.Scope = TraceScopeTraces
		if where, err = pgTraceWhere(q, "first_at", pgTraceColumns, &args); err != nil {
			return out, err
		}
		base = `SELECT team_id,origin,errors,fell_back,cache_hits,guardrail_flags,models,spans FROM gateway_trace_summaries WHERE ` + where
		branches = map[string]string{
			"status":            `SELECT 'status',CASE WHEN errors>0 THEN 'error' ELSE 'ok' END,count(*) FROM m GROUP BY 2`,
			"origin":            `SELECT 'origin',origin,count(*) FROM m GROUP BY 2`,
			"team":              `SELECT 'team',team_id,count(*) FROM m GROUP BY 2`,
			"fell_back":         `SELECT 'fell_back',fell_back::text,count(*) FROM m GROUP BY 2`,
			"cache":             `SELECT 'cache',CASE WHEN cache_hits>0 THEN 'hit' ELSE 'none' END,count(*) FROM m GROUP BY 2`,
			"guardrail.flagged": `SELECT 'guardrail.flagged',(guardrail_flags>0)::text,count(*) FROM m GROUP BY 2`,
			"model":             `(SELECT 'model',x,count(*) FROM m,unnest(models) AS x GROUP BY 2 ORDER BY 3 DESC,2 LIMIT ` + fmt.Sprint(facetValueLimit) + `)`,
			"trace.errors":      `SELECT '#trace.errors','',coalesce(max(errors),0) FROM m UNION ALL SELECT '#trace.spans','',coalesce(max(spans),0) FROM m`,
		}
	}
	sql := `WITH m AS MATERIALIZED (` + base + `) SELECT '#total','',count(*) FROM m`
	for _, name := range FacetFields(q.Scope) {
		if b, ok := branches[name]; ok && (only == "" || only == name) {
			sql += ` UNION ALL ` + b
		}
	}
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var facet, value string
		var n int64
		if err := rows.Scan(&facet, &value, &n); err != nil {
			return out, err
		}
		switch {
		case facet == "#total":
			out.Total = n
		case strings.HasPrefix(facet, "#"):
			out.Max[facet[1:]] = n
		default:
			out.Facets[facet] = append(out.Facets[facet], FacetCount{Value: value, Count: n})
		}
	}
	SortFacets(out.Facets)
	return out, rows.Err()
}

// SortFacets orders each facet's values by count, then value.
func SortFacets(facets map[string][]FacetCount) {
	for _, values := range facets {
		sort.Slice(values, func(i, j int) bool {
			if values[i].Count != values[j].Count {
				return values[i].Count > values[j].Count
			}
			return values[i].Value < values[j].Value
		})
	}
}

// EvaluationFigure counts the results of one name in a time range: one
// per evaluator or feedback label, for the explorer's lenses and facets.
type EvaluationFigure struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	Pass   int64  `json:"pass"`
	Fail   int64  `json:"fail"`
	None   int64  `json:"none"`
	Total  int64  `json:"total"`
	// Mean is the mean of the numeric values, when any.
	Mean *float64 `json:"mean,omitempty"`
	// Labels counts categorical values (at most 12 per name).
	Labels []FacetCount `json:"labels,omitempty"`
}

// EvaluationFigureRow is one group an engine counted.
type EvaluationFigureRow struct {
	Name, Source, Assessment, Label string
	Count                           int64
	Sum                             float64
	Valued                          int64
}

// FoldEvaluationFigures merges both engines' groups by name and source.
func FoldEvaluationFigures(rows []EvaluationFigureRow) []EvaluationFigure {
	type key struct{ name, source string }
	figures := map[key]*EvaluationFigure{}
	sums := map[key][2]float64{}
	labels := map[key]map[string]int64{}
	for _, r := range rows {
		k := key{r.Name, r.Source}
		f := figures[k]
		if f == nil {
			f = &EvaluationFigure{Name: r.Name, Source: r.Source}
			figures[k], labels[k] = f, map[string]int64{}
		}
		f.Total += r.Count
		switch r.Assessment {
		case "pass":
			f.Pass += r.Count
		case "fail":
			f.Fail += r.Count
		default:
			f.None += r.Count
		}
		if r.Label != "" {
			labels[k][r.Label] += r.Count
		}
		s := sums[k]
		sums[k] = [2]float64{s[0] + r.Sum, s[1] + float64(r.Valued)}
	}
	out := make([]EvaluationFigure, 0, len(figures))
	for k, f := range figures {
		if s := sums[k]; s[1] > 0 {
			mean := s[0] / s[1]
			f.Mean = &mean
		}
		for label, n := range labels[k] {
			f.Labels = append(f.Labels, FacetCount{Value: label, Count: n})
		}
		sort.Slice(f.Labels, func(i, j int) bool {
			if f.Labels[i].Count != f.Labels[j].Count {
				return f.Labels[i].Count > f.Labels[j].Count
			}
			return f.Labels[i].Value < f.Labels[j].Value
		})
		if len(f.Labels) > 12 {
			f.Labels = f.Labels[:12]
		}
		out = append(out, *f)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Total != out[j].Total {
			return out[i].Total > out[j].Total
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Source < out[j].Source
	})
	return out
}

// EvaluationFigureRows counts the valid, finished results attached to a
// trace and written in [from, to), by name, source, assessment and label,
// in the reader's teams (nil: every team).
func (s *Store) EvaluationFigureRows(ctx context.Context, teams []string, from, to time.Time) ([]EvaluationFigureRow, error) {
	if teams != nil && len(teams) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT name,source,coalesce(assessment,''),CASE WHEN metric_type='categorical' THEN left(coalesce(string_value,''),80) ELSE '' END,count(*),coalesce(sum(value) FILTER (WHERE metric_type IN('score','boolean')),0),count(value) FILTER (WHERE metric_type IN('score','boolean'))
 FROM gateway_eval_scores WHERE created_at >= $1 AND created_at < $2 AND `+teamScopeRows("team_id", "organization_id", "$3")+` AND valid AND status='ok' AND coalesce(trace_id,'')<>'' AND scope IN('span','trace')
 GROUP BY 1,2,3,4 ORDER BY 5 DESC LIMIT 2000`, from, to, teams)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvaluationFigureRow{}
	for rows.Next() {
		var r EvaluationFigureRow
		if err := rows.Scan(&r.Name, &r.Source, &r.Assessment, &r.Label, &r.Count, &r.Sum, &r.Valued); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// TraceRecord is one of the gateway's own records about a request of a
// trace, for the Logs tab: what kind it is, when, and where it opens.
type TraceRecord struct {
	Time      time.Time `json:"time"`
	Kind      string    `json:"kind"`
	Title     string    `json:"title"`
	Detail    string    `json:"detail,omitempty"`
	RequestID string    `json:"request_id,omitempty"`
	SpanID    string    `json:"span_id,omitempty"`
	// Status is ok, error or empty.
	Status string `json:"status,omitempty"`
	// Link names the console screen that holds the record: request,
	// receipts, audit, content or evaluations; with ID where it takes one.
	Link   string `json:"link,omitempty"`
	LinkID string `json:"link_id,omitempty"`
	TeamID string `json:"-"`
	// Amount is a charge line's amount, shown only with the valuation.
	Amount *string `json:"amount_usd,omitempty"`
}

// TraceRecordOptions says which record kinds a reader may be shown.
type TraceRecordOptions struct {
	ChargeLines  bool
	Receipts     bool
	Reservations bool
	Audit        bool
}

// TraceRecordLimit bounds the records of each kind one read returns.
const TraceRecordLimit = 200

// TraceRecords reads the gateway's own records of the given requests of a
// trace in the authorized teams: request log rows, charge lines, delivery
// receipts, quota reservations and audit entries. requestIDs nil reads the
// whole trace. truncated reports a kind that hit its bound.
func (s *Store) TraceRecords(ctx context.Context, traceID string, requestIDs, teams []string, o TraceRecordOptions) (out []TraceRecord, truncated bool, err error) {
	out = []TraceRecord{}
	if teams != nil && len(teams) == 0 {
		return out, false, nil
	}
	// %s: the reader's scope over the row, then the request column. A request log row names
	// its organization; a receipt or a reservation records none and is
	// asked of the request log.
	const scope = `($2::text[] IS NULL OR %s) AND ($3::text[] IS NULL OR %s = ANY($3::text[]))`
	collect := func(sql string, scan func(interface{ Scan(...any) error }) (TraceRecord, error)) error {
		rows, err := s.pool.Query(ctx, sql, traceID, teams, requestIDs, TraceRecordLimit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		n := 0
		for rows.Next() {
			r, err := scan(rows)
			if err != nil {
				return err
			}
			if n++; n > TraceRecordLimit {
				truncated = true
				continue
			}
			out = append(out, r)
		}
		return rows.Err()
	}
	usageIDs := map[int64]TraceRecord{}
	ids := []int64{}
	err = collect(`SELECT e.id,e.occurred_at,e.request_id,e.team,e.operation,e.model,coalesce(e.provider,''),e.status,e.duration_ms,coalesce(e.error_code,'') FROM gateway_usage_events e
 WHERE e.trace_id=$1 AND `+fmt.Sprintf(scope, teamRows("e.team", "e.organization_id", "$2"), "e.request_id")+` ORDER BY e.occurred_at,e.id LIMIT $4`, func(row interface{ Scan(...any) error }) (TraceRecord, error) {
		var id, duration int64
		var status int
		var operation, model, provider, code string
		r := TraceRecord{Kind: "request_log", Link: "request"}
		if err := row.Scan(&id, &r.Time, &r.RequestID, &r.TeamID, &operation, &model, &provider, &status, &duration, &code); err != nil {
			return r, err
		}
		r.LinkID = r.RequestID
		r.Title = "Request log: " + operation + " " + model
		r.Detail = fmt.Sprintf("HTTP %d, %d ms", status, duration)
		if provider != "" {
			r.Detail += ", " + provider
		}
		if code != "" {
			r.Detail += ", " + code
		}
		r.Status = "ok"
		if status >= 400 {
			r.Status = "error"
		}
		usageIDs[id] = r
		ids = append(ids, id)
		return r, nil
	})
	if err != nil {
		return nil, false, err
	}
	if o.ChargeLines && len(ids) > 0 {
		lines, err := s.pool.Query(ctx, `SELECT usage_id,attempt,provider,model,outcome,status,final,state,amount_usd::text FROM gateway_usage_charge_lines WHERE usage_id=ANY($1) ORDER BY usage_id,attempt LIMIT $2`, ids, TraceRecordLimit+1)
		if err != nil {
			return nil, false, err
		}
		n := 0
		for lines.Next() {
			var id int64
			var attempt int
			var status *int
			var provider, model, outcome, state string
			var final bool
			var amount *string
			if err := lines.Scan(&id, &attempt, &provider, &model, &outcome, &status, &final, &state, &amount); err != nil {
				lines.Close()
				return nil, false, err
			}
			if n++; n > TraceRecordLimit {
				truncated = true
				continue
			}
			parent := usageIDs[id]
			r := TraceRecord{Time: parent.Time, Kind: "charge_line", RequestID: parent.RequestID, TeamID: parent.TeamID, Link: "request", LinkID: parent.RequestID, Amount: amount,
				Title: fmt.Sprintf("Charge line: attempt %d, %s %s", attempt, provider, model), Detail: outcome + ", cost " + state, Status: "ok"}
			if status != nil {
				r.Detail += fmt.Sprintf(", HTTP %d", *status)
			}
			if final {
				r.Detail += ", final"
			}
			if outcome != LineAnswered {
				r.Status = "error"
			}
			out = append(out, r)
		}
		lines.Close()
		if err := lines.Err(); err != nil {
			return nil, false, err
		}
	}
	if o.Receipts {
		err = collect(`SELECT d.accepted_at,d.request_id,d.team,d.state,d.reason,d.internal_event_id FROM gateway_durable_usage d
 WHERE d.trace_id=$1 AND `+fmt.Sprintf(scope, requestRows("d.team", "d.request_id", "d.accepted_at", "d.organization_id", "$2"), "d.request_id")+` ORDER BY d.accepted_at LIMIT $4`, func(row interface{ Scan(...any) error }) (TraceRecord, error) {
			var state, reason string
			r := TraceRecord{Kind: "delivery_receipt", Link: "receipts"}
			if err := row.Scan(&r.Time, &r.RequestID, &r.TeamID, &state, &reason, &r.LinkID); err != nil {
				return r, err
			}
			r.Title, r.Detail, r.Status = "Delivery receipt: "+state, reason, "ok"
			if state == "indeterminate" {
				r.Status = "error"
			}
			return r, nil
		})
		if err != nil {
			return nil, false, err
		}
	}
	if o.Reservations {
		err = collect(`SELECT q.created_at,q.request_id,q.team_id,q.state,q.model,q.settled_at FROM gateway_quota_reservations q
 WHERE q.trace_id=$1 AND `+fmt.Sprintf(scope, requestRows("q.team_id", "q.request_id", "q.created_at", "q.organization_id", "$2"), "q.request_id")+` ORDER BY q.created_at LIMIT $4`, func(row interface{ Scan(...any) error }) (TraceRecord, error) {
			var state, model string
			var settled *time.Time
			r := TraceRecord{Kind: "quota_reservation"}
			if err := row.Scan(&r.Time, &r.RequestID, &r.TeamID, &state, &model, &settled); err != nil {
				return r, err
			}
			r.Title, r.Detail, r.Status = "Quota reservation: "+state, model, "ok"
			if settled != nil {
				r.Detail += ", settled " + settled.UTC().Format(time.RFC3339)
			}
			return r, nil
		})
		if err != nil {
			return nil, false, err
		}
	}
	if o.Audit && len(usageIDs) > 0 {
		// Audit rows carry no team: they are read only for the requests the
		// team predicate above already chose, and only for a reader the
		// caller found to hold audit:read over every team.
		seen := map[string]bool{}
		requests := []string{}
		for _, r := range usageIDs {
			if !seen[r.RequestID] {
				seen[r.RequestID] = true
				requests = append(requests, r.RequestID)
			}
		}
		rows, err := s.pool.Query(ctx, `SELECT occurred_at,action,target_id,request_id FROM gateway_identity_audit WHERE request_id=ANY($1) ORDER BY occurred_at,id LIMIT $2`, requests, TraceRecordLimit+1)
		if err != nil {
			return nil, false, err
		}
		n := 0
		for rows.Next() {
			r := TraceRecord{Kind: "audit", Link: "audit", Status: "ok"}
			var action, target string
			if err := rows.Scan(&r.Time, &action, &target, &r.RequestID); err != nil {
				rows.Close()
				return nil, false, err
			}
			if n++; n > TraceRecordLimit {
				truncated = true
				continue
			}
			r.Title, r.Detail, r.LinkID = "Admin audit: "+action, target, r.RequestID
			out = append(out, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, false, err
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	return out, truncated, nil
}

// EvaluationTraceFilter selects the traces an evaluation or feedback term
// names: the traces with a valid, finished result that matches, written at
// or after From.
type EvaluationTraceFilter struct {
	// Teams bounds the results: nil is unscoped, an empty slice nothing.
	Teams []string
	// From and To bound when the results were written; a zero To is open.
	From, To time.Time
	// Name is the evaluator or label name; empty is any.
	Name string
	// Sources keeps these sources (feedback terms); empty is any.
	Sources    []string
	Assessment string
	// ValueOp and Value compare the numeric value (TermEq, TermGT, ...).
	ValueOp string
	Value   float64
	// Label keeps the results whose categorical value is this label.
	Label string
	// Version keeps the results of one evaluator version; Submitter those
	// one submitter sent.
	Version   int64
	Submitter string
	// CountOp and Count compare the number of matching results per trace.
	CountOp string
	Count   int64
	// EvaluatorID keeps one evaluator's own runs (a route
	// experiment): its results by ID, never a same-named score sent by a
	// client or a reviewer, and never a judge guardrail's check, which
	// judges another text than the live evaluator does.
	EvaluatorID string
	// GroupBy names what the term selects: "" the traces,
	// GroupSessions the sessions or GroupEndUsers the end users whose
	// results match (any result of the session or the end user: on its
	// spans and traces, and on the session itself).
	GroupBy string
}

// The units an evaluation term may select.
const (
	GroupSessions = "session_id"
	GroupEndUsers = "end_user"
)

// EvaluationGroupColumn is the result column a filter groups by, with the
// scopes of results it counts.
func EvaluationGroupColumn(f EvaluationTraceFilter) (column, scopes string) {
	switch f.GroupBy {
	case GroupSessions, GroupEndUsers:
		return f.GroupBy, "'span','trace','session'"
	}
	return "trace_id", "'span','trace'"
}

// SQLCompare is the SQL operator of a term operator, "" when it has none.
func SQLCompare(op string) string {
	return map[string]string{TermEq: "=", TermGT: ">", TermGTE: ">=", TermLT: "<", TermLTE: "<="}[op]
}

// EvaluationTraceIDs lists the traces of a filter, the most recently
// judged first, at most MaxTraceIDFilter+1 so the caller can tell a
// truncated set.
func (s *Store) EvaluationTraceIDs(ctx context.Context, f EvaluationTraceFilter) ([]string, error) {
	f.GroupBy = ""
	keys, err := s.evaluationKeys(ctx, f)
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = k[1]
	}
	return out, err
}

// EvaluationGroupKeys lists the (team, session) or (team, end user) pairs
// of a filter grouped by session or end user: a session ID or an
// end user is only unique within its team.
func (s *Store) EvaluationGroupKeys(ctx context.Context, f EvaluationTraceFilter) ([][2]string, error) {
	return s.evaluationKeys(ctx, f)
}

func (s *Store) evaluationKeys(ctx context.Context, f EvaluationTraceFilter) ([][2]string, error) {
	if f.Teams != nil && len(f.Teams) == 0 {
		return nil, nil
	}
	args := []any{f.From, f.Teams}
	arg := func(v any) string { args = append(args, v); return fmt.Sprintf("$%d", len(args)) }
	column, scopes := EvaluationGroupColumn(f)
	where := `created_at >= $1 AND ` + teamScopeRows("team_id", "organization_id", "$2") + ` AND valid AND status='ok' AND coalesce(` + column + `,'')<>'' AND scope IN(` + scopes + `)`
	if !f.To.IsZero() {
		where += " AND created_at < " + arg(f.To)
	}
	if f.Name != "" {
		where += " AND name=" + arg(f.Name)
	}
	if len(f.Sources) > 0 {
		where += " AND source=ANY(" + arg(f.Sources) + "::text[])"
	}
	if f.Assessment != "" {
		where += " AND coalesce(assessment,'')=" + arg(f.Assessment)
	}
	if op := SQLCompare(f.ValueOp); op != "" {
		where += " AND value " + op + " " + arg(f.Value)
	}
	if f.Label != "" {
		where += " AND coalesce(string_value,'')=" + arg(f.Label)
	}
	if f.Version > 0 {
		where += " AND evaluator_version=" + arg(f.Version)
	}
	if f.Submitter != "" {
		where += " AND coalesce(submitter,'')=" + arg(f.Submitter)
	}
	if f.EvaluatorID != "" {
		where += " AND evaluator_id=" + arg(f.EvaluatorID) + " AND created_by NOT LIKE 'guardrail:%'"
	}
	having := ""
	if op := SQLCompare(f.CountOp); op != "" {
		having = " HAVING count(*) " + op + " " + arg(f.Count)
	}
	// A trace ID names one trace across teams; a session or an end user is
	// counted per team.
	group, team := column, "''"
	if f.GroupBy != "" {
		group, team = "team_id,"+column, "team_id"
	}
	rows, err := s.pool.Query(ctx, `SELECT `+team+`,`+column+` FROM gateway_eval_scores WHERE `+where+` GROUP BY `+group+having+fmt.Sprintf(` ORDER BY max(created_at) DESC,`+column+` LIMIT %d`, MaxTraceIDFilter+1), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := [][2]string{}
	for rows.Next() {
		var k [2]string
		if err := rows.Scan(&k[0], &k[1]); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// traceAlertScope limits a team's alerts about a trace to those recorded in
// the team's current organization: an alert raised under the former
// organization does not come back when the trace or the request ID is seen
// again after the team moved. An alert records its organization at each
// raise (migration 236), and that decides. Only an alert raised
// before migration 236 records none, and for it the request log row nearest
// to the alert answers: nearest to its last occurrence, which is the one its
// detail describes (an alert that fires again keeps its first instant and
// takes the new detail). That fallback compares the gateway's clock with
// the database's.
var traceAlertScope = recordedOrganization("a.recorded_organization_id", inOrganizationOf("a.recorded_organization_id", "a.team_id"), `(CASE WHEN coalesce(a.detail->>'request_id','')<>'' THEN `+requestInCurrentOrganization("a.team_id", "(a.detail->>'request_id')", "a.last_seen_at", "NULL")+` ELSE `+traceInCurrentOrganization("a.team_id", "(a.detail->>'trace_id')", "a.last_seen_at")+` END)`)

// TraceAlerts lists the alerts whose detail names the trace or one of its
// requests, in the reader's scope (nil: every alert), as Logs tab records:
// the alerts of its teams about what they recorded in their current
// organization, and the alerts raised in an organization it reads by
// organization.
func (s *Store) TraceAlerts(ctx context.Context, traceID string, requestIDs, teams []string) ([]TraceRecord, error) {
	if teams != nil && len(teams) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT a.first_seen_at,a.id,a.title,a.severity,a.state,a.team_id,coalesce(a.detail->>'request_id','') FROM gateway_alerts a
 WHERE (a.detail->>'trace_id'=$1 OR a.detail->>'request_id'=ANY($2::text[])) AND ($3::text[] IS NULL OR (a.scope='team' AND ((a.team_id=ANY($3::text[]) AND `+traceAlertScope+`) OR `+recordedForReader("a.team_id", "a.recorded_organization_id", "$3")+`))) ORDER BY a.first_seen_at LIMIT $4`, traceID, requestIDs, teams, TraceRecordLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TraceRecord{}
	for rows.Next() {
		r := TraceRecord{Kind: "alert", Link: "alerts", Status: "error"}
		var title, severity, state string
		if err := rows.Scan(&r.Time, &r.LinkID, &title, &severity, &state, &r.TeamID, &r.RequestID); err != nil {
			return nil, err
		}
		r.Title, r.Detail = "Alert: "+title, severity+", "+state
		out = append(out, r)
	}
	return out, rows.Err()
}

// TraceBucket is one step of the count-over-time strip.
type TraceBucket struct {
	At     time.Time `json:"at"`
	OK     int64     `json:"ok"`
	Errors int64     `json:"errors"`
	// DurationUS sums the durations of the step's rows (a trace from its
	// first span's start to its last span's end), for the average-latency
	// monitor; it is not part of the histogram's answer.
	DurationUS int64 `json:"-"`
}

// HistogramStep picks the step of a time range: at most 60 buckets.
func HistogramStep(from, to time.Time) time.Duration {
	span := to.Sub(from)
	for _, step := range []time.Duration{time.Second, 5 * time.Second, 15 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 3 * time.Hour, 6 * time.Hour, 24 * time.Hour} {
		if span <= 60*step {
			return step
		}
	}
	return 7 * 24 * time.Hour
}

// Histogram counts a query's rows over time, in HistogramStep buckets.
func (s *Store) Histogram(ctx context.Context, q TraceQuery) ([]TraceBucket, error) {
	out := []TraceBucket{}
	if q.Teams != nil && len(q.Teams) == 0 || q.TraceIDs != nil && len(q.TraceIDs) == 0 {
		return out, nil
	}
	args := []any{}
	table, column, columns, duration, failed := pgExplorerSource(q.Scope)
	where, err := pgTraceWhere(q, column, columns, &args)
	if err != nil {
		return nil, err
	}
	step := HistogramStepOf(q)
	args = append(args, step)
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`SELECT floor(extract(epoch FROM %s) / $%d)::bigint AS b,count(*) FILTER (WHERE NOT (%s)),count(*) FILTER (WHERE %s),coalesce(sum(%s),0)::bigint FROM %s WHERE %s GROUP BY 1 ORDER BY 1`, column, len(args), failed, failed, duration, table, where), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b int64
		var t TraceBucket
		if err := rows.Scan(&b, &t.OK, &t.Errors, &t.DurationUS); err != nil {
			return nil, err
		}
		t.At = time.Unix(b*step, 0).UTC()
		out = append(out, t)
	}
	return out, rows.Err()
}

// TraceStats are the figures of a query's rows: percentiles of duration,
// the cost and the tokens. CostUSD is nil when no row has one.
type TraceStats struct {
	Rows          int64   `json:"rows"`
	DurationP50US int64   `json:"duration_p50_us"`
	DurationP95US int64   `json:"duration_p95_us"`
	DurationAvgUS int64   `json:"duration_avg_us"`
	CostUSD       *string `json:"cost_usd,omitempty"`
	InputTokens   int64   `json:"input_tokens"`
	OutputTokens  int64   `json:"output_tokens"`
	Errors        int64   `json:"errors"`
}

// pgExplorerSource is the table, time column, columns and the duration,
// error and model expressions of a scope.
func pgExplorerSource(scope string) (table, column string, columns map[string]TraceColumn, duration, failed string) {
	if scope == TraceScopeSpans {
		return "gateway_spans", "started_at", pgSpanColumns, "duration_us", "status = 'error'"
	}
	return "gateway_trace_summaries", "first_at", pgTraceColumns, "(extract(epoch FROM last_at - first_at) * 1000000)", "errors > 0"
}

// Stats computes the figures of a query's rows.
func (s *Store) Stats(ctx context.Context, q TraceQuery) (TraceStats, error) {
	var out TraceStats
	if q.Teams != nil && len(q.Teams) == 0 || q.TraceIDs != nil && len(q.TraceIDs) == 0 {
		return out, nil
	}
	table, column, columns, duration, failed := pgExplorerSource(q.Scope)
	args := []any{}
	where, err := pgTraceWhere(q, column, columns, &args)
	if err != nil {
		return out, err
	}
	err = s.pool.QueryRow(ctx, `SELECT count(*),coalesce(percentile_disc(0.5) WITHIN GROUP (ORDER BY d),0)::bigint,coalesce(percentile_disc(0.95) WITHIN GROUP (ORDER BY d),0)::bigint,coalesce(avg(d),0)::bigint,
 sum(cost_usd)::text,coalesce(sum(input_tokens),0)::bigint,coalesce(sum(output_tokens),0)::bigint,count(*) FILTER (WHERE failed)
 FROM (SELECT `+duration+` AS d,cost_usd,input_tokens,output_tokens,(`+failed+`) AS failed FROM `+table+` WHERE `+where+`) x`, args...).
		Scan(&out.Rows, &out.DurationP50US, &out.DurationP95US, &out.DurationAvgUS, &out.CostUSD, &out.InputTokens, &out.OutputTokens, &out.Errors)
	return out, err
}

// Chart metrics and breakdowns.
var (
	ChartMetrics = []string{"count", "errors", "duration", "tokens", "cost"}
	ChartGroups  = []string{"none", "status", "origin", "team", "model"}
)

// ChartCell is one bucket of one group: the sum of the metric and the rows
// it was summed over (duration is shown as their mean).
type ChartCell struct {
	At    time.Time
	Key   string
	Sum   float64
	Count int64
}

// ChartSeries is one group of a chart: its total and its value per bucket.
type ChartSeries struct {
	Key   string  `json:"key"`
	Total float64 `json:"total"`
	// Folded marks the series that sums the groups past the largest: a
	// group that is itself called "other" stays a group.
	Folded bool         `json:"folded,omitempty"`
	Points []ChartPoint `json:"points"`
}

// chartFolded is the key of the folded series while the cells are added:
// no group has it, since a group is a status, an origin, a team or a model.
const chartFolded = "\x00"

// ChartPoint is a series' value in one bucket.
type ChartPoint struct {
	At    time.Time `json:"at"`
	Value float64   `json:"value"`
}

// FoldChart turns cells into at most top series, largest first, the rest
// summed into "other". A duration is the mean over its rows; the other
// metrics add up.
func FoldChart(cells []ChartCell, metric string, top int) []ChartSeries {
	type acc struct {
		sum   float64
		count int64
	}
	value := func(a acc) float64 {
		if metric == "duration" {
			if a.count == 0 {
				return 0
			}
			return a.sum / float64(a.count)
		}
		return a.sum
	}
	totals := map[string]acc{}
	for _, c := range cells {
		t := totals[c.Key]
		totals[c.Key] = acc{t.sum + c.Sum, t.count + c.Count}
	}
	keys := make([]string, 0, len(totals))
	for k := range totals {
		keys = append(keys, k)
	}
	// The largest groups by rows for a mean, by value otherwise.
	weight := func(k string) float64 {
		if metric == "duration" {
			return float64(totals[k].count)
		}
		return totals[k].sum
	}
	sort.Slice(keys, func(i, j int) bool {
		if weight(keys[i]) != weight(keys[j]) {
			return weight(keys[i]) > weight(keys[j])
		}
		return keys[i] < keys[j]
	})
	kept := map[string]bool{}
	for i, k := range keys {
		if i < top {
			kept[k] = true
		}
	}
	points := map[string]map[time.Time]acc{}
	total := map[string]acc{}
	order := []string{}
	for _, c := range cells {
		k := c.Key
		if !kept[k] {
			k = chartFolded
		}
		if points[k] == nil {
			points[k] = map[time.Time]acc{}
			order = append(order, k)
		}
		p := points[k][c.At]
		points[k][c.At] = acc{p.sum + c.Sum, p.count + c.Count}
		t := total[k]
		total[k] = acc{t.sum + c.Sum, t.count + c.Count}
	}
	out := make([]ChartSeries, 0, len(order))
	for _, k := range order {
		s := ChartSeries{Key: k, Total: value(total[k]), Points: []ChartPoint{}}
		for at, a := range points[k] {
			s.Points = append(s.Points, ChartPoint{At: at, Value: value(a)})
		}
		sort.Slice(s.Points, func(i, j int) bool { return s.Points[i].At.Before(s.Points[j].At) })
		if k == chartFolded {
			s.Key, s.Folded = "other", true
		}
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Folded != out[j].Folded {
			return out[j].Folded
		}
		if out[i].Total != out[j].Total {
			return out[i].Total > out[j].Total
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// Chart sums a metric of a query's rows by time bucket and group. metric
// and by come from ChartMetrics and ChartGroups (checked by the caller).
func (s *Store) Chart(ctx context.Context, q TraceQuery, metric, by string) ([]ChartCell, error) {
	out := []ChartCell{}
	if q.Teams != nil && len(q.Teams) == 0 || q.TraceIDs != nil && len(q.TraceIDs) == 0 {
		return out, nil
	}
	table, column, columns, duration, failed := pgExplorerSource(q.Scope)
	args := []any{}
	where, err := pgTraceWhere(q, column, columns, &args)
	if err != nil {
		return nil, err
	}
	value := map[string]string{"count": "1", "errors": "CASE WHEN " + failed + " THEN 1 ELSE 0 END", "duration": duration, "tokens": "coalesce(input_tokens,0)+coalesce(output_tokens,0)", "cost": "coalesce(cost_usd,0)"}[metric]
	key, from := "''", table
	switch by {
	case "status":
		key = "CASE WHEN " + failed + " THEN 'error' ELSE 'ok' END"
	case "origin":
		key = "origin"
	case "team":
		key = "team_id"
	case "model":
		key = "coalesce(model,'')"
		if q.Scope != TraceScopeSpans {
			// A trace counts once under each model it used.
			key, from = "mdl", table+" CROSS JOIN LATERAL unnest(CASE WHEN cardinality(models)=0 THEN ARRAY['']::text[] ELSE models END) AS mdl"
		}
	}
	if value == "" {
		return nil, fmt.Errorf("%w: unknown metric", ErrTraceQuery)
	}
	step := HistogramStepOf(q)
	args = append(args, step)
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`SELECT floor(extract(epoch FROM %s) / $%d)::bigint,%s,sum(%s)::float8,count(*) FROM %s WHERE %s GROUP BY 1,2 ORDER BY 1`, column, len(args), key, value, from, where), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b int64
		var c ChartCell
		if err := rows.Scan(&b, &c.Key, &c.Sum, &c.Count); err != nil {
			return nil, err
		}
		c.At = time.Unix(b*step, 0).UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}

// RequestCommentCounts counts the comments on each request, by team and
// request ID, in the reader's teams (nil: every team).
func (s *Store) RequestCommentCounts(ctx context.Context, teams, requestIDs []string) (map[[2]string]int, error) {
	out := map[[2]string]int{}
	if len(requestIDs) == 0 || teams != nil && len(teams) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT team_id,target_id,count(*) FROM gateway_eval_comments WHERE target_type='request' AND target_id=ANY($1::text[]) AND ($2::text[] IS NULL OR `+targetRows("gateway_eval_comments.team_id", "gateway_eval_comments.target_type", "gateway_eval_comments.target_id", "gateway_eval_comments.created_at", "gateway_eval_comments.organization_id", "$2")+`) AND deleted_at IS NULL GROUP BY 1,2`, requestIDs, teams)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var team, id string
		var n int
		if err := rows.Scan(&team, &id, &n); err != nil {
			return nil, err
		}
		out[[2]string{team, id}] = n
	}
	return out, rows.Err()
}

// RequestQueue is a review queue one of a trace's requests is in.
type RequestQueue struct {
	QueueID   string `json:"queue_id"`
	Name      string `json:"name"`
	TeamID    string `json:"team_id"`
	RequestID string `json:"request_id"`
	Status    string `json:"status"`
}

// RequestQueues lists the review queues the given requests are in, in the
// reader's teams (nil: every team).
func (s *Store) RequestQueues(ctx context.Context, teams, requestIDs []string) ([]RequestQueue, error) {
	out := []RequestQueue{}
	if len(requestIDs) == 0 || teams != nil && len(teams) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT q.id,q.name,q.team_id,i.target_id,i.status FROM gateway_eval_queue_items i JOIN gateway_eval_queues q ON q.id=i.queue_id
 WHERE i.target_type='request' AND i.target_id=ANY($1::text[]) AND q.deleted_at IS NULL AND ($2::text[] IS NULL OR (q.team_id=ANY($2::text[]) AND `+targetInCurrentOrganization("q.team_id", "i.target_type", "i.target_id", "i.created_at", "i.organization_id")+`)) ORDER BY q.name,q.id LIMIT 50`, requestIDs, teams)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r RequestQueue
		if err := rows.Scan(&r.QueueID, &r.Name, &r.TeamID, &r.RequestID, &r.Status); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ToolCell is one tool's calls in one step of the tool calls view
// (tool_call_analytics): Name is the tool span's name (the
// executed tool, or "client tool" for a tool a client reported, whose name
// is structure and stays in the attributes) and Server the MCP server it
// ran on. Timed counts the calls with a measured duration (a client
// reported its tool after the fact: it has none) and DurationUS sums them.
type ToolCell struct {
	At         time.Time
	Server     string
	Name       string
	Calls      int64
	Errors     int64
	Timed      int64
	DurationUS int64
}

// ToolCells reads the tool calls of a spans query by step (byStep) or over
// the whole range, server and name: the spans of an executed tool
// (execute_tool <tool>) and of a tool a client reported, never an MCP
// listing ("MCP operation").
func (s *Store) ToolCells(ctx context.Context, q TraceQuery, byStep bool) ([]ToolCell, error) {
	out := []ToolCell{}
	if q.Teams != nil && len(q.Teams) == 0 || q.TraceIDs != nil && len(q.TraceIDs) == 0 {
		return out, nil
	}
	q.Scope = TraceScopeSpans
	args := []any{}
	where, err := pgTraceWhere(q, "started_at", pgSpanColumns, &args)
	if err != nil {
		return nil, err
	}
	step := HistogramStepOf(q)
	bucket := "0::bigint"
	if byStep {
		args = append(args, step)
		bucket = "floor(extract(epoch FROM started_at) / $" + fmt.Sprint(len(args)) + ")::bigint"
	}
	rows, err := s.pool.Query(ctx, `SELECT `+bucket+`,coalesce(attributes->>'server',''),name,count(*),count(*) FILTER (WHERE status='error'),
 count(*) FILTER (WHERE coalesce(subkind,'')<>'client_tool'),coalesce(sum(duration_us) FILTER (WHERE coalesce(subkind,'')<>'client_tool'),0)::bigint
 FROM gateway_spans WHERE kind='tool' AND (name LIKE 'execute\_tool %' OR coalesce(subkind,'')='client_tool') AND `+where+` GROUP BY 1,2,3 ORDER BY 1,2,3 LIMIT `+fmt.Sprint(MaxToolCells+1), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b int64
		var c ToolCell
		if err := rows.Scan(&b, &c.Server, &c.Name, &c.Calls, &c.Errors, &c.Timed, &c.DurationUS); err != nil {
			return nil, err
		}
		if byStep {
			c.At = time.Unix(b*step, 0).UTC()
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// MaxToolCells bounds the cells one tool calls read returns: 60 steps of
// about 80 tools; a read past it says it was cut.
const MaxToolCells = 5000
