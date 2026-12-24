package gateway

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/realcall"
)

// TestRealGuardrailsOnEmbeddingsAndGenerateContent sends two real calls
// through guardrails on routes they did not read before: an OpenAI
// embeddings input under an input mask reaches the provider with the
// canary replaced (the provider answers a vector for the masked text, and
// the recording keeps the body that was sent), and a native Gemini
// GenerateContent answer under an output mask comes back with the canary
// masked inside the candidate's parts. The canary is a pattern match, not
// a key-shaped value. Replayed from its recording; live (package realcall)
// one embedding of a dozen tokens and one generation of a few dozen.
func TestRealGuardrailsOnEmbeddingsAndGenerateContent(t *testing.T) {
	const canary = "CANARY-482913"
	rc := realcall.Start(t, realcall.Plan{PerCallUSD: "0.002", Record: true, Covers: []string{"openai", "gemini"}})
	rc.SetKeyEnv("OPENAI_API_KEY")
	rc.SetKeyEnv("GEMINI_API_KEY")
	s := fixture(t, "https://api.openai.com/v1")
	throughSession(s, rc)
	c := s.config.Load()
	c.Providers[0].APIKeyEnv = "OPENAI_API_KEY"
	c.Providers = append(c.Providers, config.Provider{ID: "gem", Protocol: "gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta", APIKeyEnv: "GEMINI_API_KEY"})
	c.Models[0].Capabilities = []string{"embeddings"}
	c.Models[0].Targets[0].Model = "text-embedding-3-small"
	addTestTextPrices(c, "a", "text-embedding-3-small")
	addTestTextPrices(c, "gem", geminiPlanModel)
	c.Models = append(c.Models, config.Model{ID: "gemini-native", Capabilities: []string{"generate_content"}, Targets: []config.Target{{Provider: "gem", Model: geminiPlanModel}}})
	c.Keys[0].AllowedModels = []string{"public", "gemini-native"}
	c.Features["guardrails"], c.Features["gemini_generate_content"] = true, true
	canaryRule := []config.GuardrailPattern{{Name: "canary", Regex: `CANARY-\d{6}`}}
	c.Guardrails = []config.Guardrail{
		{ID: "canary-in", Name: "Canary in", Mode: "mask", Patterns: canaryRule, Models: []string{"public"}},
		{ID: "canary-out", Name: "Canary out", Mode: "mask", Patterns: canaryRule, Stages: []string{"output"}, Models: []string{"gemini-native"}},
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

	embedding := send("/v1/embeddings", `{"model":"public","input":"The note says `+canary+`."}`)
	if embedding.Code != 200 || embedding.Header().Get("X-Gateway-Guardrails") != "canary-in=1" || !strings.Contains(embedding.Body.String(), `"embedding"`) {
		t.Fatalf("embeddings, input mask: %d %q %.300s", embedding.Code, embedding.Header().Get("X-Gateway-Guardrails"), rc.Redact(embedding.Body.String()))
	}
	t.Logf("embeddings: 200, %s", embedding.Header().Get("X-Gateway-Guardrails"))

	generated := send("/v1beta/models/gemini-native:generateContent", `{"contents":[{"role":"user","parts":[{"text":"Reply with exactly this text and nothing else: `+canary+`"}]}],"generationConfig":{"maxOutputTokens":40}}`)
	body := generated.Body.String()
	if generated.Code != 200 || strings.Contains(body, canary) || !strings.Contains(body, "[REDACTED:canary]") || generated.Header().Get("X-Gateway-Guardrails-Output") != "canary-out=1" {
		t.Fatalf("generateContent, output mask: %d %q %.400s", generated.Code, generated.Header().Get("X-Gateway-Guardrails-Output"), rc.Redact(body))
	}
	t.Logf("generateContent: 200, %s", generated.Header().Get("X-Gateway-Guardrails-Output"))
}
