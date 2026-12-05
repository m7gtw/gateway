package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/m7gtw/gateway/internal/querylang"
)

// The query language's compiler. internal/querylang parses a
// query into an expression over typed fields; this file turns that
// expression into one predicate for an engine. An engine is a TraceDialect:
// its column expression for each field of a scope and a few functions for
// what differs (binding, prefix match, array membership, related spans).
// Fields come from the dialect's allowlist and every value is a bound
// parameter, so nothing a reader writes is ever part of a statement.

// Explorer scopes.
const (
	TraceScopeTraces = querylang.ScopeTraces
	TraceScopeSpans  = querylang.ScopeSpans
)

// Term operators.
const (
	TermEq     = querylang.TermEq
	TermExists = querylang.TermExists
	TermGT     = querylang.TermGT
	TermGTE    = querylang.TermGTE
	TermLT     = querylang.TermLT
	TermLTE    = querylang.TermLTE
)

// Field types.
const (
	FieldText     = querylang.FieldText
	FieldEnum     = querylang.FieldEnum
	FieldBool     = querylang.FieldBool
	FieldNumber   = querylang.FieldNumber
	FieldDuration = querylang.FieldDuration
	FieldMoney    = querylang.FieldMoney
	FieldTag      = querylang.FieldTag
)

// ErrTraceQuery is a query a compiler refuses.
var ErrTraceQuery = errors.New("invalid trace query")

// TraceField is one field of the query language.
type TraceField = querylang.Field

// TraceTerm is one parsed, typed term of a query.
type TraceTerm = querylang.Term

// TraceFields lists the fields of a scope ("" for every field).
func TraceFields(scope string) []TraceField { return querylang.Fields(scope) }

// TraceFieldOf finds a field of a scope by the name a query wrote.
func TraceFieldOf(scope, name string) (TraceField, string, bool) {
	return querylang.FieldOf(scope, name)
}

// FacetFields are the default facets of a scope, in display order.
func FacetFields(scope string) []string { return querylang.FacetFields(scope) }

// TraceColumn is how one engine reads a field.
type TraceColumn struct {
	// Expr is the column or expression; text reads '' for none.
	Expr string
	// Enum maps a value to its predicate (enum and bool fields that are
	// not a plain column).
	Enum map[string]string
	// Array marks Expr as an array of text.
	Array bool
}

// TraceDialect is what a compiler needs from an engine.
type TraceDialect struct {
	Columns map[string]TraceColumn
	// Arg binds a value and returns its placeholder.
	Arg func(v any) string
	// Prefix is the predicate "expr starts with the bound value".
	Prefix func(expr, placeholder string) string
	// Has is the predicate "array expr contains the bound value".
	Has func(expr, placeholder string) string
	// HasPrefix is "some element of array expr starts with the bound value".
	HasPrefix func(expr, placeholder string) string
	// Keyed reads a keyed field (tag.<name>, guardrail.<id>.outcome) by
	// its bound key.
	Keyed func(field, placeholder string) string
	// InSet is "expr is one of the bound list of text".
	InSet func(expr, placeholder string) string
	// TraceID, RequestID and Team are the row's own columns, for a
	// resolved set of traces or requests.
	TraceID, RequestID, Team string
	// Org is the organization a row was recorded in ('' for none), for a
	// resolved organization term; empty where the scope has none.
	Org string
	// Number casts a bound number for a comparison, where the engine
	// would otherwise bind it as the column's own type (an integer column
	// would truncate 1.5 to 1); nil where a bound number is already one.
	Number func(placeholder string) string
	// TagNames is the array of a row's tag names, for the facet of the
	// names in use.
	TagNames string
	// Related writes a related term (a child or parent span); nil where
	// the scope has none.
	Related func(rel string, sub *querylang.Expr) (string, error)
	// Units writes a resolved topic term as a semi-join on the
	// topic assignments; nil where the engine or the scope has none.
	Units func(u querylang.UnitSet) (string, error)
}

