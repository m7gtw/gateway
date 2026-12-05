package config

import (
	"strings"
	"testing"
)

// logging.write_mode is async unless declared; only async and sync
// are accepted, and the error names the setting.
func TestLogWriteModeDefaultsAndValidation(t *testing.T) {
	t.Setenv("REQUEST_EVENTS_KEY_HASH", strings.Repeat("ab", 32))
	t.Setenv("REQUEST_EVENTS_PROVIDER", "synthetic")
	t.Setenv(DefaultDatabaseURLEnv, "postgres://gateway@127.0.0.1:5432/gateway")
	for _, tc := range []struct {
		logging, mode, source string
	}{
		{"", LogWriteAsync, "default"},
		{"logging:\n  level: warn\n", LogWriteAsync, "default"},
		{"logging:\n  write_mode: async\n", LogWriteAsync, "yaml"},
		{"logging:\n  write_mode: sync\n", LogWriteSync, "yaml"},
		{"logging:\n  write_mode: sync\n  request_events: stdout\n", LogWriteSync, "yaml"},
	} {
		c, err := LoadRaw([]byte(requestEventsYAML(tc.logging)))
		if err != nil {
			t.Fatalf("%q: %v", tc.logging, err)
		}
		if c.Logging.LogWriteMode() != tc.mode || c.Logging.LogWriteSource() != tc.source {
			t.Fatalf("%q = %s/%s", tc.logging, c.Logging.LogWriteMode(), c.Logging.LogWriteSource())
		}
	}
	for _, bad := range []string{"Async", "SYNC", "buffered", "true", "off", "1"} {
		_, err := LoadRaw([]byte(requestEventsYAML("logging:\n  write_mode: " + bad + "\n")))
		if err == nil || !strings.Contains(err.Error(), "logging.write_mode must be async or sync") {
			t.Fatalf("write_mode %s: %v", bad, err)
		}
	}
}
