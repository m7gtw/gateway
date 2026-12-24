package gateway

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// capturedUpstream records every request body it receives and answers with
// the given status and body.
type capturedUpstream struct {
	mu     sync.Mutex
	bodies []map[string]json.RawMessage
}

func (c *capturedUpstream) server(t *testing.T, status int, answer string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		c.mu.Lock()
		c.bodies = append(c.bodies, body)
		c.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (c *capturedUpstream) last(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.bodies) == 0 {
		t.Fatal("upstream not called")
	}
	return c.bodies[len(c.bodies)-1]
}

func (c *capturedUpstream) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.bodies)
}

const chatAnswer = `{"id":"c","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`

func policyFixture(t *testing.T, urls ...string) (*Server, *bytes.Buffer) {
	t.Helper()
	s := fixture(t, urls...)
	var logs bytes.Buffer
	// No timestamp: its fractional seconds could match a value the tests
	// assert never reaches the log (such as "0.9").
	s.log = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if len(groups) == 0 && a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}))
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["request_parameter_policy"] = true })
	return s, &logs
}

func chatRequest(s *Server, body string) *httptest.ResponseRecorder {
	return call(s, "POST", "/v1/chat/completions", testToken, body)
}

func policyJSONCall(s *Server, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func expectField(t *testing.T, body map[string]json.RawMessage, field, want string) {
	t.Helper()
	if got := string(body[field]); got != want {
		t.Errorf("%s = %s, want %s (body %v)", field, got, want, body)
	}
}

func expectAbsent(t *testing.T, body map[string]json.RawMessage, fields ...string) {
	t.Helper()
	for _, field := range fields {
		if _, ok := body[field]; ok {
			t.Errorf("%s was sent: %s", field, body[field])
		}
	}
}

func TestRequestPolicyDefaultsOverridesCapAndDrop(t *testing.T) {
	up := &capturedUpstream{}
	s, logs := policyFixture(t, up.server(t, 200, chatAnswer).URL)
	c := s.config.Load()
	c.Models[0].Targets[0].RequestDefaults = map[string]any{"temperature": 0.2, "reasoning_effort": "minimal", "service_tier": "flex", "seed": 7}
	c.Models[0].Targets[0].RequestOverrides = map[string]any{"store": false}
	c.Models[0].Targets[0].MaxOutputTokens = 100
	c.Models[0].Targets[0].DropParameters = []string{"logit_bias"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}

	// The client's own values win over defaults; overrides, the ceiling and
	// the drop apply regardless.
	got := chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}],"temperature":0.9,"max_tokens":500,"store":true,"logit_bias":{"50256":-100},"secret_note":"x"}`)
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	body := up.last(t)
	expectField(t, body, "temperature", "0.9")
	expectField(t, body, "reasoning_effort", `"minimal"`)
	expectField(t, body, "service_tier", `"flex"`)
	expectField(t, body, "seed", "7")
	expectField(t, body, "store", "false")
	expectField(t, body, "max_tokens", "100")
	expectField(t, body, "secret_note", `"x"`)
	expectAbsent(t, body, "logit_bias", "max_completion_tokens")
	if h := got.Header().Get(droppedParametersHeader); h != "logit_bias" {
		t.Errorf("dropped header = %q", h)
	}
	log := logs.String()
	for _, want := range []string{`"parameters_defaulted":"reasoning_effort,seed,service_tier"`, `"parameters_overridden":"store"`, `"parameters_capped":"max_tokens"`, `"parameters_dropped":"logit_bias"`} {
		if !strings.Contains(log, want) {
			t.Errorf("upstream_attempt log lacks %s: %s", want, log)
		}
	}
	// Names only: no value of the policy or the client reaches the log.
	for _, value := range []string{"flex", "minimal", "50256", "0.9"} {
		if strings.Contains(log, value) {
			t.Errorf("log carries value %q", value)
		}
	}

	// Nothing sent: every default applies and the ceiling becomes the limit.
	logs.Reset()
	got = chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	body = up.last(t)
	expectField(t, body, "temperature", "0.2")
	expectField(t, body, "max_completion_tokens", "100")
	expectAbsent(t, body, "max_tokens")
	if h := got.Header().Get(droppedParametersHeader); h != "" {
		t.Errorf("dropped header without a drop = %q", h)
	}
	// A limit under the ceiling and an explicit null are the client's.
	got = chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":40,"temperature":null}`)
	body = up.last(t)
	expectField(t, body, "max_completion_tokens", "40")
	expectField(t, body, "temperature", "0.2")
	expectAbsent(t, body, "max_tokens")

	// The object form reaches a Chat Completions target as its effort.
	c.Models[0].Targets[0].RequestDefaults = map[string]any{"reasoning_effort": map[string]any{"effort": "high", "summary": "auto"}}
	chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	expectField(t, up.last(t), "reasoning_effort", `"high"`)
	// Without an effort it does not apply there at all.
	c.Models[0].Targets[0].RequestDefaults = map[string]any{"reasoning_effort": map[string]any{"summary": "auto"}}
	chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	expectAbsent(t, up.last(t), "reasoning_effort")
}

