// Package querylang is the gateway's one query language: the
// grammar, the field catalogue and an in-memory matcher. Request logs, the
// trace explorer (traces and spans), evaluator rule filters, alert rules and
// saved views all write the same string; each storage engine compiles the
// parsed expression to its own SQL from an allowlist of typed fields
// (internal/store, internal/clickhousestore), and nothing a reader writes
// reaches a statement except as a bound value. The package depends on
// nothing else in the gateway, so configuration can validate a query too.
package querylang

import "strings"

// Scopes: what a query selects.
const (
	// ScopeTraces selects traces (one row per team's summary of a trace).
	ScopeTraces = "traces"
	// ScopeSpans selects spans.
	ScopeSpans = "spans"
	// ScopeLogs selects request log rows.
	ScopeLogs = "logs"
	// ScopeRules matches one request as it is captured, in memory: the
	// filter of an evaluator rule.
	ScopeRules = "rules"
	// ScopeSessions selects sessions: one row per team's summary of the
	// traces that share a session ID (session_explorer).
	ScopeSessions = "sessions"
	// ScopeUsers selects end users: one row per team's end user, summed
	// over the traces of the time range (end_user_pages).
	ScopeUsers = "users"
)

// Scopes lists the scopes, in display order.
var Scopes = []string{ScopeTraces, ScopeSpans, ScopeLogs, ScopeRules, ScopeSessions, ScopeUsers}

// Term operators.
const (
	TermEq     = "eq"
	TermExists = "exists"
	TermGT     = "gt"
	TermGTE    = "gte"
	TermLT     = "lt"
	TermLTE    = "lte"
)

// Field types.
const (
	FieldText     = "text"
	FieldEnum     = "enum"
	FieldBool     = "bool"
	FieldNumber   = "number"
	FieldDuration = "duration"
	FieldMoney    = "money"
	// FieldTag is a field whose name carries a key: tag.<name> and
	// guardrail.<id>.outcome.
	FieldTag = "tag"
)

// Field is one field of the language.
type Field struct {
	Name string `json:"name"`
	Type string `json:"type"`
	// Values lists an enum's values.
	Values []string `json:"values,omitempty"`
	// Scopes are the scopes the field filters directly.
	Scopes []string `json:"scopes"`
	// Facet marks a field the facet rail counts by default; any text, enum
	// or boolean field can be counted on request.
	Facet bool `json:"facet,omitempty"`
	// Needs names the visibility a reader needs to use the field: tags,
	// session, end_user or cost; empty for none.
	Needs string `json:"needs,omitempty"`
	// Pattern is how a keyed field is written (tag.<name>).
	Pattern string `json:"pattern,omitempty"`
	Help    string `json:"help"`
}

var (
	tsl  = []string{ScopeTraces, ScopeSpans, ScopeLogs}
	tslr = []string{ScopeTraces, ScopeSpans, ScopeLogs, ScopeRules}
	ts   = []string{ScopeTraces, ScopeSpans}
	sl   = []string{ScopeSpans, ScopeLogs}
	slr  = []string{ScopeSpans, ScopeLogs, ScopeRules}
	t    = []string{ScopeTraces}
	// The session and end user scopes.
	tslSU = []string{ScopeTraces, ScopeSpans, ScopeLogs, ScopeSessions, ScopeUsers}
	tsSU  = []string{ScopeTraces, ScopeSpans, ScopeSessions, ScopeUsers}
	ss    = []string{ScopeSessions}
	us    = []string{ScopeUsers}
	s     = []string{ScopeSpans}
	l     = []string{ScopeLogs}
)

// SpanKinds are the values of span.kind.
var SpanKinds = []string{"request", "routing", "provider_attempt", "cache", "guardrail", "tool", "judge", "helper", "app"}

