package evals

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

func TestOriginRuns(t *testing.T) {
	for _, c := range []struct {
		runsOn, origin string
		want           bool
	}{{"live", "app", true}, {"live", "", true}, {"live", "experiment", false}, {"live", "playground", false}, {"live", "evaluation", false}, {"live", "replay", false}, {"live", "helper", false}, {"live", "shadow", false},
		{"experiments", "experiment", true}, {"experiments", "app", false}, {"both", "app", true}, {"both", "experiment", true}, {"both", "evaluation", false}, {"both", "playground", false}} {
		if got := originRuns(c.runsOn, c.origin); got != c.want {
			t.Errorf("originRuns(%q, %q) = %v", c.runsOn, c.origin, got)
		}
	}
}

func TestDiffLines(t *testing.T) {
	got := diffLines("a\nb\nc\n", "a\nx\nc\nd\n")
	want := []diffLine{{Op: "equal", Text: "a"}, {Op: "delete", Text: "b"}, {Op: "insert", Text: "x"}, {Op: "equal", Text: "c"}, {Op: "insert", Text: "d"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("diff = %v", got)
	}
	if same := diffLines("a\nb", "a\nb\n"); len(same) != 2 || same[0].Op != "equal" || same[1].Op != "equal" {
		t.Fatalf("equal texts differ: %v", same)
	}
}

func TestPathVariables(t *testing.T) {
	for expr, scopes := range map[string]string{
		"span.model": "span trace", "span.attributes.tool": "span trace", "span.tags.env": "span trace", "spans[*].name": "trace", "spans[kind:tool].attributes.tool": "trace", "spans[0].kind": "trace", "spans[-1].status": "trace",
		"trace.id": "span trace", "trace.spans": "span trace", "session.transcript": "session", "session.traces[*].input": "session", "session.traces[0].output": "session", "session.id": "session", "metadata.env": "span trace",
	} {
		for _, scope := range []string{"span", "trace", "session"} {
			err := validatePathVariable(scope, expr)
			if want := strings.Contains(" "+scopes+" ", " "+scope+" "); (err == nil) != want {
				t.Errorf("{{%s}} for a %s evaluator: %v, want allowed=%v", expr, scope, err, want)
			}
		}
	}
	for _, bad := range []string{"span.nope", "spans[x].name", "spans[*]", "trace.nope", "session.traces[*].secret", "metadata.", "span.attributes."} {
		if validatePathVariable("trace", bad) == nil && validatePathVariable("session", bad) == nil {
			t.Errorf("{{%s}} accepted", bad)
		}
	}
	if got := pathVariables("a {{ span.model }} b {{spans[kind:tool].attributes.tool}} {{input}} {{span.model}}"); fmt.Sprint(got) != "[span.model spans[kind:tool].attributes.tool]" {
		t.Fatalf("path variables: %v", got)
	}
	start := time.Unix(1700000000, 0)
	in, status := int64(12), 200
	target := &evaluationTarget{Scope: "trace", TraceID: "t1", SessionID: "s1", Spans: []store.SpanRow{
		{SpanID: "a", Kind: "request", Name: "POST /v1/chat/completions", Model: "chat", Status: "ok", StartedAt: start, DurationUS: 2_000_000, InputTokens: &in, HTTPStatus: &status, Tags: map[string]string{"env": "prod"}},
		{SpanID: "b", ParentSpanID: "a", Kind: "tool", Name: "search", Status: "error", StartedAt: start.Add(time.Second), DurationUS: 500_000, Attributes: json.RawMessage(`{"tool":"search","server":"docs"}`)},
		{SpanID: "c", ParentSpanID: "a", Kind: "tool", Name: "fetch", Status: "ok", StartedAt: start.Add(1500 * time.Millisecond), DurationUS: 100_000, Attributes: json.RawMessage(`{"tool":"fetch"}`)},
	}, Turns: []targetTurn{{RequestID: "r1", Input: json.RawMessage(`[{"role":"user","content":"hello"}]`), Output: "hi"}, {RequestID: "r2", Input: json.RawMessage(`[{"role":"user","content":"bye"}]`), Output: "goodbye"}}}
	target.Span = &target.Spans[0]
	for expr, want := range map[string]string{
		"span.model": "chat", "span.duration_ms": "2000", "span.input_tokens": "12", "span.http_status": "200", "span.tags.env": "prod", "metadata.env": "prod", "span.output_tokens": "",
		"spans[kind:tool].attributes.tool": `["search","fetch"]`, "spans[*].kind": `["request","tool","tool"]`, "spans[1].name": "search", "spans[-1].name": "fetch", "spans[9].name": "",
		"trace.id": "t1", "trace.spans": "3", "trace.errors": "1", "trace.duration_ms": "2000",
		"session.id": "s1", "session.turns": "2", "session.traces[*].input": `["hello","bye"]`, "session.traces[-1].output": "goodbye", "session.traces[0].request_id": "r1",
		"session.transcript": "User: hello\nAssistant: hi\n\nUser: bye\nAssistant: goodbye",
	} {
		if got := target.resolvePath(expr); got != want {
			t.Errorf("{{%s}} = %q, want %q", expr, got, want)
		}
	}
	values, long := target.resolvePaths("{{session.transcript}} {{trace.id}}", 20)
	if len(long) != 1 || long[0] != "session.transcript" || len(values["session.transcript"]) > 20 || values["trace.id"] != "t1" {
		t.Fatalf("a long variable: %v %v", values, long)
	}
	// A prompt with no target behind it is left as it is; with one, a
	// typed value replaces the resolved one.
	if got := strings.NewReplacer(judgeReplacements("{{span.model}} {{output}}", nil, judgeSources{Output: "o"})...).Replace("{{span.model}} {{output}}"); got != "{{span.model}} o" {
		t.Fatalf("no target: %q", got)
	}
	src := judgeSources{Output: "o", Paths: map[string]string{"span.model": "chat"}, Overrides: map[string]string{"span.model": "typed", "output": "typed answer"}}
	if got := strings.NewReplacer(judgeReplacements("{{ span.model }} {{output}}", nil, src)...).Replace("{{ span.model }} {{output}}"); got != "typed typed answer" {
		t.Fatalf("overrides: %q", got)
	}
}

// The matcher's span facts answer every field of the spans scope; a field
// added to the catalogue without a fact here would match nothing.
func TestSpanQueryFactsCoverTheSpansScope(t *testing.T) {
	attempt, status, tokens, cost := int16(1), 200, int64(5), "0.01"
	rows := []store.SpanRow{
		{TeamID: "t", TraceID: "tr", SpanID: "a", Kind: "request", Name: "POST /v1/chat/completions", Origin: "app", Status: "ok", Model: "chat", Provider: "p", ProviderModel: "pm", RequestID: "r", KeyID: "k", Principal: "pr", SessionID: "s", EndUser: "u", HTTPStatus: &status, InputTokens: &tokens, OutputTokens: &tokens, CacheReadTokens: &tokens, ReasoningTokens: &tokens, CostUSD: &cost, CostState: "known", ErrorCode: "e", CustomerOrg: "co", CustomerTeam: "ct", CustomerMember: "cm", Subkind: "chat", Tags: map[string]string{"env": "prod"}, DurationUS: 1000,
			Attributes: json.RawMessage(`{"fell_back":true,"agent":"a","requested_model":"rm","operation":"chat","route":"/v1/chat/completions","attempts":2,"timeout_kind":"idle","service_tier":"flex","parent_session_id":"ps","canary_side":"canary","auto_route":"auto","cache_kind":"exact","guardrail_blocked":"g1","prompt_id":"p1","prompt_revision":3,"prompt_source":"rendered","prompt_label":"production","capture_state":"evaluation","ttfb_ms":12,"tools_available":2,"tools_called":1}`)},
		{TeamID: "t", TraceID: "tr", SpanID: "b", ParentSpanID: "a", Kind: "provider_attempt", Attempt: &attempt, Origin: "app", Status: "ok", Attributes: json.RawMessage(`{"final":true}`)},
		{TeamID: "t", TraceID: "tr", SpanID: "c", ParentSpanID: "a", Kind: "cache", Origin: "app", Status: "ok", Attributes: json.RawMessage(`{"hit":true,"kind":"semantic"}`)},
		{TeamID: "t", TraceID: "tr2", SpanID: "e", Kind: "request", Origin: "shadow", Status: "ok"},
		{TeamID: "t", TraceID: "tr", SpanID: "d", ParentSpanID: "a", Kind: "guardrail", Origin: "app", Status: "ok", Attributes: json.RawMessage(`{"guardrail":"g1","outcome":"blocked"}`)},
		{TeamID: "t", TraceID: "tr", SpanID: "f", Kind: "app", Subkind: "llm", Origin: "app", Status: "ok", Attributes: json.RawMessage(`{"source":"otlp","service":"shop","issues":[{"code":"missing_model","effect":"x","fix":"y"}]}`)},
	}
	facts := newSpanQueryFacts(rows)
	for _, f := range querylang.Fields(querylang.ScopeSpans) {
		if f.Name == querylang.FieldReviewQueue {
			// Queue membership is resolved at query time; an evaluator's
			// filter refuses it (below).
			if _, err := parseEvaluatorFilter("span", "review.queue:q1"); err == nil {
				t.Error("an evaluator's filter took review.queue")
			}
			continue
		}
		if f.Name == querylang.FieldOrganization {
			// Resolved at query time too, and refused likewise.
			if _, err := parseEvaluatorFilter("span", "organization:org_a"); err == nil {
				t.Error("an evaluator's filter took organization")
			}
			continue
		}
		key := ""
		if f.Type == querylang.FieldTag {
			key = map[string]string{"tag": "env", "guardrail.outcome": "g1"}[f.Name]
		}
		answered := false
		for _, row := range facts {
			if v := row.Fact(f.Name, key); v != nil && v != "" && v != false {
				answered = true
			}
		}
		if !answered {
			t.Errorf("no span of the fixture answers the field %s", f.Name)
		}
	}
	match := func(q string, i int) bool {
		e, err := parseEvaluatorFilter("span", q)
		if err != nil {
			t.Fatal(q, err)
		}
		return querylang.Match(e, facts[i])
	}
	for q, want := range map[string]bool{
		"span.kind:request tag.env:prod": true, "span.kind:request tag.env:dev": false,
		"capture:evaluation model:chat*": true, "duration>=1ms fell_back:true -origin:playground": true, "span.kind:(tool OR request) cost<0.5": true, "http_status:500": false, "guardrail.g1.outcome:blocked": false,
	} {
		if got := match(q, 0); got != want {
			t.Errorf("%q on the request span = %v", q, got)
		}
	}
	if !match("span.final:true span.kind:provider_attempt", 1) || !match("guardrail.g1.outcome:blocked", 4) {
		t.Error("child spans do not match their own facts")
	}
	// A span is matched alone: its relatives may be stored in another
	// write, so a span evaluator's filter takes no child. or parent. term.
	for _, bad := range []string{"evaluation.helpful:*", `"free text"`, "nope:1", "span.kind:request child.span.kind:cache", "parent.span.kind:request"} {
		if _, err := parseEvaluatorFilter("span", bad); err == nil {
			t.Errorf("filter %q accepted", bad)
		}
	}
	// A trace or session evaluator's filter is a query of traces.
	if _, err := parseEvaluatorFilter("trace", "trace.errors>=1 tag.env:prod child.span.kind:tool"); err != nil {
		t.Fatal(err)
	}
}

// A definition of before evaluators that holds {{a.b}} as text stays
// valid: paths over the target are checked for a live definition alone.
func TestLegacyPromptWithDottedBracesStaysValid(t *testing.T) {
	c := &config.Config{Models: []config.Model{{ID: "judge", Capabilities: []string{"chat"}}}, Features: map[string]bool{}}
	legacy := store.EvalEvaluator{TeamID: "t", Name: "placeholders", JudgeModel: "judge", Prompt: "The answer must not contain placeholders such as {{session.user}} or {{span.nope}}: {{output}}", Output: json.RawMessage(`{"data_type":"boolean"}`)}
	if _, err := validateEvaluator(c, legacy); err != nil {
		t.Fatalf("a legacy definition is refused: %v", err)
	}
	s := zeroModule()
	if _, err := s.checkEvaluatorDefinition(c, &legacy); err == nil || !strings.Contains(err.Error(), "session") {
		t.Fatalf("the check accepts a path of another scope: %v", err)
	}
}

// A rule with more values than a query list usually takes still folds
// into a filter that matches the same requests; a value with a double
// quote cannot be written and is reported.
func TestFoldedRuleFilterMatchesTheRule(t *testing.T) {
	models := make([]string, 40)
	for i := range models {
		models[i] = fmt.Sprintf("model-%02d", i)
	}
	rule := store.EvalRule{Models: models, Filter: store.EvalRuleFilter{Keys: []string{"k1", "k 2"}, Tags: map[string]string{"env": "prod", "app": "*"}, SessionRequired: true}}
	filter, err := parseEvaluatorFilter("span", foldedRuleFilter(rule))
	if err != nil {
		t.Fatalf("%s: %v", foldedRuleFilter(rule), err)
	}
	span := func(model, key, session string, tags map[string]string) spanQueryFacts {
		return newSpanQueryFacts([]store.SpanRow{{Kind: "request", Model: model, KeyID: key, SessionID: session, Tags: tags}})[0]
	}
	for _, c := range []struct {
		model, key, session string
		tags                map[string]string
	}{{"model-39", "k 2", "s", map[string]string{"env": "prod", "app": "x"}}, {"model-00", "k1", "s", map[string]string{"env": "prod", "app": "y"}}, {"other", "k1", "s", map[string]string{"env": "prod", "app": "x"}},
		{"model-01", "k3", "s", map[string]string{"env": "prod", "app": "x"}}, {"model-01", "k1", "", map[string]string{"env": "prod", "app": "x"}}, {"model-01", "k1", "s", map[string]string{"env": "dev", "app": "x"}}, {"model-01", "k1", "s", map[string]string{"env": "prod"}}} {
		want := ruleMatches(rule, c.model, evaltypes.CaptureFacts{KeyID: c.key, Session: c.session, Tags: c.tags})
		if got := querylang.Match(filter, span(c.model, c.key, c.session, c.tags)); got != want {
			t.Errorf("%+v: the folded filter says %v, the rule %v", c, got, want)
		}
	}
	if !ruleHoldsQuote(store.EvalRule{Filter: store.EvalRuleFilter{EndUsers: []string{`a"b`}}}) || ruleHoldsQuote(rule) {
		t.Error("a quoted value is not detected")
	}
}

func TestRefusalReason(t *testing.T) {
	ctx := context.WithValue(context.Background(), quotaRefusesKey{}, true)
	budget := zeroModule().judgeBudgetRefusal(ctx, "judge model", 429, []byte(`{"error":{"code":"quota_exceeded"}}`))
	for err, want := range map[error]string{budget: "judge_budget_refused", judgeStatusError("judge model", 403, "insufficient_permissions"): "judge_refused", judgeStatusError("decision model", 400, "context_length_exceeded"): "judge_refused"} {
		if got := refusalReason(err); got != want {
			t.Errorf("%v -> %s", err, got)
		}
	}
	// A 429 that is not quota_exceeded, or one outside a customer or final
	// quota, is no budget refusal: it is retried.
	if zeroModule().judgeBudgetRefusal(ctx, "judge model", 429, []byte(`{"error":{"code":"rate_limit_exceeded"}}`)) != nil || zeroModule().judgeBudgetRefusal(context.Background(), "judge model", 429, []byte(`{"error":{"code":"quota_exceeded"}}`)) != nil {
		t.Error("a budget refusal from a rate limit")
	}
	// A reservation larger than a policy's whole limit (422
	// quota_request_exceeds_limit) never fits any window: the judge pauses as
	// budget-refused, with or without a customer or final quota.
	for _, c := range []context.Context{ctx, context.Background()} {
		if err := zeroModule().judgeBudgetRefusal(c, "judge model", 422, []byte(`{"error":{"code":"quota_request_exceeds_limit"}}`)); refusalReason(err) != "judge_budget_refused" {
			t.Errorf("422 quota_request_exceeds_limit -> %v", err)
		}
	}
	if zeroModule().judgeBudgetRefusal(ctx, "judge model", 422, []byte(`{"error":{"code":"invalid_request"}}`)) != nil {
		t.Error("a budget refusal from another 422")
	}
	// A plain error that reads "refused" is not a judge refusal.
	if refused, _ := judgeRefusal(fmt.Errorf("judge model refused: quota_exceeded")); refused {
		t.Error("a refusal read from text")
	}
}

// Only a judge answer that will not change by itself is a refusal (which
// pauses a live evaluator); 408 and 429 are retried within the run, and
// any other 4xx is an error the job retries with its own backoff.
func TestJudgeStatusClasses(t *testing.T) {
	for _, code := range []int{400, 401, 403, 404, 405, 413, 415, 422} {
		err := judgeStatusError("judge model", code, "x")
		if !judgeStatusPauses(code) || judgeStatusRetried(code) || !strings.Contains(err.Error(), "refused") {
			t.Fatalf("%d: %v", code, err)
		}
		if status, reason := judgeFailureReason(err); status != "skipped" || reason != "judge_refused" {
			t.Fatalf("%d: %s %s", code, status, reason)
		}
	}
	// The provider's own error code never changes the class: a 409 whose
	// code reads "refused" is retried, a 402 whose code reads "parse" is
	// judge_failed.
	for code, problem := range map[int]string{409: "request_refused", 402: "cannot_parse_billing"} {
		err := judgeStatusError("judge model", code, problem)
		if refused, _ := judgeRefusal(err); refused {
			t.Fatalf("%d %s paused", code, problem)
		}
		if status, reason := judgeFailureReason(err); status != "error" || reason != "judge_failed" {
			t.Fatalf("%d %s: %s %s", code, problem, status, reason)
		}
	}
	for _, code := range []int{402, 409, 410, 425, 451} {
		err := judgeStatusError("decision model", code, "x")
		if judgeStatusPauses(code) || judgeStatusRetried(code) || strings.Contains(err.Error(), "refused") {
			t.Fatalf("%d: %v", code, err)
		}
		if status, reason := judgeFailureReason(err); status != "error" || reason != "judge_failed" {
			t.Fatalf("%d: %s %s", code, status, reason)
		}
	}
	for _, code := range []int{408, 429, 500, 502, 503, 504, corekit.StatusClientClosedRequest} {
		if !judgeStatusRetried(code) || judgeStatusPauses(code) {
			t.Fatalf("%d is not retried", code)
		}
	}
}
