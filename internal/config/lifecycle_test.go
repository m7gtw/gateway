package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestLifecycleCaptureDefaultsZeroAndProvenance(t *testing.T) {
	for _, tc := range []struct {
		name    string
		raw     LifecycleConfig
		env     map[string]string
		values  [2]time.Duration
		sources [2]string
	}{
		{"omitted", LifecycleConfig{}, nil, [2]time.Duration{2 * time.Second, 130 * time.Second}, [2]string{"default", "default"}},
		{"explicitdefaults", LifecycleConfig{DrainDelay: "2s", ShutdownTimeout: "130s"}, nil, [2]time.Duration{2 * time.Second, 130 * time.Second}, [2]string{"yaml", "yaml"}},
		{"explicitzero", LifecycleConfig{DrainDelay: "0s", ShutdownTimeout: "1s"}, nil, [2]time.Duration{0, time.Second}, [2]string{"yaml", "yaml"}},
		{"equalenv", LifecycleConfig{}, map[string]string{"GATEWAY_DRAIN_DELAY": "2s", "GATEWAY_SHUTDOWN_TIMEOUT": "130s"}, [2]time.Duration{2 * time.Second, 130 * time.Second}, [2]string{"environment", "environment"}},
		{"zeroenv", LifecycleConfig{DrainDelay: "3s", ShutdownTimeout: "5m"}, map[string]string{"GATEWAY_DRAIN_DELAY": "0s", "GATEWAY_SHUTDOWN_TIMEOUT": "130s"}, [2]time.Duration{0, 130 * time.Second}, [2]string{"environment", "environment"}},
		{"emptyenv", LifecycleConfig{DrainDelay: "30s", ShutdownTimeout: "5m"}, map[string]string{}, [2]time.Duration{30 * time.Second, 5 * time.Minute}, [2]string{"yaml", "yaml"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := map[string]int{}
			captured, err := tc.raw.Capture(func(name string) string {
				calls[name]++
				if calls[name] > 1 {
					return "private-second-read-canary"
				}
				return tc.env[name]
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(calls) != 3 || calls["GATEWAY_DRAIN_DELAY"] != 1 || calls["GATEWAY_SHUTDOWN_TIMEOUT"] != 1 || calls["KUBERNETES_SERVICE_HOST"] != 1 {
				t.Fatal("override was not captured exactly once")
			}
			applied, ok := captured.Applied()
			if !ok || applied.DrainDelay != tc.values[0] || applied.ShutdownTimeout != tc.values[1] {
				t.Fatal("applied values wrong")
			}
			rows := captured.Settings()
			if len(rows) != 2 || rows[0].Default != "2s" || rows[1].Default != "2m10s" {
				t.Fatal("default metadata wrong")
			}
			for i, row := range rows {
				if row.Source == nil || *row.Source != tc.sources[i] || row.Value == nil || *row.Value != httpDurationString(tc.values[i]) || row.Group != "lifecycle" || !row.RestartRequired {
					t.Fatal("captured row/source wrong")
				}
			}
			*rows[0].Value = "changed"
			*rows[1].Source = "changed"
			if *captured.Settings()[0].Value == "changed" || *captured.Settings()[1].Source == "changed" {
				t.Fatal("DTO aliases capture")
			}
			before := captured.Settings()
			captured.DrainDelay = "private-raw-edit-canary"
			if !reflect.DeepEqual(before, captured.Settings()) {
				t.Fatal("raw edit rewrote applied snapshot")
			}
			raw, _ := json.Marshal(Config{Lifecycle: captured})
			if strings.Contains(string(raw), "private-raw-edit-canary") || strings.Contains(string(raw), "Lifecycle") {
				t.Fatal("private lifecycle exported")
			}
		})
	}
}

// In a Pod an omitted drain_delay is 10s, long enough for endpoint
// removal to reach every node; an explicit value, YAML or environment, still
// wins, and outside a Pod the default stays 2s.
func TestLifecycleDrainDefaultInKubernetes(t *testing.T) {
	pod := map[string]string{"KUBERNETES_SERVICE_HOST": "10.0.0.1"}
	for _, tc := range []struct {
		name   string
		raw    LifecycleConfig
		env    map[string]string
		value  time.Duration
		source string
		def    string
	}{
		{"pod-omitted", LifecycleConfig{}, pod, 10 * time.Second, "default", "10s"},
		{"pod-yaml", LifecycleConfig{DrainDelay: "2s"}, pod, 2 * time.Second, "yaml", "10s"},
		{"pod-yaml-zero", LifecycleConfig{DrainDelay: "0s"}, pod, 0, "yaml", "10s"},
		{"pod-env", LifecycleConfig{}, map[string]string{"KUBERNETES_SERVICE_HOST": "10.0.0.1", "GATEWAY_DRAIN_DELAY": "5s"}, 5 * time.Second, "environment", "10s"},
		{"outside", LifecycleConfig{}, nil, 2 * time.Second, "default", "2s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captured, err := tc.raw.Capture(func(name string) string { return tc.env[name] })
			if err != nil {
				t.Fatal(err)
			}
			applied, _ := captured.Applied()
			settings := captured.Settings()
			if len(settings) != 2 || settings[0].Source == nil {
				t.Fatalf("incomplete lifecycle settings: %+v", settings)
			}
			row := settings[0]
			if applied.DrainDelay != tc.value || *row.Source != tc.source || row.Default != tc.def || applied.ShutdownTimeout != 130*time.Second {
				t.Fatalf("drain=%s source=%s default=%s", applied.DrainDelay, *row.Source, row.Default)
			}
		})
	}
}

func TestLifecycleYAMLScalarContractLoadAndProbe(t *testing.T) {
	fixtureValidationDatabase(t)
	t.Setenv("LIFECYCLE_SCALAR_PROVIDER", "synthetic")
	prefix := fmt.Sprintf(`version: 1
features: {chat_completions: true}
keys: [{id: test, team: platform, principal: synthetic, kind: virtual, sha256: %q, allowed_models: [public], scopes: [route:chat]}]
providers: [{id: provider, protocol: openai, base_url: "http://127.0.0.1:1/v1", api_key_env: LIFECYCLE_SCALAR_PROVIDER}]
models: [{id: public, capabilities: [chat], targets: [{provider: provider, model: exact-model}]}]
`, strings.Repeat("c", 64))
	check := func(name, body string, want bool) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "private-scalar-path-canary.yaml")
			if err := os.WriteFile(path, []byte(prefix+body), 0600); err != nil {
				t.Fatal(err)
			}
			_, loadErr := Load(path)
			_, _, probeErr := ReadProbeConfig(path, false)
			if (loadErr == nil) != want || (probeErr == nil) != want {
				t.Fatalf("full/structural scalar contract mismatch: full=%v probe=%v", loadErr, probeErr)
			}
			for _, err := range []error{loadErr, probeErr} {
				if err != nil && strings.Contains(err.Error(), "canary") {
					t.Fatal("scalar diagnostic disclosed input")
				}
			}
		})
	}
	for _, field := range []string{"drain_delay", "shutdown_timeout"} {
		for _, scalar := range []string{"0", "0.0", "0e0", "0x0", "false", "[0s]", "{value: 0s}"} {
			check(field+"/non-string/"+scalar, "lifecycle: {"+field+": "+scalar+"}\n", false)
		}
	}
	for _, tc := range []struct{ name, body string }{
		{"stringzero", "lifecycle: {drain_delay: \"0\", shutdown_timeout: 1s}\n"},
		{"durationzero", "lifecycle: {drain_delay: 0s, shutdown_timeout: 130s}\n"},
		{"null", "lifecycle: {drain_delay: null, shutdown_timeout: null}\n"},
		{"omitted", "lifecycle: {}\n"},
		{"alias", "lifecycle: {drain_delay: &duration 1s, shutdown_timeout: *duration}\n"},
		{"merge", "lifecycle:\n  <<: {drain_delay: 0s, shutdown_timeout: 1s}\n"},
		{"override-unused-numeric-merge", "lifecycle:\n  <<: {drain_delay: 0.0, shutdown_timeout: 1s}\n  drain_delay: 0s\n"},
	} {
		check(tc.name, tc.body, true)
	}
	check("numeric-alias", "lifecycle: {drain_delay: &numeric 0.0, shutdown_timeout: *numeric}\n", false)
	check("numeric-merge", "lifecycle:\n  <<: {drain_delay: 0.0, shutdown_timeout: 1s}\n", false)
	check("unknown-field", "lifecycle: {drain_delay: 0s, private-unknown-canary: 1s}\n", false)
	// The standalone probe checks scalar structure without requiring unrelated
	// lifecycle semantics; normal startup still validates the duration itself.
	path := filepath.Join(t.TempDir(), "semantic-only.yaml")
	if err := os.WriteFile(path, []byte(prefix+"lifecycle: {drain_delay: private-duration-canary}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || strings.Contains(err.Error(), "private-duration-canary") {
		t.Fatal("full validation did not safely reject invalid duration string")
	}
	if _, _, err := ReadProbeConfig(path, false); err != nil {
		t.Fatal("structural probe started validating unrelated duration semantics")
	}
}