// fields is the catalogue, in the order the console lists it.
var fields = []Field{
	{Name: "status", Type: FieldEnum, Values: []string{"ok", "error", "unset"}, Scopes: tsl, Facet: true, Help: "ok or error: a trace is an error when any of its spans is; a request when it failed or its answer was cut"},
	{Name: "origin", Type: FieldText, Scopes: tsl, Facet: true, Help: "How the traffic entered: app, evaluation, experiment, playground, helper, shadow, replay"},
	{Name: "model", Type: FieldText, Scopes: tslr, Facet: true, Help: "A model alias the trace used, or the model of the span or request"},
	{Name: "team", Type: FieldText, Scopes: tslSU, Facet: true, Help: "Team ID"},
	{Name: FieldOrganization, Type: FieldText, Scopes: tsl, Help: "Organization ID: the rows recorded in the organization; a row that records none counts for the organization its team is in now"},
	{Name: "fell_back", Type: FieldBool, Scopes: ts, Facet: true, Help: "A request moved to another target"},
	{Name: "cache", Type: FieldEnum, Values: []string{"hit", "none"}, Scopes: ts, Facet: true, Help: "hit when a cache answered"},
	{Name: "guardrail.flagged", Type: FieldBool, Scopes: ts, Facet: true, Help: "A guardrail flagged, masked or blocked"},
	{Name: "session", Type: FieldText, Scopes: append(append([]string{}, tslr...), ScopeSessions), Needs: "session", Help: "Session ID"},
	{Name: "end_user", Type: FieldText, Scopes: append(append([]string{}, tslr...), ScopeSessions, ScopeUsers), Needs: "end_user", Help: "End user"},
	{Name: "trace_id", Type: FieldText, Scopes: tsl, Help: "Trace ID"},
	{Name: "request_id", Type: FieldText, Scopes: tsl, Help: "Request ID (of a trace: its root request)"},
	{Name: "name", Type: FieldText, Scopes: ts, Help: "Root span name of a trace, or the span's name"},
	{Name: "duration", Type: FieldDuration, Scopes: append(append([]string{}, tsl...), ScopeSessions), Help: "Duration: 250ms, 2s, 1m; a bare number is milliseconds (of a session: its first trace's start to its last trace's end)"},
	{Name: "cost", Type: FieldMoney, Scopes: tsSU, Needs: "cost", Help: "Cost in US dollars"},
	{Name: "tokens.input", Type: FieldNumber, Scopes: tsl, Help: "Input tokens"},
	{Name: "tokens.output", Type: FieldNumber, Scopes: tsl, Help: "Output tokens"},
	{Name: "tokens.total", Type: FieldNumber, Scopes: tslSU, Help: "Input plus output tokens"},
	{Name: "shadow", Type: FieldBool, Scopes: tsl, Help: "Shadow traffic (origin shadow)"},
	{Name: "trace.spans", Type: FieldNumber, Scopes: t, Help: "Spans in the trace"},
	{Name: "trace.llm_calls", Type: FieldNumber, Scopes: t, Help: "Model calls in the trace"},
	{Name: "trace.tool_calls", Type: FieldNumber, Scopes: t, Help: "Tool calls in the trace"},
	{Name: "trace.errors", Type: FieldNumber, Scopes: t, Facet: true, Help: "Spans in error in the trace"},
	{Name: "trace.tokens", Type: FieldNumber, Scopes: t, Help: "Input plus output tokens of the whole trace"},
	// The figures of a session and of an end user.
	{Name: "session.traces", Type: FieldNumber, Scopes: ss, Help: "Traces in the session"},
	{Name: "session.requests", Type: FieldNumber, Scopes: ss, Help: "Requests in the session"},
	{Name: "user.traces", Type: FieldNumber, Scopes: us, Help: "Traces of the end user in the time range"},
	{Name: "user.sessions", Type: FieldNumber, Scopes: us, Help: "Sessions of the end user in the time range"},
	{Name: "user.requests", Type: FieldNumber, Scopes: us, Help: "Requests of the end user in the time range"},
	{Name: "user.errors", Type: FieldNumber, Scopes: us, Help: "Traces in error of the end user in the time range"},
	{Name: "agent", Type: FieldText, Scopes: []string{ScopeSpans, ScopeSessions}, Help: "The agent the client declared for the request (asserted), on request spans"},
	{Name: "span.kind", Type: FieldEnum, Values: SpanKinds, Scopes: s, Facet: true, Help: "Span kind"},
	{Name: "span.subkind", Type: FieldText, Scopes: s, Help: "Span sub-kind (a request's operation)"},
	{Name: "span.attempt", Type: FieldNumber, Scopes: s, Help: "Provider attempt number"},
	{Name: "span.final", Type: FieldBool, Scopes: s, Help: "The provider attempt that answered the request"},
	{Name: "span_id", Type: FieldText, Scopes: s, Help: "Span ID"},
	{Name: "provider", Type: FieldText, Scopes: sl, Facet: true, Help: "Provider"},
	{Name: "provider_model", Type: FieldText, Scopes: s, Help: "The provider's model name"},
	{Name: "requested_model", Type: FieldText, Scopes: sl, Help: "The model the client asked for, when the gateway served another"},
	{Name: "operation", Type: FieldText, Scopes: sl, Help: "Operation: chat, embeddings, responses, ..."},
	{Name: "route", Type: FieldText, Scopes: s, Help: "The API route of a request span"},
	{Name: "http_status", Type: FieldNumber, Scopes: sl, Help: "HTTP status"},
	{Name: "error_code", Type: FieldText, Scopes: sl, Help: "Error code"},
	{Name: "attempts", Type: FieldNumber, Scopes: sl, Help: "Provider sends the request made"},
	{Name: "timeout", Type: FieldText, Scopes: sl, Help: "The timeout that ended the request: first_byte, idle, max_duration, client_stall, request, attempt"},
	{Name: "service_tier", Type: FieldText, Scopes: sl, Help: "Service tier"},
	{Name: "key", Type: FieldText, Scopes: slr, Help: "Key ID"},
	{Name: "principal", Type: FieldText, Scopes: sl, Help: "Principal"},
	{Name: "owner", Type: FieldText, Scopes: l, Help: "Owner of the key: user:<id> or workload:<id>"},
	{Name: "customer.org", Type: FieldText, Scopes: s, Help: "Customer organization"},
	{Name: "customer.team", Type: FieldText, Scopes: s, Help: "Customer team"},
	{Name: "customer.member", Type: FieldText, Scopes: s, Needs: "end_user", Help: "Customer member"},
	{Name: "parent_session", Type: FieldText, Scopes: []string{ScopeSpans, ScopeSessions}, Needs: "session", Help: "The session an agent's sub-session was started from"},
	{Name: "canary.side", Type: FieldText, Scopes: s, Help: "The arm of a canary rollout the request was routed to: stable or canary (none without a rollout)"},
	{Name: "auto_route", Type: FieldText, Scopes: s, Help: "The auto-routing alias that chose the model"},
	{Name: "cache.kind", Type: FieldText, Scopes: s, Help: "The cache that answered: exact or semantic"},
	{Name: "guardrail.blocked", Type: FieldBool, Scopes: sl, Help: "A guardrail blocked the request"},
	{Name: "guardrail.outcome", Type: FieldTag, Scopes: s, Pattern: "guardrail.<id>.outcome", Help: "The outcome of one guardrail: passed, blocked, masked, would_block, would_mask"},
	{Name: "valuation", Type: FieldEnum, Values: []string{"known", "partial", "unknown", "none"}, Scopes: tsSU, Needs: "cost", Help: "Whether the cost is known"},
	// The prompt revision a request was built from, on the
	// request span and the request log row (prompt_tracking), or the
	// required system prompt the gateway applied.
	{Name: "prompt.id", Type: FieldText, Scopes: sl, Help: "The registry prompt the request was built from (rendered by the gateway, declared by the client, or the required system prompt)"},
	{Name: "prompt.revision", Type: FieldNumber, Scopes: sl, Help: "The revision of that prompt"},
	{Name: "prompt.source", Type: FieldEnum, Values: []string{"rendered", "system", "declared"}, Scopes: sl, Help: "How the gateway knows the prompt: rendered (a render token it signed), system (the required system prompt it applied) or declared (the client's headers, a claim)"},
	{Name: "prompt.label", Type: FieldText, Scopes: sl, Help: "The prompt label the render resolved (production, staging), when the prompt was rendered by label"},
	{Name: "capture", Type: FieldEnum, Values: []string{"none", "audit_only", "evaluation"}, Scopes: s, Help: "Whether the request's content was captured, and for what"},
	{Name: "ttfb", Type: FieldDuration, Scopes: sl, Help: "Time to the first byte of the answer"},
	{Name: "tokens.cached", Type: FieldNumber, Scopes: s, Help: "Input tokens read from the provider's prompt cache"},
	{Name: "tokens.reasoning", Type: FieldNumber, Scopes: s, Help: "Reasoning tokens"},
	{Name: "helper", Type: FieldText, Scopes: l, Help: "Helper sub-kind of a helper call"},
	{Name: "batch", Type: FieldText, Scopes: l, Help: "Batch ID"},
	{Name: "parent_request", Type: FieldText, Scopes: l, Help: "The request a helper or judge call was made for"},
	{Name: "tag", Type: FieldTag, Scopes: slr, Needs: "tags", Pattern: "tag.<name>", Help: "A request tag: tag.<name>:<value>"},
	// The tools a request offered and the tool calls its answer
	// made, counted on the request span (query_tool_fields), and the
	// review queues a trace is an item of (query_review_queue).
	{Name: "tools.available", Type: FieldNumber, Scopes: s, Help: "Tools the request offered the model, on request spans (tools.available>0 tools.called:0 is a request that offered tools and called none)"},
	{Name: "tools.called", Type: FieldNumber, Scopes: s, Help: "Tool calls the model's answer made, on request spans"},
	// An ingested application span's instrumentation issues and
	// the service that sent it.
	{Name: "issue", Type: FieldText, Scopes: s, Help: "An instrumentation issue of an ingested application span, by code: issue:missing_model, issue:invalid_tokens, issue:* for any"},
	{Name: "service", Type: FieldText, Scopes: s, Help: "The service.name of the application that sent an ingested span"},
	{Name: FieldReviewQueue, Type: FieldText, Scopes: tsl, Help: "A review queue the trace is an item of, by queue ID (as a trace, a span, a request or a session); review.queue:* is any queue you may read"},
}

