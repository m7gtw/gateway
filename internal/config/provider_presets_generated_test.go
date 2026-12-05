package config

import (
	"net/url"
	"testing"
)

func TestGeneratedPresetsAreSafeAndNeverShadowCurated(t *testing.T) {
	if len(generatedPresets) < 20 {
		t.Fatalf("only %d generated presets; was the generator run?", len(generatedPresets))
	}
	seen := map[string]bool{}
	for _, p := range generatedPresets {
		u, err := url.Parse(p.BaseURL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || p.Protocol != "openai" || !networkEnvName.MatchString(p.KeyEnv) {
			t.Fatalf("unsafe generated preset %+v", p)
		}
		if seen[p.ID] {
			t.Fatalf("duplicate generated preset %s", p.ID)
		}
		seen[p.ID] = true
		got, ok := LookupProviderPreset(p.ID)
		if !ok {
			t.Fatalf("generated preset %s not registered", p.ID)
		}
		// When a hand-written preset exists with the same ID, it is the one
		// served; otherwise the generated one is.
		if got.BaseURL != p.BaseURL && got.Name == p.Name {
			t.Fatalf("preset %s resolved inconsistently", p.ID)
		}
	}
	// Each generated preset names its cost-map provider, so the
	// automatic price catalog needs no hand mapping; curated ones do not
	// borrow it.
	for _, p := range generatedPresets {
		if generatedCostMapProviders[p.ID] == "" {
			t.Fatalf("generated preset %s has no cost-map provider", p.ID)
		}
	}
	if GeneratedCostMapProvider(generatedPresets[0].ID) == "" || GeneratedCostMapProvider("openai") != "" || GeneratedCostMapProvider("nope") != "" {
		t.Fatal("generated cost-map provider lookup")
	}
	// A provider declared with only a generated preset expands to it.
	pr := Provider{ID: "x", Preset: generatedPresets[0].ID}
	if err := ApplyPreset(&pr); err != nil || pr.BaseURL != generatedPresets[0].BaseURL || pr.Protocol != "openai" || pr.APIKeyEnv != generatedPresets[0].KeyEnv {
		t.Fatalf("apply generated preset: %v %+v", err, pr)
	}
}
