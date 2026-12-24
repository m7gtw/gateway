package config

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestPublicPromptFlagsDefaultsDependenciesAndScope(t *testing.T) {
	c, err := decodeConfig([]byte("version: 1"), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"prompt_api", "prompt_api_render"} {
		if !KnownFeature(id) || !RuntimeMutableFeature(id) || !c.FeatureOn(id) || !TenantPlanFeature(id) || featurePlanScopes[id] != "public_resource" {
			t.Fatal("incorrect public prompt flag packaging", id)
		}
	}
	for _, flags := range []map[string]bool{{"prompt_api": true}, {"prompt_api_render": true}, {"ui": true, "prompt_registry": true, "prompt_api_render": true}} {
		if ValidateEditionDependencies(flags) == nil {
			t.Fatal("missing flag prerequisite accepted")
		}
	}
	if err := ValidateEditionDependencies(map[string]bool{"ui": true, "prompt_registry": true, "prompt_api": true, "prompt_api_render": true}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_PROMPT_PROVIDER", "synthetic")
	h := sha256.Sum256([]byte("synthetic-long-bootstrap-key"))
	c = &Config{Version: 1, Keys: []Key{{ID: "key", Principal: "app", Kind: "service_account", Team: "platform", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"model"}}}, Providers: []Provider{{ID: "provider", Protocol: "openai", BaseURL: "https://example.invalid/v1", APIKeyEnv: "TEST_PROMPT_PROVIDER"}}, Models: []Model{{ID: "model", Targets: []Target{{Provider: "provider", Model: "upstream"}}}}, TeamPolicies: []TeamPolicy{{Team: "platform", AllowedModels: []string{"model"}, Scopes: []string{"prompts:read", "prompts:render"}}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.TeamPolicies[0].Scopes = []string{"prompts:write"}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "scope") {
		t.Fatal("unimplemented prompt write scope accepted", err)
	}
}