// FieldReviewQueue is the field no engine reads itself: the gateway
// resolves it to the traces of the queue's items before a statement is
// written.
const FieldReviewQueue = "review.queue"

// FieldOrganization is resolved by the gateway too: the organization a
// row was recorded in, and for a row that records none the organization
// its team is in now, which only the gateway's database knows. It is the
// rule of the usage query's organization dimension.
const FieldOrganization = "organization"

// aliases are other names of a field: the span.* and trace.*
// spellings of fields that keep their short name here.
var aliases = map[string]string{"span.name": "name", "span.status": "status", "trace.cost": "cost", "trace.duration": "duration"}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// Fields lists the fields of a scope ("" for every field).
func Fields(scope string) []Field {
	out := []Field{}
	for _, f := range fields {
		if scope == "" || contains(f.Scopes, scope) {
			out = append(out, f)
		}
	}
	return out
}

// FieldOf finds a field of a scope by the name a query wrote. tag.<n> is
// the tag field with n as its key, guardrail.<id>.outcome the guardrail
// outcome with the guardrail's ID.
func FieldOf(scope, name string) (Field, string, bool) {
	key := ""
	if a, ok := aliases[name]; ok {
		name = a
	}
	switch {
	case strings.HasPrefix(name, "tag.") && len(name) > 4:
		name, key = "tag", name[4:]
	case strings.HasPrefix(name, "guardrail.") && strings.HasSuffix(name, ".outcome") && len(name) > len("guardrail..outcome"):
		name, key = "guardrail.outcome", name[len("guardrail."):len(name)-len(".outcome")]
	}
	for _, f := range fields {
		if f.Name == name && contains(f.Scopes, scope) {
			if (f.Type == FieldTag) != (key != "") {
				return Field{}, "", false
			}
			return f, key, true
		}
	}
	return Field{}, "", false
}

// FacetFields are the default facets of a scope, in display order.
func FacetFields(scope string) []string {
	out := []string{}
	for _, f := range Fields(scope) {
		if f.Facet {
			out = append(out, f.Name)
		}
	}
	return out
}

// Countable reports whether a field's values can be counted as a facet.
func Countable(f Field) bool {
	return f.Type == FieldText || f.Type == FieldEnum || f.Type == FieldBool
}
