package clickhousestore

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// The trace explorer on the analytics store engine: the same
// lists, facets and figures as the database's (store/trace_explorer.go),
// read from gateway_trace_summaries_v1 and gateway_spans_v1. A trace's
// summary is the fold of its batch rows, so the list groups them: a first
// pass picks the page (window, teams, terms, cursor) from the grouped rows
// and a second reads those traces' rows by primary key and folds them with
// store.FoldTraceSummary, the rule the trace detail uses, so a list row and
// its detail show the same figures.

// lateBatchWindow is how far around the time range a trace's batch rows
// are read for the first pass. After it: a trace that starts inside the
// range and keeps receiving spans is filtered on all of them. Before it:
// a trace that started earlier is seen to have, and is left out as the
// database leaves it out (its summary's first_at is before the range).
const lateBatchWindow = 24 * time.Hour

func chDialect(columns map[string]store.TraceColumn, args *[]any) store.TraceDialect {
	return store.TraceDialect{Columns: columns,
		Arg:       func(v any) string { *args = append(*args, v); return "?" },
		Prefix:    func(expr, ph string) string { return "startsWith(" + expr + ", " + ph + ")" },
		Has:       func(expr, ph string) string { return "has(" + expr + ", " + ph + ")" },
		HasPrefix: func(expr, ph string) string { return "arrayExists(x -> startsWith(x, " + ph + "), " + expr + ")" },
		Keyed: func(field, ph string) string {
			if field == "guardrail.outcome" {
				return "if(kind = 'guardrail' AND JSONExtractString(attributes, 'guardrail') = " + ph + ", JSONExtractString(attributes, 'outcome'), '')"
			}
			return "tags[" + ph + "]"
		},
		InSet:    func(expr, ph string) string { return "has(" + ph + ", " + expr + ")" },
		TagNames: "mapKeys(tags)",
		TraceID:  "trace_id", RequestID: "request_id", Team: "toString(team_id)",
		Org: "toString(organization_id)",
	}
}

// chAttrNumber reads a numeric attribute; another type reads as missing.
func chAttrNumber(name string) string {
	return "if(JSONType(attributes, '" + name + "') IN ('Int64', 'UInt64', 'Double'), JSONExtractFloat(attributes, '" + name + "'), NULL)"
}

// chTokensTotal is input plus output tokens, missing when neither is known.
const chTokensTotal = "if(input_tokens IS NULL AND output_tokens IS NULL, NULL, ifNull(input_tokens, 0) + ifNull(output_tokens, 0))"

func chAttrText(name string) string { return "JSONExtractString(attributes, '" + name + "')" }

func chShadow(origin string) map[string]string {
	return map[string]string{"true": origin + " = 'shadow'", "false": origin + " != 'shadow'"}
}

const (
	chSpanFinal        = `(kind = 'provider_attempt' AND JSONExtractBool(attributes, 'final'))`
	chGuardrailBlocked = `((kind = 'guardrail' AND JSONExtractString(attributes, 'outcome') = 'blocked') OR (kind = 'request' AND JSONExtractString(attributes, 'guardrail_blocked') != ''))`
)

const flaggedOutcomes = `('blocked','masked','would_block','would_mask')`

var chTraceColumns = map[string]store.TraceColumn{
	"status":            {Enum: map[string]string{"ok": "t_errors = 0", "error": "t_errors > 0", "unset": "0"}},
	"origin":            {Expr: "t_origin"},
	"model":             {Expr: "t_models", Array: true},
	"team":              {Expr: "toString(team_id)"},
	"fell_back":         {Enum: map[string]string{"true": "t_fell", "false": "NOT t_fell"}},
	"cache":             {Enum: map[string]string{"hit": "t_cache > 0", "none": "t_cache = 0"}},
	"guardrail.flagged": {Enum: map[string]string{"true": "t_guard > 0", "false": "t_guard = 0"}},
	"session":           {Expr: "t_session"},
	"end_user":          {Expr: "t_end_user"},
	"trace_id":          {Expr: "trace_id"},
	"request_id":        {Expr: "t_request"},
	"name":              {Expr: "t_name"},
	"duration":          {Expr: "dateDiff('microsecond', t_first, t_last)"},
	"cost":              {Expr: "t_cost"},
	"tokens.input":      {Expr: "t_input"},
	"tokens.output":     {Expr: "t_output"},
	"tokens.total":      {Expr: "if(t_input IS NULL AND t_output IS NULL, NULL, ifNull(t_input, 0) + ifNull(t_output, 0))"},
	"shadow":            {Enum: chShadow("t_origin")},
	"valuation":         {Expr: "t_cost_state"},
	"trace.spans":       {Expr: "t_spans"},
	"trace.llm_calls":   {Expr: "t_llm"},
	"trace.tool_calls":  {Expr: "t_tool"},
	"trace.errors":      {Expr: "t_errors"},
	"trace.tokens":      {Expr: "if(t_input IS NULL AND t_output IS NULL, NULL, ifNull(t_input, 0) + ifNull(t_output, 0))"},
	// Resolved to a set of traces before compiling.
	querylang.FieldReviewQueue: {},
	// Resolved by the gateway, like a review queue.
	querylang.FieldOrganization: {},
}

