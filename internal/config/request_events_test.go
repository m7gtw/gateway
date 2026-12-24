package config

import (
	"strings"
	"testing"
)

func requestEventsYAML(logging string) string {
	return `version: 1
features: {}
` + logging + `keys:
  - id: local
    kind: virtual
    principal: application
    team: platform
    sha256_env: REQUEST_EVENTS_KEY_HASH
    allowed_models: [model]
providers:
  - id: upstream
    protocol: openai
    base_url: https://provider.example.test/v1
    api_key_env: REQUEST_EVENTS_PROVIDER
models:
  - id: model
    targets:
      - provider: upstream
        model: upstream-model
`
}

// logging.request_events is off unless declared; an unquoted YAML
// "off" stays the string, and anything but off or stdout stops the boot.
func TestRequestEventsSettingDefaultsAndValidation(t *testing.T) {
	t.Setenv("REQUEST_EVENTS_KEY_HASH", strings.Repeat("ab", 32))
	t.Setenv("REQUEST_EVENTS_PROVIDER", "synthetic")
	t.Setenv(DefaultDatabaseURLEnv, "postgres://gateway@127.0.0.1:5432/gateway")
	for _, tc := range []struct {
		logging, mode, source string
	}{
		{"", RequestEventsOff, "default"},
		{"logging:\n  level: info\n", RequestEventsOff, "default"},
		{"logging:\n  request_events: off\n", RequestEventsOff, "yaml"},
		{"logging:\n  request_events: \"off\"\n", RequestEventsOff, "yaml"},
		{"logging:\n  request_events: stdout\n", RequestEventsStdout, "yaml"},
	} {
		c, err := LoadRaw([]byte(requestEventsYAML(tc.logging)))
		if err != nil {
			t.Fatalf("%q: %v", tc.logging, err)
		}
		if c.Logging.RequestEventsMode() != tc.mode || c.Logging.RequestEventsSource() != tc.source {
			t.Fatalf("%q = %s/%s", tc.logging, c.Logging.RequestEventsMode(), c.Logging.RequestEventsSource())
		}
	}
	for _, bad := range []string{"false", "true", "Stdout", "stderr", "file", "\"\"x"} {
		_, err := LoadRaw([]byte(requestEventsYAML("logging:\n  request_events: " + bad + "\n")))
		if err == nil {
			t.Fatalf("request_events %s accepted", bad)
		}
	}
	if _, err := LoadRaw([]byte(requestEventsYAML("logging:\n  request_events: syslog\n"))); err == nil || !strings.Contains(err.Error(), "logging.request_events must be off or stdout") {
		t.Fatal("unnamed setting in the error", err)
	}
}
