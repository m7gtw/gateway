package evals

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// codeTestConfig turns on code evaluators and everything they require.
func codeTestConfig() *config.Config {
	return &config.Config{
		Models: []config.Model{{ID: "judge", Capabilities: []string{"chat"}}, {ID: "decide", Capabilities: []string{"systemone"}}},
		Features: map[string]bool{"evals": true, "evaluation_results": true, "evaluation_tracing": true, "eval_capture": true, "trace_query": true, "span_store": true,
			"evaluators": true, "code_evaluators": true, "systemone_decisions": true},
	}
}

func codeTestServer(t *testing.T) *module {
	t.Helper()
	return moduleOn(t, codeTestConfig(), nil)
}

// Every template of the library is a valid evaluator of its kind and
// scope, and every fixture gives the documented result: code and rule
// templates are run, judge and decision templates have their prompt
// rendered with the fixture and their documented verdict mapped by the
// pass criteria.
func TestEvaluatorTemplateFixtures(t *testing.T) {
	s := codeTestServer(t)
	c := s.Running()
	categories := map[string]bool{}
	for _, cat := range templateCategories {
		categories[cat.ID] = true
	}
	used := map[string]bool{}
	seen := map[string]bool{}
	kinds := map[string]int{}
	recommended := 0
	for _, tpl := range allEvaluatorTemplates() {
		if seen[tpl.ID] || tpl.Description == "" || tpl.ExampleOutput == "" || !categories[tpl.Category] || len(tpl.Fixtures) == 0 {
			t.Fatalf("%s: id, description, example output, category or fixtures", tpl.ID)
		}
		seen[tpl.ID], used[tpl.Category] = true, true
		kinds[tpl.Kind]++
		if tpl.Recommended {
			recommended++
		}
		output, _ := json.Marshal(tpl.Output)
		ev := store.EvalEvaluator{Name: tpl.Name, Output: output, Multimodal: tpl.Multimodal, EvaluatorLive: store.EvaluatorLive{Scope: tpl.Scope}}
		switch tpl.Kind {
		case "llm_judge":
			ev.JudgeModel, ev.Prompt = "judge", tpl.Prompt
		case "decision":
			ev.JudgeModel, ev.Prompt = "decide", tpl.Prompt
		case "code":
			ev.Code = tpl.Code
		case "rule":
			ev.Rule = tpl.Rule
		default:
			t.Fatalf("%s: kind %q", tpl.ID, tpl.Kind)
		}
		out, err := validateEvaluator(c, ev)
		if err != nil {
			t.Fatalf("%s: %v", tpl.ID, err)
		}
		if tpl.Kind == "code" {
			if err := s.checkCodeSource(tpl.Code); err != nil {
				t.Fatalf("%s: %v", tpl.ID, err)
			}
		}
		// A placeholder is declared and blocks publishing; no other
		// template holds one.
		if field := placeholderField(ev, out); (field != "") != (len(tpl.Placeholders) > 0) {
			t.Fatalf("%s: placeholder %q, declared %v", tpl.ID, field, tpl.Placeholders)
		}
		if out.DataType == "numeric" && tpl.Kind == "llm_judge" && out.Pass != nil && out.Pass.Op != "gte" {
			t.Fatalf("%s: a judge's score is higher-is-better", tpl.ID)
		}
		for _, f := range tpl.Fixtures {
			name := tpl.ID + "/" + f.Name
			switch tpl.Kind {
			case "code":
				// The fixture's data is what a target of the scope gives.
				run := s.codeRuntime().engine.RunEvaluator(context.Background(), tpl.Code, f.Data)
				if run.Status != "ok" {
					t.Fatalf("%s: %s %s", name, run.Status, run.Error)
				}
				v, err := codeValue(run.Value, out)
				var co *codeOutcome
				if f.Status != "" {
					if !errors.As(err, &co) || codeOutcomeStatus(co) != f.Status {
						t.Fatalf("%s: want %s, got %v", name, f.Status, err)
					}
					continue
				}
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				checkFixture(t, name, out, v, f)
			case "rule":
				expected, _ := json.Marshal(f.Expected)
				if f.Expected == "" {
					expected = nil
				}
				v, err := codeVerdict(ev.Rule, out, judgeSources{Output: f.Output, Expected: expected})
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				checkFixture(t, name, out, v, f)
			default:
				input, _ := json.Marshal(f.Input)
				expected, _ := json.Marshal(f.Expected)
				src := judgeSources{Input: input, Output: f.Output, Expected: expected}
				vars, _ := decodeJudgeVariables(ev.Variables)
				rendered := strings.NewReplacer(judgeReplacements(tpl.Prompt, vars, src)...).Replace(tpl.Prompt)
				for _, v := range []string{"{{input}}", "{{output}}", "{{expected}}"} {
					if strings.Contains(rendered, v) {
						t.Fatalf("%s: %s left in the prompt", name, v)
					}
				}
				if f.Input != "" && !strings.Contains(rendered, f.Input) && tpl.Scope != "session" {
					t.Fatalf("%s: the fixture's input is not in the prompt", name)
				}
				v := judgeVerdict{Value: f.Value, StringValue: f.Label}
				if out.DataType == "categorical" && !corekit.ContainsString(out.Categories, f.Label) {
					t.Fatalf("%s: label %q", name, f.Label)
				}
				checkFixture(t, name, out, v, f)
			}
		}
	}
	for cat := range categories {
		if !used[cat] {
			t.Fatal("category without a template:", cat)
		}
	}
	// The library of built-in evaluators: judges, decision models, code
	// and rules.
	for _, id := range []string{"goal_completeness", "agent_task_completion", "tool_selection", "tool_argument_correctness", "sentiment", "toxicity", "failure_to_answer", "topic_relevancy",
		"prompt_injection", "hallucination", "language_match", "code_empty_tool_result", "code_user_input_contains", "code_repeated_tool_calls", "code_latency_budget", "code_session_turn_summary",
		"code_fell_back", "code_served_from_cache", "code_guardrail_flagged", "code_cost_over_budget", "code_attempt_count", "rule_regex", "rule_length_between"} {
		if !seen[id] {
			t.Fatal("missing template", id)
		}
	}
	if kinds["llm_judge"] < 30 || kinds["decision"] < 3 || kinds["code"] < 20 || kinds["rule"] < 7 || recommended != 3 {
		t.Fatalf("library %v, recommended %d", kinds, recommended)
	}
}