var chSpanColumns = map[string]store.TraceColumn{
	"status":            {Expr: "toString(status)"},
	"origin":            {Expr: "toString(origin)"},
	"model":             {Expr: "toString(model)"},
	"team":              {Expr: "toString(team_id)"},
	"fell_back":         {Enum: map[string]string{"true": "(kind = 'request' AND JSONExtractBool(attributes, 'fell_back'))", "false": "NOT (kind = 'request' AND JSONExtractBool(attributes, 'fell_back'))"}},
	"cache":             {Enum: map[string]string{"hit": "(kind = 'cache' AND JSONExtractBool(attributes, 'hit'))", "none": "NOT (kind = 'cache' AND JSONExtractBool(attributes, 'hit'))"}},
	"guardrail.flagged": {Enum: map[string]string{"true": "(kind = 'guardrail' AND JSONExtractString(attributes, 'outcome') IN " + flaggedOutcomes + ")", "false": "NOT (kind = 'guardrail' AND JSONExtractString(attributes, 'outcome') IN " + flaggedOutcomes + ")"}},
	"session":           {Expr: "session_id"},
	"end_user":          {Expr: "end_user"},
	"trace_id":          {Expr: "trace_id"},
	"request_id":        {Expr: "request_id"},
	"name":              {Expr: "name"},
	"duration":          {Expr: "duration_us"},
	"cost":              {Expr: "toFloat64OrNull(ifNull(cost_usd, ''))"},
	"tokens.input":      {Expr: "input_tokens"},
	"tokens.output":     {Expr: "output_tokens"},
	"tokens.total":      {Expr: chTokensTotal},
	"shadow":            {Enum: chShadow("origin")},
	"agent":             {Expr: "JSONExtractString(attributes, 'agent')"},
	"span.kind":         {Expr: "toString(kind)"},
	"span.subkind":      {Expr: "toString(subkind)"},
	"span.attempt":      {Expr: "attempt"},
	"span.final":        {Enum: map[string]string{"true": chSpanFinal, "false": "NOT " + chSpanFinal}},
	"span_id":           {Expr: "span_id"},
	"provider":          {Expr: "toString(provider)"},
	"provider_model":    {Expr: "toString(provider_model)"},
	"requested_model":   {Expr: chAttrText("requested_model")},
	"operation":         {Expr: chAttrText("operation")},
	"route":             {Expr: chAttrText("route")},
	"http_status":       {Expr: "http_status"},
	"error_code":        {Expr: "toString(error_code)"},
	"attempts":          {Expr: chAttrNumber("attempts")},
	"timeout":           {Expr: chAttrText("timeout_kind")},
	"service_tier":      {Expr: chAttrText("service_tier")},
	"key":               {Expr: "toString(key_id)"},
	"principal":         {Expr: "toString(principal)"},
	"customer.org":      {Expr: "customer_org"},
	"customer.team":     {Expr: "customer_team"},
	"customer.member":   {Expr: "customer_member"},
	"parent_session":    {Expr: chAttrText("parent_session_id")},
	"canary.side":       {Expr: chAttrText("canary_side")},
	"auto_route":        {Expr: chAttrText("auto_route")},
	"cache.kind":        {Expr: "if(kind = 'cache', if(JSONExtractBool(attributes, 'hit'), JSONExtractString(attributes, 'kind'), ''), JSONExtractString(attributes, 'cache_kind'))"},
	"guardrail.blocked": {Enum: map[string]string{"true": chGuardrailBlocked, "false": "NOT " + chGuardrailBlocked}},
	"guardrail.outcome": {},
	"valuation":         {Expr: "toString(cost_state)"},
	"prompt.id":         {Expr: chAttrText("prompt_id")},
	"prompt.revision":   {Expr: chAttrNumber("prompt_revision")},
	"prompt.source":     {Expr: chAttrText("prompt_source")},
	"prompt.label":      {Expr: chAttrText("prompt_label")},
	"capture":           {Expr: "if(JSONExtractString(attributes, 'capture_state') = '', 'none', JSONExtractString(attributes, 'capture_state'))"},
	"ttfb":              {Expr: "(" + chAttrNumber("ttfb_ms") + " * 1000)"},
	"tokens.cached":     {Expr: "cache_read_tokens"},
	"tokens.reasoning":  {Expr: "reasoning_tokens"},
	"tag":               {},
	// Counts on the request span (query_tool_fields), and the
	// review queue resolved before compiling.
	"tools.available": {Expr: chAttrNumber("tools_available")},
	"tools.called":    {Expr: chAttrNumber("tools_called")},
	// The codes of an app span's issues, and its service.
	"issue":                    {Expr: "arrayMap(x -> JSONExtractString(x, 'code'), JSONExtractArrayRaw(attributes, 'issues'))", Array: true},
	"service":                  {Expr: chAttrText("service")},
	querylang.FieldReviewQueue: {},
	// Resolved by the gateway, like a review queue.
	querylang.FieldOrganization: {},
}

// chLogColumns reads the request log copy.
var chLogColumns = map[string]store.TraceColumn{
	"status":            {Enum: map[string]string{"ok": "NOT " + failedRow, "error": failedRow, "unset": "0"}},
	"origin":            {Expr: "if(origin = '', 'app', toString(origin))"},
	"model":             {Expr: "toString(model)"},
	"team":              {Expr: "toString(team)"},
	"session":           {Expr: "session_id"},
	"end_user":          {Expr: "end_user"},
	"trace_id":          {Expr: "trace_id"},
	"request_id":        {Expr: "request_id"},
	"duration":          {Expr: "(duration_ms * 1000)"},
	"tokens.input":      {Expr: "input_tokens"},
	"tokens.output":     {Expr: "output_tokens"},
	"tokens.total":      {Expr: chTokensTotal},
	"shadow":            {Enum: chShadow("origin")},
	"provider":          {Expr: "toString(provider)"},
	"requested_model":   {Expr: "toString(requested_model)"},
	"operation":         {Expr: "toString(operation)"},
	"http_status":       {Expr: "status"},
	"error_code":        {Expr: "toString(error_code)"},
	"attempts":          {Expr: "attempts"},
	"timeout":           {Expr: "toString(timeout_kind)"},
	"service_tier":      {Expr: "toString(service_tier)"},
	"key":               {Expr: "toString(key_id)"},
	"principal":         {Expr: "toString(principal)"},
	"owner":             {Expr: "if(owner_kind = '', '', concat(toString(owner_kind), ':', owner_id))"},
	"guardrail.blocked": {Enum: map[string]string{"true": "guardrail_blocked != ''", "false": "guardrail_blocked = ''"}},
	"ttfb":              {Expr: "(ttfb_ms * 1000)"},
	"helper":            {Expr: "toString(helper_kind)"},
	"batch":             {Expr: "batch_id"},
	// 0 is no revision, as NULL in PostgreSQL.
	"prompt.id":       {Expr: "toString(prompt_id)"},
	"prompt.revision": {Expr: "if(prompt_revision = 0, NULL, prompt_revision)"},
	"prompt.source":   {Expr: "toString(prompt_source)"},
	"prompt.label":    {Expr: "toString(prompt_label)"},
	"parent_request":  {Expr: "parent_request_id"},
	"tag":             {},
	// Resolved to a set of traces before compiling.
	querylang.FieldReviewQueue: {},
	// Resolved by the gateway, like a review queue.
	querylang.FieldOrganization: {},
}

