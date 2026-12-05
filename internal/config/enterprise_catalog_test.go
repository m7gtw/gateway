package config

import "testing"

func TestEnterpriseBuildCatalogEmptyDefaultAndStrictClassification(t *testing.T) {
	c, err := CompiledEnterpriseCatalog()
	if err != nil || len(c.Features) != 0 {
		t.Fatal("default chooses a commercial cutoff", err)
	}
	c, err = ParseEnterpriseCatalog([]byte(`{"version":1,"features":{"prompt_management":["prompts:manage"]}}`))
	if err != nil || !c.Protects("prompts:manage") || c.Protects("prompts:read") {
		t.Fatal("incorrect write boundary", err)
	}
	for _, raw := range []string{`{"version":1,"features":{"unknown":["prompts:manage"]}}`, `{"version":1,"features":{"license_management":["entitlements:manage"]}}`, `{"version":1,"features":{"prompt_management":["prompts:read"]}}`, `{"version":1,"features":{"prompt_management":["prompts:manage","prompts:manage"]}}`, `{"version":1,"features":{},"features":{}}`, `{"version":1,"features":{"prompt_management":["prompts:manage"]},"runtime_trust":"x"}`} {
		if _, err = ParseEnterpriseCatalog([]byte(raw)); err == nil {
			t.Fatal("invalid catalog accepted")
		}
	}
	if !KnownFeature("enterprise_trial") || RuntimeMutableFeature("enterprise_trial") {
		t.Fatal("trial boot flag")
	}
	trial := Config{Features: map[string]bool{"enterprise_trial": true}}
	if trial.ValidateLicense() == nil {
		t.Fatal("missing storage/parent accepted")
	}
}
