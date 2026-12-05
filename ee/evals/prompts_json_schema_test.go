package evals

import (
	"encoding/json"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestPromptJSONSchemaEvalDispatcherAndAdminRawInput(t *testing.T) {
	p := typedManagedPrompt(t)
	if out, err := runMessages(&p, []byte(`{"name":"hi","count":2,"extra":false}`)); err != nil || out[0]["content"] != "Hello hi; count=2; optional=false" {
		t.Fatal("eval bypassed typed dispatcher", out, err)
	}
	if _, err := runMessages(&p, []byte(`{"name":"hi","count":0.10000000000000001}`)); err == nil {
		t.Fatal("eval rounded numeric input")
	}
}

// typedManagedPrompt is a managed prompt whose input is a JSON Schema.
func typedManagedPrompt(t *testing.T) config.PromptDefinition {
	t.Helper()
	p := config.PromptDefinition{ID: "support", Team: "platform", Name: "Support", SchemaProfile: config.PromptJSONSchemaProfile,
		Messages: []config.PromptMessage{{Role: "user", Content: "Hello {{name}}; count={{count}}; optional={{extra}}"}}}
	if err := json.Unmarshal([]byte(`{"type":"object","additionalProperties":false,"properties":{"name":{"type":"string","minLength":1,"maxLength":100},"count":{"type":"integer","minimum":0,"maximum":100},"extra":{"type":["boolean","null"]}},"required":["name","count"]}`), &p.InputSchema); err != nil {
		t.Fatal(err)
	}
	return p
}