func chLogDialect(args *[]any) store.TraceDialect {
	d := chDialect(chLogColumns, args)
	d.Team = "toString(team)"
	return d
}

// related writes a related term as a semi-join on the span table, bounded
// by the time range and by the reader's own team scope. The values are
// bound in the order the text reads them.
func (k SpanSink) related(q store.TraceQuery, args *[]any) func(rel string, sub *querylang.Expr) (string, error) {
	return func(rel string, sub *querylang.Expr) (string, error) {
		from, to := q.From, q.To.Add(store.RelatedWindow)
		outer, inner, extra := "(toString(team_id), trace_id)", "toString(team_id), trace_id", ""
		switch {
		case q.Scope == store.TraceScopeTraces && rel == querylang.RelChild:
		case q.Scope == store.TraceScopeSpans && rel == querylang.RelChild:
			outer, inner, extra = "(toString(team_id), trace_id, span_id)", "toString(team_id), trace_id, parent_span_id", " AND parent_span_id != ''"
		case q.Scope == store.TraceScopeSpans && rel == querylang.RelParent:
			outer, inner = "(toString(team_id), trace_id, parent_span_id)", "toString(team_id), trace_id, span_id"
			from, to = q.From.Add(-store.RelatedWindow), q.To
		default:
			return "", fmt.Errorf("%w: %s. terms are not read in the %s scope", store.ErrTraceQuery, rel, q.Scope)
		}
		out := "(" + outer + " IN (SELECT " + inner + " FROM " + k.qualified() + " WHERE started_at >= " + chMicros + " AND started_at < " + chMicros
		*args = append(*args, from.UnixMicro(), to.UnixMicro())
		out += teamScope(q.Teams, k.orgs, args) + extra
		pred, err := store.CompileTraceExpr(store.TraceScopeSpans, sub, chDialect(chSpanColumns, args))
		if err != nil {
			return "", err
		}
		return out + " AND " + pred + "))", nil
	}
}

const chMicros = `fromUnixTimestamp64Micro(?, 'UTC')`

// chCostState folds the cost states of a trace's batch rows as the
// database merges them (store.mergeCostState): rows with no priced span
// say nothing, all known is known, all unknown is unknown, a mix is
// partial.
const chCostState = `multiIf(countIf(cost_state NOT IN ('none', '')) = 0, 'none', countIf(cost_state NOT IN ('none', '')) = countIf(cost_state = 'known'), 'known', countIf(cost_state NOT IN ('none', '')) = countIf(cost_state IN ('known', 'estimated')), 'estimated', countIf(cost_state NOT IN ('none', '')) = countIf(cost_state = 'unknown'), 'unknown', 'partial')`

func nothing(q store.TraceQuery) bool {
	return q.Teams != nil && len(q.Teams) == 0 || q.TraceIDs != nil && len(q.TraceIDs) == 0
}

// traceGroups is the first pass: one row per (team, trace) of the window
// with the folded figures the terms read, the terms applied.
func (k SpanSink) traceGroups(q store.TraceQuery, args *[]any) (string, error) {
	q.Scope = store.TraceScopeTraces
	where := `first_at >= ` + chMicros + ` AND first_at < ` + chMicros
	*args = append(*args, q.From.Add(-lateBatchWindow).UnixMicro(), q.To.Add(lateBatchWindow).UnixMicro())
	where += teamScope(q.Teams, k.orgs, args)
	if q.TraceIDs != nil {
		where += ` AND has(?, trace_id)`
		*args = append(*args, q.TraceIDs)
	}
	if len(q.ExcludeTraceIDs) > 0 {
		where += ` AND NOT has(?, trace_id)`
		*args = append(*args, q.ExcludeTraceIDs)
	}
	// A trace named exactly is a primary key lookup.
	for _, t := range append(append([]store.TraceTerm{}, q.Terms...), q.Expr.TopTerms()...) {
		if t.Field == "trace_id" && t.Op == store.TermEq && !t.Prefix && !t.Negate {
			where += ` AND trace_id = ?`
			*args = append(*args, t.Value)
		}
	}
	having := `t_first >= ` + chMicros + ` AND t_first < ` + chMicros
	*args = append(*args, q.From.UnixMicro(), q.To.UnixMicro())
	d := chDialect(chTraceColumns, args)
	// A trace's batches are grouped: its organization is the one any of
	// them records.
	d.Org = "max(toString(organization_id))"
	d.Related = k.related(q, args)
	d.Units = k.units("trace_id", "t_session", args)
	terms, err := store.CompileTraceQuery(q, d)
	if err != nil {
		return "", err
	}
	if terms != "" {
		having += ` AND ` + terms
	}
	return `SELECT team_id, trace_id, min(first_at) AS t_first, max(last_at) AS t_last, sum(spans) AS t_spans, sum(errors) AS t_errors, max(fell_back) AS t_fell, sum(cache_hits) AS t_cache, sum(guardrail_flags) AS t_guard,
 sum(llm_calls) AS t_llm, sum(tool_calls) AS t_tool, groupUniqArrayArray(models) AS t_models, argMin(toString(origin), first_at) AS t_origin, argMin(root_name, first_at) AS t_name, argMin(root_request_id, first_at) AS t_request,
 anyIf(session_id, session_id != '') AS t_session, anyIf(end_user, end_user != '') AS t_end_user,
 if(countIf(cost_usd IS NOT NULL) > 0, sum(toFloat64OrZero(ifNull(cost_usd, ''))), NULL) AS t_cost, sum(input_tokens) AS t_input, sum(output_tokens) AS t_output,
 sum(requests) AS t_requests, if(countIf(cost_usd IS NOT NULL) > 0, sum(toDecimal128OrZero(ifNull(cost_usd, ''), 18)), NULL) AS t_cost_exact,
 ` + chCostState + ` AS t_cost_state
 FROM ` + k.summaries() + ` WHERE ` + where + ` GROUP BY team_id, trace_id HAVING ` + having, nil
}

