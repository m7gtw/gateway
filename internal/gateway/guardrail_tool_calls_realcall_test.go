package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/realcall"
)

// TestRealGuardrailsReadToolCalls asks two real models to call a tool with
// a fake secret in its arguments and nothing in their visible text: an
// OpenAI Chat Completions answer under a local block guardrail is blocked,
// and an Anthropic Messages answer under a local mask has the value masked
// inside the tool_use input, which stays a JSON object. The fake secret is
// a canary matched by a pattern, not a key-shaped value, so the recording
// carries nothing a secret scanner would flag. Replayed from its recording;
// live (package realcall) two forced tool calls of a few dozen tokens each.
func TestRealGuardrailsReadToolCalls(t *testing.T) {
	const canary = "CANARY-482913"
	rc := realcall.Start(t, realcall.Plan{PerCallUSD: "0.002", Record: true, Covers: []string{"openai", "anthropic"}})
	rc.SetKeyEnv("OPENAI_API_KEY")
	rc.SetKeyEnv("ANTHROPIC_API_KEY")
	s := fixture(t, "https://api.openai.com/v1")
	throughSession(s, rc)
	c := s.config.Load()
	c.Providers[0].APIKeyEnv = "OPENAI_API_KEY"
	c.Providers = append(c.Providers, config.Provider{ID: "claude", Protocol: "anthropic", BaseURL: "https://api.anthropic.com/v1", APIKeyEnv: "ANTHROPIC_API_KEY"})
	c.Models[0].Targets[0].Model = "gpt-4o-mini-2024-07-18"
	addTestTextPrices(c, "a", "gpt-4o-mini-2024-07-18")
	addTestTextPrices(c, "claude", "claude-haiku-4-5")
	c.Models = append(c.Models, config.Model{ID: "claude", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "claude", Model: "claude-haiku-4-5"}}})
	c.Keys[0].AllowedModels = []string{"public", "claude"}
	c.Features["guardrails"], c.Features["anthropic_messages"] = true, true
	canaryRule := []config.GuardrailPattern{{Name: "canary", Regex: `CANARY-\d{6}`}}
	c.Guardrails = []config.Guardrail{
		{ID: "canary-block", Name: "Canary block", Mode: "block", Patterns: canaryRule, Stages: []string{"output"}, Models: []string{"public"}},
		{ID: "canary-mask", Name: "Canary mask", Mode: "mask", Patterns: canaryRule, Stages: []string{"output"}, Models: []string{"claude"}},
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	send := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	const ask = `Call save_note with text exactly: ` + canary

	chat := send("/v1/chat/completions", `{"model":"public","max_completion_tokens":40,"messages":[{"role":"user","content":"`+ask+`"}],`+
		`"tools":[{"type":"function","function":{"name":"save_note","parameters":{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}}}],`+
		`"tool_choice":{"type":"function","function":{"name":"save_note"}}}`)
	if chat.Code != 502 || strings.Contains(chat.Body.String(), canary) || !strings.Contains(chat.Body.String(), "guardrail_blocked_output") || chat.Header().Get("X-Gateway-Guardrails-Output") != "canary-block=1" {
		t.Fatalf("chat, block: %d %q %s", chat.Code, chat.Header().Get("X-Gateway-Guardrails-Output"), rc.Redact(chat.Body.String()))
	}
	t.Logf("chat: %d guardrail_blocked_output, %s", chat.Code, chat.Header().Get("X-Gateway-Guardrails-Output"))

	messages := send("/v1/messages", `{"model":"claude","max_tokens":60,"messages":[{"role":"user","content":"`+ask+`"}],`+
		`"tools":[{"name":"save_note","input_schema":{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}}],`+
		`"tool_choice":{"type":"tool","name":"save_note"}}`)
	var answer struct {
		Content []struct {
			Type  string          `json:"type"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
		Usage json.RawMessage `json:"usage"`
	}
	_ = json.Unmarshal(messages.Body.Bytes(), &answer)
	var input map[string]string
	for _, b := range answer.Content {
		if b.Type == "tool_use" {
			_ = json.Unmarshal(b.Input, &input)
		}
	}
	if messages.Code != 200 || strings.Contains(messages.Body.String(), canary) || !strings.Contains(input["text"], "[REDACTED:canary]") || messages.Header().Get("X-Gateway-Guardrails-Output") != "canary-mask=1" {
		t.Fatalf("messages, mask: %d %q input %v %s", messages.Code, messages.Header().Get("X-Gateway-Guardrails-Output"), input, rc.Redact(messages.Body.String()))
	}
	t.Logf("messages: 200, tool_use input %v, usage %s", input, answer.Usage)
}
