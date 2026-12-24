package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Review follow-ups: each test failed on the first implementation.

func TestRequestPolicyCeilingReadsEveryIntegralNumber(t *testing.T) {
	up := &capturedUpstream{}
	s, _ := policyFixture(t, up.server(t, 200, chatAnswer).URL)
	c := s.config.Load()
	c.Models[0].Targets[0].MaxOutputTokens = 100
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, limit := range []string{"500.0", "5e2", "5.0E+2"} {
		got := chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_tokens":`+limit+`}`)
		if got.Code != 200 {
			t.Fatal(limit, got.Code, got.Body.String())
		}
		expectField(t, up.last(t), "max_tokens", "100")
	}
	// An integral value under the ceiling is the client's, as sent.
	chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":50.0}`)
	expectField(t, up.last(t), "max_completion_tokens", "50.0")
	// A limit the ceiling cannot read is refused before any provider call.
	calls := up.count()
	for _, limit := range []string{"10.5", `"500"`, "0", "-3", "true", "1e400"} {
		got := chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_tokens":`+limit+`}`)
		if got.Code != 422 || !strings.Contains(got.Body.String(), "max_tokens must be a positive whole number") {
			t.Fatal(limit, got.Code, got.Body.String())
		}
	}
	if up.count() != calls {
		t.Fatal("an unreadable limit reached the provider")
	}
}

func TestRequestPolicyNativeCeilingReadsEveryIntegralNumber(t *testing.T) {
	up := &capturedUpstream{}
	answer := `{"id":"resp_1","object":"response","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
	s, _ := policyFixture(t, up.server(t, 200, answer).URL)
	c := s.config.Load()
	c.Features["openai_responses"] = true
	c.Models[0].Capabilities = []string{"responses"}
	c.Models[0].Targets[0].MaxOutputTokens = 50
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := policyJSONCall(s, "/v1/responses", `{"model":"public","input":"hi","max_output_tokens":5e2}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	expectField(t, up.last(t), "max_output_tokens", "50")
	if got := policyJSONCall(s, "/v1/responses", `{"model":"public","input":"hi","max_output_tokens":12.5}`); got.Code != 422 {
		t.Fatal("non-integral limit", got.Code, got.Body.String())
	}
}

func TestRequestPolicyNullLimitIsReplacedNotDuplicated(t *testing.T) {
	up := &capturedUpstream{}
	s, _ := policyFixture(t, up.server(t, 200, chatAnswer).URL)
	c := s.config.Load()
	c.Models[0].Targets[0].MaxOutputTokens = 100
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_tokens":null}`)
	body := up.last(t)
	expectField(t, body, "max_completion_tokens", "100")
	expectAbsent(t, body, "max_tokens")
	chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_tokens":null,"max_completion_tokens":null}`)
	body = up.last(t)
	expectField(t, body, "max_completion_tokens", "100")
	expectAbsent(t, body, "max_tokens")
}

func TestResponsesEncoderKeepsRefusingAClientEffortObject(t *testing.T) {
	up := &capturedUpstream{}
	s, _ := policyFixture(t, up.server(t, 200, chatAnswer).URL)
	c := s.config.Load()
	c.Models[0].Targets[0].API = config.TargetAPIResponses
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, flag := range []bool{false, true} {
		c.Features["request_parameter_policy"] = flag
		got := chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}],"reasoning_effort":{"effort":"high","summary":"auto"}}`)
		if got.Code != 422 || !strings.Contains(got.Body.String(), "reasoning_effort must be a string") || strings.Contains(got.Body.String(), "object") {
			t.Fatal("flag", flag, got.Code, got.Body.String())
		}
	}
	if up.count() != 0 {
		t.Fatal("a client effort object reached the provider")
	}
}

func TestRequestPolicyNeverInjectsWhatTheTargetCannotCarry(t *testing.T) {
	up := &capturedUpstream{}
	srv := up.server(t, 200, anthropicAnswer)
	s, logs := policyFixture(t)
	c := s.config.Load()
	c.Providers = append(c.Providers, config.Provider{ID: "claude", Protocol: "anthropic", BaseURL: srv.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"})
	c.Models[0].Capabilities = []string{"chat"}
	addTestTextPrices(c, "claude", "claude-test")
	c.Models[0].Targets = []config.Target{{Provider: "claude", Model: "claude-test",
		RequestDefaults:  map[string]any{"seed": 1, "verbosity": "low", "temperature": 0.3},
		RequestOverrides: map[string]any{"store": false}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"", config.UnsupportedParametersDrop} {
		c.Models[0].UnsupportedParameters = mode
		got := chatRequest(s, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
		if got.Code != 200 || got.Header().Get(droppedParametersHeader) != "" {
			t.Fatal(mode, got.Code, got.Header(), got.Body.String())
		}
		body := up.last(t)
		expectField(t, body, "temperature", "0.3")
		expectAbsent(t, body, "seed", "verbosity", "store")
	}
	if !strings.Contains(logs.String(), `"parameters_not_applicable":"seed,verbosity"`) || !strings.Contains(logs.String(), `"parameters_overridden":"store"`) {
		t.Fatal(logs.String())
	}
}

func TestRequestPolicyNativeGenerateContentSaysItDidNotApply(t *testing.T) {
	s, logs := policyFixture(t, "http://127.0.0.1:1")
	c := s.config.Load()
	c.Features["gemini_generate_content"] = true
	c.Providers[0].Protocol = "gemini"
	c.Models[0].Capabilities = []string{"generate_content"}
	c.Models[0].Targets[0].RequestDefaults = map[string]any{"temperature": 0.2}
	c.Models[0].Targets[0].MaxOutputTokens = 64
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: http.NoBody}, nil
	})
	r := httptest.NewRequest("POST", "/v1beta/models/public:generateContent", strings.NewReader(`{"contents":[{"parts":[{"text":"hi"}]}]}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+testToken)
	s.Handler().ServeHTTP(httptest.NewRecorder(), r)
	if !strings.Contains(logs.String(), `"parameters_not_applicable":"temperature,max_output_tokens"`) {
		t.Fatal(logs.String())
	}
}

func TestRequestPolicyProtectsStoreAndStreamOptions(t *testing.T) {
	for _, name := range []string{"store", "stream_options"} {
		c := &config.Config{Models: []config.Model{{ID: "m", Targets: []config.Target{{Provider: "p", Model: "x", DropParameters: []string{name}}}}}}
		if err := c.ValidateRequestPolicies(); err == nil || !strings.Contains(err.Error(), "cannot remove "+name) {
			t.Fatal(name, err)
		}
	}
}

func TestSemanticCacheKeyFollowsTheRequestPolicyFlag(t *testing.T) {
	f := semanticCacheFixture(t, config.SemanticCachePolicy{Enabled: true, TTL: "1m"})
	c := f.s.config.Load()
	c.Features["request_parameter_policy"] = true
	c.Models[0].Targets[0].RequestDefaults = map[string]any{"temperature": 0.1}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	ask := func() {
		call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function")))
	}
	ask()
	ask()
	if f.chats.Load() != 1 {
		t.Fatal("same state must hit", f.chats.Load())
	}
	c.Features["request_parameter_policy"] = false
	ask()
	if f.chats.Load() != 2 {
		t.Fatal("an answer made under the policy was served without it", f.chats.Load())
	}
	c.Features["request_parameter_policy"] = true
	ask()
	if f.chats.Load() != 2 {
		t.Fatal("the policy-on entry must still hit", f.chats.Load())
	}
}
