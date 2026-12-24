package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadVertexYAML(t *testing.T, provider, capability, model string) error {
	t.Helper()
	fixtureValidationDatabase(t)
	yaml := `version: 1
listen: ":8080"
features: {embeddings: true, chat_completions: true}
providers:
  - ` + provider + `
models:
  - id: m
    capabilities: [` + capability + `]
    targets: [{provider: v, model: "` + model + `"}]
keys:
  - {id: k, principal: app, team: platform, kind: service_account, sha256: "` + strings.Repeat("a", 64) + `", allowed_models: [m], scopes: ["route:*"]}
`
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	return err
}

// Gemini on Vertex AI: the publisher path only on the Vertex host of the same
// location, only with a Google token; the Gemini API stays an API-key host.
func TestVertexGeminiProviderValidation(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "k")
	valid := map[string]string{
		"preset regional": `{id: v, preset: vertex_ai, base_url: "https://us-central1-aiplatform.googleapis.com/v1/projects/lab-project/locations/us-central1/publishers/google"}`,
		"global":          `{id: v, protocol: gemini, base_url: "https://aiplatform.googleapis.com/v1/projects/lab-project/locations/global/publishers/google", auth: {type: gcp_adc}}`,
		"v1beta1 number":  `{id: v, protocol: gemini, base_url: "https://europe-west4-aiplatform.googleapis.com/v1beta1/projects/123456789/locations/europe-west4/publishers/google/", auth: {type: gcp_adc}}`,
		"gemini api key":  `{id: v, preset: gemini}`,
	}
	for name, provider := range valid {
		if err := loadVertexYAML(t, provider, "chat", "gemini-3.5-flash-lite"); err != nil {
			t.Errorf("%s rejected: %v", name, err)
		}
	}
	invalid := map[string]string{
		"location mismatch":   `{id: v, protocol: gemini, base_url: "https://us-east1-aiplatform.googleapis.com/v1/projects/lab-project/locations/us-central1/publishers/google", auth: {type: gcp_adc}}`,
		"global on regional":  `{id: v, protocol: gemini, base_url: "https://us-central1-aiplatform.googleapis.com/v1/projects/lab-project/locations/global/publishers/google", auth: {type: gcp_adc}}`,
		"api key to vertex":   `{id: v, protocol: gemini, api_key_env: GEMINI_API_KEY, base_url: "https://aiplatform.googleapis.com/v1/projects/lab-project/locations/global/publishers/google"}`,
		"publisher elsewhere": `{id: v, protocol: gemini, api_key_env: GEMINI_API_KEY, base_url: "https://vertex.example.com/v1/projects/lab-project/locations/global/publishers/google"}`,
		"vertex host no path": `{id: v, protocol: gemini, base_url: "https://aiplatform.googleapis.com/v1", auth: {type: gcp_adc}}`,
		"other publisher":     `{id: v, protocol: gemini, base_url: "https://aiplatform.googleapis.com/v1/projects/lab-project/locations/global/publishers/anthropic", auth: {type: gcp_adc}}`,
		"adc to gemini api":   `{id: v, protocol: gemini, base_url: "https://generativelanguage.googleapis.com", auth: {type: gcp_adc}}`,
		"plain http":          `{id: v, protocol: gemini, base_url: "http://aiplatform.googleapis.com/v1/projects/lab-project/locations/global/publishers/google", auth: {type: gcp_adc}}`,
		"preset no base_url":  `{id: v, preset: vertex_ai}`,
	}
	for name, provider := range invalid {
		if err := loadVertexYAML(t, provider, "chat", "gemini-3.5-flash-lite"); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// Embeddings ride :predict, which only Vertex has; the Gemini API alias
// keeps chat or GenerateContent.
func TestVertexEmbeddingAliasValidation(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "k")
	vertex := `{id: v, preset: vertex_ai, base_url: "https://aiplatform.googleapis.com/v1/projects/lab-project/locations/global/publishers/google"}`
	if err := loadVertexYAML(t, vertex, "embeddings", "gemini-embedding-001"); err != nil {
		t.Fatalf("vertex embeddings rejected: %v", err)
	}
	if err := loadVertexYAML(t, vertex, "embeddings, chat", "gemini-embedding-001"); err == nil {
		t.Fatal("embeddings mixed with chat accepted")
	}
	if err := loadVertexYAML(t, `{id: v, preset: gemini}`, "embeddings", "gemini-embedding-001"); err == nil {
		t.Fatal("embeddings on the Gemini API accepted")
	}
	if err := loadVertexYAML(t, vertex, "embeddings", "../models/x"); err == nil {
		t.Fatal("unsafe model segment accepted")
	}
}

func TestVertexGeminiDetection(t *testing.T) {
	for base, want := range map[string]bool{
		"https://aiplatform.googleapis.com/v1/projects/lab-project/locations/global/publishers/google": true,
		"https://generativelanguage.googleapis.com/v1beta":                                             false,
		"https://aiplatform.googleapis.com/v1/projects/lab-project/locations/global/endpoints/openapi": false,
	} {
		if got := (Provider{Protocol: "gemini", BaseURL: base}).VertexGemini(); got != want {
			t.Errorf("%s: %v", base, got)
		}
	}
	if (Provider{Protocol: "openai", BaseURL: "https://aiplatform.googleapis.com/v1/projects/lab-project/locations/global/publishers/google"}).VertexGemini() {
		t.Error("openai protocol detected as Vertex Gemini")
	}
}
