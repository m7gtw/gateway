package config

import "testing"

func TestLegacyFeatureDefaultsKeepExplicitFalseAndOrigins(t *testing.T) {
	for _, raw := range []string{"version: 1", "features: {docs_site: false, model_test: true}", "features:\n  <<: {docs_site: true, emergency_stop: false}\n  docs_site: false\n"} {
		c, err := decodeConfig([]byte(raw), true)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"emergency_stop", "model_test", "provider_presets", "wildcard_aliases", "docs_site"} {
			if c.DeclaredFeatures[id] {
				if c.FeatureOn(id) != c.Features[id] {
					t.Fatal("explicit state changed")
				}
			} else if !c.FeatureOn(id) || !c.Features[id] {
				t.Fatal("legacy default not preserved")
			}
		}
		if c.FeatureOn("chat_completions") {
			t.Fatal("other omitted features activated")
		}
		if c.DeclaredFeatures["docs_site"] && c.FeatureOn("docs_site") {
			t.Fatal("merged explicitfalse lost")
		}
	}
	if !(&Config{}).FeatureOn("docs_site") {
		t.Fatal("factory lost legacy default")
	}
}
