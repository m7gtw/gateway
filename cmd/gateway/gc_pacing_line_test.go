package main

import (
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// gc_pacing is logged once whoever chose the values: the observed
// percentage and soft limit with the source of each, environment > YAML >
// default or derived, also when the environment set both.
func TestGCPacingLineNamesValuesAndSources(t *testing.T) {
	yaml := 300
	for _, tc := range []struct {
		env    map[string]string
		raw    config.RuntimeConfig
		gc, mm string
	}{
		{nil, config.RuntimeConfig{}, "default", "derived"},
		{nil, config.RuntimeConfig{GCPercent: &yaml}, "yaml", "derived"},
		{map[string]string{"GOGC": "100"}, config.RuntimeConfig{GCPercent: &yaml}, "environment", "derived"},
		{map[string]string{"GOGC": "50", "GOMEMLIMIT": "1GiB"}, config.RuntimeConfig{}, "environment", "environment"},
	} {
		p, err := chooseGCPacing(func(name string) string { return tc.env[name] }, func() (int64, bool) { return 1 << 30, true }, tc.raw)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]any{}
		for _, a := range gcPacingAttrs(123, 456, p) {
			got[a.Key] = a.Value.Any()
		}
		want := map[string]any{"gc_percent": int64(123), "gc_source": tc.gc, "memory_limit_bytes": int64(456), "memory_source": tc.mm, "restart_required": true}
		if len(got) != len(want) {
			t.Fatalf("attributes %v", got)
		}
		for k, v := range want {
			if got[k] != v {
				t.Fatalf("%s = %v, want %v (%v)", k, got[k], v, got)
			}
		}
	}
}