func checkFixture(t *testing.T, name string, out evaltypes.EvaluatorOutput, v judgeVerdict, f templateFixture) {
	t.Helper()
	if f.Value != nil && (v.Value == nil || math.Abs(*v.Value-*f.Value) > 1e-9) {
		t.Fatalf("%s: value %v, want %v", name, v.Value, *f.Value)
	}
	if f.Label != "" && v.StringValue != f.Label {
		t.Fatalf("%s: label %q, want %q", name, v.StringValue, f.Label)
	}
	got := out.Assess(v.Value, v.StringValue)
	if v.Assessment != "" {
		got = v.Assessment
	}
	if want := f.Assessment; want != "" && got != want {
		t.Fatalf("%s: assessment %s, want %s", name, got, want)
	}
}

// What evaluate(data) may return, and how each answer is read.
func TestCodeValueContract(t *testing.T) {
	boolean, numeric, categorical := boolOut(true), scoreOut(0, 10, "gte", 5), catOut([]string{"a", "b"}, "a")
	value := func(raw string, out evaltypes.EvaluatorOutput) (judgeVerdict, *codeOutcome) {
		v, err := codeValue(json.RawMessage(raw), out)
		var co *codeOutcome
		if err != nil && !errors.As(err, &co) {
			t.Fatal(err)
		}
		return v, co
	}
	ok := func(raw string, out evaltypes.EvaluatorOutput, want float64, label string) judgeVerdict {
		t.Helper()
		v, co := value(raw, out)
		if co != nil || label == "" && (v.Value == nil || *v.Value != want) || label != "" && v.StringValue != label {
			t.Fatalf("%s: %+v %+v", raw, v, co)
		}
		return v
	}
	ok(`true`, boolean, 1, "")
	ok(`false`, boolean, 0, "")
	ok(`1`, boolean, 1, "")
	ok(`true`, numeric, 10, "")
	ok(`false`, numeric, 0, "")
	ok(`7.5`, numeric, 7.5, "")
	ok(`"b"`, categorical, 0, "b")
	v := ok(`{"value": 3, "assessment": "pass", "reasoning": "three", "metadata": {"k": 1}}`, numeric, 3, "")
	if v.Assessment != "pass" || v.Explanation != "three" || string(v.Metadata) != `{"k":1}` {
		t.Fatalf("%+v", v)
	}
	if v := ok(`{"assessment": "fail"}`, boolean, 0, ""); v.Assessment != "fail" {
		t.Fatal(v.Assessment)
	}
	for raw, reason := range map[string]string{
		`null`: "code_no_result", `""`: "code_no_result", `[1,2]`: "code_invalid_result", `{"x": 1}`: "code_invalid_result", `{"value": 1, "assessment": "maybe"}`: "code_invalid_result",
		`{"value": 1, "reasoning": 5}`: "code_invalid_result", `{"value": 1, "metadata": [1]}`: "code_invalid_result", `{"value": {"a": 1}}`: "code_invalid_result",
	} {
		if _, co := value(raw, boolean); co == nil || codeOutcomeReason(co) != reason {
			t.Fatalf("%s: %+v", raw, co)
		}
	}
	for _, c := range []struct {
		raw string
		out evaltypes.EvaluatorOutput
	}{{`11`, numeric}, {`-1`, numeric}, {`2`, boolean}, {`"c"`, categorical}, {`true`, categorical}, {`3`, categorical}, {`"a"`, boolean}, {`{"assessment": "pass"}`, numeric}} {
		if _, co := value(c.raw, c.out); co == nil || codeOutcomeReason(co) != "code_invalid_result" || codeOutcomeStatus(co) != "error" {
			t.Fatalf("%s: %+v", c.raw, co)
		}
	}
	if _, co := value(`null`, boolean); codeOutcomeStatus(co) != "skipped" {
		t.Fatal(codeOutcomeStatus(co))
	}
}

