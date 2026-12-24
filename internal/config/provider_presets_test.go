package config

import (
	"net/url"
	"strings"
	"testing"
)

func TestProviderPresetsAreWellFormed(t *testing.T) {
	if len(providerPresets) < 60 {
		t.Fatal("presets", len(providerPresets))
	}
	for id, p := range providerPresets {
		u, err := url.Parse(strings.NewReplacer("{resource}", "r", "{region}", "us-east-1", "{project}", "p", "{account}", "a", "{workspace}", "w").Replace(p.BaseURL))
		if err != nil || u.Host == "" || (u.Scheme != "https" && !p.Local) || p.ID != id || p.Name == "" {
			t.Errorf("preset %s: bad base url or identity", id)
		}
		if p.Protocol != "openai" && p.Protocol != "anthropic" && p.Protocol != "gemini" && p.Protocol != "bedrock" && p.Protocol != "systemone" && p.Protocol != "cohere" && p.Protocol != "elevenlabs" && p.Protocol != "deepgram" && p.Protocol != "stability" && p.Protocol != "replicate" && p.Protocol != "fal" && p.Protocol != "bfl" && p.Protocol != "polly" && p.Protocol != "azure_speech" && p.Protocol != "watsonx" && p.Protocol != "sap_ai_core" && p.Protocol != "triton" {
			t.Errorf("preset %s: protocol", id)
		}
		if !p.Local && p.Auth == nil && p.KeyEnv == "" {
			t.Errorf("preset %s: no credential", id)
		}
	}
}

func TestApplyPreset(t *testing.T) {
	p := Provider{ID: "g", Preset: "groq"}
	if err := ApplyPreset(&p); err != nil || p.BaseURL != "https://api.groq.com/openai/v1" || p.Protocol != "openai" || p.APIKeyEnv != "GROQ_API_KEY" {
		t.Fatal(p, err)
	}
	b := Provider{ID: "b", Preset: "bedrock_openai", BaseURL: "https://bedrock-runtime.eu-west-1.amazonaws.com/openai/v1"}
	if err := ApplyPreset(&b); err != nil || b.Auth == nil || b.Auth.Region != "eu-west-1" || b.APIKeyEnv != "" {
		t.Fatal("bedrock region from endpoint", b.Auth, err)
	}
	if err := ApplyPreset(&Provider{ID: "a", Preset: "azure_openai"}); err == nil {
		t.Fatal("template preset without base_url")
	}
	if err := ApplyPreset(&Provider{ID: "x", Preset: "groq", Protocol: "anthropic"}); err == nil {
		t.Fatal("protocol conflict")
	}
	if err := ApplyPreset(&Provider{ID: "x", Preset: "nope"}); err == nil {
		t.Fatal("unknown preset")
	}
	o := Provider{ID: "o", Preset: "ollama"}
	if err := ApplyPreset(&o); err != nil || o.AuthType() != "none" || o.UsesStaticSecret() {
		t.Fatal("local preset", o, err)
	}
}

// The native Cohere protocol takes chat, embeddings or rerank,
// one per alias; adds Messages, Responses and GenerateContent
// through the canonical chat format.
func TestCohereProtocolCapabilities(t *testing.T) {
	t.Setenv("COHERE_API_KEY", "test-key")
	base := func(capabilities ...string) *Config {
		return &Config{Version: 1, Features: map[string]bool{}, Keys: fixtureKeys(Key{ID: "k", Principal: "p", Kind: "service_account", SHA256: strings.Repeat("a", 64), AllowedModels: []string{"m"}, Scopes: []string{"route:*"}}), Providers: []Provider{{ID: "co", Protocol: "cohere", BaseURL: "https://api.cohere.com/v2", APIKeyEnv: "COHERE_API_KEY"}},
			Models: []Model{{ID: "m", Capabilities: capabilities, Targets: []Target{{Provider: "co", Model: "command-a-03-2025"}}}}}
	}
	for _, ok := range [][]string{nil, {"chat"}, {"embeddings"}, {"messages"}, {"responses"}, {"generate_content"}} {
		if err := base(ok...).Validate(); err != nil {
			t.Fatalf("%v: %v", ok, err)
		}
	}
	for _, bad := range [][]string{{"chat", "embeddings"}, {"messages", "chat"}, {"moderations"}} {
		if err := base(bad...).Validate(); err == nil || !strings.Contains(err.Error(), "incompatible protocol") {
			t.Fatalf("%v accepted: %v", bad, err)
		}
	}
}

// The two Ark regions that serve the Seedream image models, each with
// its documented base URL and the key the provider's own SDK reads.
func TestArkPresetsForSeedreamImages(t *testing.T) {
	for id, base := range map[string]string{
		"volcengine": "https://ark.cn-beijing.volces.com/api/v3",
		"byteplus":   "https://ark.ap-southeast.bytepluses.com/api/v3",
	} {
		p := Provider{ID: "ark", Preset: id}
		if err := ApplyPreset(&p); err != nil || p.Protocol != "openai" || p.BaseURL != base || p.APIKeyEnv != "ARK_API_KEY" || p.AuthType() != "bearer" {
			t.Fatalf("%s: %+v %v", id, p, err)
		}
	}
}
