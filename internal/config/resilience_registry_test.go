package config

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestManagedRegistryLegacyDigestsAndPresence(t *testing.T) {
	catalogs := []any{ParameterDefinitions(), ParameterDefinitionsV2(), ParameterDefinitionsV3(), ParameterDefinitionsV4(), ParameterDefinitionsV5()}
	hashes := []string{"3b6dbf9c9200324e95e40ce64c74a848554dc20afb66378eff2393a6d86b8fde", "327a3f088c6688097cf87cc8f19d1063516a7423444a80c3eb5d0788e9e72c99", "92d13a746f2b3cba7777288765427296e7e8350c866a4421c9e08ddc8eeb4b4d", "edba13f9ed35214413b796e2c20ee47011b17af37fc0b65196bc87619d3ebe7f", "d116e4e241921e49861c41aca4a81dfa88582f56383228f004032106e3fd0e98"}
	for i, c := range catalogs {
		b, _ := json.Marshal(c)
		if fmt.Sprintf("%x", sha256.Sum256(b)) != hashes[i] {
			t.Fatalf("legacy V%d bytes changed", i+1)
		}
	}
	c := ParameterDefinitionsV6()
	if c.Version != 6 || len(c.Parameters) != 54 {
		t.Fatal("V6 cardinality")
	}
	raw, _ := json.Marshal(c)
	var wire struct{ Parameters []map[string]any }
	_ = json.Unmarshal(raw, &wire)
	// Literal oracles deliberately do not read the producer's source table.
	want := [][5]string{
		{"network.stream_first_byte_timeout", "1m", "100ms", "30m", "default"},
		{"network.stream_idle_timeout", "2m", "0s", "30m", "default"},
		{"network.stream_max_duration", "30m", "1s", "24h0m", "default"},
		{"network.client_write_stall_timeout", "1m", "100ms", "30m", "default"},
		{"models[].request_timeout", "", "100ms", "30m", "inherit"},
		{"models[].stream_timeouts.first_byte", "", "100ms", "30m", "inherit"},
		{"models[].stream_timeouts.idle", "", "0s", "30m", "inherit"},
		{"models[].stream_timeouts.max_duration", "", "1s", "24h0m", "inherit"},
		{"models[].stream_timeouts.write_stall", "", "100ms", "30m", "inherit"},
		{"models[].retry.max_attempts", "", "2", "3", "required"},
		{"models[].retry.initial_backoff", "", "10ms", "1s", "required"},
		{"models[].retry.max_backoff", "", "10ms", "10s", "required"},
		{"models[].latency_routing.max_age", "", "1s", "15m", "required"},
		{"models[].latency_routing.probe_every", "", "2", "1000", "required"},
		{"models[].targets[].admission.max_concurrency", "", "1", "1024", "required"},
		{"models[].targets[].admission.queue_capacity", "0", "0", "1024", "default"},
		{"models[].targets[].admission.queue_timeout", "1s", "1ms", "30s", "default"},
		{"resiliency.circuit_breaker.failure_threshold", "3", "1", "100", "default"},
		{"resiliency.circuit_breaker.open_duration", "30s", "1s", "10m", "default"},
	}
	for i, w := range want {
		d := wire.Parameters[i+35]
		if d["key"] != w[0] || d["minimum"] != w[2] || d["maximum"] != w[3] || d["presence"] != w[4] || d["restart_required"] != false || d["yaml_requires_restart"] != true {
			t.Fatal("managed contract", i)
		}
		if w[1] == "" {
			if d["default"] != nil {
				t.Fatal("fabricated fallback")
			}
		} else if d["default"] != w[1] {
			t.Fatal("default drift")
		}
		count := 11
		if d["kind"] == "managed_duration" {
			count = 14
		}
		if len(d) != count {
			t.Fatal("shape")
		}
	}
	a := c.Parameters[35].(ManagedDurationParameterDefinition)
	*a.Default = "bad"
	a.Sources[0] = "bad"
	*a.MaximumTextLength = 1
	fresh := ParameterDefinitionsV6().Parameters[35].(ManagedDurationParameterDefinition)
	if *fresh.Default != "1m" || fresh.Sources[0] != "default" || *fresh.MaximumTextLength != 16 {
		t.Fatal("aliased metadata")
	}
}
func TestManagedDurationGoBoundaryGrammar(t *testing.T) {
	for _, s := range []string{strings.Repeat("0", 100) + "1s", "0.999999999999999999s", "+1s", "1.0000000001s"} {
		d, err := time.ParseDuration(s)
		if err != nil || !validManagedDuration(breakerOpenPolicy, d) {
			t.Fatal("valid raw duration", s)
		}
	}
	if validManagedDuration(breakerOpenPolicy, 999999999*time.Nanosecond) {
		t.Fatal("rounded boundary widened")
	}
	if managedDuration(retryInitialPolicy, "") != 0 || managedDuration(latencyAgePolicy, "") != 0 {
		t.Fatal("creation preset became fallback")
	}
}
