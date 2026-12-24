package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigDocumentDoesNotSilentlyIgnoreFollowingSettings(t *testing.T) {
	fixtureValidationDatabase(t)
	t.Setenv("CONFIG_LOADER_PROVIDER", "synthetic")
	t.Setenv("CONFIG_LOADER_HASH", strings.Repeat("ab", 32))
	base := `version: 1
keys:
  - id: local
    kind: virtual
    principal: application
    team: platform
    sha256_env: CONFIG_LOADER_HASH
    allowed_models: [model]
providers:
  - id: upstream
    protocol: openai
    base_url: https://provider.example.test/v1
    api_key_env: CONFIG_LOADER_PROVIDER
models:
  - id: model
    targets:
      - provider: upstream
        model: upstream-model
`
	file := filepath.Join(t.TempDir(), "config.yaml")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(base)
	if _, err := Load(file); err != nil {
		t.Fatal(err)
	}
	write(strings.Replace(base, "    team: platform\n", "", 1))
	if _, err := Load(file); err == nil || !strings.Contains(err.Error(), "keys[0].team") {
		t.Fatalf("teamless YAML key: %v", err)
	}
	for _, extra := range []string{"---\nnetwork:\n  request_timeout: 0s\n", "---\n", "---\nproviders: [malformed"} {
		write(base + extra)
		if _, err := Load(file); err == nil {
			t.Fatal("ignored a second configuration document")
		}
	}
	write(strings.Replace(base, "api_key_env: CONFIG_LOADER_PROVIDER", "api_key_env: sk-not-an-environment-variable", 1))
	_, err := Load(file)
	if err == nil || strings.Contains(err.Error(), "sk-not-an-environment-variable") {
		t.Fatalf("invalid secret reference accepted or disclosed: %v", err)
	}
}
