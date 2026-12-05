package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// The query language's conformance suite. One set of stored
// spans, the same on either span engine; every query is read through the
// explorer's API (parser, resolution, compiler, statement) and its rows are
// compared with the in-memory matcher of internal/querylang, the reference
// both engines must agree with. A query that the two engines answered
// differently would differ from the reference on at least one of them.

func TestQueryConformancePostgres(t *testing.T)           { runQueryConformance(t, false) }
func TestQueryConformancePostgresClickHouse(t *testing.T) { runQueryConformance(t, true) }

// conformanceSpan is a stored span with its attributes as the test wrote
// them.
type conformanceSpan struct {
	row   store.SpanRow
	attrs map[string]any
}

func attrString(m map[string]any, name string) string {
	s, _ := m[name].(string)
	return s
}

// attrNumber reads a numeric attribute: a string is not a number, as on
// the engines.
func attrNumber(m map[string]any, name string) any {
	switch v := m[name].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	}
	return nil
}

func number(p *int64) any {
	if p == nil {
		return nil
	}
	return float64(*p)
}

var flaggedOutcomes = map[string]bool{"blocked": true, "masked": true, "would_block": true, "would_mask": true}

// spanFacts is one span for the reference matcher, with the other spans a
// related term may reach.
type spanFacts struct {
	s   conformanceSpan
	all []conformanceSpan
}

func (f spanFacts) Fact(field, key string) any {
	r, a := f.s.row, f.s.attrs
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
		return r.Kind == "request" && a["fell_back"] == true
	case "cache":
		if r.Kind == "cache" && a["hit"] == true {
			return "hit"
		}
		return "none"
	case "guardrail.flagged":
		return r.Kind == "guardrail" && flaggedOutcomes[attrString(a, "outcome")]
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
		v, _ := strconv.ParseFloat(*r.CostUSD, 64)
		return v
	case "tokens.input":
		return number(r.InputTokens)
	case "tokens.output":
		return number(r.OutputTokens)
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
		return number(r.CacheReadTokens)
	case "tokens.reasoning":
		return number(r.ReasoningTokens)
	case "shadow":
		return r.Origin == "shadow"
	case "agent":
		return attrString(a, "agent")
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
		return attrString(a, "requested_model")
	case "operation":
		return attrString(a, "operation")
	case "route":
		return attrString(a, "route")
	case "http_status":
		if r.HTTPStatus == nil {
			return nil
		}
		return float64(*r.HTTPStatus)
	case "error_code":
		return r.ErrorCode
	case "attempts":
		return attrNumber(a, "attempts")
	case "timeout":
		return attrString(a, "timeout_kind")
	case "service_tier":
		return attrString(a, "service_tier")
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
		return attrString(a, "parent_session_id")
	case "canary.side":
		return attrString(a, "canary_side")
	case "auto_route":
		return attrString(a, "auto_route")
	case "cache.kind":
		if r.Kind == "cache" {
			if a["hit"] == true {
				return attrString(a, "kind")
			}
			return ""
		}
		return attrString(a, "cache_kind")
	case "guardrail.blocked":
		return r.Kind == "guardrail" && attrString(a, "outcome") == "blocked" || r.Kind == "request" && attrString(a, "guardrail_blocked") != ""
	case "guardrail.outcome":
		if r.Kind == "guardrail" && attrString(a, "guardrail") == key {
			return attrString(a, "outcome")
		}
		return ""
	case "valuation":
		return r.CostState
	case "prompt.id":
		return attrString(a, "prompt_id")
	case "prompt.revision":
		return attrNumber(a, "prompt_revision")
	case "capture":
		if s := attrString(a, "capture_state"); s != "" {
			return s
		}
		return "none"
	case "ttfb":
		if v, ok := attrNumber(a, "ttfb_ms").(float64); ok {
			return v * 1000
		}
		return nil
	case "tag":
		if v, ok := r.Tags[key]; ok {
			return v
		}
		return nil
	}
	panic("no reference for the span field " + field)
}

func (f spanFacts) Related(rel string, sub *querylang.Expr) bool {
	for _, o := range f.all {
		if o.row.TeamID != f.s.row.TeamID || o.row.TraceID != f.s.row.TraceID {
			continue
		}
		child := rel == querylang.RelChild && o.row.ParentSpanID == f.s.row.SpanID
		parent := rel == querylang.RelParent && f.s.row.ParentSpanID != "" && o.row.SpanID == f.s.row.ParentSpanID
		if (child || parent) && querylang.Match(sub, spanFacts{o, f.all}) {
			return true
		}
	}
	return false
}