// SQL constants both engines read.
const (
	sqlTrue  = "(1=1)"
	sqlFalse = "(1=0)"
)

// CompileTraceQuery is the predicate of a query's Terms and Expr joined by
// AND ("" when there is none).
func CompileTraceQuery(q TraceQuery, d TraceDialect) (string, error) {
	terms, err := CompileTraceTerms(q.Scope, q.Terms, d)
	if err != nil {
		return "", err
	}
	if q.Expr == nil {
		return terms, nil
	}
	expr, err := CompileTraceExpr(q.Scope, q.Expr, d)
	if err != nil {
		return "", err
	}
	if terms == "" {
		return expr, nil
	}
	return terms + " AND " + expr, nil
}

// CompileTraceTerms turns terms joined by AND into one predicate ("" when
// there is none).
func CompileTraceTerms(scope string, terms []TraceTerm, d TraceDialect) (string, error) {
	parts := []string{}
	for _, t := range terms {
		p, err := compileTerm(scope, t, d)
		if err != nil {
			return "", err
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, " AND "), nil
}

// CompileTraceExpr turns an expression into one predicate. Evaluation and
// text terms must have been resolved to sets first: one left in the tree
// is refused, never ignored.
func CompileTraceExpr(scope string, e *querylang.Expr, d TraceDialect) (string, error) {
	if e == nil {
		return sqlTrue, nil
	}
	switch e.Kind {
	case querylang.KindAnd, querylang.KindOr:
		parts := make([]string, len(e.Args))
		for i, a := range e.Args {
			p, err := CompileTraceExpr(scope, a, d)
			if err != nil {
				return "", err
			}
			parts[i] = p
		}
		sep := " AND "
		if e.Kind == querylang.KindOr {
			sep = " OR "
		}
		return "(" + strings.Join(parts, sep) + ")", nil
	case querylang.KindNot:
		p, err := CompileTraceExpr(scope, e.Args[0], d)
		if err != nil {
			return "", err
		}
		// A comparison with a missing number is unknown, and so is its
		// negation in SQL; here it reads as false, so NOT keeps the row.
		return "(NOT coalesce(" + p + ", false))", nil
	case querylang.KindTerm:
		return compileTerm(scope, e.Term, d)
	case querylang.KindTrue:
		return sqlTrue, nil
	case querylang.KindFalse:
		return sqlFalse, nil
	case querylang.KindTraces:
		if len(e.IDs) == 0 || d.TraceID == "" {
			return sqlFalse, nil
		}
		return d.InSet(d.TraceID, d.Arg(e.IDs)), nil
	case querylang.KindRequests:
		if d.RequestID == "" || d.Team == "" {
			return sqlFalse, nil
		}
		teams := make([]string, 0, len(e.ByTeam))
		for team, ids := range e.ByTeam {
			if len(ids) > 0 {
				teams = append(teams, team)
			}
		}
		if len(teams) == 0 {
			return sqlFalse, nil
		}
		// A request ID is only unique within its team.
		sort.Strings(teams)
		parts := make([]string, len(teams))
		for i, team := range teams {
			parts[i] = "(" + d.Team + " = " + d.Arg(team) + " AND " + d.InSet(d.RequestID, d.Arg(e.ByTeam[team])) + ")"
		}
		return "(" + strings.Join(parts, " OR ") + ")", nil
	case querylang.KindRelated:
		if d.Related == nil {
			return "", fmt.Errorf("%w: %s. terms are not read here", ErrTraceQuery, e.Rel)
		}
		return d.Related(e.Rel, e.Sub)
	case querylang.KindOrganization:
		if d.Org == "" || d.Team == "" {
			return "", fmt.Errorf("%w: organization terms are not read here", ErrTraceQuery)
		}
		// The rule of recorded data: a row belongs to the organization it
		// was recorded in, and one that records none to the organization
		// its team is in now.
		recorded := "(" + d.Org + " = " + d.Arg(e.Organization) + ")"
		if len(e.Teams) == 0 {
			return recorded, nil
		}
		return "(" + recorded + " OR (" + d.Org + " = '' AND " + d.InSet(d.Team, d.Arg(e.Teams)) + "))", nil
	case querylang.KindUnits:
		if d.Units == nil {
			return "", fmt.Errorf("%w: topic terms are not read here", ErrTraceQuery)
		}
		return d.Units(e.Units)
	case querylang.KindTopic:
		return "", fmt.Errorf("%w: a topic term was not resolved", ErrTraceQuery)
	case querylang.KindEval:
		return "", fmt.Errorf("%w: an evaluation term was not resolved", ErrTraceQuery)
	case querylang.KindText:
		return "", fmt.Errorf("%w: a text term was not resolved", ErrTraceQuery)
	}
	return "", fmt.Errorf("%w: unknown expression", ErrTraceQuery)
}

func compileTerm(scope string, t TraceTerm, d TraceDialect) (string, error) {
	f, _, ok := TraceFieldOf(scope, t.Name())
	if !ok {
		return "", fmt.Errorf("%w: unknown field %s", ErrTraceQuery, t.Field)
	}
	if f.Name == querylang.FieldReviewQueue {
		return "", fmt.Errorf("%w: a review.queue term was not resolved", ErrTraceQuery)
	}
	if f.Name == querylang.FieldOrganization {
		return "", fmt.Errorf("%w: an organization term was not resolved", ErrTraceQuery)
	}
	col, ok := d.Columns[f.Name]
	if !ok {
		return "", fmt.Errorf("%w: field %s is not readable on this engine", ErrTraceQuery, t.Field)
	}
	expr := col.Expr
	if f.Type == FieldTag {
		expr = d.Keyed(f.Name, d.Arg(t.Key))
	}
	var p string
	switch {
	case t.Op == TermExists:
		switch {
		case col.Array:
			p = "(" + d.arrayNotEmpty(expr) + ")"
		case f.Type == FieldText || f.Type == FieldTag:
			p = "(" + expr + " <> '')"
		case f.Type == FieldNumber || f.Type == FieldDuration || f.Type == FieldMoney:
			p = "(" + expr + " IS NOT NULL)"
		default:
			return "", fmt.Errorf("%w: %s:* is not supported", ErrTraceQuery, t.Field)
		}
	case t.Op == TermEq && (f.Type == FieldEnum || f.Type == FieldBool) && col.Enum != nil:
		p, ok = col.Enum[t.Value]
		if !ok {
			return "", fmt.Errorf("%w: %s does not take %q", ErrTraceQuery, t.Field, t.Value)
		}
		p = "(" + p + ")"
	case t.Op == TermEq && (f.Type == FieldText || f.Type == FieldEnum || f.Type == FieldTag):
		ph := d.Arg(t.Value)
		switch {
		case col.Array && t.Prefix:
			p = d.HasPrefix(expr, ph)
		case col.Array:
			p = d.Has(expr, ph)
		case t.Prefix:
			p = d.Prefix(expr, ph)
		default:
			p = "(" + expr + " = " + ph + ")"
		}
	case f.Type == FieldNumber || f.Type == FieldDuration || f.Type == FieldMoney:
		op := SQLCompare(t.Op)
		if op == "" {
			return "", fmt.Errorf("%w: operator on %s", ErrTraceQuery, t.Field)
		}
		ph := d.Arg(t.Number)
		if d.Number != nil {
			ph = d.Number(ph)
		}
		p = "(" + expr + " " + op + " " + ph + ")"
	default:
		return "", fmt.Errorf("%w: %s does not take that operator", ErrTraceQuery, t.Field)
	}
	if t.Negate {
		// A comparison with a missing number is unknown in SQL, and so is
		// its negation; here it reads as false, so its negation keeps
		// the row (as the in-memory matcher does).
		p = "NOT coalesce(" + p + ", false)"
	}
	return p, nil
}

func (d TraceDialect) arrayNotEmpty(expr string) string {
	// Both engines: an empty prefix matches any element.
	return d.HasPrefix(expr, d.Arg(""))
}

// FacetTagNames is the facet of the tag names in use (spans and request
// logs): the field "tag" with no name.
const FacetTagNames = "tag"

// FacetExpr is the expression a facet of the field groups by: the value
// as text (” when the row has none), and whether it is an array to
// unfold. A number has no facet.
func FacetExpr(scope, name string, d TraceDialect) (expr string, array bool, err error) {
	if name == FacetTagNames {
		// The tag names in use: what tag.<name> may be asked of.
		if _, ok := d.Columns["tag"]; !ok || d.TagNames == "" {
			return "", false, fmt.Errorf("%w: %s has no facet", ErrTraceQuery, name)
		}
		return d.TagNames, true, nil
	}
	f, key, ok := TraceFieldOf(scope, name)
	if !ok || !querylang.Countable(f) && f.Type != FieldTag {
		return "", false, fmt.Errorf("%w: %s has no facet", ErrTraceQuery, name)
	}
	col, ok := d.Columns[f.Name]
	if !ok {
		return "", false, fmt.Errorf("%w: field %s is not readable on this engine", ErrTraceQuery, name)
	}
	switch {
	case f.Type == FieldTag:
		return d.Keyed(f.Name, d.Arg(key)), false, nil
	case col.Enum != nil:
		// The first value whose predicate holds, in the catalogue's order.
		values := f.Values
		if f.Type == FieldBool {
			values = []string{"true", "false"}
		}
		expr = "CASE"
		for _, v := range values {
			if p, ok := col.Enum[v]; ok {
				expr += " WHEN " + p + " THEN '" + v + "'"
			}
		}
		return expr + " ELSE '' END", false, nil
	}
	return col.Expr, col.Array, nil
}

// --- PostgreSQL ---

func pgDialect(columns map[string]TraceColumn, args *[]any) TraceDialect {
	arg := func(v any) string { *args = append(*args, v); return fmt.Sprintf("$%d", len(*args)) }
	return TraceDialect{Columns: columns, Arg: arg,
		Prefix: func(expr, ph string) string {
			return "(left(" + expr + ", char_length(" + ph + "::text)) = " + ph + "::text)"
		},
		Has: func(expr, ph string) string { return "(" + ph + "::text = ANY(" + expr + "))" },
		HasPrefix: func(expr, ph string) string {
			return "EXISTS(SELECT 1 FROM unnest(" + expr + ") AS x WHERE left(x, char_length(" + ph + "::text)) = " + ph + "::text)"
		},
		Keyed: func(field, ph string) string {
			if field == "guardrail.outcome" {
				return "(CASE WHEN kind='guardrail' AND attributes->>'guardrail' = " + ph + "::text THEN coalesce(attributes->>'outcome','') ELSE '' END)"
			}
			return "coalesce(tags->>" + ph + ",'')"
		},
		Number:   func(ph string) string { return ph + "::double precision" },
		InSet:    func(expr, ph string) string { return "(" + expr + " = ANY(" + ph + "::text[]))" },
		TagNames: "ARRAY(SELECT jsonb_object_keys(tags))",
		TraceID:  "trace_id", RequestID: "coalesce(request_id,'')", Team: "team_id",
		Org: "coalesce(organization_id,'')",
	}
}

// pgUnits writes a resolved topic term as a semi-join (an anti-join for
// "none") on the assignments, for the PostgreSQL table a statement reads
// (both name team_id, trace_id and session_id; the statement reads the
// table without an alias, so the join names it). The organization rule is
// already on both sides: the outer statement reads only rows of each
// team's current organization, and the topics and maps of the set were
// resolved among the maps the reader sees, which a team that moved
// organization left behind. A topic may hold any number of units: nothing
// is listed, and the planner joins by hash.
func pgUnits(arg func(any) string, table string) func(u querylang.UnitSet) (string, error) {
	return func(u querylang.UnitSet) (string, error) {
		pred := ""
		switch u.Mode {
		case querylang.TopicAny:
			if len(u.TopicIDs) == 0 {
				return sqlFalse, nil
			}
			pred = "ta.topic_id = ANY(" + arg(u.TopicIDs) + "::text[])"
		case querylang.TopicOutlier:
			if len(u.MapIDs) == 0 {
				return sqlFalse, nil
			}
			pred = "ta.map_id = ANY(" + arg(u.MapIDs) + "::text[]) AND ta.facet = " + arg(u.Facet) + " AND ta.topic_id = ''"
		case querylang.TopicNone:
			if len(u.MapIDs) == 0 {
				return sqlTrue, nil
			}
			pred = "ta.map_id = ANY(" + arg(u.MapIDs) + "::text[]) AND ta.facet = " + arg(u.Facet)
		default:
			return "", fmt.Errorf("%w: unknown topic term", ErrTraceQuery)
		}
		sub := func(column, types string) string {
			return "EXISTS(SELECT 1 FROM gateway_topic_assignments ta WHERE ta.team_id = " + table + ".team_id AND ta.unit_id = " + table + "." + column + " AND " + pred + " AND ta.unit_type IN (" + types + "))"
		}
		parts := []string{}
		if u.ByTrace {
			parts = append(parts, sub("trace_id", "'trace'"))
		}
		if u.BySession {
			parts = append(parts, sub("session_id", "'session','run'"))
		}
		if len(parts) == 0 {
			if u.Mode == querylang.TopicNone {
				return sqlTrue, nil
			}
			return sqlFalse, nil
		}
		out := "(" + strings.Join(parts, " OR ") + ")"
		if u.Mode == querylang.TopicNone {
			return "(NOT " + out + ")", nil
		}
		return out, nil
	}
}

// pgTokensTotal is input plus output tokens: missing when neither is
// known, and one side alone counts as itself.
const pgTokensTotal = "(CASE WHEN input_tokens IS NULL AND output_tokens IS NULL THEN NULL ELSE coalesce(input_tokens,0) + coalesce(output_tokens,0) END)"

func pgShadow(origin string) map[string]string {
	return map[string]string{"true": origin + " = 'shadow'", "false": origin + " <> 'shadow'"}
}

var pgTraceColumns = map[string]TraceColumn{
	"status":            {Enum: map[string]string{"ok": "errors = 0", "error": "errors > 0", "unset": "false"}},
	"origin":            {Expr: "origin"},
	"model":             {Expr: "models", Array: true},
	"team":              {Expr: "team_id"},
	"fell_back":         {Enum: map[string]string{"true": "fell_back", "false": "NOT fell_back"}},
	"cache":             {Enum: map[string]string{"hit": "cache_hits > 0", "none": "cache_hits = 0"}},
	"guardrail.flagged": {Enum: map[string]string{"true": "guardrail_flags > 0", "false": "guardrail_flags = 0"}},
	"session":           {Expr: "coalesce(session_id,'')"},
	"end_user":          {Expr: "coalesce(end_user,'')"},
	"trace_id":          {Expr: "trace_id"},
	"request_id":        {Expr: "coalesce(root_request_id,'')"},
	"name":              {Expr: "coalesce(root_name,'')"},
	"duration":          {Expr: "(extract(epoch FROM last_at - first_at) * 1000000)"},
	"cost":              {Expr: "cost_usd"},
	"tokens.input":      {Expr: "input_tokens"},
	"tokens.output":     {Expr: "output_tokens"},
	"tokens.total":      {Expr: pgTokensTotal},
	"shadow":            {Enum: pgShadow("origin")},
	"valuation":         {Expr: "cost_state"},
	"trace.spans":       {Expr: "spans"},
	"trace.llm_calls":   {Expr: "llm_calls"},
	"trace.tool_calls":  {Expr: "tool_calls"},
	"trace.errors":      {Expr: "errors"},
	"trace.tokens":      {Expr: pgTokensTotal},
	// Resolved to a set of traces before compiling.
	querylang.FieldReviewQueue: {},
	// Resolved by the gateway, like a review queue.
	querylang.FieldOrganization: {},
}

// pgAttrText reads a text attribute of a span, ” for none.
func pgAttrText(name string) string { return "coalesce(attributes->>'" + name + "','')" }

// pgAttrNumber reads a numeric attribute; an attribute of another type
// (an application span may name anything) reads as missing, never as an
// error.
func pgAttrNumber(name string) string {
	return "(CASE WHEN jsonb_typeof(attributes->'" + name + "')='number' THEN (attributes->>'" + name + "')::numeric END)"
}

const (
	pgSpanFinal        = `(kind='provider_attempt' AND coalesce(attributes @> '{"final":true}', false))`
	pgGuardrailBlocked = `((kind='guardrail' AND coalesce(attributes->>'outcome','')='blocked') OR (kind='request' AND coalesce(attributes->>'guardrail_blocked','')<>''))`
)

var pgSpanColumns = map[string]TraceColumn{
	"status":            {Expr: "status"},
	"origin":            {Expr: "origin"},
	"model":             {Expr: "coalesce(model,'')"},
	"team":              {Expr: "team_id"},
	"fell_back":         {Enum: map[string]string{"true": "(kind='request' AND attributes @> '{\"fell_back\":true}')", "false": "NOT (kind='request' AND coalesce(attributes @> '{\"fell_back\":true}', false))"}},
	"cache":             {Enum: map[string]string{"hit": "(kind='cache' AND attributes @> '{\"hit\":true}')", "none": "NOT (kind='cache' AND coalesce(attributes @> '{\"hit\":true}', false))"}},
	"guardrail.flagged": {Enum: map[string]string{"true": "(kind='guardrail' AND coalesce(attributes->>'outcome','') IN ('blocked','masked','would_block','would_mask'))", "false": "NOT (kind='guardrail' AND coalesce(attributes->>'outcome','') IN ('blocked','masked','would_block','would_mask'))"}},
	"session":           {Expr: "coalesce(session_id,'')"},
	"end_user":          {Expr: "coalesce(end_user,'')"},
	"trace_id":          {Expr: "trace_id"},
	"request_id":        {Expr: "coalesce(request_id,'')"},
	"name":              {Expr: "name"},
	"duration":          {Expr: "duration_us"},
	"cost":              {Expr: "cost_usd"},
	"tokens.input":      {Expr: "input_tokens"},
	"tokens.output":     {Expr: "output_tokens"},
	"tokens.total":      {Expr: pgTokensTotal},
	"shadow":            {Enum: pgShadow("origin")},
	"agent":             {Expr: pgAttrText("agent")},
	"span.kind":         {Expr: "kind"},
	"span.subkind":      {Expr: "coalesce(subkind,'')"},
	"span.attempt":      {Expr: "attempt"},
	"span.final":        {Enum: map[string]string{"true": pgSpanFinal, "false": "NOT " + pgSpanFinal}},
	"span_id":           {Expr: "span_id"},
	"provider":          {Expr: "coalesce(provider,'')"},
	"provider_model":    {Expr: "coalesce(provider_model,'')"},
	"requested_model":   {Expr: pgAttrText("requested_model")},
	"operation":         {Expr: pgAttrText("operation")},
	"route":             {Expr: pgAttrText("route")},
	"http_status":       {Expr: "http_status"},
	"error_code":        {Expr: "coalesce(error_code,'')"},
	"attempts":          {Expr: pgAttrNumber("attempts")},
	"timeout":           {Expr: pgAttrText("timeout_kind")},
	"service_tier":      {Expr: pgAttrText("service_tier")},
	"key":               {Expr: "coalesce(key_id,'')"},
	"principal":         {Expr: "coalesce(principal,'')"},
	"customer.org":      {Expr: "coalesce(customer_org,'')"},
	"customer.team":     {Expr: "coalesce(customer_team,'')"},
	"customer.member":   {Expr: "coalesce(customer_member,'')"},
	"parent_session":    {Expr: pgAttrText("parent_session_id")},
	"canary.side":       {Expr: pgAttrText("canary_side")},
	"auto_route":        {Expr: pgAttrText("auto_route")},
	// The cache that answered: on the request span, and on the cache
	// span that hit.
	"cache.kind":        {Expr: `(CASE WHEN kind='cache' THEN CASE WHEN coalesce(attributes @> '{"hit":true}', false) THEN coalesce(attributes->>'kind','') ELSE '' END ELSE coalesce(attributes->>'cache_kind','') END)`},
	"guardrail.blocked": {Enum: map[string]string{"true": pgGuardrailBlocked, "false": "NOT " + pgGuardrailBlocked}},
	"guardrail.outcome": {},
	"valuation":         {Expr: "cost_state"},
	"prompt.id":         {Expr: pgAttrText("prompt_id")},
	"prompt.revision":   {Expr: pgAttrNumber("prompt_revision")},
	"prompt.source":     {Expr: pgAttrText("prompt_source")},
	"prompt.label":      {Expr: pgAttrText("prompt_label")},
	"capture":           {Expr: "coalesce(nullif(attributes->>'capture_state',''),'none')"},
	"ttfb":              {Expr: "(" + pgAttrNumber("ttfb_ms") + " * 1000)"},
	"tokens.cached":     {Expr: "cache_read_tokens"},
	"tokens.reasoning":  {Expr: "reasoning_tokens"},
	"tag":               {},
	// Counts on the request span (query_tool_fields), and the
	// review queue resolved before compiling.
	"tools.available": {Expr: pgAttrNumber("tools_available")},
	"tools.called":    {Expr: pgAttrNumber("tools_called")},
	// The codes of an app span's issues, and its service.
	"issue":                    {Expr: `ARRAY(SELECT x->>'code' FROM jsonb_array_elements(CASE WHEN jsonb_typeof(attributes->'issues')='array' THEN attributes->'issues' ELSE '[]'::jsonb END) x)`, Array: true},
	"service":                  {Expr: pgAttrText("service")},
	querylang.FieldReviewQueue: {},
	// Resolved by the gateway, like a review queue.
	querylang.FieldOrganization: {},
}

// pgLogColumns reads the request log (gateway_usage_events).
var pgLogColumns = map[string]TraceColumn{
	"status":            {Enum: map[string]string{"ok": "NOT " + failedRow, "error": failedRow, "unset": "false"}},
	"origin":            {Expr: originExpr("origin")},
	"model":             {Expr: "model"},
	"team":              {Expr: "team"},
	"session":           {Expr: "coalesce(session_id,'')"},
	"end_user":          {Expr: "coalesce(end_user,'')"},
	"trace_id":          {Expr: "trace_id"},
	"request_id":        {Expr: "request_id"},
	"duration":          {Expr: "(duration_ms * 1000)"},
	"tokens.input":      {Expr: "input_tokens"},
	"tokens.output":     {Expr: "output_tokens"},
	"tokens.total":      {Expr: pgTokensTotal},
	"shadow":            {Enum: pgShadow(originExpr("origin"))},
	"provider":          {Expr: "provider"},
	"requested_model":   {Expr: "coalesce(requested_model,'')"},
	"operation":         {Expr: "operation"},
	"http_status":       {Expr: "status"},
	"error_code":        {Expr: "coalesce(error_code,'')"},
	"attempts":          {Expr: "attempts"},
	"timeout":           {Expr: "coalesce(timeout_kind,'')"},
	"service_tier":      {Expr: "coalesce(service_tier,'')"},
	"key":               {Expr: "key_id"},
	"principal":         {Expr: "principal"},
	"owner":             {Expr: "(CASE WHEN owner_kind IS NULL THEN '' ELSE owner_kind || ':' || coalesce(owner_id,'') END)"},
	"guardrail.blocked": {Enum: map[string]string{"true": "coalesce(guardrail_blocked,'') <> ''", "false": "coalesce(guardrail_blocked,'') = ''"}},
	"ttfb":              {Expr: "(ttfb_ms * 1000)"},
	"helper":            {Expr: "coalesce(helper_kind,'')"},
	"batch":             {Expr: "coalesce(batch_id,'')"},
	// The prompt revision of the request.
	"prompt.id":       {Expr: "coalesce(prompt_id,'')"},
	"prompt.revision": {Expr: "prompt_revision"},
	"prompt.source":   {Expr: "coalesce(prompt_source,'')"},
	"prompt.label":    {Expr: "coalesce(prompt_label,'')"},
	"parent_request":  {Expr: "coalesce(parent_request_id,'')"},
	"tag":             {},
	// Resolved to a set of traces before compiling.
	querylang.FieldReviewQueue: {},
	// Resolved by the gateway, like a review queue.
	querylang.FieldOrganization: {},
}

// pgLogDialect compiles a request log query.
func pgLogDialect(args *[]any) TraceDialect {
	d := pgDialect(pgLogColumns, args)
	d.RequestID, d.Team = "request_id", "team"
	return d
}

// logQueryClause is a request log query as " AND (...)" over
// gateway_usage_events ("" for none), its values appended to args.
func logQueryClause(e *querylang.Expr, args *[]any) (string, error) {
	if e == nil {
		return "", nil
	}
	p, err := CompileTraceExpr(querylang.ScopeLogs, e, pgLogDialect(args))
	if err != nil {
		return "", err
	}
	return " AND " + p, nil
}

// FacetValues counts a query's rows by the values of one field: the most
// frequent, at most facetValueLimit (a facet of any text, enum,
// boolean or keyed field, not only the default ones). Rows without a value
// are not counted.
func (s *Store) FacetValues(ctx context.Context, q TraceQuery, field string) ([]FacetCount, error) {
	out := []FacetCount{}
	if q.Teams != nil && len(q.Teams) == 0 || q.TraceIDs != nil && len(q.TraceIDs) == 0 {
		return out, nil
	}
	table, column, columns := "gateway_trace_summaries", "first_at", pgTraceColumns
	if q.Scope == TraceScopeSpans {
		table, column, columns = "gateway_spans", "started_at", pgSpanColumns
	}
	args := []any{}
	where, err := pgTraceWhere(q, column, columns, &args)
	if err != nil {
		return nil, err
	}
	expr, array, err := FacetExpr(q.Scope, field, pgDialect(columns, &args))
	if err != nil {
		return nil, err
	}
	return s.facetRows(ctx, table, where, expr, array, args)
}

func (s *Store) facetRows(ctx context.Context, table, where, expr string, array bool, args []any) ([]FacetCount, error) {
	out := []FacetCount{}
	sql := `SELECT v,count(*) FROM (SELECT (` + expr + `)::text AS v FROM ` + table + ` WHERE ` + where + `) m WHERE v <> '' GROUP BY 1 ORDER BY 2 DESC,1 LIMIT ` + fmt.Sprint(facetValueLimit)
	if array {
		sql = `SELECT x,count(*) FROM ` + table + `,unnest(` + expr + `) AS x WHERE ` + where + ` AND x <> '' GROUP BY 1 ORDER BY 2 DESC,1 LIMIT ` + fmt.Sprint(facetValueLimit)
	}
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var f FacetCount
		if err := rows.Scan(&f.Value, &f.Count); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// SpanRequests lists the requests that have a span matching the query, by
// team, the most recent first: at most limit+1 pairs, so the caller can
// tell a truncated set. The request log asks it to resolve a span field
// (a canary side, a customer, a cache kind) it does not hold itself.
func (s *Store) SpanRequests(ctx context.Context, q TraceQuery, limit int) (map[string][]string, error) {
	out := map[string][]string{}
	if q.Teams != nil && len(q.Teams) == 0 {
		return out, nil
	}
	q.Scope = TraceScopeSpans
	args := []any{}
	where, err := pgTraceWhere(q, "started_at", pgSpanColumns, &args)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT team_id,request_id FROM gateway_spans WHERE `+where+` AND coalesce(request_id,'') <> '' GROUP BY 1,2 ORDER BY max(started_at) DESC,2 LIMIT `+fmt.Sprint(limit+1), args...)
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
