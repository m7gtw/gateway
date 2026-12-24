package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestInvalidConfigurationIsRefusedAtLoad owns contract C1: the gateway's own
// loader refuses a configuration it cannot honour, naming the setting and
// never echoing a secret, instead of starting on what it silently dropped.
func TestInvalidConfigurationIsRefusedAtLoad(t *testing.T) {
	t.Setenv(DefaultDatabaseURLEnv, "postgres://example.invalid/validation")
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
	load := func(text string) error {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(file)
		return err
	}
	if err := load(base); err != nil {
		t.Fatalf("the valid configuration is refused: %v", err)
	}
	for name, tc := range map[string]struct{ text, want string }{
		"a key without its team":          {strings.Replace(base, "    team: platform\n", "", 1), "keys[0].team"},
		"a misspelt setting":              {base + "network:\n  request_timout: 30s\n", ""},
		"a flag without its prerequisite": {base + "features: {span_store: false, trace_explorer: true}\n", "trace_explorer requires span_store"},
		"a second document":               {base + "---\nnetwork:\n  request_timeout: 0s\n", ""},
		"an empty second document":        {base + "---\n", ""},
		"a malformed second document":     {base + "---\nproviders: [malformed", ""},
	} {
		if err := load(tc.text); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: loaded with error %v, want a refusal naming %q", name, err, tc.want)
		}
	}
	secret := "sk-not-an-environment-variable"
	if err := load(strings.Replace(base, "api_key_env: CONFIG_LOADER_PROVIDER", "api_key_env: "+secret, 1)); err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("a secret in place of its variable name: accepted or echoed: %v", err)
	}
}
