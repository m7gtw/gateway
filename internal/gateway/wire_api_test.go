package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

const (
	wireTools          = `[{"type":"function","function":{"name":"get_time","parameters":{"type":"object","properties":{}}}}]`
	wireResponseAnswer = `{"id":"resp_1","object":"response","status":"completed","output":[{"type":"message","id":"m","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":4,"output_tokens":2,"total_tokens":6}}`
	wireResponseStream = "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_s\",\"object\":\"response\",\"status\":\"in_progress\"}}\n\n" +
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_s\",\"object\":\"response\",\"status\":\"completed\",\"usage\":{\"input_tokens\":4,\"output_tokens\":2,\"total_tokens\":6}}}\n\n"
)

// wireUpstream is an OpenAI fake with both APIs: it records the path and
// body of every call and answers each path in its own format, or with the
// status queued for the next calls.
type wireUpstream struct {
	mu     sync.Mutex
	paths  []string
	bodies []map[string]json.RawMessage
	fail   []int
}

func (u *wireUpstream) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		u.mu.Lock()
		u.paths = append(u.paths, r.URL.Path)
		u.bodies = append(u.bodies, body)
		status := 0
		if len(u.fail) > 0 {
			status, u.fail = u.fail[0], u.fail[1:]
		}
		u.mu.Unlock()
		if status != 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"message":"busy"}}`))
			return
		}
		stream := string(body["stream"]) == "true"
		switch {
		case strings.HasSuffix(r.URL.Path, "/responses") && stream:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(wireResponseStream))
		case strings.HasSuffix(r.URL.Path, "/responses"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(wireResponseAnswer))
		case stream:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(chatAnswer))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (u *wireUpstream) calls() ([]string, []map[string]json.RawMessage) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string{}, u.paths...), append([]map[string]json.RawMessage{}, u.bodies...)
}

// wireFixture is one alias whose targets are api: auto openai connections.
func wireFixture(t *testing.T, urls ...string) (*Server, *bytes.Buffer) {
	t.Helper()
	s := fixture(t, urls...)
	var logs bytes.Buffer
	s.log = slog.New(slog.NewJSONHandler(&logs, nil))
	c := s.config.Load()
	for i := range c.Models[0].Targets {
		c.Models[0].Targets[i].API = config.TargetAPIAuto
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return s, &logs
}

func wireChat(extra string) string {
	return `{"model":"public","messages":[{"role":"user","content":"hi"}]` + extra + `}`
}

// Every rule of the table, through the attempt plan.
func TestAutoWireAPIRules(t *testing.T) {
	c := &config.Config{Features: map[string]bool{}}
	m := &config.Model{ID: "m"}
	auto := config.Target{Provider: "p", Model: "gpt", API: config.TargetAPIAuto}
	for _, tc := range []struct {
		name, extra, reason string
		responses           bool
	}{
		{"plain chat", ``, wireReasonNoNeed, false},
		{"effort without tools", `,"reasoning_effort":"high"`, wireReasonNoNeed, false},
		{"xhigh without tools", `,"reasoning_effort":"xhigh"`, wireReasonNoNeed, false},
		{"effort max", `,"reasoning_effort":"max"`, wireReasonEffortMax, true},
		{"tools with effort", `,"reasoning_effort":"low","tools":` + wireTools, wireReasonToolsWithReasoning, true},
		{"tools with effort none", `,"reasoning_effort":"none","tools":` + wireTools, wireReasonNoNeed, false},
		{"tools without effort", `,"tools":` + wireTools, wireReasonNoNeed, false},
		{"tools with null effort", `,"reasoning_effort":null,"tools":` + wireTools, wireReasonNoNeed, false},
		{"empty tools with effort", `,"reasoning_effort":"low","tools":[]`, wireReasonNoNeed, false},
		{"client effort object", `,"reasoning_effort":{"effort":"high","summary":"auto"}`, wireReasonNoNeed, false},
		// The Responses encoder refuses these fields, so auto keeps Chat
		// Completions and its answer, never a lossy Responses call.
		{"max with n", `,"reasoning_effort":"max","n":2`, wireReasonNotTranslatable, false},
		{"tools with effort and logprobs", `,"reasoning_effort":"low","logprobs":true,"tools":` + wireTools, wireReasonNotTranslatable, false},
		{"max with a non-function tool", `,"reasoning_effort":"max","tools":[{"type":"custom","custom":{"name":"x"}}]`, wireReasonNotTranslatable, false},
		{"max with stop", `,"reasoning_effort":"max","stop":["x"]`, wireReasonNotTranslatable, false},
	} {
		var body map[string]json.RawMessage
		if err := json.Unmarshal([]byte(wireChat(tc.extra)), &body); err != nil {
			t.Fatal(tc.name, err)
		}
		before := string(wireJSON(t, body))
		_, _, plan := planChatAttempt(c, m, auto, "openai", "chat", body)
		if !plan.openai || !plan.auto || plan.responses != tc.responses || plan.reason != tc.reason {
			t.Errorf("%s: %+v, want responses=%v reason=%s", tc.name, plan, tc.responses, tc.reason)
		}
		if after := string(wireJSON(t, body)); after != before {
			t.Errorf("%s: the plan changed the client body", tc.name)
		}
		// A fixed API never depends on the body.
		for api, responses := range map[string]bool{"": false, config.TargetAPIChatCompletions: false, config.TargetAPIResponses: true} {
			fixed := auto
			fixed.API = api
			if _, _, plan := planChatAttempt(c, m, fixed, "openai", "chat", body); plan.responses != responses || plan.auto {
				t.Errorf("%s: api %q became %+v", tc.name, api, plan)
			}
		}
		if _, _, plan := planChatAttempt(c, m, auto, "anthropic", "chat", body); plan.openai || plan.api() != "" {
			t.Errorf("%s: another protocol got a wire API: %+v", tc.name, plan)
		}
	}
	// The default API of a translated Responses ingress is unchanged.
	if _, _, plan := planChatAttempt(c, m, config.Target{}, "openai", "responses", map[string]json.RawMessage{}); !plan.responses {
		t.Fatal("responses ingress default", plan)
	}
}

func wireJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The request parameter policy takes part: a policy effort object or
// a policy effort with the client's tools needs Responses; without the flag
// the policy is not applied, so neither is the rule.
func TestAutoWireAPIFollowsTheParameterPolicy(t *testing.T) {
	m := &config.Model{ID: "m"}
	object := config.Target{Provider: "p", Model: "gpt", API: config.TargetAPIAuto, RequestDefaults: map[string]any{"reasoning_effort": map[string]any{"effort": "high", "summary": "auto"}}}
	effort := config.Target{Provider: "p", Model: "gpt", API: config.TargetAPIAuto, RequestDefaults: map[string]any{"reasoning_effort": "medium", "seed": 7}}
	var plain, tools map[string]json.RawMessage
	_ = json.Unmarshal([]byte(wireChat(``)), &plain)
	_ = json.Unmarshal([]byte(wireChat(`,"tools":`+wireTools)), &tools)
	on := &config.Config{Features: map[string]bool{"request_parameter_policy": true}}
	out, report, plan := planChatAttempt(on, m, object, "openai", "chat", plain)
	if !plan.responses || plan.reason != wireReasonEffortObject || !report.effortObject || !strings.HasPrefix(string(out["reasoning_effort"]), "{") {
		t.Fatalf("policy object: %+v %+v %s", plan, report, out["reasoning_effort"])
	}
	out, report, plan = planChatAttempt(on, m, effort, "openai", "chat", tools)
	if !plan.responses || plan.reason != wireReasonToolsWithReasoning || string(out["reasoning_effort"]) != `"medium"` {
		t.Fatalf("policy effort with tools: %+v %s", plan, out)
	}
	// seed has no Responses field: it is reported as not applicable.
	if _, ok := out["seed"]; ok || strings.Join(report.skipped, ",") != "seed" {
		t.Fatalf("seed on the Responses attempt: %v %v", out, report.skipped)
	}
	// Without tools the same policy effort stays on Chat Completions, with
	// seed applied there.
	out, report, plan = planChatAttempt(on, m, effort, "openai", "chat", plain)
	if plan.responses || string(out["seed"]) != "7" || len(report.skipped) != 0 {
		t.Fatalf("policy effort without tools: %+v %v %v", plan, out, report.skipped)
	}
	off := &config.Config{Features: map[string]bool{}}
	if _, _, plan := planChatAttempt(off, m, object, "openai", "chat", plain); plan.responses {
		t.Fatal("a policy that is off chose Responses")
	}
	// Under unsupported_parameters: drop, a client field the Responses
	// encoder would drop keeps Chat Completions, so nothing is removed.
	drop := &config.Model{ID: "m", UnsupportedParameters: config.UnsupportedParametersDrop}
	var withLogprobs map[string]json.RawMessage
	_ = json.Unmarshal([]byte(wireChat(`,"reasoning_effort":"max","logprobs":true`)), &withLogprobs)
	out, report, plan = planChatAttempt(on, drop, config.Target{Provider: "p", Model: "gpt", API: config.TargetAPIAuto}, "openai", "chat", withLogprobs)
	if plan.responses || plan.reason != wireReasonNotTranslatable || len(report.unsupported) != 0 || string(out["logprobs"]) != "true" {
		t.Fatalf("drop mode: %+v %+v %v", plan, report, out)
	}
}

// End to end: the same auto target answers a plain request on Chat
// Completions and a Responses-only one on /responses, JSON and stream, and
// says so in upstream_attempt.
func TestAutoWireAPIPicksTheEndpointPerRequest(t *testing.T) {
	up := &wireUpstream{}
	s, logs := wireFixture(t, up.server(t).URL)
	if got := chatRequest(s, wireChat(``)); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := chatRequest(s, wireChat(`,"reasoning_effort":"max","max_completion_tokens":32`)); got.Code != 200 || !strings.Contains(got.Body.String(), `"object":"chat.completion"`) || !strings.Contains(got.Body.String(), `"content":"ok"`) {
		t.Fatal(got.Code, got.Body.String())
	}
	got := chatRequest(s, wireChat(`,"stream":true,"reasoning_effort":"low","tools":`+wireTools))
	if got.Code != 200 || !strings.Contains(got.Body.String(), "data: [DONE]") || !strings.Contains(got.Body.String(), `"content":"ok"`) {
		t.Fatal(got.Code, got.Body.String())
	}
	paths, bodies := up.calls()
	if len(bodies) != 3 || strings.Join(paths, " ") != "/chat/completions /responses /responses" {
		t.Fatal(paths, bodies)
	}
	expectField(t, bodies[1], "reasoning", `{"effort":"max"}`)
	expectField(t, bodies[1], "store", "false")
	expectField(t, bodies[1], "max_output_tokens", "32")
	expectAbsent(t, bodies[1], "reasoning_effort", "messages")
	expectField(t, bodies[2], "stream", "true")
	if !strings.Contains(string(bodies[2]["tools"]), `"name":"get_time"`) {
		t.Fatal(string(bodies[2]["tools"]))
	}
	attempts := upstreamAttempts(t, logs)
	want := [][2]string{{"chat_completions", wireReasonNoNeed}, {"responses", wireReasonEffortMax}, {"responses", wireReasonToolsWithReasoning}}
	if len(attempts) != len(want) {
		t.Fatal(logs.String())
	}
	for i, w := range want {
		if attempts[i]["wire_api"] != w[0] || attempts[i]["wire_api_reason"] != w[1] {
			t.Errorf("attempt %d: %v", i, attempts[i])
		}
	}
}

func upstreamAttempts(t *testing.T, logs *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(logs.String(), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == "upstream_attempt" {
			out = append(out, record)
		}
	}
	return out
}

// A fixed api keeps its endpoint whatever the body, and its attempt log
// keeps its fields: no wire_api, no reason.
func TestFixedWireAPIIsUnchanged(t *testing.T) {
	up := &wireUpstream{}
	s, logs := wireFixture(t, up.server(t).URL)
	c := s.config.Load()
	for _, api := range []string{"", config.TargetAPIChatCompletions} {
		c.Models[0].Targets[0].API = api
		if got := chatRequest(s, wireChat(`,"reasoning_effort":"max","tools":`+wireTools)); got.Code != 200 {
			t.Fatal(api, got.Code)
		}
	}
	c.Models[0].Targets[0].API = config.TargetAPIResponses
	if got := chatRequest(s, wireChat(``)); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	paths, _ := up.calls()
	if strings.Join(paths, " ") != "/chat/completions /chat/completions /responses" {
		t.Fatal(paths)
	}
	for i, attempt := range upstreamAttempts(t, logs) {
		if _, ok := attempt["wire_api"]; ok || attempt["wire_api_reason"] != nil {
			t.Errorf("attempt %d: %v", i, attempt)
		}
	}
}

// Fallback and retries plan each attempt again: a fixed Chat
// Completions target that answers 429 twice falls back to an auto target,
// which picks Responses for the same body; its retry after a 503 uses the
// same API again.
func TestAutoWireAPIPerAttemptAcrossFallbackAndRetry(t *testing.T) {
	first, second := &wireUpstream{fail: []int{429, 429}}, &wireUpstream{fail: []int{503}}
	s, logs := wireFixture(t, first.server(t).URL, second.server(t).URL)
	c := s.config.Load()
	c.Features["inference_retries"] = true
	c.Models[0].Targets[0].API = config.TargetAPIChatCompletions
	c.Models[0].Retry = &config.RetryPolicy{MaxAttempts: 2, InitialBackoff: "10ms", MaxBackoff: "10ms"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := chatRequest(s, wireChat(`,"reasoning_effort":"max"`)); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	firstPaths, _ := first.calls()
	secondPaths, _ := second.calls()
	if strings.Join(firstPaths, " ") != "/chat/completions /chat/completions" || strings.Join(secondPaths, " ") != "/responses /responses" {
		t.Fatal(firstPaths, secondPaths)
	}
	var got []string
	for _, attempt := range upstreamAttempts(t, logs) {
		api, _ := attempt["wire_api"].(string)
		got = append(got, attempt["provider"].(string)+":"+api)
	}
	// The fixed target logs no wire_api; the auto one logs each choice.
	if strings.Join(got, " ") != "a: a: b:responses b:responses" {
		t.Fatal(got, logs.String())
	}
}

// A native /v1/responses request to an auto target keeps the passthrough:
// it is already in the Responses API.
func TestAutoWireAPIKeepsNativeResponses(t *testing.T) {
	up := &wireUpstream{}
	s, logs := wireFixture(t, up.server(t).URL)
	c := s.config.Load()
	c.Features["openai_responses"] = true
	c.Models[0].Capabilities = []string{"responses"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := policyJSONCall(s, "/v1/responses", `{"model":"public","input":"hi","store":false}`); got.Code != 200 || got.Header().Get("X-Gateway-Translation") != "" {
		t.Fatal(got.Code, got.Header(), got.Body.String())
	}
	paths, bodies := up.calls()
	if len(bodies) != 1 || strings.Join(paths, " ") != "/responses" || string(bodies[0]["input"]) != `"hi"` {
		t.Fatal(paths, bodies)
	}
	if attempts := upstreamAttempts(t, logs); len(attempts) != 1 || attempts[0]["wire_api"] != nil || attempts[0]["wire_api_reason"] != nil {
		t.Fatal(logs.String())
	}
	if !nativeIngress("responses", "openai", config.Target{API: config.TargetAPIAuto}) || nativeIngress("responses", "openai", config.Target{API: config.TargetAPIChatCompletions}) {
		t.Fatal("native ingress")
	}
}

// The request event names the API of the send that answered, null for a
// target of another protocol and before any send.
func TestRequestEventWireAPI(t *testing.T) {
	up := &wireUpstream{}
	s, _ := wireFixture(t, up.server(t).URL)
	drain := attachEvents(t, s)
	chatRequest(s, wireChat(`,"reasoning_effort":"max"`))
	chatRequest(s, wireChat(``))
	events := drain()
	if len(events) != 2 || events[0]["wire_api"] != "responses" || events[1]["wire_api"] != "chat_completions" {
		t.Fatal(events)
	}
	checkSchema(t, events[0])
	u := &usageState{}
	r := httptest.NewRequest("POST", "/", nil)
	r = r.WithContext(context.WithValue(r.Context(), usageContextKey{}, u))
	noteWireAPI(r, "responses")
	noteWireAPI(r, "")
	if u.wireAPI != "" {
		t.Fatal("a later send to another protocol kept the wire API")
	}
}

// Under a quota the profile measures the API the attempt uses: a stream on
// Responses always ends with usage and bounds reasoning in its output
// limit, so it is admitted without include_usage or max_completion_tokens.
func TestQuotaProfileFollowsAutoWireAPI(t *testing.T) {
	t.Setenv("K", "k")
	c := &config.Config{Features: map[string]bool{"tpm_limits": true, "quota_streaming": true, "stream_usage": true},
		Providers: []config.Provider{{ID: "p", Protocol: "openai", BaseURL: "https://api.openai.com/v1", APIKeyEnv: "K"}}}
	m := &config.Model{ID: "m", Targets: []config.Target{{Provider: "p", Model: "gpt", API: config.TargetAPIAuto}}}
	decode := func(raw string) map[string]json.RawMessage {
		var body map[string]json.RawMessage
		_ = json.Unmarshal([]byte(raw), &body)
		return body
	}
	toolsBody := `{"model":"m","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high","max_tokens":64,"tools":` + wireTools + `}`
	wire := quotaChatWire(c, m, "chat", decode(toolsBody))
	if wire == nil || !wire.responses {
		t.Fatal("tools with effort are not planned on Responses", wire)
	}
	if _, reason := quotaProfileWire(c, m, "chat", []byte(toolsBody), wire); reason != "" {
		t.Fatal("Responses bounds reasoning in max_output_tokens:", reason)
	}
	highBody := `{"model":"m","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high","max_tokens":64}`
	wire = quotaChatWire(c, m, "chat", decode(highBody))
	if wire == nil || wire.responses {
		t.Fatal("high effort is not planned on Chat Completions", wire)
	}
	if _, reason := quotaProfileWire(c, m, "chat", []byte(highBody), wire); reason != "reasoning_requires_max_completion_tokens" {
		t.Fatal("Chat Completions max_tokens does not bound reasoning:", reason)
	}
	c.Providers[0].Protocol = "anthropic"
	if quotaChatWire(c, m, "chat", decode(highBody)) != nil {
		t.Fatal("another protocol got a wire API")
	}
}

// A nested member the Responses encoder would not map keeps Chat
// Completions too: the encoder reads messages, tools and
// response_format through structs that ignore what they do not know.
func TestAutoWireAPIRefusesNestedLoss(t *testing.T) {
	c := &config.Config{Features: map[string]bool{}}
	m := &config.Model{ID: "m"}
	auto := config.Target{Provider: "p", Model: "gpt", API: config.TargetAPIAuto}
	plan := func(raw string) wirePlan {
		var body map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			t.Fatal(err)
		}
		_, _, p := planChatAttempt(c, m, auto, "openai", "chat", body)
		return p
	}
	for name, raw := range map[string]string{
		"message name":        `{"messages":[{"role":"user","name":"alice","content":"hi"}],"reasoning_effort":"max"}`,
		"part member":         `{"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}],"reasoning_effort":"max"}`,
		"image member":        `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.org/a.png","format":"png"}}]}],"reasoning_effort":"max"}`,
		"tool call member":    `{"messages":[{"role":"user","content":"x"},{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","extra":true,"function":{"name":"get_time","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c","content":"1"}],"reasoning_effort":"max"}`,
		"assistant refusal":   `{"messages":[{"role":"user","content":"x"},{"role":"assistant","content":null,"refusal":"No."},{"role":"user","content":"y"}],"reasoning_effort":"max"}`,
		"annotations":         `{"messages":[{"role":"user","content":"x"},{"role":"assistant","content":"a","annotations":[{"type":"url_citation"}]},{"role":"user","content":"y"}],"reasoning_effort":"max"}`,
		"tool member":         `{"messages":[{"role":"user","content":"x"}],"reasoning_effort":"low","tools":[{"type":"function","function":{"name":"f","parameters":{},"examples":[{"a":1}]}}]}`,
		"schema format extra": `{"messages":[{"role":"user","content":"x"}],"reasoning_effort":"max","response_format":{"type":"json_schema","json_schema":{"name":"n","schema":{},"x":1}}}`,
	} {
		if p := plan(raw); p.responses || p.reason != wireReasonNotTranslatable {
			t.Errorf("%s: %+v", name, p)
		}
	}
	// What the encoder carries in full still goes to Responses.
	full := `{"messages":[{"role":"system","content":"s"},{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"https://example.org/a.png","detail":"low"}}]},{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"get_time","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c","content":"1"}],"reasoning_effort":"low","tools":` + wireTools + `,"tool_choice":"auto","response_format":{"type":"json_schema","json_schema":{"name":"n","schema":{},"strict":true}}}`
	if p := plan(full); !p.responses || p.reason != wireReasonToolsWithReasoning {
		t.Fatalf("full body: %+v", p)
	}
	// The second turn of an SDK tool loop replays the assistant message as
	// the SDK parsed it (refusal: null, annotations: [], an index left from
	// a stream): empty members carry nothing, so it still goes to Responses.
	replay := `{"messages":[{"role":"user","content":"x"},{"role":"assistant","content":null,"refusal":null,"annotations":[],"audio":null,"function_call":null,"tool_calls":[{"id":"c","index":0,"type":"function","function":{"name":"get_time","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c","content":"1"}],"reasoning_effort":"low","tools":` + wireTools + `}`
	if p := plan(replay); !p.responses || p.reason != wireReasonToolsWithReasoning {
		t.Fatalf("SDK replay: %+v", p)
	}
}

