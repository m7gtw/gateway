package config

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestResilienceSettingsOriginsAndDefaults(t *testing.T) {
	for _, tc := range []struct{ name, yaml, threshold, duration string }{
		{"omitted", "{}", "default", "default"},
		{"null", "resiliency: {circuit_breaker: {failure_threshold: null, open_duration: null}}", "default", "default"},
		{"empty", "resiliency: {circuit_breaker: {open_duration: ''}}", "default", "default"},
		{"explicit defaults", "resiliency: {circuit_breaker: {failure_threshold: 3, open_duration: 30s}}", "yaml", "yaml"},
		{"mixed", "resiliency: {circuit_breaker: {failure_threshold: 3}}", "yaml", "default"},
		{"alias merge", "resiliency: {circuit_breaker: {<<: &policy {failure_threshold: 3, open_duration: 30s}}}", "yaml", "yaml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := decodeConfig([]byte(tc.yaml), false)
			if err != nil {
				t.Fatal(err)
			}
			if err = c.ValidateResiliency(); err != nil {
				t.Fatal(err)
			}
			rows := c.Resiliency.Settings("")
			if len(rows) != 2 || *rows[0].Value != "3" || *rows[1].Value != "30s" || *rows[0].Source != tc.threshold || *rows[1].Source != tc.duration {
				t.Fatalf("rows %#v", rows)
			}
			if !rows[0].RestartRequired || !rows[1].RestartRequired {
				t.Fatal("file changes require rollout")
			}
			for _, row := range rows {
				raw, _ := json.Marshal(row)
				if strings.Contains(string(raw), "metadataKnown") {
					t.Fatal("private origin leaked")
				}
			}
		})
	}
}
func TestResilienceSettingsUnknownManagedAndCloneOwnership(t *testing.T) {
	var unknown ResiliencyConfig
	if rows := unknown.Settings(""); rows[0].Value != nil || rows[1].Source != nil {
		t.Fatal("unknown origin invented")
	}
	c, err := decodeConfig([]byte("resiliency: {circuit_breaker: {failure_threshold: 3, open_duration: 30s}}"), false)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(c.Resiliency)
	if err != nil {
		t.Fatal(err)
	}
	var copy ResiliencyConfig
	if err = json.Unmarshal(data, &copy); err != nil {
		t.Fatal(err)
	}
	if copy.Settings("")[0].Value != nil {
		t.Fatal("JSON manufactures private trust")
	}
	copy = copy.WithOriginsFrom(c.Resiliency)
	*copy.CircuitBreaker.FailureThreshold = 4
	if *c.Resiliency.CircuitBreaker.FailureThreshold != 3 || copy.Settings("")[0].Value != nil {
		t.Fatal("public policy pointer alias")
	}
	rows := c.Resiliency.WithManagedOrigin().Settings("console")
	for _, row := range rows {
		if *row.Source != "console" || row.RestartRequired {
			t.Fatal("console whole-policy origin/runtime")
		}
	}
	*rows[0].Value = "PRIVATE_DTO"
	if *c.Resiliency.Settings("")[0].Value != "3" {
		t.Fatal("DTO aliased source")
	}
	if c.Resiliency.Settings("PRIVATE_SOURCE")[0].Value != nil {
		t.Fatal("invalid source trusted")
	}
	c.Resiliency.CircuitBreaker.FailureThreshold = new(int)
	if c.ValidateResiliency() == nil || c.Resiliency.Settings("")[0].Value != nil {
		t.Fatal("zero is invalid, not a default normalization")
	}
}
func TestStreamClockDefaultsFreshAndMatchCurrentBounds(t *testing.T) {
	want := map[string]string{"first_byte": "1m", "idle": "2m", "max_duration": "30m", "write_stall": "1m"}
	got := StreamClockDefaults()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("defaults %v", got)
	}
	got["idle"] = "PRIVATE_MUTATION"
	defaults := StreamClockDefaults()
	clocks := (&Config{}).StreamClocks(nil)
	values := []time.Duration{clocks.FirstByte, clocks.Idle, clocks.MaxDuration, clocks.WriteStall}
	for i, key := range []string{"first_byte", "idle", "max_duration", "write_stall"} {
		d, err := time.ParseDuration(defaults[key])
		if err != nil || d != values[i] {
			t.Fatal("default projection changed runtime")
		}
	}
}

func TestCircuitRegistryNilZeroAndFractionalRaw(t *testing.T) {
	n, d := (CircuitBreakerConfig{}).Settings()
	if n != 3 || d != 30000000000 {
		t.Fatal("circuit defaults")
	}
	zero := 0
	n, _ = (CircuitBreakerConfig{FailureThreshold: &zero}).Settings()
	if n != 0 || validManagedInteger(breakerThresholdPolicy, n) {
		t.Fatal("explicit zero must be invalid")
	}
	_, d = (CircuitBreakerConfig{OpenDuration: "0.999999999999999999s"}).Settings()
	if !validManagedDuration(breakerOpenPolicy, d) {
		t.Fatal("valid fractional policy rejected")
	}
}
