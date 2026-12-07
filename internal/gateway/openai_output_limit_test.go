package gateway

import (
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// TestOpenAIOutputLimitIsMaxCompletionTokens: OpenAI's current chat models
// refuse max_tokens (a real gpt-5.4-mini call answered 400
// unsupported_parameter to an agent app that sends it), so a connection to
// OpenAI itself sends the limit as max_completion_tokens, the smaller one
// when both are named. Another openai-protocol connection keeps the client's
// field, and a target on the Responses API keeps its own translation.
func TestOpenAIOutputLimitIsMaxCompletionTokens(t *testing.T) {
	var seen map[string]any
	cases := []struct {
		body string
		want float64
	}{
		{`{"model":"public","max_tokens":7,"messages":[{"role":"user","content":"hi"}]}`, 7},
		{`{"model":"public","max_completion_tokens":5,"messages":[{"role":"user","content":"hi"}]}`, 5},
		{`{"model":"public","max_tokens":9,"max_completion_tokens":4,"messages":[{"role":"user","content":"hi"}]}`, 4},
		{`{"model":"public","max_tokens":3,"max_completion_tokens":8,"messages":[{"role":"user","content":"hi"}]}`, 3},
	}
	s := zaiLimitLab(t, "openai", &seen)
	for _, tc := range cases {
		w := zaiPost(s, "/v1/chat/completions", tc.body)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", tc.body, w.Code, w.Body.String())
		}
		if _, old := seen["max_tokens"]; old || seen["max_completion_tokens"] != tc.want {
			t.Fatalf("%s: upstream got %v", tc.body, seen)
		}
	}
	// A request without a limit gains none.
	if w := zaiPost(s, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); w.Code != 200 || seen["max_tokens"] != nil || seen["max_completion_tokens"] != nil {
		t.Fatalf("limit invented: %d %v", w.Code, seen)
	}
	// A compatible server that is not OpenAI may read only max_tokens.
	for _, preset := range []string{"", "groq"} {
		s = zaiLimitLab(t, preset, &seen)
		w := zaiPost(s, "/v1/chat/completions", cases[0].body)
		if _, renamed := seen["max_completion_tokens"]; w.Code != 200 || seen["max_tokens"] != float64(7) || renamed {
			t.Fatalf("preset %q rewritten: %d %v", preset, w.Code, seen)
		}
	}
	// On the Responses API the limit is max_output_tokens, as before. Only
	// the body sent is read: the lab's upstream answers in the chat shape.
	s = zaiLimitLab(t, "openai", &seen)
	s.config.Load().Models[0].Targets[0].API = "responses"
	zaiPost(s, "/v1/chat/completions", cases[0].body)
	if seen["max_output_tokens"] != float64(7) || seen["max_completion_tokens"] != nil || seen["max_tokens"] != nil {
		t.Fatalf("responses target: %v", seen)
	}
}

func TestOpenAIConnection(t *testing.T) {
	for _, tc := range []struct {
		p    *config.Provider
		want bool
	}{
		{nil, false},
		{&config.Provider{Protocol: "openai", Preset: "openai", BaseURL: "http://127.0.0.1:9/v1"}, true},
		{&config.Provider{Protocol: "openai", BaseURL: "https://api.openai.com/v1"}, true},
		{&config.Provider{Protocol: "openai", BaseURL: "https://EU.api.openai.com/v1"}, true},
		{&config.Provider{Protocol: "openai", Preset: "groq", BaseURL: "https://api.openai.com/v1"}, false},
		{&config.Provider{Protocol: "openai", BaseURL: "https://api.openai.com.example.test/v1"}, false},
		{&config.Provider{Protocol: "openai", BaseURL: "https://notapi.openai.com/v1"}, false},
		{&config.Provider{Protocol: "openai", BaseURL: "http://vllm:8000/v1"}, false},
		{&config.Provider{Protocol: "openai", BaseURL: "://bad"}, false},
		{&config.Provider{Protocol: "anthropic", BaseURL: "https://api.openai.com/v1"}, false},
	} {
		if got := openaiConnection(tc.p); got != tc.want {
			t.Fatalf("%+v: %v, want %v", tc.p, got, tc.want)
		}
	}
}

func TestOpenAIOutputLimitLeavesOtherBodies(t *testing.T) {
	for _, body := range []string{
		`{"model":"m","max_completion_tokens":5}`,
		`{"model":"m","max_tokens":"5"}`,
		`{"model":"m","max_tokens":0}`,
		`{"model":"m","max_tokens":5,"max_completion_tokens":"x"}`,
		`{"model":"m","messages":[{"role":"user","content":"say \"max_tokens\""}]}`,
		`not json "max_tokens"`,
	} {
		if got := string(openaiOutputLimit([]byte(body))); got != body {
			t.Fatalf("%s rewritten to %s", body, got)
		}
	}
	if got := string(openaiOutputLimit([]byte(`{"max_tokens":6,"max_completion_tokens":null,"model":"m"}`))); got != `{"max_completion_tokens":6,"model":"m"}` {
		t.Fatalf("null max_completion_tokens: %s", got)
	}
	// A whole value in another JSON number form is a limit too.
	for body, want := range map[string]string{
		`{"max_tokens":7.0,"model":"m"}`: `{"max_completion_tokens":7,"model":"m"}`,
		`{"max_tokens":5e2,"model":"m"}`: `{"max_completion_tokens":500,"model":"m"}`,
	} {
		if got := string(openaiOutputLimit([]byte(body))); got != want {
			t.Fatalf("%s: %s", body, got)
		}
	}
	if body := `{"max_tokens":7.5,"model":"m"}`; string(openaiOutputLimit([]byte(body))) != body {
		t.Fatal("a fractional limit was rewritten")
	}
}
