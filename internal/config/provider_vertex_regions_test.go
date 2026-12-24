package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The us and eu multi-region endpoints serve their own location
// only, on their own host.
func TestVertexMultiRegionHosts(t *testing.T) {
	valid := map[string]string{
		"us": `{id: v, protocol: gemini, base_url: "https://aiplatform.us.rep.googleapis.com/v1/projects/lab-project/locations/us/publishers/google", auth: {type: gcp_adc}}`,
		"eu": `{id: v, preset: vertex_ai, base_url: "https://aiplatform.eu.rep.googleapis.com/v1/projects/lab-project/locations/eu/publishers/google"}`,
	}
	for name, provider := range valid {
		if err := loadVertexYAML(t, provider, "chat", "gemini-3.5-flash-lite"); err != nil {
			t.Errorf("%s rejected: %v", name, err)
		}
	}
	invalid := map[string]string{
		"us on a prefixed host":    `{id: v, protocol: gemini, base_url: "https://us-aiplatform.googleapis.com/v1/projects/lab-project/locations/us/publishers/google", auth: {type: gcp_adc}}`,
		"region on a multi-region": `{id: v, protocol: gemini, base_url: "https://aiplatform.us.rep.googleapis.com/v1/projects/lab-project/locations/us-central1/publishers/google", auth: {type: gcp_adc}}`,
		"eu on the us host":        `{id: v, protocol: gemini, base_url: "https://aiplatform.us.rep.googleapis.com/v1/projects/lab-project/locations/eu/publishers/google", auth: {type: gcp_adc}}`,
		"another rep multi-region": `{id: v, protocol: gemini, base_url: "https://aiplatform.asia.rep.googleapis.com/v1/projects/lab-project/locations/asia/publishers/google", auth: {type: gcp_adc}}`,
		"adc to a lookalike rep":   `{id: v, protocol: openai, base_url: "https://aiplatform.us.rep.googleapis.com.example.com/v1", auth: {type: gcp_adc}}`,
	}
	for name, provider := range invalid {
		if err := loadVertexYAML(t, provider, "chat", "gemini-3.5-flash-lite"); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	for location, host := range map[string]string{"global": "aiplatform.googleapis.com", "us": "aiplatform.us.rep.googleapis.com", "eu": "aiplatform.eu.rep.googleapis.com", "us-central1": "us-central1-aiplatform.googleapis.com"} {
		if got := VertexLocationHost(location); got != host {
			t.Errorf("%s: %s", location, got)
		}
	}
}

// Priority_paygo is a Gemini on Vertex AI setting at the
// locations that serve Priority PayGo, checked with the flag off too.
func TestPriorityPayGoValidation(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "k")
	vertex := func(host, location, mode string) string {
		return `{id: v, protocol: gemini, base_url: "https://` + host + `/v1/projects/lab-project/locations/` + location + `/publishers/google", auth: {type: gcp_adc}, priority_paygo: ` + mode + `}`
	}
	valid := map[string]string{
		"global on":          vertex("aiplatform.googleapis.com", "global", "on"),
		"us on":              vertex("aiplatform.us.rep.googleapis.com", "us", "on"),
		"eu provisioned":     vertex("aiplatform.eu.rep.googleapis.com", "eu", "provisioned_first"),
		"regional off":       vertex("us-central1-aiplatform.googleapis.com", "us-central1", "off"),
		"gemini api omitted": `{id: v, preset: gemini}`,
	}
	for name, provider := range valid {
		if err := loadVertexYAML(t, provider, "chat", "gemini-3.5-flash-lite"); err != nil {
			t.Errorf("%s rejected: %v", name, err)
		}
	}
	invalid := map[string]string{
		"regional":     vertex("us-central1-aiplatform.googleapis.com", "us-central1", "on"),
		"unknown mode": vertex("aiplatform.googleapis.com", "global", "always"),
		"gemini api":   `{id: v, preset: gemini, priority_paygo: on}`,
		"openai":       `{id: v, protocol: openai, base_url: "https://us-central1-aiplatform.googleapis.com/v1/projects/lab-project/locations/us-central1/endpoints/openapi", auth: {type: gcp_adc}, priority_paygo: on}`,
	}
	for name, provider := range invalid {
		err := loadVertexYAML(t, provider, "chat", "gemini-3.5-flash-lite")
		if err == nil || !strings.Contains(err.Error(), "priority_paygo") && !strings.Contains(err.Error(), "Priority PayGo") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := (Provider{}).PriorityPayGoMode(); got != PriorityPayGoOff {
		t.Errorf("default mode %q", got)
	}
}

func loadVertexBatchYAML(t *testing.T, provider, model string) error {
	t.Helper()
	fixtureValidationDatabase(t)
	yaml := `version: 1
listen: ":8080"
features: {chat_completions: true, batches: true, provider_batches: true}
providers:
  - ` + provider + `
models:
  - id: m
    capabilities: [chat]
    batch: provider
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

// Partner and open models batch on Vertex AI's OpenAI-compatible
// endpoint, in a region, with Cloud Storage; never as an OpenAI Batch API.
func TestVertexPartnerBatchValidation(t *testing.T) {
	storage := `batch: {input_uri: "gs://b/in", output_uri: "gs://b/out"}`
	openapi := func(host, location string) string {
		return `{id: v, preset: vertex_openai, base_url: "https://` + host + `/v1/projects/lab-project/locations/` + location + `/endpoints/openapi", ` + storage + `}`
	}
	regional := openapi("us-central1-aiplatform.googleapis.com", "us-central1")
	if err := loadVertexBatchYAML(t, regional, "openai/gpt-oss-120b-maas"); err != nil {
		t.Fatalf("partner batch rejected: %v", err)
	}
	if err := loadVertexBatchYAML(t, regional, "meta/llama-3.3-70b-instruct-maas"); err != nil {
		t.Fatalf("llama batch rejected: %v", err)
	}
	gemini := `{id: v, preset: vertex_ai, base_url: "https://us-central1-aiplatform.googleapis.com/v1/projects/lab-project/locations/us-central1/publishers/google", ` + storage + `}`
	for name, c := range map[string]struct{ provider, model, want string }{
		"global":            {openapi("aiplatform.googleapis.com", "global"), "openai/gpt-oss-120b-maas", "in a region"},
		"us multi-region":   {openapi("aiplatform.us.rep.googleapis.com", "us"), "openai/gpt-oss-120b-maas", "in a region"},
		"host mismatch":     {openapi("us-east5-aiplatform.googleapis.com", "us-central1"), "openai/gpt-oss-120b-maas", "is served by"},
		"no storage":        {`{id: v, preset: vertex_openai, base_url: "https://us-central1-aiplatform.googleapis.com/v1/projects/lab-project/locations/us-central1/endpoints/openapi"}`, "openai/gpt-oss-120b-maas", "needs batch storage"},
		"google model":      {regional, "google/gemini-3.5-flash-lite", "partner or open model"},
		"bare model":        {regional, "gpt-oss-120b-maas", "partner or open model"},
		"partner on gemini": {gemini, "meta/llama-3.3-70b-instruct-maas", "endpoints/openapi"},
		"s3 storage":        {`{id: v, preset: vertex_openai, base_url: "https://us-central1-aiplatform.googleapis.com/v1/projects/lab-project/locations/us-central1/endpoints/openapi", batch: {input_uri: "s3://b/in", output_uri: "s3://b/out"}}`, "openai/gpt-oss-120b-maas", "gs://"},
		"path in model":     {regional, "openai/../x", "partner or open model"},
	} {
		err := loadVertexBatchYAML(t, c.provider, c.model)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestVertexOpenAIDetectionAndPartnerModels(t *testing.T) {
	adc := &ProviderAuth{Type: "gcp_adc"}
	for base, want := range map[string]bool{
		"https://us-central1-aiplatform.googleapis.com/v1/projects/lab-project/locations/us-central1/endpoints/openapi": true,
		"https://aiplatform.googleapis.com/v1beta1/projects/123/locations/global/endpoints/openapi/":                    true,
		"https://aiplatform.googleapis.com/v1/projects/lab-project/locations/global/publishers/google":                  false,
		"https://api.openai.com/v1": false,
	} {
		p := Provider{Protocol: "openai", BaseURL: base, Auth: adc}
		if got := p.VertexOpenAI(); got != want {
			t.Errorf("%s: %v", base, got)
		}
		if want && p.BatchProtocol() != "vertex_openai" {
			t.Errorf("%s: batch protocol %q", base, p.BatchProtocol())
		}
	}
	if (Provider{Protocol: "openai", BaseURL: "https://api.openai.com/v1"}).BatchProtocol() != "openai" {
		t.Error("OpenAI lost its batch API")
	}
	for name, want := range map[string][2]string{"openai/gpt-oss-120b-maas": {"openai", "gpt-oss-120b-maas"}, "meta/llama-4-maverick-17b-128e-instruct-maas": {"meta", "llama-4-maverick-17b-128e-instruct-maas"}, "qwen/qwen3-235b-a22b-instruct-2507-maas": {"qwen", "qwen3-235b-a22b-instruct-2507-maas"}} {
		publisher, id, ok := VertexPartnerModel(name)
		if !ok || publisher != want[0] || id != want[1] {
			t.Errorf("%s: %s %s %v", name, publisher, id, ok)
		}
	}
	for _, name := range []string{"google/gemini-3.5-flash-lite", "gpt-oss", "a/b/c", "Meta/llama", "/x", "openai/"} {
		if _, _, ok := VertexPartnerModel(name); ok {
			t.Errorf("%s accepted", name)
		}
	}
}