// The sandbox's limits become typed error results, and the data a run
// reads has the documented shape for each scope.
func TestCodeEvaluatorRunsAndLimits(t *testing.T) {
	s := codeTestServer(t)
	out := boolOut(true)
	run := func(code string, src judgeSources) (judgeVerdict, error) {
		return s.codeVerdict(context.Background(), store.EvalEvaluator{TeamID: "t1", Code: code}, out, src)
	}
	reason := func(err error) string {
		var co *codeOutcome
		if !errors.As(err, &co) {
			return ""
		}
		return codeOutcomeReason(co)
	}
	for code, want := range map[string]string{
		`function evaluate() { while (true) {} }`:                                      "code_timeout",
		`function evaluate() { const a = []; while (true) a.push("x".repeat(65536)) }`: "code_memory_limit",
		`function evaluate() { return "y".repeat(20000) }`:                             "code_output_limit",
		`function evaluate() { throw new Error("boom") }`:                              "code_error",
		`function evaluate() { return [1] }`:                                           "code_invalid_result",
		`function evaluate() { return null }`:                                          "code_no_result",
	} {
		_, err := run(code, judgeSources{})
		if got := reason(err); got != want && !(want == "code_memory_limit" && got == "code_timeout") {
			t.Fatalf("%s: %s (%v)", code, got, err)
		}
	}
	// Text the program controls (what it throws, a key or a label it
	// returns) may be captured content: it is never part of the message a
	// result, a job or a span stores, only of the detail a content
	// reader's test pane shows.
	secret := judgeSources{Output: "the customer's card ends 4417"}
	cat := evaltypes.EvaluatorOutput{DataType: "categorical", Categories: []string{"a", "b"}}
	for _, c := range []struct {
		code string
		out  evaltypes.EvaluatorOutput
	}{
		{`function evaluate(d) { throw new Error(d.output) }`, out},
		{`function evaluate(d) { return {[d.output]: 1} }`, out},
		{`function evaluate(d) { return d.output }`, cat},
	} {
		_, err := s.codeVerdict(context.Background(), store.EvalEvaluator{TeamID: "t1", Code: c.code}, c.out, secret)
		var co *codeOutcome
		if !errors.As(err, &co) || strings.Contains(err.Error(), "4417") || !strings.Contains(codeOutcomeDetail(co), "4417") {
			t.Fatalf("%s: %v / %q", c.code, err, co)
		}
	}
	// A run's console output comes back with its verdict.
	v, err := run(`function evaluate(d) { console.log("seen", d.scope); return true }`, judgeSources{})
	if err != nil || len(v.Logs) != 1 || v.Logs[0] != "seen item" || v.Raw != "true" {
		t.Fatal(err, v.Logs, v.Raw)
	}
	// Data larger than evaluation.code.max_input_bytes skips the run.
	big := strings.Repeat("x", 300<<10)
	if _, err := run(`function evaluate() { return true }`, judgeSources{Output: big}); reason(err) != "content_truncated" {
		t.Fatal(err)
	}
	// The team's slots: a third concurrent run of one team waits for one to
	// free, and is refused as code_busy only when none frees in time.
	rt := s.codeRuntime()
	ctx := context.Background()
	r1, _ := rt.slot(ctx, "busy")
	r2, _ := rt.slot(ctx, "busy")
	if _, err := run(`function evaluate() { return true }`, judgeSources{}); reason(err) != "" {
		t.Fatal("another team was refused", err)
	}
	go func() { time.Sleep(100 * time.Millisecond); r1() }()
	if _, err := s.codeVerdict(ctx, store.EvalEvaluator{TeamID: "busy", Code: `function evaluate() { return true }`}, out, judgeSources{}); reason(err) != "" {
		t.Fatal("a run that waits for a freed slot", err)
	}
	r1, _ = rt.slot(ctx, "busy")
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := s.codeVerdict(short, store.EvalEvaluator{TeamID: "busy", Code: `function evaluate() { return true }`}, out, judgeSources{}); reason(err) != "code_busy" {
		t.Fatal(err)
	}
	r1()
	r2()
	if n := codeSlotsTaken(rt, "busy"); n != 0 {
		t.Fatal("slots still taken", n)
	}
	// The shapes.
	cost := "0.0021"
	span := store.SpanRow{TraceID: "t", SpanID: "s", Kind: "request", Name: "chat", Status: "ok", DurationUS: 1500000, CostUSD: &cost, Attributes: json.RawMessage(`{"fell_back":true,"attempts":2}`),
		Tags: map[string]string{"env": "prod"}, EndUser: "secret-user", StartedAt: time.Unix(0, 0)}
	input := json.RawMessage(`[{"role":"user","content":"hi there"}]`)
	data := codeData(judgeSources{Input: input, Output: "hello", Target: &evaluationTarget{Scope: "span", TraceID: "t", SpanID: "s", Span: &span, Input: input, Output: "hello"}})
	raw, _ := json.Marshal(data)
	for _, want := range []string{`"scope":"span"`, `"duration_ms":1500`, `"cost_usd":0.0021`, `"fell_back":true`, `"input_text":"hi there"`, `"output":"hello"`, `"metadata":{"env":"prod"}`} {
		if !strings.Contains(string(raw), want) {
			t.Fatal(want, string(raw))
		}
	}
	if strings.Contains(string(raw), "secret-user") {
		t.Fatal("the end user reached the data", string(raw))
	}
	// A target whose content was not read has none in its data.
	data = codeData(judgeSources{Target: &evaluationTarget{Scope: "trace", TraceID: "t", Span: &span, Spans: []store.SpanRow{span}, ContentReason: "content_not_captured"}})
	raw, _ = json.Marshal(data)
	if !strings.Contains(string(raw), `"input":null`) || !strings.Contains(string(raw), `"output":null`) || !strings.Contains(string(raw), `"spans":[{`) {
		t.Fatal(string(raw))
	}
	data = codeData(judgeSources{Target: &evaluationTarget{Scope: "session", SessionID: "s1", Turns: []targetTurn{{RequestID: "r1", Input: input, Output: "a"}, {RequestID: "r2", Input: input, Output: "b"}}}})
	raw, _ = json.Marshal(data)
	if !strings.Contains(string(raw), `"traces":[{"input":[{"role":"user"`) || !strings.Contains(string(raw), `"request_id":"r2"`) {
		t.Fatal(string(raw))
	}
	// Reading content is decided by the source.
	if needsContent(store.EvalEvaluator{Code: `function evaluate(d) { return d.span.duration_ms < 100 }`}) || !needsContent(store.EvalEvaluator{Code: `function evaluate(d) { return d.output.length > 0 }`}) {
		t.Fatal("content")
	}
}

