package config

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRealtimeRuntimePolicyStrictAndSnapshotOwnership(t *testing.T) {
	valid := `{"max_session":"","max_sessions_per_key":0,"key_session_limits":{},"default_max_output_tokens":0}`
	var p RealtimePolicy
	if err := json.Unmarshal([]byte(valid), &p); err != nil {
		t.Fatal(err)
	}
	base := RealtimeConfig{MaxSession: "7m", MaxSessionsPerKey: 3, KeySessionLimits: map[string]int{"key": 2}, DefaultMaxOutputTokens: 7777, metadata: domainOrigins{known: true, explicit: [6]bool{true, true, true, true}}}
	boot := base.PolicySettings(true)
	changed, err := base.WithRuntimePolicy(&p)
	if err != nil {
		t.Fatal(err)
	}
	if changed.SessionCeiling() != 30*time.Minute || changed.SessionLimit("key") != 100 || changed.MaxOutputTokens() != 4096 || !reflect.DeepEqual(boot, changed.PolicySettings(true)) {
		t.Fatal("runtime defaults changed boot capture")
	}
	if base.SessionCeiling() != 7*time.Minute || base.SessionLimit("key") != 2 || base.MaxOutputTokens() != 7777 {
		t.Fatal("base mutated")
	}
	for _, source := range changed.PolicySources() {
		if source == nil || *source != "console" {
			t.Fatal("runtime sentinel source")
		}
	}
	p.KeySessionLimits["mutate"] = 1
	if changed.SessionLimit("mutate") != 100 {
		t.Fatal("input map shared")
	}
	current := changed.RuntimeOverride()
	current.KeySessionLimits["mutate"] = 1
	if changed.SessionLimit("mutate") != 100 {
		t.Fatal("output map shared")
	}
	clone := CloneRealtimeConfig(changed)
	clone.runtime.KeySessionLimits["mutate"] = 1
	clone.KeySessionLimits["raw-only"] = 2
	if changed.SessionLimit("mutate") != 100 || base.KeySessionLimits["raw-only"] != 0 {
		t.Fatal("clone maps shared")
	}
	changed, err = changed.WithRuntimePolicy(nil)
	if err != nil || changed.SessionLimit("key") != 2 || changed.RuntimeOverride() != nil {
		t.Fatal("reversion")
	}
	for _, raw := range []string{`null`, `[]`, `{}`, strings.Replace(valid, `"max_session"`, `"Max_session"`, 1), strings.Replace(valid, `"max_session":""`, `"max_session":null`, 1), strings.Replace(valid, `"max_sessions_per_key":0`, `"max_sessions_per_key":1.5`, 1), strings.Replace(valid, `"key_session_limits":{}`, `"key_session_limits":null`, 1), strings.Replace(valid, `"key_session_limits":{}`, `"key_session_limits":{"a":1,"a":2}`, 1), strings.Replace(valid, `"max_session":""`, `"max_session":"1s"`, 1), strings.Replace(valid, `"default_max_output_tokens":0`, `"default_max_output_tokens":100001`, 1), strings.Replace(valid, `"max_session":""`, `"max_session":"","max_session":"1m"`, 1), valid + `{}`} {
		var value RealtimePolicy
		if json.Unmarshal([]byte(raw), &value) == nil {
			t.Fatalf("accepted invalid policy %q", raw)
		}
	}
	if !KnownFeature("realtime_management") || !RuntimeMutableFeature("realtime_management") || !(&Config{}).FeatureOn("realtime_management") {
		t.Fatal("flag catalog/default/lifecycle")
	}
}

// Selectors are on the response reservation/admission path; copying the entire
// key map for a read both wastes work and scales with unrelated key entries.
func TestRealtimeRuntimePolicySelectorsAllocateNothing(t *testing.T) {
	p := RealtimePolicy{MaxSession: "2m", MaxSessionsPerKey: 3, KeySessionLimits: map[string]int{"test": 1}, DefaultMaxOutputTokens: 777}
	c, err := (RealtimeConfig{}).WithRuntimePolicy(&p)
	if err != nil {
		t.Fatal(err)
	}
	var duration time.Duration
	var sessions int
	var output int64
	if n := testing.AllocsPerRun(100, func() { duration = c.SessionCeiling(); sessions = c.SessionLimit("test"); output = c.MaxOutputTokens() }); n != 0 {
		t.Fatalf("runtime selector allocations %g", n)
	}
	if duration != 2*time.Minute || sessions != 1 || output != 777 {
		t.Fatal("selector values")
	}
}
