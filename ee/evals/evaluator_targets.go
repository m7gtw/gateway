package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// What an evaluator judges: a span, a trace or a session as
// plain data, the variables a judge prompt reads from it by path, and the
// span as the query language's in-memory matcher sees it.

// spanQueryFacts is one span for querylang.Match, with the other spans of
// its batch for child. and parent. terms. It answers every field of the
// spans scope as the SQL of both engines does; the conformance test of the
// query language holds the reference the two are checked against.
type spanQueryFacts struct {
	row   *store.SpanRow
	attrs map[string]any
	all   []spanQueryFacts
	// topics are the topics of the span's unit, by facet, once it was
	// assigned; nil when the span is matched as it is stored.
	topics map[string]querylang.UnitTopics
}

// TopicsOf implements querylang.TopicFacts.
func (f spanQueryFacts) TopicsOf(facet string) (names, ids []string, outlier, assigned bool) {
	return querylang.MapFacts{Topics: f.topics}.TopicsOf(facet)
}

func newSpanQueryFacts(rows []store.SpanRow) []spanQueryFacts {
	out := make([]spanQueryFacts, len(rows))
	for i := range rows {
		out[i].row = &rows[i]
		if len(rows[i].Attributes) > 0 {
			_ = json.Unmarshal(rows[i].Attributes, &out[i].attrs)
		}
	}
	for i := range out {
		out[i].all = out
	}
	return out
}

func factText(a map[string]any, k string) string {
	s, _ := a[k].(string)
	return s
}

func factNumber(a map[string]any, k string) any {
	if f, ok := a[k].(float64); ok {
		return f
	}
	return nil
}

func factInt(p *int64) any {
	if p == nil {
		return nil
	}
	return float64(*p)
}

