package config

import "testing"

// An Anthropic alias serves its native Messages route or, translated, Chat
// Completions, Responses or GenerateContent; one alias
// never mixes them.
func TestAnthropicAliasCapabilities(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "k")
	provider := `{id: v, preset: anthropic}`
	for _, capability := range []string{"chat", "messages", "responses", "generate_content"} {
		if err := loadVertexYAML(t, provider, capability, "claude-haiku-4-5"); err != nil {
			t.Errorf("%s rejected: %v", capability, err)
		}
	}
	for _, capability := range []string{"chat, messages", "messages, responses", "embeddings", ""} {
		if err := loadVertexYAML(t, provider, capability, "claude-haiku-4-5"); err == nil {
			t.Errorf("%q accepted", capability)
		}
	}
}
