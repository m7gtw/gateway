package config

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
)

func runtimeConfigPtr[T any](v T) *T { return &v }

func TestRuntimePolicyFiniteBoundsAndPresence(t *testing.T) {
	if p := (RuntimeConfig{}).Policy(); p.GCPercent != 200 || p.MemoryLimitShare != 0.9 || p.MemoryLimitMiB != 0 {
		t.Fatal("consumed defaults changed")
	}
	for _, r := range []RuntimeConfig{
		{GCPercent: runtimeConfigPtr(-1)}, {GCPercent: runtimeConfigPtr(0)}, {GCPercent: runtimeConfigPtr(2147483647)},
		{MemoryLimitShare: runtimeConfigPtr(math.SmallestNonzeroFloat64)}, {MemoryLimitShare: runtimeConfigPtr(1.0)},
		{MemoryLimitMiB: runtimeConfigPtr(int64(-1))}, {MemoryLimitMiB: runtimeConfigPtr(MaxRuntimeMemoryMiB)},
	} {
		if err := r.Validate(); err != nil {
			t.Fatal("valid runtime policy refused")
		}
	}
	for _, r := range []RuntimeConfig{
		{GCPercent: runtimeConfigPtr(-2)}, {GCPercent: runtimeConfigPtr(int(int64(math.MaxInt32) + 1))},
		{MemoryLimitShare: runtimeConfigPtr(0.0)}, {MemoryLimitShare: runtimeConfigPtr(-0.1)}, {MemoryLimitShare: runtimeConfigPtr(1.01)}, {MemoryLimitShare: runtimeConfigPtr(math.NaN())}, {MemoryLimitShare: runtimeConfigPtr(math.Inf(1))}, {MemoryLimitShare: runtimeConfigPtr(math.Inf(-1))},
		{MemoryLimitMiB: runtimeConfigPtr(int64(-2))}, {MemoryLimitMiB: runtimeConfigPtr(MaxRuntimeMemoryMiB + 1)},
	} {
		if r.Validate() == nil {
			t.Fatal("invalid/nonfinite/overflowing runtime policy accepted")
		}
	}
}

func TestRuntimeCapturedPolicyObservationPrivacyAndOwnership(t *testing.T) {
	for _, r := range []RuntimeConfig{{}, {GCPercent: runtimeConfigPtr(200), MemoryLimitShare: runtimeConfigPtr(0.9), MemoryLimitMiB: runtimeConfigPtr(int64(0))}, {GCPercent: runtimeConfigPtr(0), MemoryLimitShare: runtimeConfigPtr(math.SmallestNonzeroFloat64), MemoryLimitMiB: runtimeConfigPtr(int64(-1))}} {
		unknown := r.Summary()
		for _, row := range unknown.Configured {
			if row.Value != nil || row.Source != nil {
				t.Fatal("uncaptured factory invented policy")
			}
		}
		if unknown.Applied.GCPercent != nil || unknown.Applied.MemoryLimitBytes != nil {
			t.Fatal("uncaptured factory invented observation")
		}
		captured, err := r.WithApplied(-1, math.MaxInt64, "environment", "environment")
		if err != nil {
			t.Fatal(err)
		}
		summary := captured.Summary()
		if *summary.Applied.MemoryLimitBytes != "9223372036854775807" || *summary.Applied.GCPercent != -1 {
			t.Fatal("runtime observation rounded or lost off")
		}
		for i, row := range summary.Configured {
			want := "default"
			if i == 0 && r.GCPercent != nil || i == 1 && r.MemoryLimitShare != nil || i == 2 && r.MemoryLimitMiB != nil {
				want = "yaml"
			}
			if row.Source == nil || *row.Source != want || row.Value == nil || !row.RestartRequired || row.Group != "runtime" {
				t.Fatal("configured provenance wrong")
			}
		}
		before := captured.Summary()
		if captured.GCPercent != nil {
			*captured.GCPercent = 1
		}
		if captured.MemoryLimitShare != nil {
			*captured.MemoryLimitShare = 0.5
		}
		if captured.MemoryLimitMiB != nil {
			*captured.MemoryLimitMiB = 7
		}
		if !reflect.DeepEqual(before, captured.Summary()) {
			t.Fatal("mutable raw policy changed boot capture")
		}
		*summary.Applied.MemoryLimitBytes = "tampered"
		*summary.Configured[0].Source = "tampered"
		if *captured.Summary().Applied.MemoryLimitBytes == "tampered" || *captured.Summary().Configured[0].Source == "tampered" {
			t.Fatal("DTO aliases private capture")
		}
		raw, _ := json.Marshal(Config{Runtime: captured})
		if strings.Contains(string(raw), "Runtime") || strings.Contains(string(raw), "runtime_settings") {
			t.Fatal("private block escaped config JSON")
		}
	}
	if _, err := (RuntimeConfig{}).WithApplied(100, -1, "environment", "environment"); err == nil {
		t.Fatal("negative observed bytes accepted")
	}
	if _, err := (RuntimeConfig{}).WithApplied(100, 0, "private-source-canary", "runtime"); err == nil || strings.Contains(err.Error(), "private-source-canary") {
		t.Fatal("unknown observation source accepted/disclosed")
	}
}

func TestRuntimeRegistryConfiguredDefaultsRemainDistinctFromObservedEnvironment(t *testing.T) {
	gc, share, mib := 0, math.SmallestNonzeroFloat64, int64(-1)
	raw := RuntimeConfig{GCPercent: &gc, MemoryLimitShare: &share, MemoryLimitMiB: &mib}
	captured, err := raw.WithApplied(-1, 33554433, "environment", "environment")
	if err != nil {
		t.Fatal(err)
	}
	s := captured.Summary()
	if *s.Configured[0].Value != "0" || *s.Configured[1].Value != "5e-324" || *s.Configured[2].Value != "-1" || *s.Applied.GCPercent != -1 || *s.Applied.MemoryLimitBytes != "33554433" {
		t.Fatal("configured policy substituted for observed runtime")
	}
	for _, r := range s.Configured {
		if r.Source == nil || *r.Source != "yaml" {
			t.Fatal("policy ENV source invented")
		}
	}
	if s.Configured[0].Default != "200" || s.Configured[1].Default != "0.9" || s.Configured[2].Default != "0" {
		t.Fatal("registry defaults changed")
	}
}