// Fact implements querylang.Facts.
func (f spanQueryFacts) Fact(field, key string) any {
	r, a := f.row, f.attrs
	switch field {
	case "status":
		return r.Status
	case "origin":
		return r.Origin
	case "model":
		return r.Model
	case "team":
		return r.TeamID
	case "fell_back":
		return r.Kind == store.SpanKindRequest && a["fell_back"] == true
	case "cache":
		if r.Kind == "cache" && a["hit"] == true {
			return "hit"
		}
		return "none"
	case "guardrail.flagged":
		return r.Kind == "guardrail" && store.GuardrailFlagged(factText(a, "outcome"))
	case "session":
		return r.SessionID
	case "end_user":
		return r.EndUser
	case "trace_id":
		return r.TraceID
	case "request_id":
		return r.RequestID
	case "name":
		return r.Name
	case "duration":
		return float64(r.DurationUS)
	case "cost":
		if r.CostUSD == nil {
			return nil
		}
		v, err := strconv.ParseFloat(*r.CostUSD, 64)
		if err != nil {
			return nil
		}
		return v
	case "tokens.input":
		return factInt(r.InputTokens)
	case "tokens.output":
		return factInt(r.OutputTokens)
	case "tokens.total":
		if r.InputTokens == nil && r.OutputTokens == nil {
			return nil
		}
		total := 0.0
		for _, p := range []*int64{r.InputTokens, r.OutputTokens} {
			if p != nil {
				total += float64(*p)
			}
		}
		return total
	case "tokens.cached":
		return factInt(r.CacheReadTokens)
	case "tokens.reasoning":
		return factInt(r.ReasoningTokens)
	case "shadow":
		return r.Origin == "shadow"
	case "agent":
		return factText(a, "agent")
	case "span.kind":
		return r.Kind
	case "span.subkind":
		return r.Subkind
	case "span.attempt":
		if r.Attempt == nil {
			return nil
		}
		return float64(*r.Attempt)
	case "span.final":
		return r.Kind == "provider_attempt" && a["final"] == true
	case "span_id":
		return r.SpanID
	case "provider":
		return r.Provider
	case "provider_model":
		return r.ProviderModel
	case "requested_model":
		return factText(a, "requested_model")
	case "operation":
		return factText(a, "operation")
	case "route":
		return factText(a, "route")
	case "http_status":
		if r.HTTPStatus == nil {
			return nil
		}
		return float64(*r.HTTPStatus)
	case "error_code":
		return r.ErrorCode
	case "attempts":
		return factNumber(a, "attempts")
	case "timeout":
		return factText(a, "timeout_kind")
	case "service_tier":
		return factText(a, "service_tier")
	case "key":
		return r.KeyID
	case "principal":
		return r.Principal
	case "customer.org":
		return r.CustomerOrg
	case "customer.team":
		return r.CustomerTeam
	case "customer.member":
		return r.CustomerMember
	case "parent_session":
		return factText(a, "parent_session_id")
	case "canary.side":
		return factText(a, "canary_side")
	case "auto_route":
		return factText(a, "auto_route")
	case "cache.kind":
		if r.Kind == "cache" {
			if a["hit"] == true {
				return factText(a, "kind")
			}
			return ""
		}
		return factText(a, "cache_kind")
	case "guardrail.blocked":
		return r.Kind == "guardrail" && factText(a, "outcome") == "blocked" || r.Kind == store.SpanKindRequest && factText(a, "guardrail_blocked") != ""
	case "guardrail.outcome":
		if r.Kind == "guardrail" && factText(a, "guardrail") == key {
			return factText(a, "outcome")
		}
		return ""
	case "valuation":
		return r.CostState
	case "prompt.id":
		return factText(a, "prompt_id")
	case "prompt.revision":
		return factNumber(a, "prompt_revision")
	case "prompt.source":
		return factText(a, "prompt_source")
	case "prompt.label":
		return factText(a, "prompt_label")
	case "tools.available":
		return factNumber(a, "tools_available")
	case "tools.called":
		return factNumber(a, "tools_called")
	case "issue":
		// An ingested application span's issue codes.
		list, _ := a["issues"].([]any)
		var codes []string
		for _, x := range list {
			if m, ok := x.(map[string]any); ok {
				if c, ok := m["code"].(string); ok {
					codes = append(codes, c)
				}
			}
		}
		if len(codes) == 0 {
			return nil
		}
		return codes
	case "service":
		return factText(a, "service")
	case "capture":
		if s := factText(a, "capture_state"); s != "" {
			return s
		}
		return "none"
	case "ttfb":
		if v, ok := a["ttfb_ms"].(float64); ok {
			return v * 1000
		}
		return nil
	case "tag":
		if v, ok := r.Tags[key]; ok {
			return v
		}
		return nil
	}
	// A field this matcher does not know matches nothing: an evaluator
	// never judges more than its filter says.
	return nil
}

// Related implements querylang.Relations over the spans of the batch.
func (f spanQueryFacts) Related(rel string, sub *querylang.Expr) bool {
	for _, o := range f.all {
		if o.row.TeamID != f.row.TeamID || o.row.TraceID != f.row.TraceID {
			continue
		}
		child := rel == querylang.RelChild && o.row.ParentSpanID == f.row.SpanID
		parent := rel == querylang.RelParent && f.row.ParentSpanID != "" && o.row.SpanID == f.row.ParentSpanID
		if (child || parent) && querylang.Match(sub, o) {
			return true
		}
	}
	return false
}

// evaluatorFilterVisibility is what an evaluator's filter may read: every
// span and trace field. Evaluation and text terms are refused apart (an
// evaluator's filter is matched in memory and never reads content).
var evaluatorFilterVisibility = querylang.Visibility{Tags: true, Session: true, EndUser: true, Cost: true, Topics: true}

// evaluatorFilterScope is the query scope of an evaluator's filter: spans
// for a span evaluator, traces for a trace or session evaluator.
func evaluatorFilterScope(scope string) string {
	if scope == store.EvaluatorScopeSpan {
		return querylang.ScopeSpans
	}
	return querylang.ScopeTraces
}