func TestRequestPolicyOverrideReplacesEitherOutputLimit(t *testing.T) {
	up := &capturedUpstream{}
	s, _ := policyFixture(t, up.server(t, 200, chatAnswer).URL)
	c := s.config.Load()
	c.Models[0].Targets[0].RequestOverrides = map[string]any{"max_tokens": 64, "temperature": 1}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":900,"temperature":0}`)
	body := up.last(t)
	expectField(t, body, "max_tokens", "64")
	expectField(t, body, "temperature", "1")
	expectAbsent(t, body, "max_completion_tokens")
}

func TestRequestPolicyFlagOffKeepsTheClientBody(t *testing.T) {
	up := &capturedUpstream{}
	s, logs := policyFixture(t, up.server(t, 200, chatAnswer).URL)
	c := s.config.Load()
	c.Features["request_parameter_policy"] = false
	c.Models[0].UnsupportedParameters = "drop"
	c.Models[0].Targets[0].RequestDefaults = map[string]any{"temperature": 0.2}
	c.Models[0].Targets[0].RequestOverrides = map[string]any{"store": false}
	c.Models[0].Targets[0].MaxOutputTokens = 10
	c.Models[0].Targets[0].DropParameters = []string{"user"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got := chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_tokens":500,"store":true,"user":"u1"}`)
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	body := up.last(t)
	expectField(t, body, "max_tokens", "500")
	expectField(t, body, "store", "true")
	expectField(t, body, "user", `"u1"`)
	expectAbsent(t, body, "temperature")
	if got.Header().Get(droppedParametersHeader) != "" || strings.Contains(logs.String(), "parameters_") {
		t.Fatal("a disabled policy reported changes", got.Header(), logs.String())
	}
}

func TestRequestPolicyFallbackUsesEachTargetsOwnPolicy(t *testing.T) {
	first, second := &capturedUpstream{}, &capturedUpstream{}
	s, logs := policyFixture(t, first.server(t, 503, `{"error":{"message":"busy"}}`).URL, second.server(t, 200, chatAnswer).URL)
	c := s.config.Load()
	c.Models[0].Targets[0].RequestDefaults = map[string]any{"temperature": 0.1}
	c.Models[0].Targets[0].DropParameters = []string{"seed"}
	c.Models[0].Targets[1].RequestDefaults = map[string]any{"temperature": 0.7, "top_p": 0.5}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got := chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}],"seed":3}`)
	if got.Code != 200 || got.Header().Get("X-Gateway-Provider") != "b" {
		t.Fatal(got.Code, got.Header(), got.Body.String())
	}
	a, b := first.last(t), second.last(t)
	expectField(t, a, "temperature", "0.1")
	expectAbsent(t, a, "seed", "top_p")
	expectField(t, b, "temperature", "0.7")
	expectField(t, b, "top_p", "0.5")
	expectField(t, b, "seed", "3")
	// The header describes the attempt that answered, which dropped nothing.
	if h := got.Header().Get(droppedParametersHeader); h != "" {
		t.Errorf("dropped header from the failed attempt = %q", h)
	}
	if n := strings.Count(logs.String(), `"msg":"upstream_attempt"`); n != 2 || !strings.Contains(logs.String(), `"parameters_dropped":"seed"`) {
		t.Errorf("attempt logs = %d: %s", n, logs.String())
	}
}

const anthropicAnswer = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":1}}`

