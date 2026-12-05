package gateway

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// TestRealAdaptiveThinking sends one Chat Completions request with a
// low reasoning_effort through the gateway to the real Claude model named
// by GATEWAY_POLICY_REAL, on a target with thinking_mode: adaptive, and then
// the same request on the default budget shape, which the models without
// a token budget refuse unbilled. It never runs in the gate: it needs that
// variable and ANTHROPIC_API_KEY. It logs statuses, the error type and the
// usage counters, never content or a credential.
func TestRealAdaptiveThinking(t *testing.T) {
	model := os.Getenv("GATEWAY_POLICY_REAL")
	if model == "" || os.Getenv("ANTHROPIC_API_KEY") == "" {
		t.Skip("set GATEWAY_POLICY_REAL to a Claude model and ANTHROPIC_API_KEY to call the real API (costs money)")
	}
	s, _ := policyFixture(t)
	c := s.config.Load()
	c.Providers = append(c.Providers, config.Provider{ID: "claude", Protocol: "anthropic", BaseURL: "https://api.anthropic.com/v1", APIKeyEnv: "ANTHROPIC_API_KEY"})
	c.Models[0].Capabilities = []string{"chat"}
	c.Models[0].Targets = []config.Target{{Provider: "claude", Model: model, ThinkingMode: config.ThinkingModeAdaptive}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	const body = `{"model":"public","max_tokens":256,"reasoning_effort":"low","messages":[{"role":"user","content":"Reply with the single word OK."}]}`
	got := chatRequest(s, body)
	var answer struct {
		Model   string `json:"model"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage json.RawMessage `json:"usage"`
		Error struct {
			Type string `json:"type"`
			Code any    `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(got.Body.Bytes(), &answer)
	if got.Code != 200 || len(answer.Choices) != 1 {
		t.Fatalf("adaptive: status %d, error type %q code %v", got.Code, answer.Error.Type, answer.Error.Code)
	}
	t.Logf("adaptive: status 200, model %q, finish %q, answer of %d bytes, usage %s", answer.Model, answer.Choices[0].FinishReason, len(answer.Choices[0].Message.Content), answer.Usage)

	// The default shape on the same model: thinking {type: enabled,
	// budget_tokens}. A refusal bills nothing.
	c.Models[0].Targets[0].ThinkingMode = ""
	budget := chatRequest(s, `{"model":"public","max_tokens":2048,"reasoning_effort":"low","messages":[{"role":"user","content":"Reply with the single word OK."}]}`)
	answer.Error.Type, answer.Error.Code = "", nil
	_ = json.Unmarshal(budget.Body.Bytes(), &answer)
	t.Logf("budget shape on the same model: status %d, error type %q code %v", budget.Code, answer.Error.Type, answer.Error.Code)
}
