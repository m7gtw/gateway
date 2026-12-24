package config

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestInferenceFlagRegistryCoversCapabilitiesAndDefaultsClosed(t *testing.T) {
	if len(InferenceCapabilityFlags) != len(Capabilities) {
		t.Fatal("capability flag registry diverges from validation")
	}
	for capability := range Capabilities {
		flag, exists := InferenceCapabilityFlags[capability]
		if !exists || !KnownFeature(flag) || !RuntimeMutableFeature(flag) {
			t.Fatalf("capability %s lacks a runtime flag", capability)
		}
		if InferenceEnabled(nil, capability) || InferenceEnabled(map[string]bool{}, capability) || InferenceEnabled(map[string]bool{flag: false}, capability) {
			t.Fatalf("omitted/disabled flag enabled %s", capability)
		}
		if !InferenceEnabled(map[string]bool{flag: true}, capability) {
			t.Fatalf("enabled flag not honored %s", capability)
		}
	}
	if InferenceEnabled(map[string]bool{"future": true}, "future") {
		t.Fatal("unknown capability must fail closed")
	}
}

func TestDisabledInferencePreservesLatentConfiguration(t *testing.T) {
	h := sha256.Sum256([]byte("test-client-secret"))
	t.Setenv("TEST_LATENT_PROVIDER_SECRET", "secret")
	c := &Config{Version: 1, Features: map[string]bool{}, Keys: fixtureKeys(Key{ID: "test", Principal: "app", Kind: "virtual", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"latent"}, Scopes: []string{"route:embeddings"}}), Providers: []Provider{{ID: "example", Protocol: "openai", BaseURL: "https://example.org/v1", APIKeyEnv: "TEST_LATENT_PROVIDER_SECRET"}}, Models: []Model{{ID: "latent", Capabilities: []string{"embeddings"}, Targets: []Target{{Provider: "example", Model: "upstream-embedding"}}}}}
	if err := c.Validate(); err != nil {
		t.Fatalf("disabled capability must remain valid configuration: %v", err)
	}
	c.Models[0].Capabilities = []string{"invented"}
	if c.Validate() == nil {
		t.Fatal("disabled routes must not bypass snapshot validation")
	}
}
