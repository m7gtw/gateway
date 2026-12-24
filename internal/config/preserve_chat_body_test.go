package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPreserveChatBodyYAMLFlagDefaultAndDependency(t *testing.T) {
	fixtureValidationDatabase(t)
	t.Setenv("PRESERVE_CHAT_TEST_PROVIDER", "synthetic")
	t.Setenv("PRESERVE_CHAT_TEST_HASH", strings.Repeat("ab", 32))
	if !KnownFeature("preserve_chat_body") || !RuntimeMutableFeature("preserve_chat_body") {
		t.Fatal("preserve_chat_body must be a known runtime flag")
	}
	base := `version: 1
keys:
  - id: local
    kind: virtual
    principal: application
    team: platform
    sha256_env: PRESERVE_CHAT_TEST_HASH
    allowed_models: [model]
providers:
  - id: upstream
    protocol: openai
    base_url: https://provider.example.test/v1
    api_key_env: PRESERVE_CHAT_TEST_PROVIDER
models:
  - id: model
    targets:
      - provider: upstream
        model: upstream-model
`
	for _, tc := range []struct {
		name, features   string
		enabled, invalid bool
	}{
		{"omitted", "features: {chat_completions: true}\n", true, false},
		{"disabled", "features: {chat_completions: true, preserve_chat_body: false}\n", false, false},
		{"enabled", "features: {chat_completions: true, preserve_chat_body: true}\n", true, false},
		{"chat disabled", "features: {chat_completions: false, preserve_chat_body: true}\n", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(base+tc.features), 0600); err != nil {
				t.Fatal(err)
			}
			c, err := Load(path)
			if tc.invalid {
				if err == nil || !strings.Contains(err.Error(), "preserve_chat_body requires chat_completions") {
					t.Fatalf("dependency: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.Features["preserve_chat_body"] != tc.enabled {
				t.Fatalf("effective flag = %v", c.Features["preserve_chat_body"])
			}
		})
	}
}
