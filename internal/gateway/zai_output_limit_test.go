package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// zaiLimitLab serves a Chat Completions upstream that records the body it
// received.
func zaiLimitLab(t *testing.T, preset string, seen *map[string]any) *Server {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seen = nil
		_ = json.NewDecoder(r.Body).Decode(seen)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "c", "object": "chat.completion", "created": 1, "model": "glm", "choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": "ok"}, "finish_reason": "length"}}, "usage": map[string]int{"prompt_tokens": 3, "completion_tokens": 1, "total_tokens": 4}})
	}))
	t.Cleanup(upstream.Close)
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Providers[0].Preset = preset
	c.Features["openai_responses"] = true
	c.Features["anthropic_messages"] = true
	c.Models[0].Capabilities = []string{"chat", "responses", "messages"}
	c.Models[0].Targets[0].API = "chat_completions"
	return s
}

// TestZAIOutputLimitIsMaxTokens: Z.ai ignores max_completion_tokens (a real
// glm-4.7-flashx call with 5 answered 425 tokens), so the zai preset sends
// the limit as max_tokens, the smaller one when both are named, on Chat
// Completions and on the Responses and Messages translations. Another
// connection keeps the field as the client or the translation wrote it.
func TestZAIOutputLimitIsMaxTokens(t *testing.T) {
	var seen map[string]any
	cases := []struct {
		path, body string
		want       float64
	}{
		{"/v1/chat/completions", `{"model":"public","max_completion_tokens":5,"messages":[{"role":"user","content":"hi"}]}`, 5},
		{"/v1/chat/completions", `{"model":"public","max_tokens":7,"messages":[{"role":"user","content":"hi"}]}`, 7},
		{"/v1/chat/completions", `{"model":"public","max_tokens":9,"max_completion_tokens":4,"messages":[{"role":"user","content":"hi"}]}`, 4},
		{"/v1/chat/completions", `{"model":"public","max_tokens":3,"max_completion_tokens":8,"messages":[{"role":"user","content":"hi"}]}`, 3},
		{"/v1/responses", `{"model":"public","input":"hi","max_output_tokens":16}`, 16},
		{"/v1/messages", `{"model":"public","max_tokens":12,"messages":[{"role":"user","content":"hi"}]}`, 12},
	}
	s := zaiLimitLab(t, "zai", &seen)
	for _, tc := range cases {
		w := zaiPost(s, tc.path, tc.body)
		if w.Code != 200 {
			t.Fatalf("%s %s: %d %s", tc.path, tc.body, w.Code, w.Body.String())
		}
		if _, ok := seen["max_completion_tokens"]; ok || seen["max_tokens"] != tc.want {
			t.Fatalf("%s %s: upstream got %v", tc.path, tc.body, seen)
		}
	}
	s = zaiLimitLab(t, "", &seen)
	w := zaiPost(s, "/v1/chat/completions", `{"model":"public","max_completion_tokens":5,"messages":[{"role":"user","content":"hi"}]}`)
	if _, renamed := seen["max_tokens"]; w.Code != 200 || seen["max_completion_tokens"] != float64(5) || renamed {
		t.Fatalf("another connection rewritten: %d %v", w.Code, seen)
	}
}

func TestZAIOutputLimitLeavesOtherBodies(t *testing.T) {
	for _, body := range []string{
		`{"model":"m","max_tokens":5}`,
		`{"model":"m","max_completion_tokens":"5"}`,
		`{"model":"m","max_completion_tokens":0}`,
		`{"model":"m","max_completion_tokens":5,"max_tokens":"x"}`,
		`not json "max_completion_tokens"`,
	} {
		if got := string(zaiOutputLimit([]byte(body))); got != body {
			t.Fatalf("%s rewritten to %s", body, got)
		}
	}
	if got := string(zaiOutputLimit([]byte(`{"max_completion_tokens":6,"max_tokens":null,"model":"m"}`))); got != `{"max_tokens":6,"model":"m"}` {
		t.Fatalf("null max_tokens: %s", got)
	}
}

// TestZAIThinkingAndToolStreamUnderBudgets: on a Z.ai connection the budget
// profile admits Z.ai's thinking setting and tool_stream, and a reasoning
// effort with max_tokens (Z.ai bounds reasoning with it); the valuation
// profile reads the body without them. Another connection keeps refusing
// them, and a malformed setting still refuses on Z.ai.
func TestZAIThinkingAndToolStreamUnderBudgets(t *testing.T) {
	const thinking = `{"model":"public","max_tokens":64,"thinking":{"type":"disabled","clear_thinking":true},"tool_stream":true,"stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`
	const effort = `{"model":"public","max_tokens":64,"reasoning_effort":"low","messages":[{"role":"user","content":"hi"}]}`
	s := fixture(t, "https://api.z.ai/api/paas/v4")
	c, m := s.base, &s.base.Models[0]
	c.Features["quota_streaming"], c.Features["stream_usage"] = true, true
	c.Providers[0].Preset = "zai"
	for _, body := range []string{thinking, effort} {
		if a, reason := quotaProfile(c, m, "chat", []byte(body)); reason != "" || a.OutputTokens != 64 {
			t.Fatalf("zai refused %s: %q", body, reason)
		}
	}
	for body, want := range map[string]string{
		strings.Replace(thinking, `"disabled"`, `"auto"`, 1):                       "unsupported_parameter",
		strings.Replace(thinking, `"clear_thinking":true`, `"budget_tokens":9`, 1): "unsupported_parameter",
		strings.Replace(thinking, `"tool_stream":true`, `"tool_stream":"yes"`, 1):  "unsupported_parameter",
	} {
		if _, reason := quotaProfile(c, m, "chat", []byte(body)); reason != want {
			t.Fatalf("zai %s: %q, want %q", body, reason, want)
		}
	}
	c.Providers[0].Preset = ""
	if _, reason := quotaProfile(c, m, "chat", []byte(thinking)); reason != "unsupported_parameter" {
		t.Fatalf("thinking admitted off Z.ai: %q", reason)
	}
	if _, reason := quotaProfile(c, m, "chat", []byte(effort)); reason != "reasoning_requires_max_completion_tokens" {
		t.Fatalf("effort with max_tokens admitted off Z.ai: %q", reason)
	}
	if reason := valuationRequestProfile("chat", []byte(thinking), false); reason == "" {
		t.Fatal("the valuation profile no longer refuses thinking by itself")
	}
	if reason := valuationRequestProfile("chat", zaiValuationPayload([]byte(thinking)), false); reason != "" {
		t.Fatalf("Z.ai body not valued: %q", reason)
	}
	bad := strings.Replace(thinking, `"disabled"`, `"auto"`, 1)
	if reason := valuationRequestProfile("chat", zaiValuationPayload([]byte(bad)), false); reason == "" {
		t.Fatal("malformed thinking valued")
	}
}
