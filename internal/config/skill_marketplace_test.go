package config

import "testing"

func TestSkillMarketplaceBaseURL(t *testing.T) {
	for _, ok := range []string{"", "https://gateway.example.com", "https://gateway.example.com/prefix/", "http://127.0.0.1:8080", "http://localhost:8080"} {
		if err := (SkillMarketplaceConfig{PublicBaseURL: ok}).Validate(); err != nil {
			t.Fatal(ok, err)
		}
	}
	for _, bad := range []string{"gateway.example.com", "http://gateway.example.com", "https://user:pw@gateway.example.com", "https://gateway.example.com/?x=1", "https://gateway.example.com/#f", "ftp://gateway.example.com", "https://"} {
		if (SkillMarketplaceConfig{PublicBaseURL: bad}).Validate() == nil {
			t.Fatal("accepted", bad)
		}
	}
	if got := (SkillMarketplaceConfig{PublicBaseURL: "https://g.example/p/"}).Base(); got != "https://g.example/p" {
		t.Fatal(got)
	}
	c := extensionConfig(t)
	c.Features["ui"], c.Features["skill_registry"], c.Features["skill_marketplace"] = true, true, true
	if err := c.Validate(); err != nil || c.FeatureOn("skill_marketplace") || c.FeatureRequirements()["skill_marketplace"].Detail == "" {
		t.Fatalf("marketplace without a base URL must be inactive with a requirement: %v", err)
	}
}