// paths.chat of an auto target is its Chat Completions path; its Responses
// calls use paths.responses or /responses. api: responses keeps paths.chat.
func TestAutoWireAPIPaths(t *testing.T) {
	up := &wireUpstream{}
	s, _ := wireFixture(t, up.server(t).URL)
	c := s.config.Load()
	c.Models[0].Targets[0].Paths = map[string]string{"chat": "/proxy/chat"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	chatRequest(s, wireChat(``))
	chatRequest(s, wireChat(`,"reasoning_effort":"max"`))
	c.Features["openai_responses"] = true
	c.Models[0].Capabilities = []string{"chat", "responses"}
	c.Models[0].Targets[0].Paths["responses"] = "/proxy/responses"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	chatRequest(s, wireChat(`,"reasoning_effort":"max"`))
	c.Models[0].Targets[0].API = config.TargetAPIResponses
	chatRequest(s, wireChat(``))
	paths, _ := up.calls()
	if strings.Join(paths, " ") != "/proxy/chat /responses /proxy/responses /proxy/chat" {
		t.Fatal(paths)
	}
}

// A Messages client with thinking and tools reaches an auto target's
// Responses API; a streamed auto→Responses answer carries the usage chunk
// the client asked for.
func TestAutoWireAPIFromMessagesAndStreamUsage(t *testing.T) {
	up := &wireUpstream{}
	s, logs := wireFixture(t, up.server(t).URL)
	c := s.config.Load()
	c.Features["anthropic_messages"] = true
	c.Models[0].Capabilities = []string{"chat", "messages"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got := policyJSONCall(s, "/v1/messages", `{"model":"public","max_tokens":4096,"thinking":{"type":"enabled","budget_tokens":2048},"tools":[{"name":"get_time","input_schema":{"type":"object","properties":{}}}],"messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"type":"message"`) {
		t.Fatal(got.Code, got.Body.String())
	}
	got = chatRequest(s, wireChat(`,"stream":true,"stream_options":{"include_usage":true},"reasoning_effort":"max"`))
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"prompt_tokens":4`) || !strings.Contains(got.Body.String(), "data: [DONE]") {
		t.Fatal(got.Code, got.Body.String())
	}
	paths, bodies := up.calls()
	if len(bodies) != 2 || strings.Join(paths, " ") != "/responses /responses" {
		t.Fatal(paths, bodies)
	}
	expectField(t, bodies[0], "reasoning", `{"effort":"medium"}`)
	attempts := upstreamAttempts(t, logs)
	if len(attempts) != 2 || attempts[0]["wire_api_reason"] != wireReasonToolsWithReasoning || attempts[1]["wire_api_reason"] != wireReasonEffortMax {
		t.Fatal(logs.String())
	}
}

// The quota profile accepts the Responses-only efforts an auto target sends
// there: max, and a policy object counted as its effort.
func TestQuotaProfileAcceptsResponsesEfforts(t *testing.T) {
	t.Setenv("K", "k")
	c := &config.Config{Features: map[string]bool{"tpm_limits": true, "request_parameter_policy": true},
		Providers: []config.Provider{{ID: "p", Protocol: "openai", BaseURL: "https://api.openai.com/v1", APIKeyEnv: "K"}}}
	m := &config.Model{ID: "m", Targets: []config.Target{{Provider: "p", Model: "gpt", API: config.TargetAPIAuto,
		RequestOverrides: map[string]any{"reasoning_effort": map[string]any{"effort": "high", "summary": "auto"}}}}}
	var body map[string]json.RawMessage
	_ = json.Unmarshal([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"max_tokens":64}`), &body)
	raw, _ := json.Marshal(body)
	payload := quotaPolicyPayload(c, m, "chat", false, body, raw)
	if !strings.Contains(string(payload), `"summary":"auto"`) {
		t.Fatalf("policy payload: %s", payload)
	}
	wire := quotaChatWire(c, m, "chat", body)
	if wire == nil || !wire.responses || !wire.policyEffortObject {
		t.Fatal("policy object is not planned on Responses", wire)
	}
	if _, reason := quotaProfileWire(c, m, "chat", payload, wire); reason != "" {
		t.Fatal("policy object:", reason)
	}
	maxBody := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"max","max_tokens":64}`)
	if _, reason := quotaProfileWire(c, m, "chat", maxBody, &quotaWire{responses: true}); reason != "" {
		t.Fatal("max:", reason)
	}
	// A client's object keeps its refusal, on either API; only the
	// policy's object counts as its effort.
	for _, w := range []*quotaWire{{responses: true}, {}, nil} {
		if _, reason := quotaProfileWire(c, m, "chat", payload, w); reason != "unsupported_reasoning_effort" {
			t.Fatal("client object:", w, reason)
		}
	}
}
