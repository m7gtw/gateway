package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// thinking_mode: adaptive sends what the Claude models without a token
// budget accept; the default keeps the budget form for the older ones.
func TestChatToClaudeThinkingModes(t *testing.T) {
	body := func(effort string) map[string]json.RawMessage {
		return map[string]json.RawMessage{"messages": json.RawMessage(`[{"role":"user","content":"hi"}]`), "reasoning_effort": json.RawMessage(`"` + effort + `"`)}
	}
	decode := func(payload []byte) map[string]any {
		t.Helper()
		var out map[string]any
		if err := json.Unmarshal(payload, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, effort := range []string{"low", "medium", "high", "xhigh", "max"} {
		payload, _, err := anthropicChatRequestImages(body(effort), "claude-test", false, nil, imageOptions{}, true)
		if err != nil {
			t.Fatal(effort, err)
		}
		out := decode(payload)
		thinking, _ := out["thinking"].(map[string]any)
		output, _ := out["output_config"].(map[string]any)
		if len(thinking) != 1 || thinking["type"] != "adaptive" || len(output) != 1 || output["effort"] != effort {
			t.Errorf("%s: thinking %v output_config %v", effort, out["thinking"], out["output_config"])
		}
		// No budget to size the limit from: the deepest efforts get twice
		// the room, and a client's own limit is never replaced.
		want := float64(8192)
		if effort == "xhigh" || effort == "max" {
			want = 16384
		}
		if out["max_tokens"] != want {
			t.Errorf("%s: default max_tokens %v, want %v", effort, out["max_tokens"], want)
		}
	}
	for _, effort := range []string{"minimal", "none", "auto"} {
		if _, _, err := anthropicChatRequestImages(body(effort), "claude-test", false, nil, imageOptions{}, true); err == nil || !strings.Contains(err.Error(), "adaptive thinking") {
			t.Errorf("%s accepted for adaptive thinking: %v", effort, err)
		}
	}
	// Budget mode is unchanged, and does not know the adaptive-only levels.
	payload, _, err := anthropicChatRequestImages(body("high"), "claude-test", false, nil, imageOptions{}, false)
	if err != nil {
		t.Fatal(err)
	}
	out := decode(payload)
	if thinking, _ := out["thinking"].(map[string]any); thinking["type"] != "enabled" || thinking["budget_tokens"] != float64(4096) {
		t.Errorf("budget mode: %v", out["thinking"])
	}
	if _, set := out["output_config"]; set {
		t.Error("budget mode must not send an effort")
	}
	if _, _, err := anthropicChatRequestImages(body("xhigh"), "claude-test", false, nil, imageOptions{}, false); err == nil {
		t.Error("xhigh has no token budget")
	}
	// No reasoning_effort: neither mode turns thinking on.
	plain := map[string]json.RawMessage{"messages": json.RawMessage(`[{"role":"user","content":"hi"}]`)}
	payload, _, err = anthropicChatRequestImages(plain, "claude-test", false, nil, imageOptions{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if out := decode(payload); out["thinking"] != nil || out["output_config"] != nil {
		t.Errorf("thinking without an effort: %s", payload)
	}

	// Bedrock Converse carries the same fields as additional model fields.
	inference := map[string]any{"topP": 0.5}
	fields, err := reasoningFields("max", "us.anthropic.claude-test-v1:0", inference, true)
	if err != nil {
		t.Fatal(err)
	}
	if fields["thinking"].(map[string]any)["type"] != "adaptive" || fields["output_config"].(map[string]any)["effort"] != "max" || inference["topP"] != nil || inference["maxTokens"] != 16384 {
		t.Errorf("bedrock adaptive: %v %v", fields, inference)
	}
	if fields, err = reasoningFields("high", "anthropic.claude-test-v1:0", map[string]any{}, false); err != nil || fields["thinking"].(map[string]any)["type"] != "enabled" {
		t.Errorf("bedrock budget: %v %v", fields, err)
	}
}

func TestThinkingModeEndToEndWithSummaryAndValidation(t *testing.T) {
	msgs := &capturedUpstream{}
	srv := msgs.server(t, 200, anthropicAnswer)
	s, _ := policyFixture(t)
	c := s.config.Load()
	c.Providers = append(c.Providers, config.Provider{ID: "claude", Protocol: "anthropic", BaseURL: srv.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"})
	c.Models[0].Capabilities = []string{"chat"}
	c.Models[0].Targets = []config.Target{{Provider: "claude", Model: "claude-test", ThinkingMode: config.ThinkingModeAdaptive, RequestDefaults: map[string]any{"reasoning_summary": "auto"}}}
	addTestTextPrices(c, "claude", "claude-test")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"xhigh"}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	sent := msgs.last(t)
	var thinking, output map[string]any
	_ = json.Unmarshal(sent["thinking"], &thinking)
	_ = json.Unmarshal(sent["output_config"], &output)
	if thinking["type"] != "adaptive" || thinking["display"] != "summarized" || thinking["budget_tokens"] != nil || output["effort"] != "xhigh" {
		t.Errorf("sent thinking %s output_config %s", sent["thinking"], sent["output_config"])
	}
	// thinking_mode only means something on a Claude target.
	c.Models[0].Targets[0].ThinkingMode = "always"
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "thinking_mode must be budget or adaptive") {
		t.Errorf("unknown mode: %v", err)
	}
}

func TestDropPresetSamplingOnNativeMessages(t *testing.T) {
	msgs := &capturedUpstream{}
	s, logs := policyFixture(t, msgs.server(t, 200, anthropicAnswer).URL)
	c := s.config.Load()
	c.Features["anthropic_messages"] = true
	c.Providers[0].Protocol, c.Providers[0].BaseURL = "anthropic", c.Providers[0].BaseURL+"/v1"
	c.Models[0].Capabilities = []string{"messages"}
	c.Models[0].Targets = c.Models[0].Targets[:1]
	c.Models[0].Targets[0].DropPresets = []string{"sampling"}
	c.Models[0].Targets[0].DropParameters = []string{"metadata.user_id", "top_p"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got := policyJSONCall(s, "/v1/messages", `{"model":"public","max_tokens":16,"temperature":0.5,"top_k":5,"top_p":0.9,"metadata":{"user_id":"u"},"messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	expectAbsent(t, msgs.last(t), "temperature", "top_k", "top_p")
	expectField(t, msgs.last(t), "metadata", `{}`)
	// Reported by the names removed, the configured entries first, and a
	// name the list and the preset share only once.
	if h := got.Header().Get(droppedParametersHeader); h != "metadata.user_id,top_p,temperature,top_k" {
		t.Errorf("dropped header = %q", h)
	}
	if !strings.Contains(logs.String(), `"parameters_dropped":"metadata.user_id,top_p,temperature,top_k"`) {
		t.Error(logs.String())
	}
	// A request that sends none of them reports nothing.
	if got = policyJSONCall(s, "/v1/messages", `{"model":"public","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 || got.Header().Get(droppedParametersHeader) != "" {
		t.Error(got.Code, got.Header().Get(droppedParametersHeader))
	}
	// Flag off: the preset is stored and inactive like the rest.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["request_parameter_policy"] = false })
	if got = policyJSONCall(s, "/v1/messages", `{"model":"public","max_tokens":16,"temperature":0.5,"messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 {
		t.Fatal(got.Code)
	}
	expectField(t, msgs.last(t), "temperature", "0.5")

	valid := c.Models[0].Targets[0]
	valid.DropParameters = nil
	for _, bad := range []struct {
		presets  []string
		defaults map[string]any
		want     string
	}{
		{[]string{"everything"}, nil, "drop_presets accepts only: sampling"},
		{[]string{"sampling", "sampling"}, nil, "drop_presets repeats sampling"},
		{[]string{"sampling"}, map[string]any{"temperature": 0.2}, "temperature is set, and dropped by the sampling preset"},
	} {
		target := valid
		target.DropPresets, target.RequestDefaults = bad.presets, bad.defaults
		c.Models[0].Targets = []config.Target{target}
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("%v %v: %v", bad.presets, bad.defaults, err)
		}
	}
}

// The input estimate of a target leaves out what its paths remove, so a
// target that fits after the drop is not skipped for its window.
func TestInputEstimateSubtractsWhatAPathRemoves(t *testing.T) {
	examples := strings.Repeat("example text ", 4000)
	body := map[string]json.RawMessage{
		"messages": json.RawMessage(`[{"role":"user","content":"hi"}]`),
		"tools":    json.RawMessage(`[{"name":"t","input_schema":{"type":"object"},"description":"` + examples + `"}]`),
		"metadata": json.RawMessage(`{"user_id":"u"}`),
	}
	members := estimateInputMembers(body)
	full := inputEstimateFor(members, body, config.Target{})
	byPath := inputEstimateFor(members, body, config.Target{DropParameters: []string{"tools[*].description"}})
	byName := inputEstimateFor(members, body, config.Target{DropParameters: []string{"tools"}})
	absent := inputEstimateFor(members, body, config.Target{DropParameters: []string{"tools[*].no_such_member"}})
	if !(byName < byPath && byPath < full/2) {
		t.Errorf("full %d, without the description %d, without tools %d", full, byPath, byName)
	}
	if absent != full {
		t.Errorf("a path that removes nothing changed the estimate: %d != %d", absent, full)
	}
	if string(body["tools"])[:9] != `[{"name":` || !strings.Contains(string(body["tools"]), "example text") {
		t.Error("the request body was modified by the estimate")
	}
	// The estimate feeds the window check of that target only.
	limit := config.Target{MaxInputTokens: int(byPath) + 50, DropParameters: []string{"tools[*].description"}}
	if limit.ContextWindowExceeded(inputEstimateFor(members, body, limit)) {
		t.Error("the target fits once the long description is removed")
	}
	limit.DropParameters = nil
	if !limit.ContextWindowExceeded(inputEstimateFor(members, body, limit)) {
		t.Error("without the drop the same target does not fit")
	}
}

// A native Messages request is never rewritten, so
// on a target declared thinking_mode: adaptive a thinking token budget is
// refused before the send, naming the field, instead of earning the
// provider's 400 after it. The adaptive and disabled shapes go through,
// and a target left in budget mode is not touched.
func TestNativeMessagesThinkingBudgetRefusedOnAdaptiveTarget(t *testing.T) {
	msgs := &capturedUpstream{}
	s, _ := policyFixture(t, msgs.server(t, 200, anthropicAnswer).URL)
	c := s.config.Load()
	c.Features["anthropic_messages"] = true
	c.Providers[0].Protocol, c.Providers[0].BaseURL = "anthropic", c.Providers[0].BaseURL+"/v1"
	c.Models[0].Capabilities = []string{"messages"}
	c.Models[0].Targets = c.Models[0].Targets[:1]
	c.Models[0].Targets[0].ThinkingMode = config.ThinkingModeAdaptive
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	sent := func() int {
		msgs.mu.Lock()
		defer msgs.mu.Unlock()
		return len(msgs.bodies)
	}
	request := func(thinking string) string {
		return `{"model":"public","max_tokens":2048,` + thinking + `"messages":[{"role":"user","content":"hi"}]}`
	}
	got := policyJSONCall(s, "/v1/messages", request(`"thinking":{"type":"enabled","budget_tokens":1024},`))
	if got.Code != 422 || !strings.Contains(got.Body.String(), "unsupported_on_provider") || !strings.Contains(got.Body.String(), "thinking_mode: adaptive") || sent() != 0 {
		t.Fatalf("budget on an adaptive target: %d %s, %d sent", got.Code, got.Body.String(), sent())
	}
	for i, thinking := range []string{`"thinking":{"type":"adaptive"},`, `"thinking":{"type":"disabled"},`, ``} {
		if got = policyJSONCall(s, "/v1/messages", request(thinking)); got.Code != 200 || sent() != i+1 {
			t.Fatalf("%q: %d %s, %d sent", thinking, got.Code, got.Body.String(), sent())
		}
	}
	// Budget mode, declared or by default, sends the client's request.
	before := sent()
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].Targets[0].ThinkingMode = "" })
	if got = policyJSONCall(s, "/v1/messages", request(`"thinking":{"type":"enabled","budget_tokens":1024},`)); got.Code != 200 || sent() != before+1 {
		t.Fatalf("budget on a budget target: %d %s", got.Code, got.Body.String())
	}
	expectField(t, msgs.last(t), "thinking", `{"type":"enabled","budget_tokens":1024}`)
}
