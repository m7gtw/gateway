package config

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// The public evals API is part of evals, and its key scopes are
// team-scoped, so team policies may list them.
func TestEvalsPublicAPIFlagAndPolicyScopes(t *testing.T) {
	t.Setenv("TEST_EVALS_PUBLIC_KEY", "secret")
	h := sha256.Sum256([]byte("a-long-random-token"))
	c := &Config{Version: 1, Keys: []Key{{ID: "k", Principal: "app", Kind: "virtual", Team: "platform", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"known"}}}, Providers: []Provider{{ID: "p", Protocol: "openai", BaseURL: "https://example.org/v1", APIKeyEnv: "TEST_EVALS_PUBLIC_KEY"}}, Models: []Model{{ID: "known", Targets: []Target{{Provider: "p", Model: "model"}}}}}
	c.TeamPolicies = []TeamPolicy{{Team: "platform", AllowedModels: []string{"known"}, Scopes: []string{"evals:read", "evals:write", "scores:write"}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.TeamPolicies[0].Scopes = []string{"evals:admin"}
	if err := c.Validate(); err == nil {
		t.Fatal("unknown evals scope accepted in a team policy")
	}
	c.TeamPolicies = nil
	c.Features = map[string]bool{"evals_public_api": true}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "evals_public_api requires evals") {
		t.Fatal("evals_public_api without evals", err)
	}
	if !KnownFeature("evals_public_api") || !RuntimeMutableFeature("evals_public_api") {
		t.Fatal("flag registration")
	}
}