// ListTraces pages through the traces of a query, newest first, as the
// database's ListTraces does.
func (k SpanSink) ListTraces(ctx context.Context, q store.TraceQuery) ([]store.TraceListRow, error) {
	out := []store.TraceListRow{}
	if nothing(q) {
		return out, nil
	}
	limit := store.ExplorerLimit(q.Limit)
	args := []any{}
	groups, err := k.traceGroups(q, &args)
	if err != nil {
		return nil, err
	}
	if c := q.After; c != nil {
		groups += ` AND (t_first < ` + chMicros + ` OR (t_first = ` + chMicros + ` AND (trace_id < ? OR (trace_id = ? AND toString(team_id) < ?))))`
		args = append(args, c.At.UnixMicro(), c.At.UnixMicro(), c.ID, c.ID, c.Team)
	}
	args = append(args, limit)
	rows, err := k.s.conn.Query(ctx, `SELECT toString(team_id), trace_id FROM (`+groups+`) ORDER BY t_first DESC, trace_id DESC, team_id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	type id struct{ team, trace string }
	page, traces := []id{}, []string{}
	for rows.Next() {
		var r id
		if err := rows.Scan(&r.team, &r.trace); err != nil {
			rows.Close()
			return nil, err
		}
		page, traces = append(page, r), append(traces, r.trace)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(page) == 0 {
		return out, err
	}
	// Second pass: the page's own rows by primary key, folded exactly.
	byTrace, err := k.summaryRowsOf(ctx, traces, q.Teams)
	if err != nil {
		return nil, err
	}
	for _, r := range page {
		sum, ok := store.FoldTraceSummary(byTrace[[2]string{r.team, r.trace}])
		if !ok {
			continue
		}
		out = append(out, store.TraceListRow{TeamID: r.team, TraceSummary: sum})
	}
	return out, nil
}

// summaryRowsOf reads the summary rows of the given traces in the
// authorized teams (nil: unscoped), by (team, trace).
func (k SpanSink) summaryRowsOf(ctx context.Context, traces, teams []string) (map[[2]string][]store.TraceSummaryDelta, error) {
	out := map[[2]string][]store.TraceSummaryDelta{}
	args := []any{traces}
	q := teamScope(teams, k.orgs, &args)
	rows, err := k.s.conn.Query(ctx, `SELECT trace_id,team_id,first_at,last_at,root_span_id,root_request_id,root_name,root_origin,spans,requests,llm_calls,tool_calls,errors,fell_back,cache_hits,guardrail_flags,dropped_spans,cost_state,cost_usd,input_tokens,output_tokens,models,session_id,end_user,origin,written_at
 FROM `+k.summaries()+` WHERE trace_id IN (SELECT arrayJoin(?))`+q+` ORDER BY written_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d store.TraceSummaryDelta
		var spans, requests, llm, tools, errs, hits, flags, dropped uint32
		if err := rows.Scan(&d.TraceID, &d.TeamID, &d.FirstAt, &d.LastAt, &d.RootSpanID, &d.RootRequestID, &d.RootName, &d.RootOrigin, &spans, &requests, &llm, &tools, &errs, &d.FellBack, &hits, &flags, &dropped, &d.CostState, &d.CostUSD, &d.InputTokens, &d.OutputTokens, &d.Models, &d.SessionID, &d.EndUser, &d.Origin, &d.WrittenAt); err != nil {
			return nil, err
		}
		d.Spans, d.Requests, d.LLMCalls, d.ToolCalls, d.Errors, d.CacheHits, d.GuardrailFlags, d.DroppedSpans = int(spans), int(requests), int(llm), int(tools), int(errs), int(hits), int(flags), int(dropped)
		key := [2]string{d.TeamID, d.TraceID}
		out[key] = append(out[key], d)
	}
	return out, rows.Err()
}

// spanWhere is the window, the team scope, the terms and the resolved
// trace sets over the span table.
func (k SpanSink) spanWhere(q store.TraceQuery, args *[]any) (string, error) {
	q.Scope = store.TraceScopeSpans
	where := `started_at >= ` + chMicros + ` AND started_at < ` + chMicros
	*args = append(*args, q.From.UnixMicro(), q.To.UnixMicro())
	where += teamScope(q.Teams, k.orgs, args)
	if q.TraceIDs != nil {
		where += ` AND has(?, trace_id)`
		*args = append(*args, q.TraceIDs)
	}
	if len(q.ExcludeTraceIDs) > 0 {
		where += ` AND NOT has(?, trace_id)`
		*args = append(*args, q.ExcludeTraceIDs)
	}
	d := chDialect(chSpanColumns, args)
	d.Related = k.related(q, args)
	d.Units = k.units("trace_id", "session_id", args)
	terms, err := store.CompileTraceQuery(q, d)
	if err != nil {
		return "", err
	}
	if terms != "" {
		where += ` AND ` + terms
	}
	return where, nil
}

// spanListColumns is spanReadColumns without the attribute, event and link
// bodies (a list row never carries them); the placeholders have their own
// names so a term on the attributes still reads the column.
var spanListColumns = strings.Replace(spanReadColumns, ",attributes,events,links,", ",'' AS no_attributes,'' AS no_events,'' AS no_links,", 1)