// parseEvaluatorFilter reads an evaluator's filter for its scope.
func parseEvaluatorFilter(scope, filter string) (*querylang.Expr, error) {
	// A filter folded from a rule lists up to 50 models, keys and end
	// users: an evaluator's filter takes lists of 64 values and 256 terms.
	e, err := querylang.Parse(filter, querylang.Options{Scope: evaluatorFilterScope(scope), Vis: evaluatorFilterVisibility, MaxTerms: 256, MaxListValues: 64})
	if err != nil {
		return nil, err
	}
	if e != nil && (e.Has(querylang.KindEval) || e.Has(querylang.KindText)) {
		return nil, querylang.Errorf("an evaluator's filter reads span and trace fields; evaluation results and text search are not available in it")
	}
	if e != nil && slices.Contains(e.FieldsUsed(), querylang.FieldReviewQueue) {
		// Queue membership is the review queues' own, read at query
		// time; a live filter matches a span as it is stored.
		return nil, querylang.Errorf("an evaluator's filter reads span and trace fields; review.queue is not available in it")
	}
	if e != nil && slices.Contains(e.FieldsUsed(), querylang.FieldOrganization) {
		// The organization of a row that records none is its team's of
		// now, which only a read knows; an evaluator belongs to one team
		// in any case.
		return nil, querylang.Errorf("an evaluator's filter reads span and trace fields; organization is not available in it")
	}
	// A span is matched when it is stored, with the spans stored beside
	// it: its parent or its children may arrive in another write, so a
	// span evaluator's filter reads the span alone.
	if e != nil && scope == store.EvaluatorScopeSpan && e.Has(querylang.KindRelated) {
		return nil, querylang.Errorf("a span evaluator's filter reads the span itself; child. and parent. terms are available to trace and session evaluators")
	}
	return e, nil
}

// resolveEvaluatorTopics replaces the topic terms of an evaluator's
// expression by the units they name, in the topics the
// evaluator's team and its organization see, as a rule's term reads them;
// the expression is unchanged without one. Every read of the explorer
// for an evaluator (its scope check, the preview, the test pane's and the
// backfill's targets) goes through it.
func (s *module) resolveEvaluatorTopics(ctx context.Context, team string, e *querylang.Expr) (*querylang.Expr, error) {
	if e == nil || !e.Has(querylang.KindTopic) {
		return e, nil
	}
	organization, err := s.Store().TeamOrganization(ctx, team)
	if err != nil {
		return nil, err
	}
	v := store.TopicVisibility{Teams: []string{team}, Organization: organization}
	return e.Map(func(n *querylang.Expr) (*querylang.Expr, error) {
		if n.Kind != querylang.KindTopic {
			return n, nil
		}
		return s.ResolveTopicTermIn(ctx, n.Topic, v)
	})
}

// --- the target as data ---

// targetTurn is one captured request of a session, in order.
type targetTurn struct {
	RequestID string
	Input     json.RawMessage
	Output    string
}

// evaluationTarget is what one run judges.
type evaluationTarget struct {
	Scope                                 string
	TeamID                                string
	TraceID, SpanID, SessionID, RequestID string
	// Span is the judged span, or the root span of a judged trace.
	Span *store.SpanRow
	// Spans are a judged trace's spans, in the order they started.
	Spans []store.SpanRow
	// Turns are a judged session's captured requests, in order.
	Turns []targetTurn
	// Input, Output and Reasoning are the captured content the judge
	// reads: the request's own for a span; the first request's input and
	// the last one's answer for a trace or a session.
	Input     json.RawMessage
	Output    string
	Reasoning string
	// Tools are the judged request's tools field (a span; a trace's first
	// request), for {{tools}}.
	Tools json.RawMessage
	// Capture is the record Input came from (its attachments); Captures
	// are every record the target's content was read from, for the audit
	// of a person's read.
	Capture  *store.Capture
	Captures []store.Capture
	// ContentReason is empty when the content was read; otherwise why not
	// (content_not_captured, content_truncated, content_unreadable) with
	// ContentCause as its explanation.
	ContentReason, ContentCause string
	ContentExpires              *time.Time
	// Prompt is the judged request's prompt revision, read when the
	// evaluator's text names {{prompt.…}}.
	Prompt *targetPrompt
}

// pathVariable finds a variable written as a path over the target:
// {{span.model}}, {{spans[kind:tool].attributes.tool}},
// {{session.transcript}}, {{metadata.env}}.
var pathVariable = lazyregexp.New(`\{\{\s*((?:span|spans|trace|session|metadata|prompt)(?:\.|\[)[^{}\s]{1,200})\s*\}\}`)

