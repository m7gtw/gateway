package config

import "testing"

func TestPromptScopedReadRequiresExplicitDependencies(t *testing.T) {
	c := extensionConfig(t)
	for _, flag := range []string{"prompt_management", "prompt_render", "prompt_delegation_management", "prompt_improve", "prompt_labels", "prompt_scoped_write", "prompt_scoped_publish"} {
		c.Features[flag] = false
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if !c.FeatureOn("prompt_scoped_read") || !RuntimeMutableFeature("prompt_scoped_read") {
		t.Fatal("scoped reads must work without prompt management or rendering and be runtime mutable")
	}
	assertRequiredFeatureEdges(t, "prompt_scoped_read", "prompt_registry", "team_scoped_console", "console_users")
}