// ListSpans pages through the spans of a query, newest first. No FINAL:
// the engine writes a span once and the rare twin sits next to it in this
// order, so it is skipped here.
func (k SpanSink) ListSpans(ctx context.Context, q store.TraceQuery) ([]store.SpanRow, error) {
	if nothing(q) {
		return []store.SpanRow{}, nil
	}
	limit := store.ExplorerLimit(q.Limit)
	args := []any{}
	where, err := k.spanWhere(q, &args)
	if err != nil {
		return nil, err
	}
	if c := q.After; c != nil {
		// As the database engine: after the span of that time, span, trace
		// and team; a position without its trace sorts after every span of
		// its time and span ID.
		where += ` AND (started_at < ` + chMicros + ` OR (started_at = ` + chMicros + ` AND (span_id < ? OR (span_id = ? AND (trace_id < ? OR (trace_id = ? AND toString(team_id) < ?))))))`
		args = append(args, c.At.UnixMicro(), c.At.UnixMicro(), c.ID, c.ID, c.Trace, c.Trace, c.Team)
	}
	args = append(args, limit+8)
	columns := spanListColumns
	if q.Attributes {
		columns = strings.Replace(spanReadColumns, ",attributes,events,links,", ",attributes,'' AS no_events,'' AS no_links,", 1)
	}
	all, err := k.querySpans(ctx, `SELECT `+columns+` FROM `+k.qualified()+` WHERE `+where+` ORDER BY started_at DESC, span_id DESC, trace_id DESC, team_id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	out := make([]store.SpanRow, 0, len(all))
	for _, r := range all {
		if n := len(out); n > 0 && out[n-1].SpanID == r.SpanID && out[n-1].TraceID == r.TraceID && out[n-1].TeamID == r.TeamID && out[n-1].StartedAt.Equal(r.StartedAt) {
			continue
		}
		if len(out) == limit {
			break
		}
		out = append(out, r)
	}
	return out, nil
}

// Facets counts a query's rows by each facet value in one pass.
func (k SpanSink) Facets(ctx context.Context, q store.TraceQuery, only string) (store.TraceFacets, error) {
	out := store.TraceFacets{Facets: map[string][]store.FacetCount{}, Max: map[string]int64{}}
	if nothing(q) {
		return out, nil
	}
	args := []any{}
	var sql string
	var maps, flags []string
	one := `toUInt64(1)`
	if q.Scope == store.TraceScopeSpans {
		where, err := k.spanWhere(q, &args)
		if err != nil {
			return out, err
		}
		maps = []string{"span.kind", "status", "origin", "team", "model", "provider"}
		flags = []string{"fell_back", "cache", "guardrail.flagged"}
		sql = `SELECT count(), countIf(kind = 'request' AND JSONExtractBool(attributes, 'fell_back')), countIf(kind = 'cache' AND JSONExtractBool(attributes, 'hit')), countIf(kind = 'guardrail' AND JSONExtractString(attributes, 'outcome') IN ` + flaggedOutcomes + `), toUInt64(0), toUInt64(0),
 (sumMap([toString(kind)], [` + one + `]) AS m1).1, m1.2, (sumMap([toString(status)], [` + one + `]) AS m2).1, m2.2, (sumMap([toString(origin)], [` + one + `]) AS m3).1, m3.2, (sumMap([toString(team_id)], [` + one + `]) AS m4).1, m4.2,
 (sumMap([toString(model)], [` + one + `]) AS m5).1, m5.2, (sumMap([toString(provider)], [` + one + `]) AS m6).1, m6.2 FROM ` + k.qualified() + ` WHERE ` + where
	} else {
		groups, err := k.traceGroups(q, &args)
		if err != nil {
			return out, err
		}
		maps = []string{"status", "origin", "team", "model"}
		flags = []string{"fell_back", "cache", "guardrail.flagged"}
		sql = `SELECT count(), countIf(t_fell), countIf(t_cache > 0), countIf(t_guard > 0), toUInt64(max(t_errors)), toUInt64(max(t_spans)),
 (sumMap([if(t_errors > 0, 'error', 'ok')], [` + one + `]) AS m1).1, m1.2, (sumMap([t_origin], [` + one + `]) AS m2).1, m2.2, (sumMap([toString(team_id)], [` + one + `]) AS m3).1, m3.2,
 (sumMap(arrayMap(x -> toString(x), t_models), arrayMap(x -> ` + one + `, t_models)) AS m4).1, m4.2 FROM (` + groups + `)`
	}
	var total, fell, hit, flagged, maxErrors, maxSpans uint64
	keys, counts := make([][]string, len(maps)), make([][]uint64, len(maps))
	dest := []any{&total, &fell, &hit, &flagged, &maxErrors, &maxSpans}
	for i := range maps {
		dest = append(dest, &keys[i], &counts[i])
	}
	if err := k.s.conn.QueryRow(ctx, sql, args...).Scan(dest...); err != nil {
		return out, err
	}
	n := func(v uint64) int64 { return int64(min(v, 1<<62)) } // #nosec G115 -- bounded
	out.Total = n(total)
	wanted := func(name string) bool {
		return (only == "" || only == name) && containsString(store.FacetFields(q.Scope), name)
	}
	for i, name := range maps {
		if !wanted(name) {
			continue
		}
		for j, v := range keys[i] {
			if v == "" && (name == "model" || name == "provider") {
				continue
			}
			out.Facets[name] = append(out.Facets[name], store.FacetCount{Value: v, Count: n(counts[i][j])})
		}
	}
	pair := func(name string, on uint64, yes, no string) {
		if !wanted(name) || total == 0 {
			return
		}
		if on > 0 {
			out.Facets[name] = append(out.Facets[name], store.FacetCount{Value: yes, Count: n(on)})
		}
		if total > on {
			out.Facets[name] = append(out.Facets[name], store.FacetCount{Value: no, Count: n(total - on)})
		}
	}
	pair(flags[0], fell, "true", "false")
	pair(flags[1], hit, "hit", "none")
	pair(flags[2], flagged, "true", "false")
	if q.Scope != store.TraceScopeSpans && wanted("trace.errors") {
		out.Max["trace.errors"], out.Max["trace.spans"] = n(maxErrors), n(maxSpans)
	}
	store.SortFacets(out.Facets)
	for name, values := range out.Facets {
		if len(values) > 50 {
			out.Facets[name] = values[:50]
		}
	}
	return out, nil
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// FigureRows counts the valid, finished results attached to a trace and
// written in [from, to), as the database's EvaluationFigureRows does.
func (k ResultSink) FigureRows(ctx context.Context, teams []string, from, to time.Time) ([]store.EvaluationFigureRow, error) {
	if teams != nil && len(teams) == 0 {
		return nil, nil
	}
	q, args := ``, []any{from.UnixMicro(), to.UnixMicro()}
	q += teamScope(teams, k.orgs, &args)
	rows, err := k.s.conn.Query(ctx, `SELECT name, toString(source), toString(assessment), if(metric_type = 'categorical', substringUTF8(string_value, 1, 80), '') AS label, count() AS n,
 sumIf(ifNull(value, 0), metric_type IN ('score','boolean') AND value IS NOT NULL), countIf(metric_type IN ('score','boolean') AND value IS NOT NULL)
 FROM `+k.results()+` FINAL WHERE created_at >= `+chMicros+` AND created_at < `+chMicros+q+` AND valid AND status = 'ok' AND trace_id != '' AND scope IN ('span','trace')
 GROUP BY name, source, assessment, label ORDER BY n DESC LIMIT 2000`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []store.EvaluationFigureRow{}
	for rows.Next() {
		var r store.EvaluationFigureRow
		var n, valued uint64
		if err := rows.Scan(&r.Name, &r.Source, &r.Assessment, &r.Label, &n, &r.Sum, &valued); err != nil {
			return nil, err
		}
		r.Count, r.Valued = int64(min(n, 1<<62)), int64(min(valued, 1<<62)) // #nosec G115 -- bounded
		out = append(out, r)
	}
	return out, rows.Err()
}

// TraceIDs lists the traces of an evaluation term, as the database's
// EvaluationTraceIDs does.
func (k ResultSink) TraceIDs(ctx context.Context, f store.EvaluationTraceFilter) ([]string, error) {
	f.GroupBy = ""
	keys, err := k.evaluationKeys(ctx, f)
	out := make([]string, len(keys))
	for i, key := range keys {
		out[i] = key[1]
	}
	return out, err
}

// GroupKeys lists the (team, session) or (team, end user) pairs of a
// grouped filter, as the database's EvaluationGroupKeys does.
func (k ResultSink) GroupKeys(ctx context.Context, f store.EvaluationTraceFilter) ([][2]string, error) {
	return k.evaluationKeys(ctx, f)
}

func (k ResultSink) evaluationKeys(ctx context.Context, f store.EvaluationTraceFilter) ([][2]string, error) {
	if f.Teams != nil && len(f.Teams) == 0 {
		return nil, nil
	}
	column, scopes := store.EvaluationGroupColumn(f)
	where, args := `created_at >= `+chMicros+` AND valid AND status = 'ok' AND `+column+` != '' AND scope IN (`+scopes+`)`, []any{f.From.UnixMicro()}
	if !f.To.IsZero() {
		where, args = where+` AND created_at < `+chMicros, append(args, f.To.UnixMicro())
	}
	where += teamScope(f.Teams, k.orgs, &args)
	if f.Name != "" {
		where, args = where+` AND name = ?`, append(args, f.Name)
	}
	if len(f.Sources) > 0 {
		where, args = where+` AND has(?, source)`, append(args, f.Sources)
	}
	if f.Assessment != "" {
		where, args = where+` AND assessment = ?`, append(args, f.Assessment)
	}
	if op := store.SQLCompare(f.ValueOp); op != "" {
		where, args = where+` AND value `+op+` ?`, append(args, f.Value)
	}
	if f.Label != "" {
		where, args = where+` AND string_value = ?`, append(args, f.Label)
	}
	if f.Version > 0 {
		where, args = where+` AND evaluator_version = ?`, append(args, f.Version)
	}
	if f.Submitter != "" {
		where, args = where+` AND submitter = ?`, append(args, f.Submitter)
	}
	if f.EvaluatorID != "" {
		where, args = where+` AND evaluator_id = ? AND NOT startsWith(created_by, 'guardrail:')`, append(args, f.EvaluatorID)
	}
	having := ``
	if op := store.SQLCompare(f.CountOp); op != "" {
		having, args = ` HAVING count() `+op+` ?`, append(args, f.Count)
	}
	args = append(args, store.MaxTraceIDFilter+1)
	group, team := column, "''"
	if f.GroupBy != "" {
		group, team = "team_id, "+column, "toString(team_id)"
	}
	rows, err := k.s.conn.Query(ctx, `SELECT `+team+`, `+column+` FROM `+k.results()+` FINAL WHERE `+where+` GROUP BY `+group+having+` ORDER BY max(created_at) DESC, `+column+` LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := [][2]string{}
	for rows.Next() {
		var key [2]string
		if err := rows.Scan(&key[0], &key[1]); err != nil {
			return nil, err
		}
		out = append(out, key)
	}
	return out, rows.Err()
}

// Histogram counts a query's rows over time, as the database's does.
func (k SpanSink) Histogram(ctx context.Context, q store.TraceQuery) ([]store.TraceBucket, error) {
	out := []store.TraceBucket{}
	if nothing(q) {
		return out, nil
	}
	args := []any{}
	step := store.HistogramStepOf(q)
	var sql string
	if q.Scope == store.TraceScopeSpans {
		where, err := k.spanWhere(q, &args)
		if err != nil {
			return nil, err
		}
		sql = `SELECT toInt64(intDiv(toUnixTimestamp(started_at), ` + strconv.FormatInt(step, 10) + `)) AS b, countIf(status != 'error'), countIf(status = 'error'), toInt64(sum(duration_us)) FROM ` + k.qualified() + ` WHERE ` + where + ` GROUP BY b ORDER BY b`
	} else {
		groups, err := k.traceGroups(q, &args)
		if err != nil {
			return nil, err
		}
		sql = `SELECT toInt64(intDiv(toUnixTimestamp(t_first), ` + strconv.FormatInt(step, 10) + `)) AS b, countIf(t_errors = 0), countIf(t_errors > 0), toInt64(sum(dateDiff('microsecond', t_first, t_last))) FROM (` + groups + `) GROUP BY b ORDER BY b`
	}
	rows, err := k.s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b int64
		var ok, errs uint64
		var duration int64
		if err := rows.Scan(&b, &ok, &errs, &duration); err != nil {
			return nil, err
		}
		out = append(out, store.TraceBucket{At: time.Unix(b*step, 0).UTC(), OK: int64(min(ok, 1<<62)), Errors: int64(min(errs, 1<<62)), DurationUS: duration}) // #nosec G115 -- bounded
	}
	return out, rows.Err()
}

