package config

import (
	"os"
	"strings"
	"testing"
)

func TestPromptScopedReadRequiresExplicitDependencies(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "synthetic-provider-key")
	t.Setenv("GATEWAY_DATABASE_URL", "postgres://synthetic")
	t.Setenv("GATEWAY_UI_ADMIN_SHA256", strings.Repeat("a", 64))
	t.Setenv("GATEWAY_UI_VIEWER_SHA256", strings.Repeat("b", 64))
	t.Setenv("GATEWAY_UI_SESSION_KEY", strings.Repeat("s", 32))
	t.Setenv("GATEWAY_CLIENT_KEY_SHA256", strings.Repeat("c", 64))
	t.Setenv("GATEWAY_PROVIDER_ENCRYPTION_KEY", strings.Repeat("d", 64))
	raw, err := os.ReadFile("../../config/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// Use the same strict loader as deployed configuration, with private fixtures.
	path := t.TempDir() + "/gateway.yaml"
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	c.Features["prompt_scoped_read"] = true
	c.Features["prompt_management"] = false
	c.Features["prompt_render"] = false
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if !RuntimeMutableFeature("prompt_scoped_read") {
		t.Fatal("scoped reads must be runtime mutable")
	}
	for _, dep := range []string{"prompt_registry", "team_scoped_console", "console_users"} {
		t.Run(dep, func(t *testing.T) {
			c.Features[dep] = false
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), "prompt_scoped_read requires") {
				t.Fatalf("missing dependency not rejected: %v", err)
			}
			c.Features[dep] = true
		})
	}
}