// traceFacts is one team's view of a trace: what its summary holds.
type traceFacts struct {
	team, trace string
	spans       []conformanceSpan
	all         []conformanceSpan
}

func (f traceFacts) root() store.SpanRow {
	for _, s := range f.spans {
		if s.row.Kind == "request" && s.row.ParentSpanID == "" {
			return s.row
		}
	}
	// With no request of the gateway, an uploaded span without a parent is
	// the root; with neither, the summary names none.
	for _, s := range f.spans {
		if s.row.Kind == "app" && s.row.ParentSpanID == "" {
			return s.row
		}
	}
	return store.SpanRow{Origin: "app"}
}

func (f traceFacts) count(match func(conformanceSpan) bool) float64 {
	n := 0
	for _, s := range f.spans {
		if match(s) {
			n++
		}
	}
	return float64(n)
}

func (f traceFacts) Fact(field, _ string) any {
	errors := f.count(func(s conformanceSpan) bool { return s.row.Status == "error" })
	switch field {
	case "status":
		if errors > 0 {
			return "error"
		}
		return "ok"
	case "origin":
		return f.root().Origin
	case "model":
		seen, out := map[string]bool{}, []string{}
		for _, s := range f.spans {
			if m := s.row.Model; s.row.Kind == "request" && m != "" && !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
		return out
	case "team":
		return f.team
	case "fell_back":
		return f.count(func(s conformanceSpan) bool { return s.row.FellBack }) > 0
	case "cache":
		if f.count(func(s conformanceSpan) bool { return s.row.CacheHit }) > 0 {
			return "hit"
		}
		return "none"
	case "guardrail.flagged":
		return f.count(func(s conformanceSpan) bool { return s.row.GuardrailFlagged }) > 0
	case "session":
		return f.root().SessionID
	case "end_user":
		return f.root().EndUser
	case "trace_id":
		return f.trace
	case "request_id":
		return f.root().RequestID
	case "name":
		return f.root().Name
	case "shadow":
		return f.root().Origin == "shadow"
	case "valuation":
		// store.mergeCostState, over the trace's request spans.
		state := "none"
		for _, s := range f.spans {
			switch b := s.row.CostState; {
			case s.row.Kind != "request" || b == "" || b == "none":
			case state == "none":
				state = b
			case state == b && (b == "known" || b == "unknown"):
			default:
				state = "partial"
			}
		}
		return state
	case "tokens.total":
		// The summary adds the tokens of the trace's request spans.
		total, known := 0.0, false
		for _, s := range f.spans {
			if s.row.Kind != "request" {
				continue
			}
			for _, p := range []*int64{s.row.InputTokens, s.row.OutputTokens} {
				if p != nil {
					total, known = total+float64(*p), true
				}
			}
		}
		if !known {
			return nil
		}
		return total
	case "trace.spans":
		return float64(len(f.spans))
	case "trace.llm_calls":
		return f.count(func(s conformanceSpan) bool { return s.row.LLMCall })
	case "trace.tool_calls":
		return f.count(func(s conformanceSpan) bool { return s.row.Kind == "tool" })
	case "trace.errors":
		return errors
	}
	panic("no reference for the trace field " + field)
}

func (f traceFacts) Related(rel string, sub *querylang.Expr) bool {
	for _, s := range f.spans {
		if querylang.Match(sub, spanFacts{s, f.all}) {
			return true
		}
	}
	return false
}

func runQueryConformance(t *testing.T, analyticsStore bool) {
	l := newLadderLab(t, analyticsStore)
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{traceExplorerFlag, corekit.TraceQueryFlag, "usage_tags", "end_user_tracking", "usage_valuation"} {
			c.Features[f] = true
		}
	})
	base := time.Now().UTC().Add(-20 * time.Minute).Truncate(time.Millisecond)
	var spans []conformanceSpan
	next := 0
	i64 := func(v int64) *int64 { return &v }
	add := func(team, org, trace, parent, request, kind string, status string, attrs map[string]any, shape func(*store.SpanRow)) string {
		next++
		id := fmt.Sprintf("%016x", 0xc0de0000+next)
		raw, _ := json.Marshal(attrs)
		r := store.SpanRow{TeamID: team, OrganizationID: org, TraceID: trace, SpanID: id, ParentSpanID: parent, TraceSource: "gateway", RequestID: request, Kind: kind, Name: kind, Origin: "app",
			StartedAt: base.Add(time.Duration(next) * time.Second), DurationUS: int64(next) * 1000, Status: status, CostState: "none", Attributes: raw, CostResolved: true}
		if shape != nil {
			shape(&r)
		}
		spans = append(spans, conformanceSpan{row: r, attrs: attrs})
		return id
	}
	status := func(code int) func(*store.SpanRow) { return func(r *store.SpanRow) { r.HTTPStatus = &code } }
	a, g := l.acmeTeam, l.globTeam
	tr := func(n int) string { return fmt.Sprintf("%032x", 0x7a00+n) }
	cost := func(v string) *string { return &v }

	// 1: a request that fell back, with a canary routing step, two
	// attempts, a masking guardrail and a failed tool call.
	r1 := add(a, l.acme, tr(1), "", "c-1", "request", "ok", map[string]any{"route": "/v1/chat/completions", "operation": "chat", "attempts": 2, "fell_back": true, "requested_model": "chat-big", "ttfb_ms": 120, "service_tier": "default", "capture_state": "evaluation", "prompt_id": "sys", "prompt_revision": 3, "agent": "planner", "parent_session_id": "s0"}, func(r *store.SpanRow) {
		r.Name, r.Model, r.KeyID, r.Principal, r.SessionID, r.EndUser = "POST /v1/chat/completions", "chat", "k1", "p1", "s1", "bob"
		r.CustomerOrg, r.CustomerTeam, r.CustomerMember, r.Tags = "acme-corp", "t1", "m1", map[string]string{"env": "prod", "app": "support"}
		r.CostState, r.CostUSD, r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.ReasoningTokens = "known", cost("0.02"), i64(100), i64(50), i64(10), i64(5)
		r.FellBack, r.Subkind = true, "chat"
		status(200)(r)
	})
	add(a, l.acme, tr(1), r1, "c-1", "routing", "ok", map[string]any{"canary_side": "canary", "strategy": "weighted", "auto_route": "auto"}, nil)
	add(a, l.acme, tr(1), r1, "c-1", "provider_attempt", "error", map[string]any{"final": false, "attempt": 1, "outcome": "provider_error"}, func(r *store.SpanRow) {
		n := int16(1)
		r.Provider, r.ProviderModel, r.ErrorCode, r.Attempt, r.LLMCall, r.CostState = "openai", "gpt-x", "upstream_http_error", &n, true, "unknown"
		status(500)(r)
	})
	add(a, l.acme, tr(1), r1, "c-1", "provider_attempt", "ok", map[string]any{"final": true, "attempt": 2, "outcome": "answered", "ttfb_ms": 80}, func(r *store.SpanRow) {
		n := int16(2)
		r.Provider, r.ProviderModel, r.Attempt, r.LLMCall, r.CostState, r.CostUSD = "anthropic", "claude-x", &n, true, "known", cost("0.02")
		status(200)(r)
	})
	add(a, l.acme, tr(1), r1, "c-1", "guardrail", "ok", map[string]any{"guardrail": "pii", "stage": "input", "outcome": "masked"}, func(r *store.SpanRow) { r.GuardrailFlagged = true })
	add(a, l.acme, tr(1), r1, "c-1", "tool", "error", map[string]any{"tool": "search"}, func(r *store.SpanRow) { r.Name = "tool search" })
	// 2: an exact cache hit, with no session and no cost.
	r2 := add(a, l.acme, tr(2), "", "c-2", "request", "ok", map[string]any{"route": "/v1/chat/completions", "operation": "chat", "attempts": 1, "fell_back": false, "cache_kind": "exact"}, func(r *store.SpanRow) {
		r.Name, r.Model, r.KeyID, r.Principal, r.Tags = "POST /v1/chat/completions", "fast", "k2", "p1", map[string]string{"env": "dev"}
		status(200)(r)
	})
	add(a, l.acme, tr(2), r2, "c-2", "cache", "ok", map[string]any{"kind": "exact", "hit": true}, func(r *store.SpanRow) { r.CacheHit = true })
	// 3: a request a guardrail blocked.
	r3 := add(a, l.acme, tr(3), "", "c-3", "request", "error", map[string]any{"route": "/v1/chat/completions", "operation": "chat", "attempts": 0, "fell_back": false, "guardrail_blocked": "pii"}, func(r *store.SpanRow) {
		r.Name, r.Model, r.KeyID, r.Principal, r.ErrorCode, r.Tags, r.EndUser = "POST /v1/chat/completions", "chat", "k1", "p2", "guardrail_blocked", map[string]string{"env": "prod"}, "alice"
		status(400)(r)
	})
	add(a, l.acme, tr(3), r3, "c-3", "guardrail", "error", map[string]any{"guardrail": "pii", "stage": "input", "outcome": "blocked"}, func(r *store.SpanRow) { r.GuardrailFlagged = true })
	add(a, l.acme, tr(3), r3, "c-3", "guardrail", "ok", map[string]any{"guardrail": "toxicity", "stage": "input", "outcome": "passed"}, nil)
	// 4: shadow traffic on the stable arm that timed out.
	r4 := add(a, l.acme, tr(4), "", "c-4", "request", "ok", map[string]any{"route": "/v1/chat/completions", "operation": "chat", "attempts": 1, "fell_back": false, "timeout_kind": "idle", "cost_note": "x"}, func(r *store.SpanRow) {
		r.Name, r.Model, r.KeyID, r.Origin, r.CostState = "POST /v1/chat/completions", "chat", "k1", "shadow", "unknown"
		status(200)(r)
	})
	add(a, l.acme, tr(4), r4, "c-4", "routing", "ok", map[string]any{"canary_side": "stable", "strategy": "weighted"}, func(r *store.SpanRow) { r.Origin = "shadow" })
	// 5: an application span whose attributes are not the gateway's (a
	// number written as text reads as missing, never as an error).
	add(a, l.acme, tr(5), "", "", "app", "ok", map[string]any{"attempts": "three", "ttfb_ms": "fast", "prompt_revision": "v2", "final": "yes"}, func(r *store.SpanRow) { r.Name = "custom step" })
	// 6: the other organization: a tool span with a failing child.
	r6 := add(g, l.globex, tr(6), "", "g-6", "request", "ok", map[string]any{"route": "/v1/responses", "operation": "responses", "attempts": 1, "fell_back": false}, func(r *store.SpanRow) {
		r.Name, r.Model, r.KeyID, r.Principal, r.CustomerOrg, r.Tags, r.SessionID = "POST /v1/responses", "chat", "g1", "gp", "globex-cust", map[string]string{"env": "prod"}, "gs1"
		r.CostState, r.CostUSD, r.InputTokens, r.OutputTokens = "known", cost("0.5"), i64(2000), i64(900)
		status(200)(r)
	})
	add(g, l.globex, tr(6), r6, "g-6", "provider_attempt", "ok", map[string]any{"final": true, "attempt": 1}, func(r *store.SpanRow) {
		n := int16(1)
		r.Provider, r.ProviderModel, r.Attempt, r.LLMCall = "openai", "gpt-x", &n, true
		status(200)(r)
	})
	t6 := add(g, l.globex, tr(6), r6, "g-6", "tool", "ok", map[string]any{"tool": "lookup"}, func(r *store.SpanRow) { r.Name = "tool lookup" })
	add(g, l.globex, tr(6), t6, "g-6", "tool", "error", map[string]any{"tool": "fetch"}, func(r *store.SpanRow) { r.Name = "tool fetch" })
	// 7: the other organization: a failed request after three sends and a
	// semantic cache miss.
	r7 := add(g, l.globex, tr(7), "", "g-7", "request", "error", map[string]any{"route": "/v1/chat/completions", "operation": "chat", "attempts": 3, "fell_back": true}, func(r *store.SpanRow) {
		r.Name, r.Model, r.KeyID, r.Principal, r.ErrorCode, r.Tags, r.FellBack = "POST /v1/chat/completions", "fast", "g1", "gp", "upstream_http_error", map[string]string{"env": "dev"}, true
		status(502)(r)
	})
	add(g, l.globex, tr(7), r7, "g-7", "cache", "ok", map[string]any{"kind": "semantic", "hit": false}, nil)
	// The same trace ID in both organizations: one row per team.
	add(a, l.acme, tr(6), "", "c-6", "request", "ok", map[string]any{"route": "/v1/embeddings", "operation": "embeddings", "attempts": 1, "fell_back": false}, func(r *store.SpanRow) {
		r.Name, r.Model, r.KeyID = "POST /v1/embeddings", "embed", "k2"
		status(200)(r)
	})

	// 8: two requests in one trace, one priced and one not: a partial cost.
	add(a, l.acme, tr(8), "", "c-8a", "request", "ok", map[string]any{"operation": "chat", "attempts": 1, "fell_back": false}, func(r *store.SpanRow) {
		r.Name, r.Model, r.KeyID, r.CostState, r.CostUSD = "POST /v1/chat/completions", "chat", "k1", "known", cost("0.001")
		status(200)(r)
	})
	add(a, l.acme, tr(8), "", "c-8b", "request", "ok", map[string]any{"operation": "chat", "attempts": 1, "fell_back": false}, func(r *store.SpanRow) {
		r.Name, r.Model, r.KeyID, r.CostState = "POST /v1/chat/completions", "fast", "k1", "unknown"
		status(200)(r)
	})

	rows := make([]store.SpanRow, len(spans))
	for i, s := range spans {
		rows[i] = s.row
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sink := l.s.newSpanSink(l.db)
	if err := sink.EnsureSpanPartitions(ctx, []time.Time{base, base.Add(24 * time.Hour)}, 14); err != nil {
		t.Fatal(err)
	}
	if _, err := sink.WriteSpans(ctx, rows, 2000, 2); err != nil {
		t.Fatal(err)
	}
	window := "&from=" + url.QueryEscape(base.Add(-time.Minute).Format(time.RFC3339Nano)) + "&to=" + url.QueryEscape(base.Add(10*time.Minute).Format(time.RFC3339Nano)) + "&limit=200"

	// The reference: the rows of a scope the matcher keeps, for a reader of
	// every team ("") or of one.
	traces := map[[2]string]*traceFacts{}
	for _, s := range spans {
		key := [2]string{s.row.TeamID, s.row.TraceID}
		if traces[key] == nil {
			traces[key] = &traceFacts{team: s.row.TeamID, trace: s.row.TraceID, all: spans}
		}
		traces[key].spans = append(traces[key].spans, s)
	}
	reference := func(scope, query, team string) []string {
		t.Helper()
		e, err := querylang.Parse(query, querylang.Options{Scope: scope, Vis: querylang.Everything})
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		out := []string{}
		if scope == querylang.ScopeSpans {
			for _, s := range spans {
				if (team == "" || s.row.TeamID == team) && querylang.Match(e, spanFacts{s, spans}) {
					out = append(out, s.row.SpanID)
				}
			}
		} else {
			for key, f := range traces {
				if (team == "" || key[0] == team) && querylang.Match(e, *f) {
					out = append(out, key[0]+"|"+key[1])
				}
			}
		}
		sort.Strings(out)
		return out
	}
	read := func(cookie, scope, query string) []string {
		t.Helper()
		code, p, body := l.explore(cookie, q(scope, query)+window)
		if code != 200 {
			t.Fatalf("%s [%s]: %d %s", query, scope, code, body)
		}
		out := []string{}
		for _, row := range p.Data {
			if scope == querylang.ScopeSpans {
				out = append(out, row.SpanID)
			} else {
				out = append(out, row.TeamID+"|"+row.TraceID)
			}
		}
		sort.Strings(out)
		return out
	}
	// Wait for the writer's rows (the analytics store answers after its
	// insert settles).
	l.waitFor("the stored spans", func() bool { return len(read(l.admin, querylang.ScopeSpans, "")) == len(spans) })

	queries := map[string][]string{
		querylang.ScopeSpans: {
			"", "status:error", "-status:error", "status:(ok OR error)", "status:unset",
			// Precedence: AND binds tighter than OR, NOT to the next term.
			"status:error span.kind:tool OR span.kind:cache", "status:error (span.kind:tool OR span.kind:cache)", "NOT status:error span.kind:tool", "NOT (status:error span.kind:tool)",
			"span.kind:request OR span.kind:tool status:error", "-span.kind:request -span.kind:tool", "NOT (span.kind:request OR span.kind:tool OR span.kind:guardrail)",
			"(span.kind:request OR span.kind:routing) (origin:shadow OR key:k2)", "not not span.kind:cache",
			// Lists, ranges, prefixes, existence.
			"span.kind:(cache OR routing OR app)", "-span.kind:(cache OR routing OR app)", "model:(chat OR embed)", "model:c*", "name:tool*", `name:"tool search"`, `name:"tool s"*`, `-name:("tool s"* OR "POST /v1/r"*)`, "name:POST* -model:fast",
			"duration:[3ms TO 9ms]", "duration:[* TO 2ms]", "duration:[15ms TO *]", "duration>10ms", "duration<=1000us", "http_status:[500 TO 599]", "http_status>=400", "-http_status>=400", "http_status:*", "-http_status:*",
			"session:*", "-session:*", "end_user:*", "end_user:(bob OR alice)", "model:*", "-model:*",
			// The gateway's facts.
			"fell_back:true", "fell_back:false", "attempts>=2", "attempts:0", "attempts:*", "-attempts:*", "-attempts>=2", "requested_model:chat-big", "operation:(chat OR embeddings)", "route:/v1/responses",
			"canary.side:canary", "canary.side:stable", "-canary.side:canary", "canary.side:*", "auto_route:auto", "shadow:true", "shadow:false span.kind:routing",
			"cache:hit", "cache:none span.kind:cache", "cache.kind:exact", "cache.kind:semantic", "cache.kind:*", "guardrail.flagged:true", "guardrail.flagged:false span.kind:guardrail",
			"guardrail.blocked:true", "guardrail.blocked:false span.kind:request", "guardrail.pii.outcome:blocked", "guardrail.pii.outcome:(masked OR blocked)", "guardrail.toxicity.outcome:*", "-guardrail.pii.outcome:* span.kind:guardrail",
			"customer.org:acme-corp", "customer.org:(acme-corp OR globex-cust)", "customer.team:t1 customer.member:m1", "team:" + a + " span.kind:request", "-team:" + a,
			"prompt.id:sys", "prompt.revision:3", "prompt.revision>=2", "prompt.revision:*", "capture:evaluation", "capture:none span.kind:request", "timeout:idle", "timeout:*", "service_tier:default",
			"valuation:known", "valuation:(unknown OR known)", "-valuation:none", "cost>0.01", "cost:[0.01 TO 0.1]", "cost:*", "-cost:*", "tokens.input>=100", "tokens.input<100.5", "tokens.input>99.5", "http_status>3000000000", "span.attempt<1.5", "tokens.output<100", "tokens.cached:10", "tokens.reasoning:*", "tokens.total>=150", "tokens.total:[100 TO 200]", "tokens.total>2000", "ttfb<100ms", "ttfb:*",
			"span.final:true", "span.final:false span.kind:provider_attempt", "span.attempt:2", "span.attempt:*", "provider:(openai OR anthropic)", "provider:openai status:error", "provider_model:gpt*", "error_code:upstream_http_error", "error_code:*",
			"key:k1", "principal:p*", "agent:planner", "parent_session:s0", "span.subkind:chat", "tag.env:prod", "tag.env:(prod OR dev)", "-tag.env:prod", "tag.app:*", "-tag.app:* span.kind:request", "tag.env:prod OR tag.app:support",
			"span.name:tool* span.status:error", "request_id:c-1", "request_id:(c-1 OR g-6)", "trace_id:" + tr(6), "trace_id:" + tr(6) + " span.kind:request",
			// Related spans.
			"child.status:error", "child.span.kind:tool child.status:error", "child.span.kind:tool OR child.span.kind:cache", "-child.span.kind:tool span.kind:request", "child.canary.side:canary",
			"parent.span.kind:request", "parent.span.kind:tool", "parent.fell_back:true status:error", "-parent.span.kind:request", "parent.model:(fast OR embed)", "parent.span.kind:request child.status:error",
			"NOT (child.status:error OR parent.span.kind:request)",
		},
		querylang.ScopeTraces: {
			"", "status:error", "-status:error", "status:ok model:chat", "model:(fast OR embed)", "model:c*", "-model:chat", "model:*", "status:error OR model:fast", "status:error (fell_back:true OR cache:hit)", "NOT (status:error OR cache:hit)",
			"fell_back:true", "fell_back:false", "cache:hit", "cache:none", "guardrail.flagged:true", "-guardrail.flagged:true", "session:*", "-session:*", "end_user:(bob OR alice)", "origin:shadow", "shadow:true", "shadow:false",
			"valuation:known", "valuation:partial", "valuation:(none OR unknown)", "-valuation:none", "tokens.total>=150", "tokens.total>2000 OR cache:hit", "trace.spans>=4", "trace.spans:[2 TO 3]", "trace.spans:1", "trace.llm_calls:2", "trace.llm_calls>=1", "trace.tool_calls>=1", "trace.errors>=1", "trace.errors:0",
			"team:" + a, "-team:" + a + " status:error", "trace_id:" + tr(6), "request_id:c-1", `name:"POST /v1/responses"`, `name:"POST /v1/r"*`, `name:"POST /v1/r*"`, "name:POST*", "name:custom*",
			// A span field asks for a trace with such a span; each term on
			// its own, child. terms of one AND on one span.
			"canary.side:canary", "canary.side:stable", "-canary.side:canary", "canary.side:canary OR cache.kind:exact", "customer.org:acme-corp guardrail.flagged:true", "customer.org:globex-cust", "provider:openai", "provider:openai provider:anthropic",
			"provider:openai http_status:500", "child.provider:openai child.http_status:500", "child.provider:anthropic child.http_status:500", "prompt.revision:3", "prompt.id:*", "guardrail.pii.outcome:blocked", "guardrail.blocked:true",
			"child.span.kind:tool child.span.status:error", "child.span.kind:tool", "-child.span.kind:tool", "child.span.kind:tool OR child.span.kind:cache", "NOT (child.span.kind:tool OR child.span.kind:cache)",
			"tag.env:prod", "tag.env:prod status:error", "-tag.env:*", "key:k2", "key:(k2 OR g1) -status:error", "attempts>=2", "timeout:idle", "span.kind:app", "operation:embeddings", "error_code:guardrail_blocked",
			"fell_back:true -child.span.kind:tool", "(canary.side:canary OR customer.org:globex-cust) trace.errors>=1",
		},
	}
	readers := []struct{ name, cookie, team string }{{"administrator", l.admin, ""}, {"team administrator", l.acmeUser, a}, {"the other organization", l.globexUser, g}}
	total := 0
	for scope, list := range queries {
		for _, query := range list {
			for _, who := range readers {
				want, got := reference(scope, query, who.team), read(who.cookie, scope, query)
				if strings.Join(want, ",") != strings.Join(got, ",") {
					t.Errorf("%s, %s, %q:\n got  %v\n want %v", scope, who.name, query, got, want)
				}
				total++
			}
		}
	}
	if total < 600 {
		t.Fatal("the suite shrank:", total)
	}

	// Facets of any field count what the matcher counts.
	type facets struct {
		Total  int64                         `json:"total"`
		Facets map[string][]store.FacetCount `json:"facets"`
	}
	for scope, fields := range map[string][]string{
		querylang.ScopeSpans:  {"canary.side", "customer.org", "key", "tag.env", "guardrail.blocked", "cache.kind", "error_code", "shadow", "valuation", "operation", "span.final", "guardrail.pii.outcome", "name"},
		querylang.ScopeTraces: {"valuation", "shadow", "name", "request_id"},
	} {
		for _, field := range fields {
			for _, who := range readers[:2] {
				got := adminGet(l.s, "/api/v1/admin/traces/facets?scope="+scope+"&field="+url.QueryEscape(field)+"&q="+url.QueryEscape("-status:unset")+window, who.cookie)
				var v facets
				if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &v) != nil {
					t.Fatal(scope, field, got.Code, got.Body.String())
				}
				f, key, _ := querylang.FieldOf(scope, field)
				counts := map[string]int64{}
				n := int64(0)
				count := func(value any) {
					switch x := value.(type) {
					case string:
						if x != "" {
							counts[x]++
						}
					case bool:
						counts[strconv.FormatBool(x)]++
					}
				}
				if scope == querylang.ScopeSpans {
					for _, s := range spans {
						if who.team == "" || s.row.TeamID == who.team {
							n++
							count(spanFacts{s, spans}.Fact(f.Name, key))
						}
					}
				} else {
					for k, tf := range traces {
						if who.team == "" || k[0] == who.team {
							n++
							count(tf.Fact(f.Name, key))
						}
					}
				}
				if v.Total != n || len(v.Facets[field]) != len(counts) {
					t.Errorf("facet %s of %s, %s: total %d (want %d), %v, want %v", field, scope, who.name, v.Total, n, v.Facets[field], counts)
					continue
				}
				for _, c := range v.Facets[field] {
					if counts[c.Value] != c.Count {
						t.Errorf("facet %s of %s, %s: %s is %d, want %d", field, scope, who.name, c.Value, c.Count, counts[c.Value])
					}
				}
			}
		}
	}
	// The tag names in use are a facet too: what tag.<name> may be asked of.
	for _, who := range readers[:2] {
		got := adminGet(l.s, "/api/v1/admin/traces/facets?scope=spans&field=tag"+window, who.cookie)
		var v facets
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &v) != nil {
			t.Fatal("tag names", got.Code, got.Body.String())
		}
		names := map[string]int64{}
		for _, s := range spans {
			if who.team == "" || s.row.TeamID == who.team {
				for name := range s.row.Tags {
					names[name]++
				}
			}
		}
		if len(v.Facets["tag"]) != len(names) || len(names) != 2 {
			t.Fatal("tag names of", who.name, v.Facets["tag"], names)
		}
		for _, c := range v.Facets["tag"] {
			if names[c.Value] != c.Count {
				t.Fatal("tag name", c.Value, c.Count, names[c.Value])
			}
		}
	}
	if got := adminGet(l.s, "/api/v1/admin/traces/facets?scope=traces&field=tag"+window, l.admin); got.Code != 400 {
		t.Fatal("tag names in the traces scope", got.Code)
	}
	// A number has no facet, and neither has a field the reader may not
	// see or one of another scope.
	for _, bad := range []string{"duration", "nope", "trace.spans"} {
		if got := adminGet(l.s, "/api/v1/admin/traces/facets?scope=spans&field="+bad+window, l.admin); got.Code != 400 {
			t.Fatal("facet", bad, got.Code)
		}
	}

	// Injection: whatever a value holds, it is bound, and the answer is
	// what the matcher says (nothing, here) with the tables intact.
	for _, hostile := range []string{`name:"x' OR '1'='1"`, `name:"'; DROP TABLE gateway_spans; --"`, `tag.env:"prod' OR 1=1 --"`, `key:"k1\" OR \"\"=\""`, `model:"chat) OR (1=1"`, `guardrail.pii'--.outcome:blocked`, `name:"%"`, `name:"_"`, "request_id:(c-1 OR \"x') OR ('1'='1\")"} {
		code, p, body := l.explore(l.admin, q(querylang.ScopeSpans, hostile)+window)
		switch {
		case code == 400:
		case code != 200:
			t.Fatalf("%s: %d %s", hostile, code, body)
		case strings.HasPrefix(hostile, "request_id:("):
			if len(p.Data) != 6 {
				t.Fatalf("%s: %d rows", hostile, len(p.Data))
			}
		case len(p.Data) != 0:
			t.Fatalf("%s matched %d rows", hostile, len(p.Data))
		}
	}
	if got := read(l.admin, querylang.ScopeSpans, ""); len(got) != len(spans) {
		t.Fatal("the spans after the hostile queries:", len(got))
	}
	// Bounds are refused before any statement.
	for query, part := range map[string]string{
		strings.Repeat("status:ok ", 65):                              "more than 64 terms",
		strings.Repeat("(", 9) + "status:ok" + strings.Repeat(")", 9): "nests deeper",
		"model:(" + strings.Repeat("a OR ", 33) + "b)":                "at most 32 values",
		strings.Repeat("x", 4097):                                     "longer than 4096",
	} {
		if code, _, body := l.explore(l.admin, q(querylang.ScopeSpans, query)+window); code != 400 || !strings.Contains(body, part) {
			t.Fatalf("%q: %d %s", query[:20], code, body)
		}
	}
	// With the flag off the explorer keeps the first subset: the same
	// rows for a query of terms, a refusal that names the feature for the
	// rest, and no facet beyond the default ones.
	subset := read(l.admin, querylang.ScopeSpans, "status:error -span.kind:tool")
	editLiveConfig(l.s, func(c *config.Config) { c.Features[corekit.TraceQueryFlag] = false })
	if got := read(l.admin, querylang.ScopeSpans, "status:error -span.kind:tool"); strings.Join(got, ",") != strings.Join(subset, ",") {
		t.Fatal("the subset changed with the flag off", got, subset)
	}
	for _, query := range []string{"status:error OR status:ok", "NOT status:ok", "(status:ok)", "model:(a OR b)", "duration:[1 TO 2]", "child.status:error", "refund"} {
		if code, _, body := l.explore(l.admin, q(querylang.ScopeSpans, query)+window); code != 400 || !strings.Contains(body, "trace_query") {
			t.Fatalf("flag off, %q: %d %s", query, code, body)
		}
	}
	if code, _, _ := l.explore(l.admin, q(querylang.ScopeTraces, "canary.side:canary")+window); code != 400 {
		t.Fatal("flag off: a span field in the traces scope", code)
	}
	if got := adminGet(l.s, "/api/v1/admin/traces/facets?scope=spans&field=canary.side"+window, l.admin); got.Code != 400 {
		t.Fatal("flag off: a facet of any field", got.Code)
	}
	for _, path := range []string{"/api/v1/admin/query/fields", "/api/v1/admin/views", "/api/v1/admin/logs/facets?field=model"} {
		if got := adminGet(l.s, path, l.admin); got.Code != 404 || !strings.Contains(got.Body.String(), "feature_disabled") {
			t.Fatal("flag off", path, got.Code, got.Body.String())
		}
	}
}