// A code evaluator's definition: the flag, no judge fields, a source that
// compiles, a typed output.
func TestCodeEvaluatorDefinition(t *testing.T) {
	s := codeTestServer(t)
	c := s.Running()
	out, _ := json.Marshal(boolOut(true))
	good := store.EvalEvaluator{Name: "errs", TeamID: "t1", Code: `function evaluate(d) { return true }`, Output: out}
	def := good
	if _, err := s.checkEvaluatorDefinition(c, &def); err != nil || def.Type != store.EvaluatorTypeCode || def.Scope != "span" {
		t.Fatal(err, def.Type)
	}
	for name, mutate := range map[string]func(*store.EvalEvaluator){
		"judge model":   func(e *store.EvalEvaluator) { e.JudgeModel = "judge" },
		"prompt":        func(e *store.EvalEvaluator) { e.Prompt = "judge {{output}} well" },
		"rule":          func(e *store.EvalEvaluator) { e.Rule = json.RawMessage(`{"type":"json_valid"}`) },
		"temperature":   func(e *store.EvalEvaluator) { v := 0.5; e.Temperature = &v },
		"ceiling":       func(e *store.EvalEvaluator) { v := "1"; e.MaxDailyCostUSD = &v },
		"syntax":        func(e *store.EvalEvaluator) { e.Code = `function evaluate( {` },
		"no evaluate":   func(e *store.EvalEvaluator) { e.Code = `function judge(d) { return 1 }` },
		"too large":     func(e *store.EvalEvaluator) { e.Code = "function evaluate() {}" + strings.Repeat(" ", 17<<10) },
		"text output":   func(e *store.EvalEvaluator) { e.Output = json.RawMessage(`{"data_type":"text"}`) },
		"decision only": func(e *store.EvalEvaluator) { e.Output = json.RawMessage(`{"data_type":"boolean","question":"q?"}`) },
	} {
		bad := good
		mutate(&bad)
		if _, err := s.checkEvaluatorDefinition(c, &bad); err == nil {
			t.Fatal(name, "accepted")
		}
	}
	// With the flag off a code evaluator is refused.
	off := codeTestConfig()
	off.Features["code_evaluators"] = false
	if _, err := validateEvaluator(off, good); err == nil {
		t.Fatal("flag off accepted")
	}
	// The spec text carries the code.
	if text := s.evaluatorSpecText(c, def); !strings.Contains(text, "Type: code") || !strings.Contains(text, "## Code\nfunction evaluate(d)") || strings.Contains(text, "Judge route") {
		t.Fatal(text)
	}
}

