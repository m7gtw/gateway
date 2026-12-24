package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestDropJSONMembersKeepsOrderBytesAndDuplicates(t *testing.T) {
	steps := func(entry string) []config.DropParameterStep {
		parsed, ok := config.ParseDropParameter(entry)
		if !ok {
			t.Fatal(entry)
		}
		return parsed[1:]
	}
	for _, c := range []struct{ raw, path, want string }{
		{`[{"name":"t","input_examples":[{"a":1}],"z":1.50},{"name":"u"}]`, "tools[*].input_examples", `[{"name":"t","z":1.50},{"name":"u"}]`},
		{`{"user_id":"u","k":"<v>"}`, "metadata.user_id", `{"k":"<v>"}`},
		{`{"user_id":"u"}`, "metadata.user_id", `{}`},
		{`{"a":1,"user_id":1,"b":2,"user_id":2}`, "metadata.user_id", `{"a":1,"b":2}`},
		{`[[{"b":1,"c":2}],[{"b":3}]]`, "a[*][*].b", `[[{"c":2}],[{}]]`},
		{`{"json_schema":{"strict":true,"name":"n"},"type":"json_schema"}`, "response_format.json_schema.strict", `{"json_schema":{"name":"n"},"type":"json_schema"}`},
	} {
		got, changed := dropJSONMembers(json.RawMessage(c.raw), steps(c.path))
		if !changed || string(got) != c.want {
			t.Errorf("%s on %s = %s (changed %v), want %s", c.path, c.raw, got, changed, c.want)
		}
	}
	// A shape the path does not describe, or a member that is absent, leaves
	// the very same bytes.
	for _, c := range []struct{ raw, path string }{
		{`"text"`, "metadata.user_id"}, {`{"user_id":1}`, "tools[*].user_id"}, {`[{"a":1}]`, "tools.a"}, {`{ "k" : 1 }`, "metadata.user_id"}, {`[1,"x",null]`, "tools[*].a"}, {`{"a":`, "metadata.a"},
	} {
		if got, changed := dropJSONMembers(json.RawMessage(c.raw), steps(c.path)); changed || string(got) != c.raw {
			t.Errorf("%s on %s changed it to %s", c.path, c.raw, got)
		}
	}
}