var (
	pathSpanSelector = lazyregexp.New(`^spans\[(\*|-?[0-9]{1,4}|kind:[a-z_]{1,32})\]\.(.+)$`)
	pathTurnSelector = lazyregexp.New(`^session\.traces\[(\*|-?[0-9]{1,4})\]\.(input|output|request_id)$`)
	pathName         = lazyregexp.New(`^[A-Za-z_][A-Za-z0-9_.-]{0,127}$`)
)

// spanPathFields are the span fields a path reads; attributes.<name> and
// tags.<name> read the span's attributes and tags.
var spanPathFields = map[string]func(*store.SpanRow) any{
	"name":           func(r *store.SpanRow) any { return r.Name },
	"kind":           func(r *store.SpanRow) any { return r.Kind },
	"subkind":        func(r *store.SpanRow) any { return r.Subkind },
	"status":         func(r *store.SpanRow) any { return r.Status },
	"origin":         func(r *store.SpanRow) any { return r.Origin },
	"model":          func(r *store.SpanRow) any { return r.Model },
	"provider":       func(r *store.SpanRow) any { return r.Provider },
	"provider_model": func(r *store.SpanRow) any { return r.ProviderModel },
	"request_id":     func(r *store.SpanRow) any { return r.RequestID },
	"trace_id":       func(r *store.SpanRow) any { return r.TraceID },
	"span_id":        func(r *store.SpanRow) any { return r.SpanID },
	"parent_span_id": func(r *store.SpanRow) any { return r.ParentSpanID },
	"session_id":     func(r *store.SpanRow) any { return r.SessionID },
	"error_code":     func(r *store.SpanRow) any { return r.ErrorCode },
	"duration_ms":    func(r *store.SpanRow) any { return r.DurationUS / 1000 },
	"started_at":     func(r *store.SpanRow) any { return r.StartedAt.UTC().Format(time.RFC3339Nano) },
	"http_status": func(r *store.SpanRow) any {
		if r.HTTPStatus == nil {
			return nil
		}
		return *r.HTTPStatus
	},
	"input_tokens": func(r *store.SpanRow) any {
		if r.InputTokens == nil {
			return nil
		}
		return *r.InputTokens
	},
	"output_tokens": func(r *store.SpanRow) any {
		if r.OutputTokens == nil {
			return nil
		}
		return *r.OutputTokens
	},
	"cost_usd": func(r *store.SpanRow) any {
		if r.CostUSD == nil {
			return nil
		}
		return *r.CostUSD
	},
}