func TestRequestPolicyUnsupportedParametersRefuseOrDrop(t *testing.T) {
	up := &capturedUpstream{}
	srv := up.server(t, 200, anthropicAnswer)
	s, logs := policyFixture(t)
	c := s.config.Load()
	c.Providers = append(c.Providers, config.Provider{ID: "claude", Protocol: "anthropic", BaseURL: srv.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"})
	c.Models[0].Capabilities = []string{"chat"}
	c.Models[0].Targets = []config.Target{{Provider: "claude", Model: "claude-test"}}
	addTestTextPrices(c, "claude", "claude-test")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	request := `{"model":"public","messages":[{"role":"user","content":"hi"}],"seed":4,"logprobs":true,"temperature":0.3}`
	// Default refuse: 422 before any provider call, naming the field.
	got := chatRequest(s, request)
	if got.Code != 422 || !strings.Contains(got.Body.String(), "unsupported_on_provider") || up.count() != 0 {
		t.Fatal("refuse", got.Code, got.Body.String(), up.count())
	}
	c.Models[0].UnsupportedParameters = config.UnsupportedParametersDrop
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got = chatRequest(s, request)
	if got.Code != 200 {
		t.Fatal("drop", got.Code, got.Body.String())
	}
	if h := got.Header().Get(droppedParametersHeader); h != "logprobs,seed" {
		t.Errorf("dropped header = %q", h)
	}
	body := up.last(t)
	expectAbsent(t, body, "seed", "logprobs")
	expectField(t, body, "temperature", "0.3")
	if !strings.Contains(logs.String(), `"parameters_unsupported_dropped":"logprobs,seed"`) {
		t.Error("log", logs.String())
	}
	// store:false is met without being sent and is not reported as a drop;
	// drop mode never removes what the encoder supports.
	got = chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}],"store":false,"top_p":0.9}`)
	if got.Code != 200 || got.Header().Get(droppedParametersHeader) != "" {
		t.Fatal(got.Code, got.Header(), got.Body.String())
	}
	expectField(t, up.last(t), "top_p", "0.9")
	// Value-level refusals stay refusals: drop is about unsupported names.
	got = chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"minimal"}`)
	if got.Code != 422 {
		t.Fatal("value refusal", got.Code, got.Body.String())
	}
}