// Stats computes the figures of a query's rows, as the database's does.
func (k SpanSink) Stats(ctx context.Context, q store.TraceQuery) (store.TraceStats, error) {
	var out store.TraceStats
	if nothing(q) {
		return out, nil
	}
	args := []any{}
	var sql string
	if q.Scope == store.TraceScopeSpans {
		where, err := k.spanWhere(q, &args)
		if err != nil {
			return out, err
		}
		sql = `SELECT count(), ` + chDiscPercentile("duration_us", "0.5") + `, ` + chDiscPercentile("duration_us", "0.95") + `, toInt64(round(ifNotFinite(avg(duration_us), 0))), countIf(cost_usd IS NOT NULL), sum(toFloat64OrZero(ifNull(cost_usd, ''))),
 toInt64(sum(ifNull(input_tokens, 0))), toInt64(sum(ifNull(output_tokens, 0))), countIf(status = 'error') FROM ` + k.qualified() + ` WHERE ` + where
	} else {
		groups, err := k.traceGroups(q, &args)
		if err != nil {
			return out, err
		}
		sql = `SELECT count(), ` + chDiscPercentile("dateDiff('microsecond', t_first, t_last)", "0.5") + `, ` + chDiscPercentile("dateDiff('microsecond', t_first, t_last)", "0.95") + `, toInt64(round(ifNotFinite(avg(dateDiff('microsecond', t_first, t_last)), 0))),
 countIf(t_cost IS NOT NULL), sum(ifNull(t_cost, 0)), toInt64(sum(ifNull(t_input, 0))), toInt64(sum(ifNull(t_output, 0))), countIf(t_errors > 0) FROM (` + groups + `)`
	}
	var rows, priced, failed uint64
	var cost float64
	if err := k.s.conn.QueryRow(ctx, sql, args...).Scan(&rows, &out.DurationP50US, &out.DurationP95US, &out.DurationAvgUS, &priced, &cost, &out.InputTokens, &out.OutputTokens, &failed); err != nil {
		return out, err
	}
	out.Rows, out.Errors = int64(min(rows, 1<<62)), int64(min(failed, 1<<62)) // #nosec G115 -- bounded
	if priced > 0 {
		v := strconv.FormatFloat(cost, 'f', 12, 64)
		out.CostUSD = &v
	}
	return out, nil
}