func TestRequestPolicyDropsNestedPaths(t *testing.T) {
	up := &capturedUpstream{}
	s, logs := policyFixture(t, up.server(t, 200, chatAnswer).URL)
	c := s.config.Load()
	c.Models[0].Targets[0].DropParameters = []string{"tools[*].function.strict", "response_format.json_schema.strict", "metadata.absent", "seed"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got := chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}],"seed":3,"metadata":{"k":"v"},"tools":[{"type":"function","function":{"name":"f","strict":true,"parameters":{"type":"object","properties":{}}}}],"response_format":{"type":"json_schema","json_schema":{"name":"n","strict":true,"schema":{"type":"object"}}}}`)
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	body := up.last(t)
	expectField(t, body, "tools", `[{"type":"function","function":{"name":"f","parameters":{"type":"object","properties":{}}}}]`)
	expectField(t, body, "response_format", `{"type":"json_schema","json_schema":{"name":"n","schema":{"type":"object"}}}`)
	expectField(t, body, "metadata", `{"k":"v"}`)
	expectAbsent(t, body, "seed")
	// Only what was removed is reported, in the configured order.
	if h := got.Header().Get(droppedParametersHeader); h != "tools[*].function.strict,response_format.json_schema.strict,seed" {
		t.Errorf("dropped header = %q", h)
	}
	if !strings.Contains(logs.String(), `"parameters_dropped":"tools[*].function.strict,response_format.json_schema.strict,seed"`) {
		t.Error(logs.String())
	}
}

func TestRequestPolicyReasoningSummaryNativeMessagesAndResponses(t *testing.T) {
	msgs := &capturedUpstream{}
	s, logs := policyFixture(t, msgs.server(t, 200, anthropicAnswer).URL)
	c := s.config.Load()
	c.Features["anthropic_messages"] = true
	c.Providers[0].Protocol, c.Providers[0].BaseURL = "anthropic", c.Providers[0].BaseURL+"/v1"
	c.Models[0].Capabilities = []string{"messages"}
	c.Models[0].Targets = c.Models[0].Targets[:1]
	c.Models[0].Targets[0].RequestDefaults = map[string]any{"reasoning_summary": "auto"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	send := func(thinking string) map[string]json.RawMessage {
		t.Helper()
		body := `{"model":"public","max_tokens":3000,"messages":[{"role":"user","content":"hi"}]`
		if thinking != "" {
			body += `,"thinking":` + thinking
		}
		got := policyJSONCall(s, "/v1/messages", body+"}")
		if got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
		return msgs.last(t)
	}
	// A default fills display only when thinking is on and the client did
	// not choose; the client's members keep their order.
	expectField(t, send(`{"type":"enabled","budget_tokens":1024}`), "thinking", `{"type":"enabled","budget_tokens":1024,"display":"summarized"}`)
	expectField(t, send(`{"type":"adaptive"}`), "thinking", `{"type":"adaptive","display":"summarized"}`)
	expectField(t, send(`{"type":"enabled","budget_tokens":1024,"display":"omitted"}`), "thinking", `{"type":"enabled","budget_tokens":1024,"display":"omitted"}`)
	expectField(t, send(`{"type":"disabled"}`), "thinking", `{"type":"disabled"}`)
	expectAbsent(t, send(""), "thinking")
	if !strings.Contains(logs.String(), `"parameters_defaulted":"reasoning_summary"`) || strings.Contains(logs.String(), "parameters_not_applicable") {
		t.Error(logs.String())
	}
	// An override is the operator's decision over the client's.
	c.Models[0].Targets[0].RequestDefaults, c.Models[0].Targets[0].RequestOverrides = nil, map[string]any{"reasoning_summary": "detailed"}
	expectField(t, send(`{"display":"omitted","type":"adaptive"}`), "thinking", `{"type":"adaptive","display":"summarized"}`)
	expectAbsent(t, send(""), "thinking")

	// Native Responses: the summary is a member of reasoning.
	resp := &capturedUpstream{}
	answer := `{"id":"resp_1","object":"response","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
	s, _ = policyFixture(t, resp.server(t, 200, answer).URL)
	c = s.config.Load()
	c.Features["openai_responses"] = true
	c.Models[0].Capabilities = []string{"responses"}
	c.Models[0].Targets[0].RequestDefaults = map[string]any{"reasoning_summary": "concise"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for sent, want := range map[string]string{
		`{"effort":"high"}`:                  `{"effort":"high","summary":"concise"}`,
		`{"effort":"high","summary":"auto"}`: `{"effort":"high","summary":"auto"}`,
	} {
		if got := policyJSONCall(s, "/v1/responses", `{"model":"public","input":"hi","reasoning":`+sent+`}`); got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
		expectField(t, resp.last(t), "reasoning", want)
	}
}

func TestRequestPolicyReasoningSummaryOnChatCompletions(t *testing.T) {
	// Chat Completions to an OpenAI target has no field for a summary.
	plain := &capturedUpstream{}
	s, logs := policyFixture(t, plain.server(t, 200, chatAnswer).URL)
	c := s.config.Load()
	c.Models[0].Targets = c.Models[0].Targets[:1]
	c.Models[0].Targets[0].RequestDefaults = map[string]any{"reasoning_summary": "auto"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high"}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	expectField(t, plain.last(t), "reasoning_effort", `"high"`)
	expectAbsent(t, plain.last(t), "reasoning_summary", "reasoning")
	if !strings.Contains(logs.String(), `"parameters_not_applicable":"reasoning_summary"`) {
		t.Error(logs.String())
	}

	// Translated to Anthropic Messages: thinking.display, only with thinking.
	msgs := &capturedUpstream{}
	srv := msgs.server(t, 200, anthropicAnswer)
	s, _ = policyFixture(t)
	c = s.config.Load()
	c.Providers = append(c.Providers, config.Provider{ID: "claude", Protocol: "anthropic", BaseURL: srv.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"})
	c.Models[0].Capabilities = []string{"chat"}
	c.Models[0].Targets = []config.Target{{Provider: "claude", Model: "claude-test", RequestDefaults: map[string]any{"reasoning_summary": "auto"}}}
	addTestTextPrices(c, "claude", "claude-test")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"low"}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	var thinking map[string]any
	if err := json.Unmarshal(msgs.last(t)["thinking"], &thinking); err != nil || thinking["type"] != "enabled" || thinking["display"] != "summarized" {
		t.Errorf("thinking = %s", msgs.last(t)["thinking"])
	}
	if got := chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	expectAbsent(t, msgs.last(t), "thinking", "reasoning_summary")
}

func TestAttemptTimeoutHandsOverToTheNextTarget(t *testing.T) {
	var slowCalls atomic.Int32
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slowCalls.Add(1)
		select {
		case <-time.After(700 * time.Millisecond):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(chatAnswer))
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(slow.Close)
	second := &capturedUpstream{}
	s, logs := policyFixture(t, slow.URL, second.server(t, 200, chatAnswer).URL)
	editLiveConfig(s, func(cfg *liveConfig) {
		cfg.Features["inference_retries"] = true
		cfg.Models[0].AttemptTimeout = "150ms"
		// A retry policy must not send a timed-out attempt to the same
		// target again: the provider may still be working on the first.
		cfg.Models[0].Retry = &config.RetryPolicy{MaxAttempts: 3, InitialBackoff: "10ms", MaxBackoff: "20ms"}
		if err := cfg.Validate(); err != nil {
			t.Fatal(err)
		}
	})
	const request = `{"model":"public","messages":[{"role":"user","content":"hi"}]}`

	// Flag off: the stored value is inactive and the slow target answers.
	got := chatRequest(s, request)
	if got.Code != 200 || got.Header().Get("X-Gateway-Provider") != "a" || second.count() != 0 {
		t.Fatal("flag off", got.Code, got.Header(), got.Body.String())
	}

	// Flag on: the slow target is left after its attempt timeout, once, and
	// the second answers well inside the total deadline.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["attempt_timeouts"] = true })
	slowCalls.Store(0)
	logs.Reset()
	started := time.Now()
	got = chatRequest(s, request)
	if got.Code != 200 || got.Header().Get("X-Gateway-Provider") != "b" {
		t.Fatal(got.Code, got.Header(), got.Body.String())
	}
	if took := time.Since(started); took < 150*time.Millisecond {
		t.Errorf("answered after %s, before the attempt timeout", took)
	}
	if strings.Contains(logs.String(), `"timeout_kind"`) {
		t.Error("a request a later target answered is not a timed-out request", logs.String())
	}
	if slowCalls.Load() != 1 || second.count() != 1 {
		t.Errorf("calls: slow %d (want 1, no retry on the same target), second %d", slowCalls.Load(), second.count())
	}
	if !strings.Contains(logs.String(), "gateway attempt timeout after 150ms") {
		t.Error("the failed attempt must name its clock", logs.String())
	}

	// A single target: the operation ends 504 and the request itself says
	// which clock ended it (migration 315 lets the usage row store it).
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].Targets = cfg.Models[0].Targets[:1] })
	logs.Reset()
	got = chatRequest(s, request)
	if got.Code != 504 {
		t.Fatal(got.Code, got.Body.String())
	}
	if !strings.Contains(logs.String(), `"timeout_kind":"attempt"`) {
		t.Error("the request must record the attempt timeout that ended it", logs.String())
	}
}

// An alias called inside another alias's request (a semantic fallback, a
// judge) must not inherit that alias's attempt timeout.
func TestAttemptTimeoutIsNotInheritedByAnotherAlias(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"attempt_timeouts": true}}
	outer := &config.Model{ID: "outer", AttemptTimeout: "5s", Targets: []config.Target{{Provider: "p1"}}}
	inner := &config.Model{ID: "inner", Targets: []config.Target{{Provider: "p1"}}}
	ctx := withAttemptTimeout(context.Background(), c, outer)
	if limit, _ := ctx.Value(attemptTimeoutKey{}).(attemptTimeout); limit.after != 5*time.Second || !limit.providers["p1"] {
		t.Fatalf("outer alias: %+v", limit)
	}
	ctx = withAttemptTimeout(ctx, c, inner)
	if limit, _ := ctx.Value(attemptTimeoutKey{}).(attemptTimeout); limit.after != 0 || limit.providers["p1"] {
		t.Fatalf("the inner alias inherited the outer one's bound: %+v", limit)
	}
	if fired := startAttemptClock(ctx, "p1", func(error) { t.Error("armed without a bound") })(); fired != nil {
		t.Fatal(fired)
	}
}