func TestLifecycleInvalidRawAndOverridesAreValueFree(t *testing.T) {
	for _, raw := range []LifecycleConfig{{DrainDelay: "-1s"}, {DrainDelay: "30.000000001s"}, {DrainDelay: "private-duration-canary"}, {ShutdownTimeout: "0s"}, {ShutdownTimeout: "999ms"}, {ShutdownTimeout: "5m1ns"}, {ShutdownTimeout: "private-duration-canary"}} {
		if _, err := raw.Capture(func(string) string { return "2s" }); err == nil || strings.Contains(err.Error(), "private-duration-canary") || strings.Contains(err.Error(), "GATEWAY_") {
			t.Fatal("invalid raw value bypassed by ENV or disclosed")
		}
	}
	for _, name := range []string{"GATEWAY_DRAIN_DELAY", "GATEWAY_SHUTDOWN_TIMEOUT"} {
		if _, err := (LifecycleConfig{}).Capture(func(key string) string {
			if key == name {
				return "private-override-canary"
			}
			return ""
		}); err == nil || strings.Contains(err.Error(), "private-override-canary") || strings.Contains(err.Error(), "GATEWAY_") {
			t.Fatal("invalid override accepted/disclosed")
		}
	}
	rows := (LifecycleConfig{DrainDelay: "0s", ShutdownTimeout: "5s"}).Settings()
	for _, row := range rows {
		if row.Value != nil || row.Source != nil {
			t.Fatal("uncaptured factory invented applied metadata")
		}
	}
}

func TestLifecycleRegistryMatchesAppliedDefaults(t *testing.T) {
	c, err := (LifecycleConfig{}).Capture(nil)
	if err != nil {
		t.Fatal(err)
	}
	got, known := c.Applied()
	if !known || got.DrainDelay != 2*time.Second || got.ShutdownTimeout != 130*time.Second {
		t.Fatal("applied lifecycle defaults changed")
	}
	metadata := ParameterDefinitions().Parameters[3:]
	for i, row := range c.Settings() {
		if row.Default != metadata[i].Default || row.Key != metadata[i].Key || row.Group != metadata[i].Group {
			t.Fatal("lifecycle metadata has a separate definition")
		}
	}
}
