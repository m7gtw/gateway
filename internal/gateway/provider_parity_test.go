package gateway

import (
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// A generated preset is priced from the cost map under the map's own
// provider key, with no hand mapping.
func TestGeneratedPresetPricingUsesCostMapKey(t *testing.T) {
	preset, ok := config.LookupProviderPreset("nano_gpt")
	if !ok {
		t.Fatal("generated preset nano_gpt missing")
	}
	c := &config.Config{Features: map[string]bool{"price_source_cost_map": true}}
	refs := pricingSources(c, config.Provider{ID: "n", Preset: "nano_gpt", Protocol: "openai", BaseURL: preset.BaseURL})
	if len(refs) != 1 || refs[0].Source != "cost_map" || refs[0].Provider != "nano-gpt" {
		t.Fatalf("refs %+v", refs)
	}
	// A base_url moved off the official host is a custom connection.
	if refs := pricingSources(c, config.Provider{ID: "n", Preset: "nano_gpt", Protocol: "openai", BaseURL: "https://proxy.example.com/v1"}); len(refs) != 0 {
		t.Fatalf("custom host priced: %+v", refs)
	}
}