func TestRequestPolicyResponsesTargetKeepsTheEffortObject(t *testing.T) {
	up := &capturedUpstream{}
	answer := `{"id":"resp_1","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
	s, _ := policyFixture(t, up.server(t, 200, answer).URL)
	c := s.config.Load()
	c.Models[0].Targets[0].API = config.TargetAPIResponses
	c.Models[0].Targets[0].RequestDefaults = map[string]any{"reasoning_effort": map[string]any{"effort": "high", "summary": "auto"}, "verbosity": "low"}
	c.Models[0].Targets[0].MaxOutputTokens = 300
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got := chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	body := up.last(t)
	expectField(t, body, "reasoning", `{"effort":"high","summary":"auto"}`)
	expectField(t, body, "text", `{"verbosity":"low"}`)
	expectField(t, body, "max_output_tokens", "300")
}

func TestRequestPolicyNativeResponsesAndMessages(t *testing.T) {
	up := &capturedUpstream{}
	answer := `{"id":"resp_1","object":"response","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
	s, logs := policyFixture(t, up.server(t, 200, answer).URL)
	c := s.config.Load()
	c.Features["openai_responses"] = true
	c.Models[0].Capabilities = []string{"responses"}
	c.Models[0].Targets[0].RequestDefaults = map[string]any{"reasoning_effort": "minimal", "verbosity": "low", "seed": 1, "service_tier": "flex"}
	c.Models[0].Targets[0].RequestOverrides = map[string]any{"store": false}
	c.Models[0].Targets[0].MaxOutputTokens = 50
	c.Models[0].Targets[0].DropParameters = []string{"metadata"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got := policyJSONCall(s, "/v1/responses", `{"model":"public","input":"hi","reasoning":{"summary":"auto"},"text":{"verbosity":"high"},"max_output_tokens":500,"store":true,"metadata":{"k":"v"}}`)
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	body := up.last(t)
	expectField(t, body, "reasoning", `{"effort":"minimal","summary":"auto"}`)
	expectField(t, body, "text", `{"verbosity":"high"}`)
	expectField(t, body, "max_output_tokens", "50")
	expectField(t, body, "store", "false")
	expectField(t, body, "service_tier", `"flex"`)
	expectAbsent(t, body, "seed", "metadata")
	if h := got.Header().Get(droppedParametersHeader); h != "metadata" {
		t.Errorf("dropped header = %q", h)
	}
	if !strings.Contains(logs.String(), `"parameters_not_applicable":"seed"`) {
		t.Error("seed has no Responses field and must be named", logs.String())
	}

	// Anthropic Messages: the ceiling is max_tokens, which the dialect requires.
	msgs := &capturedUpstream{}
	srv := msgs.server(t, 200, anthropicAnswer)
	c.Features["anthropic_messages"] = true
	c.Providers = append(c.Providers, config.Provider{ID: "claude", Protocol: "anthropic", BaseURL: srv.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"})
	c.Models[0].Capabilities = []string{"messages"}
	c.Models[0].Targets = []config.Target{{Provider: "claude", Model: "claude-test", MaxOutputTokens: 10, RequestDefaults: map[string]any{"temperature": 0.4, "reasoning_effort": "low"}}}
	addTestTextPrices(c, "claude", "claude-test")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got = policyJSONCall(s, "/v1/messages", `{"model":"public","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	body = msgs.last(t)
	expectField(t, body, "max_tokens", "10")
	expectField(t, body, "temperature", "0.4")
	expectAbsent(t, body, "reasoning_effort", "thinking")
}

func TestRequestPolicyTranslatedIngressUsesTheClientsNames(t *testing.T) {
	up := &capturedUpstream{}
	s, _ := policyFixture(t, up.server(t, 200, chatAnswer).URL)
	c := s.config.Load()
	c.Features["anthropic_messages"] = true
	c.Models[0].Capabilities = []string{"messages"}
	c.Models[0].Targets[0].DropParameters = []string{"user"}
	c.Models[0].Targets[0].MaxOutputTokens = 20
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got := policyJSONCall(s, "/v1/messages", `{"model":"public","max_tokens":100,"metadata":{"user_id":"u-1"},"messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 200 || got.Header().Get("X-Gateway-Translation") != "messages>chat" {
		t.Fatal(got.Code, got.Header(), got.Body.String())
	}
	body := up.last(t)
	expectField(t, body, "max_completion_tokens", "20")
	expectAbsent(t, body, "user")
	if h := got.Header().Get(droppedParametersHeader); h != "metadata.user_id" {
		t.Errorf("dropped header = %q, want the Messages name", h)
	}
}

func TestRequestPolicyQuotaPayloadCountsTheCeiling(t *testing.T) {
	s, _ := policyFixture(t, "http://127.0.0.1:1/v1")
	c := s.config.Load()
	c.Models[0].Targets[0].MaxOutputTokens = 64
	body := map[string]json.RawMessage{"model": json.RawMessage(`"public"`), "max_tokens": json.RawMessage(`4096`)}
	raw := []byte(`{"model":"public","max_tokens":4096}`)
	var out map[string]json.RawMessage
	if err := json.Unmarshal(quotaPolicyPayload(c, &c.Models[0], "chat", false, body, raw), &out); err != nil || string(out["max_tokens"]) != "64" {
		t.Fatal("quota payload must carry the capped limit", string(out["max_tokens"]), err)
	}
	if string(body["max_tokens"]) != "4096" {
		t.Fatal("the client's body was modified")
	}
	c.Features["request_parameter_policy"] = false
	if got := quotaPolicyPayload(c, &c.Models[0], "chat", false, body, raw); !bytes.Equal(got, raw) {
		t.Fatal("flag off must keep the payload")
	}
}
