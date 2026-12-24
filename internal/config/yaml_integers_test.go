package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestYAMLIntegerEffectiveMergeAndSanitizedErrors(t *testing.T) {
	t.Setenv("INTEGER_TEST_PROVIDER", "synthetic")
	t.Setenv(DefaultDatabaseURLEnv, "postgres://127.0.0.1:1/gateway")
	t.Setenv("INTEGER_TEST_HASH", strings.Repeat("ab", 32))
	base := `version: 1
keys:
 - id: local
   kind: virtual
   principal: application
   team: platform
   sha256_env: INTEGER_TEST_HASH
   allowed_models: [model]
providers:
 - id: upstream
   protocol: openai
   base_url: https://provider.example.test/v1
   api_key_env: INTEGER_TEST_PROVIDER
models:
 - id: model
   targets:
    - provider: upstream
      model: upstream-model
`
	cases := []struct {
		name, text string
		valid      bool
	}{
		{"plain", "network: {max_relay_streams: 2}", true},
		{"merged float", "network: {<<: &base {max_relay_streams: 1.5}}", false},
		{"overridden unused float", "network: {<<: &base {max_relay_streams: 1.5}, max_relay_streams: 2}", true},
		{"alias", "network: {max_relay_streams: &count 2, max_inflight_requests: *count}", true},
		{"integer-looking float", "network: {max_relay_streams: 2.0}", false},
		{"tag float", "network: {max_relay_streams: !!float PRIVATE_SYNTHETIC_VALUE}", false},
		{"tag int", "network: {max_relay_streams: !!int PRIVATE_SYNTHETIC_VALUE}", false},
		{"overflow", "network: {max_relay_streams: 999999999999999999999999999999999}", false},
		{"cycle", "network: &cycle {<<: *cycle}", false},
		{"unknown field", "network: {PRIVATE_SYNTHETIC_VALUE: 1}", false},
		{"null zero", "network: {max_relay_streams: null}", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(file, []byte(base+tc.text+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(file)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v error=%v", tc.valid, err)
			}
			if err != nil && strings.Contains(err.Error(), "PRIVATE_SYNTHETIC_VALUE") {
				t.Fatal("YAML error exposed scalar or map key")
			}
		})
	}
}