// A decision model's question and the descriptions of its options travel
// in its request; the probabilities are kept with the result.
func TestDecisionQuestionBuilder(t *testing.T) {
	c := codeTestConfig()
	out := evaltypes.EvaluatorOutput{DataType: "categorical", Categories: []string{"billing", "other"}, Question: "Which topic?", Options: map[string]string{"billing": "payments and refunds"}}
	raw, _ := json.Marshal(out)
	if _, err := validateEvaluator(c, store.EvalEvaluator{Name: "topic", JudgeModel: "decide", Prompt: `{"input": {{input}}, "output": {{output}}}`, Output: raw}); err != nil {
		t.Fatal(err)
	}
	q := judgeDecisionQuestion(out)
	if q["instructions"] != "Which topic?" || q["criteria"].(map[string]string)["billing"] != "payments and refunds" || q["criteria"].(map[string]string)["other"] != "other" {
		t.Fatal(q)
	}
	for name, bad := range map[string]evaltypes.EvaluatorOutput{
		"unknown option": {DataType: "categorical", Categories: []string{"a"}, Options: map[string]string{"b": "x"}},
		"boolean option": {DataType: "boolean", Options: map[string]string{"a": "x"}},
		"long question":  {DataType: "boolean", Question: strings.Repeat("q", 1001)},
	} {
		raw, _ := json.Marshal(bad)
		if _, err := validateEvaluator(c, store.EvalEvaluator{Name: "x", JudgeModel: "decide", Prompt: "state {{output}} here", Output: raw}); err == nil {
			t.Fatal(name)
		}
	}
	// A judge model takes no question.
	raw, _ = json.Marshal(evaltypes.EvaluatorOutput{DataType: "boolean", Question: "q?"})
	if _, err := validateEvaluator(c, store.EvalEvaluator{Name: "x", JudgeModel: "judge", Prompt: "judge {{output}} here", Output: raw}); err == nil {
		t.Fatal("a chat judge took a question")
	}
	v, err := decisionScore([]byte(`{"answers":{"verdict":{"type":"choice","probabilities":{"billing":0.86,"other":0.14}}}}`), out, defaultDecisionYes)
	if err != nil || v.StringValue != "billing" || !strings.Contains(string(v.ValueJSON), `"confidence":0.86`) {
		t.Fatal(err, v)
	}
	v, err = decisionScore([]byte(`{"answers":{"verdict":{"type":"noul","noul":0.91}}}`), evaltypes.EvaluatorOutput{DataType: "boolean"}, defaultDecisionYes)
	if err != nil || *v.Value != 1 || string(v.ValueJSON) != `{"probability":0.91}` {
		t.Fatal(err, v)
	}
}

// codeSlotsTaken is how many of a team's code slots are taken.
func codeSlotsTaken(rt *codeRuntime, team string) int { return len(rt.slots[team]) }

// The facts of a code outcome.
func codeOutcomeStatus(c *codeOutcome) string { return c.status }
func codeOutcomeReason(c *codeOutcome) string { return c.reason }
func codeOutcomeDetail(c *codeOutcome) string { return c.detail }

// TestToolsVariable: {{tools}} in a judge's prompt reads the tools of the
// request, as the core hands them over with the sent view.
func TestToolsVariable(t *testing.T) {
	tools := json.RawMessage(`[{"type":"function","function":{"name":"lookup_order"}}]`)
	pairs := judgeReplacements("{{tools}}", nil, judgeSources{Tools: tools})
	if len(pairs) != 2 || !strings.Contains(pairs[1], "lookup_order") {
		t.Fatal(pairs)
	}
}