func TestRequestPolicyPathIsNotSatisfiedByADecoyField(t *testing.T) {
	body := map[string]json.RawMessage{"metadata": json.RawMessage(`{"user_id":"u1","k":1}`), "metadata.user_id": json.RawMessage(`1`)}
	b := newPolicyBody(body)
	var dropped []string
	b.drop([]string{"metadata.user_id"}, &dropped)
	if string(b.out["metadata"]) != `{"k":1}` || len(dropped) != 1 || dropped[0] != "metadata.user_id" {
		t.Errorf("metadata = %s, dropped %v", b.out["metadata"], dropped)
	}
	if _, kept := b.out["metadata.user_id"]; !kept {
		t.Error("a top-level field that only looks like the path is not what the entry names")
	}
	if string(body["metadata"]) != `{"user_id":"u1","k":1}` {
		t.Error("the client's body was modified")
	}
}

// Defaults run before overrides; a summary must survive an effort the
// overrides set afterwards, and reach thinking an override turns on.
func TestRequestPolicyReasoningSummarySurvivesAnEffortOverride(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"request_parameter_policy": true}}
	target := config.Target{RequestDefaults: map[string]any{"reasoning_summary": "auto"}, RequestOverrides: map[string]any{"reasoning_effort": "high"}}
	body := map[string]json.RawMessage{"model": json.RawMessage(`"m"`)}
	out, report := chatAttemptParameters(c, &config.Model{}, target, "openai", true, body)
	if string(out["reasoning_effort"]) != `{"effort":"high","summary":"auto"}` || !report.effortObject {
		t.Errorf("responses target: %s", out["reasoning_effort"])
	}
	if strings.Join(report.defaulted, ",") != "reasoning_summary" || strings.Join(report.overridden, ",") != "reasoning_effort" {
		t.Errorf("report: %+v", report)
	}
	out, report = chatAttemptParameters(c, &config.Model{}, target, "anthropic", false, body)
	if string(out["reasoning_effort"]) != `"high"` || !report.thinkingSummary {
		t.Errorf("anthropic target: %s %+v", out["reasoning_effort"], report)
	}
	if _, leaked := out["reasoning_summary"]; leaked {
		t.Error("reasoning_summary is a policy name, never a body field")
	}
	// A client that set its own summary through the policy's object keeps
	// it under a default and loses it under an override.
	target = config.Target{RequestDefaults: map[string]any{"reasoning_effort": map[string]any{"effort": "low", "summary": "concise"}, "reasoning_summary": "auto"}}
	if out, _ = chatAttemptParameters(c, &config.Model{}, target, "openai", true, body); string(out["reasoning_effort"]) != `{"effort":"low","summary":"concise"}` {
		t.Errorf("default over an existing summary: %s", out["reasoning_effort"])
	}
	target = config.Target{RequestDefaults: map[string]any{"reasoning_effort": map[string]any{"effort": "low", "summary": "concise"}}, RequestOverrides: map[string]any{"reasoning_summary": "detailed"}}
	if out, _ = chatAttemptParameters(c, &config.Model{}, target, "openai", true, body); string(out["reasoning_effort"]) != `{"effort":"low","summary":"detailed"}` {
		t.Errorf("override of an existing summary: %s", out["reasoning_effort"])
	}
}