// Chart sums a metric by time bucket and group, as the database's does.
func (k SpanSink) Chart(ctx context.Context, q store.TraceQuery, metric, by string) ([]store.ChartCell, error) {
	out := []store.ChartCell{}
	if nothing(q) {
		return out, nil
	}
	args := []any{}
	step := strconv.FormatInt(int64(store.HistogramStep(q.From, q.To)/time.Second), 10)
	var sql string
	if q.Scope == store.TraceScopeSpans {
		where, err := k.spanWhere(q, &args)
		if err != nil {
			return nil, err
		}
		value := map[string]string{"count": "1", "errors": "status = 'error'", "duration": "duration_us", "tokens": "ifNull(input_tokens, 0) + ifNull(output_tokens, 0)", "cost": "toFloat64OrZero(ifNull(cost_usd, ''))"}[metric]
		key := map[string]string{"none": "''", "status": "if(status = 'error', 'error', 'ok')", "origin": "toString(origin)", "team": "toString(team_id)", "model": "toString(model)"}[by]
		if value == "" || key == "" {
			return nil, store.ErrTraceQuery
		}
		sql = `SELECT toInt64(intDiv(toUnixTimestamp(started_at), ` + step + `)) AS b, ` + key + ` AS g, toFloat64(sum(` + value + `)), count() FROM ` + k.qualified() + ` WHERE ` + where + ` GROUP BY b, g ORDER BY b`
	} else {
		groups, err := k.traceGroups(q, &args)
		if err != nil {
			return nil, err
		}
		value := map[string]string{"count": "1", "errors": "t_errors > 0", "duration": "dateDiff('microsecond', t_first, t_last)", "tokens": "ifNull(t_input, 0) + ifNull(t_output, 0)", "cost": "ifNull(t_cost, 0)"}[metric]
		// A trace counts once under each model it used.
		key := map[string]string{"none": "''", "status": "if(t_errors > 0, 'error', 'ok')", "origin": "t_origin", "team": "toString(team_id)", "model": "arrayJoin(if(empty(t_models), [''], arrayMap(x -> toString(x), t_models)))"}[by]
		if value == "" || key == "" {
			return nil, store.ErrTraceQuery
		}
		sql = `SELECT toInt64(intDiv(toUnixTimestamp(t_first), ` + step + `)) AS b, ` + key + ` AS g, toFloat64(sum(` + value + `)), count() FROM (` + groups + `) GROUP BY b, g ORDER BY b`
	}
	rows, err := k.s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	stepSeconds, _ := strconv.ParseInt(step, 10, 64)
	for rows.Next() {
		var b int64
		var n uint64
		var c store.ChartCell
		if err := rows.Scan(&b, &c.Key, &c.Sum, &n); err != nil {
			return nil, err
		}
		c.At, c.Count = time.Unix(b*stepSeconds, 0).UTC(), int64(min(n, 1<<62)) // #nosec G115 -- bounded
		out = append(out, c)
	}
	return out, rows.Err()
}

// chDiscPercentile is the discrete percentile of an expression as the
// database's percentile_disc computes it: the smallest value with at least
// the fraction p of the rows at or below it (the row ceil(p*n) of the
// sorted rows), zero for no rows. expr and p are the two fixed texts of
// Stats, never a value of a request.
func chDiscPercentile(expr, p string) string {
	return "toInt64(arrayElement(arraySort(groupArray(toInt64(" + expr + "))), toUInt64(greatest(1, ceil(" + p + " * count())))))"
}

