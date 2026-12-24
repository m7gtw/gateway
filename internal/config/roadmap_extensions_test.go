package config

import "testing"

func extensionConfig(t *testing.T) *Config {
	t.Helper()
	shippedEnvironment(t)
	c, err := Load("../../config/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// assertRequiredFeatureEdges checks a feature in isolation so other enabled
// children of the same prerequisite cannot mask the dependency under test.
func assertRequiredFeatureEdges(t *testing.T, flag string, deps ...string) {
	t.Helper()
	flags := make(map[string]bool)
	var enable func(string)
	enable = func(id string) {
		if flags[id] {
			return
		}
		flags[id] = true
		for _, parent := range EditionDependencies(id) {
			enable(parent)
		}
	}
	enable(flag)
	if err := ValidateEditionDependencies(flags); err != nil {
		t.Fatalf("positive control for %s: %v", flag, err)
	}
	for _, dep := range deps {
		flags[dep] = false
		if err := ValidateEditionDependencies(flags); err == nil || missingFlagDependency(flags, flag) != dep {
			t.Fatalf("%s missing dependency %s: %v", flag, dep, err)
		}
		flags[dep] = true
	}
}

func TestRoadmapExtensionFlagDefaultsAndDependencies(t *testing.T) {
	c := extensionConfig(t)
	for _, tc := range []struct {
		flag string
		deps []string
	}{
		{"usage_tag_defaults", []string{"usage_tags"}},
		{"playground_streaming", []string{"playground", "chat_completions"}},
		{"prompt_entitlements", []string{"plan_entitlements", "prompt_scoped_read"}},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			if !c.FeatureRequested(tc.flag) || !KnownFeature(tc.flag) || !RuntimeMutableFeature(tc.flag) {
				t.Fatal("extension must be registered, runtime mutable, and default on")
			}
			assertRequiredFeatureEdges(t, tc.flag, tc.deps...)
		})
	}
}