// SpanPathFieldNames lists the span fields of a path, sorted.
func spanPathFieldNames() []string {
	out := make([]string, 0, len(spanPathFields))
	for name := range spanPathFields {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func validSpanField(field string) bool {
	if spanPathFields[field] != nil {
		return true
	}
	for _, prefix := range []string{"attributes.", "tags."} {
		if rest, ok := strings.CutPrefix(field, prefix); ok {
			return pathName.MatchString(rest)
		}
	}
	return false
}

// validatePathVariable checks one path against the evaluator's scope.
func validatePathVariable(scope, expr string) error {
	notHere := func(what string) error {
		return fmt.Errorf("variable {{%s}}: %s is not available to a %s evaluator", expr, what, scope)
	}
	switch {
	case strings.HasPrefix(expr, "span."):
		if scope == store.EvaluatorScopeSession {
			return notHere("span")
		}
		if !validSpanField(expr[len("span."):]) {
			return fmt.Errorf("variable {{%s}}: span fields are %s, attributes.<name> and tags.<name>", expr, strings.Join(spanPathFieldNames(), ", "))
		}
	case strings.HasPrefix(expr, "spans["):
		if scope != store.EvaluatorScopeTrace {
			return notHere("spans[...]")
		}
		m := pathSpanSelector.FindStringSubmatch(expr)
		if m == nil || !validSpanField(m[2]) {
			return fmt.Errorf("variable {{%s}}: write spans[*].<field>, spans[kind:<kind>].<field> or spans[<index>].<field>", expr)
		}
	case strings.HasPrefix(expr, "trace."):
		if scope == store.EvaluatorScopeSession {
			return notHere("trace")
		}
		switch expr {
		case "trace.id", "trace.spans", "trace.errors", "trace.duration_ms":
		default:
			return fmt.Errorf("variable {{%s}}: trace fields are id, spans, errors and duration_ms", expr)
		}
	case strings.HasPrefix(expr, "session."):
		if scope != store.EvaluatorScopeSession {
			return notHere("session")
		}
		if expr != "session.id" && expr != "session.transcript" && expr != "session.turns" && !pathTurnSelector.MatchString(expr) {
			return fmt.Errorf("variable {{%s}}: session fields are id, turns, transcript and traces[*].input, traces[*].output, traces[*].request_id", expr)
		}
	case strings.HasPrefix(expr, "metadata."):
		if scope == store.EvaluatorScopeSession {
			return notHere("metadata")
		}
		if !pathName.MatchString(expr[len("metadata."):]) {
			return fmt.Errorf("variable {{%s}}: metadata.<name> reads one request tag", expr)
		}
	case promptPathVariable(expr):
		return validatePromptPath(scope, expr)
	default:
		return fmt.Errorf("variable {{%s}} is not a path over span, spans, trace, session, metadata or prompt", expr)
	}
	return nil
}

// pathVariables lists the distinct path variables of a text, sorted.
func pathVariables(text string) []string {
	seen := map[string]bool{}
	for _, m := range pathVariable.FindAllStringSubmatch(text, -1) {
		seen[m[1]] = true
	}
	out := make([]string, 0, len(seen))
	for expr := range seen {
		out = append(out, expr)
	}
	sort.Strings(out)
	return out
}

// pathReadsContent reports whether a path reads captured content.
func pathReadsContent(expr string) bool {
	return promptPathReadsContent(expr) || expr == "session.transcript" || strings.HasPrefix(expr, "session.traces[") && !strings.HasSuffix(expr, ".request_id")
}

func spanFieldValue(r *store.SpanRow, field string) any {
	if get := spanPathFields[field]; get != nil {
		return get(r)
	}
	if name, ok := strings.CutPrefix(field, "tags."); ok {
		if v, found := r.Tags[name]; found {
			return v
		}
		return nil
	}
	if name, ok := strings.CutPrefix(field, "attributes."); ok && len(r.Attributes) > 0 {
		var attrs map[string]any
		if json.Unmarshal(r.Attributes, &attrs) != nil {
			return nil
		}
		if v, found := attrs[name]; found {
			return v
		}
	}
	return nil
}

// valueText writes a path's value into a prompt: text as it is, the rest
// as JSON; nothing for a missing value.
func valueText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.RawMessage:
		return asText(x)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(raw)
}

// transcript writes a session's captured turns in order, as a reader
// would read them.
func (t *evaluationTarget) transcript() string {
	var b strings.Builder
	for i, turn := range t.Turns {
		if i > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("User: ")
		b.WriteString(turnUserText(turn.Input))
		b.WriteString("\nAssistant: ")
		b.WriteString(turn.Output)
	}
	return b.String()
}

// turnUserText is the newest user message of a captured input, as text;
// the whole input when it holds none.
func turnUserText(input json.RawMessage) string {
	if text := corekit.PreviewUserText(input); text != "" {
		return text
	}
	return asText(input)
}

// resolvePath reads one path over the target.
func (t *evaluationTarget) resolvePath(expr string) string {
	switch {
	case strings.HasPrefix(expr, "span."):
		if t.Span == nil {
			return ""
		}
		return valueText(spanFieldValue(t.Span, expr[len("span."):]))
	case strings.HasPrefix(expr, "spans["):
		m := pathSpanSelector.FindStringSubmatch(expr)
		if m == nil {
			return ""
		}
		sel, field := m[1], m[2]
		if i, err := strconv.Atoi(sel); err == nil {
			if i < 0 {
				i += len(t.Spans)
			}
			if i < 0 || i >= len(t.Spans) {
				return ""
			}
			return valueText(spanFieldValue(&t.Spans[i], field))
		}
		values := []any{}
		for i := range t.Spans {
			if kind, ok := strings.CutPrefix(sel, "kind:"); ok && t.Spans[i].Kind != kind {
				continue
			}
			if v := spanFieldValue(&t.Spans[i], field); v != nil && v != "" {
				values = append(values, v)
			}
		}
		return valueText(values)
	case expr == "trace.id":
		return t.TraceID
	case expr == "trace.spans":
		return strconv.Itoa(len(t.Spans))
	case expr == "trace.errors":
		n := 0
		for i := range t.Spans {
			if t.Spans[i].Status == "error" {
				n++
			}
		}
		return strconv.Itoa(n)
	case expr == "trace.duration_ms":
		var first, last time.Time
		for i := range t.Spans {
			s, e := t.Spans[i].StartedAt, t.Spans[i].StartedAt.Add(time.Duration(t.Spans[i].DurationUS)*time.Microsecond)
			if first.IsZero() || s.Before(first) {
				first = s
			}
			if e.After(last) {
				last = e
			}
		}
		return strconv.FormatInt(last.Sub(first).Milliseconds(), 10)
	case expr == "session.id":
		return t.SessionID
	case expr == "session.turns":
		return strconv.Itoa(len(t.Turns))
	case expr == "session.transcript":
		return t.transcript()
	case strings.HasPrefix(expr, "session.traces["):
		m := pathTurnSelector.FindStringSubmatch(expr)
		if m == nil {
			return ""
		}
		get := func(turn targetTurn) any {
			switch m[2] {
			case "input":
				return turnUserText(turn.Input)
			case "output":
				return turn.Output
			}
			return turn.RequestID
		}
		if i, err := strconv.Atoi(m[1]); err == nil {
			if i < 0 {
				i += len(t.Turns)
			}
			if i < 0 || i >= len(t.Turns) {
				return ""
			}
			return valueText(get(t.Turns[i]))
		}
		values := make([]any, 0, len(t.Turns))
		for _, turn := range t.Turns {
			values = append(values, get(turn))
		}
		return valueText(values)
	case strings.HasPrefix(expr, "metadata."):
		if t.Span != nil {
			return t.Span.Tags[expr[len("metadata."):]]
		}
	case promptPathVariable(expr):
		return t.resolvePromptPath(expr)
	}
	return ""
}

// resolvePaths reads every path variable of a text. A value longer than
// maxBytes is cut at maxBytes and its path listed in long: a live run
// then skips with content_truncated instead of judging a part.
func (t *evaluationTarget) resolvePaths(text string, maxBytes int) (values map[string]string, long []string) {
	values = map[string]string{}
	for _, expr := range pathVariables(text) {
		v := t.resolvePath(expr)
		if len(v) > maxBytes {
			v = strings.ToValidUTF8(v[:maxBytes], "")
			long = append(long, expr)
		}
		values[expr] = v
	}
	return values, long
}

// --- loading a target ---

// errTargetGone: the span, trace or session is no longer in the span
// store (retention), or was never kept (sampling).
var errTargetGone = errors.New("the target is not in the span store")

// targetTurnLimit bounds the captured turns of a session a judge reads.
const targetTurnLimit = 50

// readTargetContent opens the capture of one request of the team for a
// judge: the content, or the reason there is none.
func (s *module) readTargetContent(ctx context.Context, team, requestID string) (content evaltypes.CaptureContent, capture *store.Capture, reason, cause string, err error) {
	if requestID == "" {
		return content, nil, "content_not_captured", "the target names no request", nil
	}
	// Only the team's own capture: a request ID another team chose too
	// names that team's conversation.
	c, err := s.Store().GetCapture(ctx, team, requestID, false, []string{team})
	switch {
	case errors.Is(err, store.ErrIdentityNotFound):
		if kept, kerr := s.Store().ContentCaptureKept(ctx, team, requestID); kerr == nil && kept {
			return content, nil, "content_not_captured", "the team's content capture policy does not keep this request for evaluation (purposes lacks evaluation)", nil
		}
		return content, nil, "content_not_captured", "the request's content was not captured, or its capture expired", nil
	case err != nil:
		return content, nil, "", "", err
	}
	content, err = s.openCapture(c)
	switch {
	case errors.Is(err, evaltypes.ErrCaptureTruncated):
		return content, &c, "content_truncated", "the request or its answer is longer than the capture policy's max_bytes", nil
	case errors.Is(err, evaltypes.ErrCaptureNotForEvaluation):
		return content, &c, "content_not_captured", "the capture holds no sent view and text answer a judge can read", nil
	case err != nil:
		return content, &c, "content_unreadable", "the request's capture could not be decrypted", nil
	}
	return content, &c, "", "", nil
}

// contentRequestOf is the request ID a span's content is captured under:
// the gateway request's own, or, for an application span with a content
// record, the record's otlp.<trace>.<span>.
func contentRequestOf(sp *store.SpanRow) string {
	if appSpanCaptured(sp) {
		return "otlp." + sp.TraceID + "." + sp.SpanID
	}
	return sp.RequestID
}

// appSpanCaptured is an application span whose content was kept: it names
// its record, or, on the analytics store, which keeps no record column,
// says content captured.
func appSpanCaptured(sp *store.SpanRow) bool {
	if sp.Kind != store.SpanKindApp {
		return false
	}
	if sp.CaptureID != "" {
		return true
	}
	var attrs struct {
		Content string `json:"content"`
	}
	return json.Unmarshal(sp.Attributes, &attrs) == nil && attrs.Content == "captured"
}

// appSpanJudgeable is an application model span with captured content.
func appSpanJudgeable(sp *store.SpanRow) bool {
	return (sp.Subkind == corekit.AppSubkindLLM || sp.Subkind == corekit.AppSubkindAgent) && appSpanCaptured(sp)
}

// loadTarget reads what a run judges. withContent false skips the
// captured content (a preview of the span facts alone).
func (s *module) loadTarget(ctx context.Context, team, scope, traceID, spanID, sessionID string, withContent bool) (*evaluationTarget, error) {
	t := &evaluationTarget{Scope: scope, TeamID: team, TraceID: traceID, SpanID: spanID, SessionID: sessionID}
	teams := []string{team}
	switch scope {
	case store.EvaluatorScopeSpan:
		row, err := s.ReadStoredSpan(ctx, traceID, spanID, teams)
		if err != nil {
			if errors.Is(err, store.ErrIdentityNotFound) {
				return nil, errTargetGone
			}
			return nil, err
		}
		t.Span, t.RequestID, t.SessionID = &row, row.RequestID, row.SessionID
		if withContent {
			content, capture, reason, cause, err := s.readTargetContent(ctx, team, contentRequestOf(&row))
			if err != nil {
				return nil, err
			}
			t.setContent(content, capture, reason, cause)
		}
	case store.EvaluatorScopeTrace:
		read, _, err := s.ReadStoredTrace(ctx, traceID, teams)
		if err != nil {
			if errors.Is(err, store.ErrIdentityNotFound) {
				return nil, errTargetGone
			}
			return nil, err
		}
		if len(read.Spans) == 0 {
			return nil, errTargetGone
		}
		t.Spans = read.Spans
		sort.SliceStable(t.Spans, func(i, j int) bool { return t.Spans[i].StartedAt.Before(t.Spans[j].StartedAt) })
		var first, last *store.SpanRow
		for i := range t.Spans {
			sp := &t.Spans[i]
			if t.Span == nil && sp.ParentSpanID == "" {
				t.Span = sp
			}
			if sp.Kind == store.SpanKindRequest && sp.RequestID != "" {
				if first == nil {
					first = sp
				}
				last = sp
			}
		}
		if first == nil {
			// A trace the gateway served no request of is judged by its
			// application's captured model spans: the first one's
			// messages and the last one's answer.
			for i := range t.Spans {
				if sp := &t.Spans[i]; appSpanJudgeable(sp) {
					if first == nil {
						first = sp
					}
					last = sp
				}
			}
		}
		if t.Span == nil {
			t.Span = &t.Spans[0]
		}
		t.SpanID, t.SessionID = t.Span.SpanID, t.Span.SessionID
		if first != nil {
			t.RequestID = first.RequestID
		}
		if withContent {
			if first == nil {
				t.ContentReason, t.ContentCause = "content_not_captured", "the trace holds no request of the gateway"
				break
			}
			content, capture, reason, cause, err := s.readTargetContent(ctx, team, contentRequestOf(first))
			if err != nil {
				return nil, err
			}
			t.setContent(content, capture, reason, cause)
			if reason == "" && contentRequestOf(last) != contentRequestOf(first) {
				// The trace's answer is its last request's.
				end, endCapture, reason, cause, err := s.readTargetContent(ctx, team, contentRequestOf(last))
				if err != nil {
					return nil, err
				}
				if reason != "" {
					t.ContentReason, t.ContentCause = reason, cause
				} else {
					t.Output = end.Output
					if endCapture != nil {
						t.Captures = append(t.Captures, *endCapture)
						// The result's reasoning lives as long as the
						// content it came from: the earlier of the two.
						if t.ContentExpires == nil || endCapture.ExpiresAt.Before(*t.ContentExpires) {
							expires := endCapture.ExpiresAt
							t.ContentExpires = &expires
						}
					}
				}
			}
		}
	case store.EvaluatorScopeSession:
		if !withContent {
			break
		}
		captures, total, err := s.Store().SessionCaptures(ctx, team, sessionID, targetTurnLimit)
		if err != nil {
			return nil, err
		}
		if total > targetTurnLimit {
			// A judge never reads the start of a conversation as if it
			// were the whole of it.
			t.ContentReason, t.ContentCause = "content_truncated", "the session has more than "+strconv.Itoa(targetTurnLimit)+" requests"
			break
		}
		for i := range captures {
			content, err := s.openCapture(captures[i])
			if err != nil {
				// A turn that cannot be read is left out; a session with
				// none is not captured.
				continue
			}
			t.Turns = append(t.Turns, targetTurn{RequestID: captures[i].RequestID, Input: content.Input, Output: content.Output})
			t.Captures = append(t.Captures, captures[i])
			expires := captures[i].ExpiresAt
			if t.ContentExpires == nil || expires.Before(*t.ContentExpires) {
				t.ContentExpires = &expires
			}
		}
		if len(t.Turns) == 0 {
			t.ContentReason, t.ContentCause = "content_not_captured", "no request of the session was captured for evaluation"
			break
		}
		t.RequestID = t.Turns[0].RequestID
		t.Input, t.Output = t.Turns[0].Input, t.Turns[len(t.Turns)-1].Output
	default:
		return nil, fmt.Errorf("unknown scope %q", scope)
	}
	return t, nil
}

func (t *evaluationTarget) setContent(content evaltypes.CaptureContent, capture *store.Capture, reason, cause string) {
	t.ContentReason, t.ContentCause, t.Capture = reason, cause, capture
	if reason != "" {
		return
	}
	if capture != nil {
		t.Captures = append(t.Captures, *capture)
	}
	t.Input, t.Output, t.Reasoning, t.Tools = content.Input, content.Output, content.Reasoning, content.Tools
	if capture != nil {
		expires := capture.ExpiresAt
		t.ContentExpires = &expires
	}
}

// pathReadsTrace reports whether a path reads facts of the whole trace.
func pathReadsTrace(expr string) bool {
	return expr == "trace.spans" || expr == "trace.errors" || expr == "trace.duration_ms"
}

// loadTraceFacts reads the spans of a judged span's trace when the prompt
// reads the trace's facts ({{trace.spans}}, {{trace.errors}},
// {{trace.duration_ms}}): a span target holds its own span alone.
func (s *module) loadTraceFacts(ctx context.Context, t *evaluationTarget, text string) error {
	// The prompt revision and its variables are read here too:
	// every run and test reads the target's facts through this call.
	s.loadPromptFacts(ctx, t, text)
	if t.Scope != store.EvaluatorScopeSpan || len(t.Spans) > 0 {
		return nil
	}
	reads := false
	for _, expr := range pathVariables(text) {
		reads = reads || pathReadsTrace(expr)
	}
	if !reads {
		return nil
	}
	read, _, err := s.ReadStoredTrace(ctx, t.TraceID, []string{t.TeamID})
	if err != nil {
		if errors.Is(err, store.ErrIdentityNotFound) {
			return errTargetGone
		}
		return err
	}
	t.Spans = read.Spans
	return nil
}