// FacetValues counts a query's rows by the values of one field, as the
// database's FacetValues does.
func (k SpanSink) FacetValues(ctx context.Context, q store.TraceQuery, field string) ([]store.FacetCount, error) {
	out := []store.FacetCount{}
	if nothing(q) {
		return out, nil
	}
	// The facet's own bound value (a tag name) comes first in the text.
	args := []any{}
	columns := chTraceColumns
	if q.Scope == store.TraceScopeSpans {
		columns = chSpanColumns
	}
	expr, array, err := store.FacetExpr(q.Scope, field, chDialect(columns, &args))
	if err != nil {
		return nil, err
	}
	if array {
		expr = "arrayJoin(" + expr + ")"
	}
	var from string
	if q.Scope == store.TraceScopeSpans {
		where, err := k.spanWhere(q, &args)
		if err != nil {
			return nil, err
		}
		from = k.qualified() + " WHERE " + where
	} else {
		groups, err := k.traceGroups(q, &args)
		if err != nil {
			return nil, err
		}
		from = "(" + groups + ")"
	}
	rows, err := k.s.conn.Query(ctx, `SELECT v, toInt64(count()) AS n FROM (SELECT toString(`+expr+`) AS v FROM `+from+`) WHERE v != '' GROUP BY v ORDER BY n DESC, v LIMIT 50`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var f store.FacetCount
		if err := rows.Scan(&f.Value, &f.Count); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// SpanRequests lists the requests that have a span matching the query, by
// team, as the database's SpanRequests does.
func (k SpanSink) SpanRequests(ctx context.Context, q store.TraceQuery, limit int) (map[string][]string, error) {
	out := map[string][]string{}
	if q.Teams != nil && len(q.Teams) == 0 {
		return out, nil
	}
	args := []any{}
	where, err := k.spanWhere(q, &args)
	if err != nil {
		return nil, err
	}
	args = append(args, limit+1)
	rows, err := k.s.conn.Query(ctx, `SELECT toString(team_id) AS t, request_id FROM `+k.qualified()+` WHERE `+where+` AND request_id != '' GROUP BY t, request_id ORDER BY max(started_at) DESC, request_id LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var team, id string
		if err := rows.Scan(&team, &id); err != nil {
			return nil, err
		}
		out[team] = append(out[team], id)
	}
	return out, rows.Err()
}

// ToolCells reads the tool spans of a spans query by step, server and
// name, as the database's does: executed and client-reported
// tools, never an MCP listing.
func (k SpanSink) ToolCells(ctx context.Context, q store.TraceQuery, byStep bool) ([]store.ToolCell, error) {
	out := []store.ToolCell{}
	if nothing(q) {
		return out, nil
	}
	args := []any{}
	where, err := k.spanWhere(q, &args)
	if err != nil {
		return nil, err
	}
	step := store.HistogramStepOf(q)
	bucket := "toInt64(0)"
	if byStep {
		bucket = "toInt64(intDiv(toUnixTimestamp(started_at), " + strconv.FormatInt(step, 10) + "))"
	}
	sql := `SELECT ` + bucket + ` AS b, JSONExtractString(attributes, 'server') AS srv, name, count(), countIf(status = 'error'),
 countIf(ifNull(subkind, '') != 'client_tool'), toInt64(sumIf(duration_us, ifNull(subkind, '') != 'client_tool'))
 FROM ` + k.qualified() + ` WHERE kind = 'tool' AND (startsWith(name, 'execute_tool ') OR subkind = 'client_tool') AND ` + where + ` GROUP BY b, srv, name ORDER BY b, srv, name LIMIT ` + strconv.Itoa(store.MaxToolCells+1)
	rows, err := k.s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b int64
		var c store.ToolCell
		var calls, errs, timed uint64
		if err := rows.Scan(&b, &c.Server, &c.Name, &calls, &errs, &timed, &c.DurationUS); err != nil {
			return nil, err
		}
		if byStep {
			c.At = time.Unix(b*step, 0).UTC()
		}
		c.Calls, c.Errors, c.Timed = int64(min(calls, 1<<62)), int64(min(errs, 1<<62)), int64(min(timed, 1<<62)) // #nosec G115 -- bounded
		out = append(out, c)
	}
	return out, rows.Err()
}

// FailureCells reads the failure groups of a spans query, as the
// database's does: failed provider sends, failed tool calls,
// and failed requests with no failed send under them.
func (k SpanSink) FailureCells(ctx context.Context, q store.TraceQuery) ([]store.FailureCell, error) {
	out := []store.FailureCell{}
	if nothing(q) {
		return out, nil
	}
	args := []any{}
	where, err := k.spanWhere(q, &args)
	if err != nil {
		return nil, err
	}
	// The sends that failed, by parent span, so a failed request whose
	// failure is its sends' is counted by them alone.
	failedParents := `SELECT team_id, trace_id, parent_span_id FROM ` + k.qualified() + ` WHERE kind = 'provider_attempt' AND status = 'error' AND started_at >= ` + chMicros + ` AND started_at < ` + chMicros
	args = append([]any{q.From.Add(-time.Hour).UnixMicro(), q.To.Add(time.Hour).UnixMicro()}, args...)
	sql := `SELECT k, team_id, p, m, t, o, st, ec, srv, tool, count(), uniqExact(trace_id), min(started_at), max(started_at), arraySlice(groupUniqArray(trace_id), 1, 5) FROM (
 SELECT multiIf(kind = 'provider_attempt', 'provider_send', kind = 'tool', 'tool_call', 'gateway_error') AS k, team_id, trace_id, started_at,
  if(kind = 'provider_attempt', ifNull(provider, ''), '') AS p,
  if(kind IN ('provider_attempt', 'request'), ifNull(model, ''), '') AS m,
  if(kind = 'provider_attempt', ifNull(provider_model, ''), '') AS t,
  if(kind = 'provider_attempt', JSONExtractString(attributes, 'outcome'), '') AS o,
  if(kind IN ('provider_attempt', 'request'), toInt64(ifNull(http_status, 0)), toInt64(0)) AS st,
  if(kind = 'request', ifNull(error_code, ''), '') AS ec,
  if(kind = 'tool', JSONExtractString(attributes, 'server'), '') AS srv,
  if(kind = 'tool', name, '') AS tool
 FROM ` + k.qualified() + ` WHERE status = 'error' AND (kind IN ('provider_attempt', 'tool') OR (kind = 'request' AND (team_id, trace_id, span_id) NOT IN (` + failedParents + `))) AND ` + where + `
) GROUP BY k, team_id, p, m, t, o, st, ec, srv, tool ORDER BY count() DESC, k, team_id, p, m, t, o, st, ec, srv, tool LIMIT ` + strconv.Itoa(store.MaxFailureCells+1)
	rows, err := k.s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c store.FailureCell
		var n, traces uint64
		var status int64
		if err := rows.Scan(&c.Kind, &c.Team, &c.Provider, &c.Model, &c.Target, &c.Outcome, &status, &c.ErrorCode, &c.Server, &c.Tool, &n, &traces, &c.FirstSeen, &c.LastSeen, &c.Examples); err != nil {
			return nil, err
		}
		c.Status = int(status)
		c.Count, c.Traces = int64(min(n, 1<<62)), int64(min(traces, 1<<62)) // #nosec G115 -- bounded
		c.FirstSeen, c.LastSeen = c.FirstSeen.UTC(), c.LastSeen.UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}
