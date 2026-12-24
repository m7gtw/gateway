package config

import (
	"strings"
	"testing"
)

func TestQuotaVideoNativeContractAndLatentModelValidation(t *testing.T) {
	t.Setenv("QUOTA_VIDEO_CONFIG_PROVIDER_SECRET", "synthetic-provider-secret")
	base := func() *Config {
		return &Config{Version: 1, Features: map[string]bool{}, Keys: fixtureKeys(Key{ID: "client", Kind: "service_account", Principal: "test", SHA256: strings.Repeat("a", 64), AllowedModels: []string{"video-default"}, Scopes: []string{"route:video"}}), Providers: []Provider{{ID: "runway", Protocol: "runway", BaseURL: "https://api.dev.runwayml.com/v1", APIVersion: "2024-11-06", APIKeyEnv: "QUOTA_VIDEO_CONFIG_PROVIDER_SECRET"}}, Models: []Model{{ID: "video-default", Capabilities: []string{"video"}, Targets: []Target{{Provider: "runway", Model: "gen4.5", Paths: map[string]string{"video": "/text_to_video"}}}}}}
	}
	if e := base().Validate(); e != nil {
		t.Fatal("latent native profile invalid", e)
	}
	for _, change := range []func(*Config){func(c *Config) { c.Providers[0].APIVersion = "2025-01-01" }, func(c *Config) { c.Providers[0].BaseURL += "?leak=secret" }, func(c *Config) { c.Models[0].Capabilities = []string{"chat"} }, func(c *Config) { c.Models[0].Targets[0].Model = "future-model" }, func(c *Config) { c.Models[0].Targets[0].Paths["video"] = "/other" }, func(c *Config) { c.Models[0].Targets = append(c.Models[0].Targets, c.Models[0].Targets[0]) }} {
		c := base()
		change(c)
		if e := c.Validate(); e == nil {
			t.Fatal("invalid native profile accepted")
		}
	}
}
func TestQuotaVideoFeatureDependenciesDoNotAuthorizeInference(t *testing.T) {
	if !KnownFeature("quota_video") || !RuntimeMutableFeature("quota_video") {
		t.Fatal("video feature catalog mismatch")
	}
	for _, missing := range []string{"quota_media", "durable_usage", "video_generation"} {
		c := &Config{Features: map[string]bool{"quota_video": true, "quota_media": true, "durable_usage": true, "video_generation": true}}
		c.Features[missing] = false
		if c.ValidateQuotaVideo() == nil {
			t.Fatal("video accepted missing", missing)
		}
	}
}
