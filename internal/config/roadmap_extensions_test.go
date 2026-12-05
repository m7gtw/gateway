package config

import (
	"strings"
	"testing"
)

func extensionConfig(t *testing.T) *Config {
	t.Helper()
	t.Setenv("OPENAI_API_KEY", "synthetic-provider")
	t.Setenv("GATEWAY_DATABASE_URL", "postgres://synthetic")
	t.Setenv("GATEWAY_UI_ADMIN_SHA256", strings.Repeat("a", 64))
	t.Setenv("GATEWAY_UI_VIEWER_SHA256", strings.Repeat("b", 64))
	t.Setenv("GATEWAY_UI_SESSION_KEY", strings.Repeat("s", 32))
	t.Setenv("GATEWAY_CLIENT_KEY_SHA256", strings.Repeat("c", 64))
	t.Setenv("GATEWAY_PROVIDER_ENCRYPTION_KEY", strings.Repeat("d", 64))
	c, err := Load("../../config/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRoadmapExtensionFlagsAreOptInAndValidateDependencies(t *testing.T) {
	for _, tc := range []struct {
		flag string
		deps []string
	}{
		{"usage_tag_defaults", []string{"usage_tags"}},
		{"playground_streaming", []string{"playground", "chat_completions"}},
		{"prompt_entitlements", []string{"plan_entitlements", "prompt_scoped_read"}},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			c := extensionConfig(t)
			if c.Features[tc.flag] || !KnownFeature(tc.flag) || !RuntimeMutableFeature(tc.flag) {
				t.Fatal("extension must be registered, runtime mutable, and disabled by default")
			}
			c.Features["prompt_scoped_read"] = true
			c.Features["plan_entitlements"] = true
			c.Features["usage_tag_management"] = false
			c.Features[tc.flag] = true
			if err := c.Validate(); err != nil {
				t.Fatalf("positive control: %v", err)
			}
			for _, dep := range tc.deps {
				c.Features[dep] = false
				if err := c.Validate(); err == nil || !strings.Contains(err.Error(), tc.flag+" requires") {
					t.Fatalf("%s missing dependency %s: %v", tc.flag, dep, err)
				}
				c.Features[dep] = true
			}
		})
	}
}
