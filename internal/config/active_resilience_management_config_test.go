package config

import (
	"bytes"
	"encoding/json"
	"go.yaml.in/yaml/v3"
	"reflect"
	"testing"
	"time"
)

func activeManagementInt(v int) *int { return &v }

func TestActiveResilienceManagementConfigDefaultsAndBounds(t *testing.T) {
	base := ResiliencyConfig{}
	h := base.HealthSettings()
	if h.Interval != 30*time.Second || h.Timeout != 5*time.Second || h.StaleAfter != 90*time.Second || h.MaxConcurrent != 4 || h.FailureThreshold != 2 || h.SuccessThreshold != 1 || h.UnknownPolicy != "deny" || base.SharedCircuitLease() != 30*time.Second || base.StateTimeoutDuration() != 2*time.Second || base.StateRetentionDuration() != 24*time.Hour {
		t.Fatal("typed default changed")
	}
	if e := (&Config{Resiliency: base}).ValidateActiveResilience(); e != nil {
		t.Fatal(e)
	}
	valid := []ResiliencyConfig{
		{StateTimeout: "100ms", StateRetention: "10m", HealthChecks: &HealthChecksConfig{Interval: "1s", Timeout: "100ms", StaleAfter: "1100ms", MaxConcurrent: activeManagementInt(1), FailureThreshold: activeManagementInt(1), SuccessThreshold: activeManagementInt(1), UnknownPolicy: "allow"}, SharedCircuit: &SharedCircuitConfig{HalfOpenLease: "1s"}},
		{StateTimeout: "1m", StateRetention: "720h", HealthChecks: &HealthChecksConfig{Interval: "1h", Timeout: "1m", StaleAfter: "24h", MaxConcurrent: activeManagementInt(64), FailureThreshold: activeManagementInt(100), SuccessThreshold: activeManagementInt(100)}, SharedCircuit: &SharedCircuitConfig{HalfOpenLease: "10m"}},
		{HealthChecks: &HealthChecksConfig{Interval: "1.001s", Timeout: "100ms", StaleAfter: "1.101s"}},
	}
	for i, p := range valid {
		if e := (&Config{Resiliency: p}).ValidateActiveResilience(); e != nil {
			t.Fatalf("valid boundary%d: %v", i, e)
		}
	}
	bad := []ResiliencyConfig{
		{StateTimeout: "99ms"}, {StateTimeout: "1m1ms"}, {StateTimeout: "100.1ms"},
		{StateRetention: "599s"}, {StateRetention: "720h1ms"}, {StateRetention: "600.0001s"},
		{HealthChecks: &HealthChecksConfig{Interval: "999ms"}},
		{HealthChecks: &HealthChecksConfig{Interval: "1h1ms", StaleAfter: "2h"}},
		{HealthChecks: &HealthChecksConfig{Interval: "1.0001s"}},
		{HealthChecks: &HealthChecksConfig{Timeout: "99ms"}},
		{HealthChecks: &HealthChecksConfig{Timeout: "1m1ms"}},
		{HealthChecks: &HealthChecksConfig{Timeout: "100.1ms"}},
		{HealthChecks: &HealthChecksConfig{StaleAfter: "24h1ms"}, StateRetention: "720h"},
		{HealthChecks: &HealthChecksConfig{Interval: "1s", Timeout: "100ms", StaleAfter: "1099ms"}},
		{HealthChecks: &HealthChecksConfig{MaxConcurrent: activeManagementInt(0)}},
		{HealthChecks: &HealthChecksConfig{MaxConcurrent: activeManagementInt(65)}},
		{HealthChecks: &HealthChecksConfig{FailureThreshold: activeManagementInt(0)}},
		{HealthChecks: &HealthChecksConfig{SuccessThreshold: activeManagementInt(101)}},
		{HealthChecks: &HealthChecksConfig{UnknownPolicy: "ALLOW"}},
		{SharedCircuit: &SharedCircuitConfig{HalfOpenLease: "999ms"}},
		{SharedCircuit: &SharedCircuitConfig{HalfOpenLease: "10m1ms"}},
		{SharedCircuit: &SharedCircuitConfig{HalfOpenLease: "1.0001s"}},
		{StateRetention: "10m", HealthChecks: &HealthChecksConfig{StaleAfter: "601s"}},
	}
	for i, p := range bad {
		if (&Config{Resiliency: p}).ValidateActiveResilience() == nil {
			t.Fatalf("accepted invalid boundary%d", i)
		}
	}
}

func TestActiveResilienceManagementConfigStrictJSONAndYAML(t *testing.T) {
	types := []struct {
		name                     string
		valid                    string
		invalidJSON, invalidYAML []string
		fresh                    func() any
	}{
		{"target", `{"path":"/health"}`, []string{`null`, `{}`, `{"path":null}`, `{"path":"/health","method":null}`, `{"path":"/health","success_statuses":null}`, `{"path":"/health","success_statuses":[]}`, `{"path":"/health","success_statuses":[200,200]}`, `{"path":"/health","success_statuses":[200.0]}`, `{"path":"/health","Method":"HEAD"}`, `{"path":"/health","path":"/other"}`, `{"path":"/health","unknown":true}`}, []string{`{path: null}`, `{path: /health, success_statuses: null}`, `{path: /health, success_statuses: []}`, `{path: /health, success_statuses: ["200"]}`, `{path: /health, success_statuses: [0xc8]}`, `{path: /health, method: HEAD, Method: GET}`, `{path: /health, path: /other}`, `{path: /health, unknown: false}`}, func() any { return new(TargetHealthCheck) }},
		{"health", `{}`, []string{`null`, `{"interval":null}`, `{"max_concurrent":null}`, `{"max_concurrent":4.0}`, `{"max_concurrent":"4"}`, `{"Interval":"30s"}`, `{"interval":"30s","interval":"20s"}`, `{"interval":"1s","timeout":"2s","stale_after":"2s"}`, `{"unknown":1}`}, []string{`{interval: null}`, `{timeout: 5}`, `{max_concurrent: 04}`, `{max_concurrent: "4"}`, `{max_concurrent: 4.0}`, `{unknown_policy: true}`, `{Interval: 30s}`, `{interval: 30s, interval: 20s}`, `{unknown: 1}`}, func() any { return new(HealthChecksConfig) }},
		{"shared", `{}`, []string{`null`, `{"half_open_lease":null}`, `{"half_open_lease":30}`, `{"Half_Open_Lease":"30s"}`, `{"half_open_lease":"30s","half_open_lease":"20s"}`, `{"half_open_lease":"100.1ms"}`, `{"unknown":false}`}, []string{`{half_open_lease: null}`, `{half_open_lease: 30}`, `{Half_Open_Lease: 30s}`, `{half_open_lease: 30s, half_open_lease: 20s}`, `{unknown: false}`}, func() any { return new(SharedCircuitConfig) }},
	}
	for _, tc := range types {
		t.Run(tc.name, func(t *testing.T) {
			if e := json.Unmarshal([]byte(tc.valid), tc.fresh()); e != nil {
				t.Fatal("valid explicit default profile", e)
			}
			for i, raw := range tc.invalidJSON {
				if json.Unmarshal([]byte(raw), tc.fresh()) == nil {
					t.Fatalf("malformed JSON%d accepted", i)
				}
			}
			for i, raw := range tc.invalidYAML {
				if yaml.Unmarshal([]byte(raw), tc.fresh()) == nil {
					t.Fatalf("malformed YAML%d accepted", i)
				}
			}
		})
	}
}

func TestActiveResilienceManagementConfigCloneOwnershipAndTargetAdmission(t *testing.T) {
	p := &TargetHealthCheck{Path: "/health"}
	if e := ValidateTargetHealthCheck(p); e != nil || p.EffectiveMethod() != "GET" || !reflect.DeepEqual(p.EffectiveSuccessStatuses(), []int{200}) {
		t.Fatal("omitted defaults", e)
	}
	statuses := p.EffectiveSuccessStatuses()
	statuses[0] = 299
	if !p.Successful(200) || p.Successful(299) {
		t.Fatal("default slice alias")
	}
	empty := &TargetHealthCheck{Path: "/health", SuccessStatuses: []int{}}
	clone := CloneTargetHealthCheck(empty)
	if clone.SuccessStatuses == nil || ValidateTargetHealthCheck(clone) == nil {
		t.Fatal("explicit empty cloned into default")
	}
	p = &TargetHealthCheck{Method: "HEAD", Path: "/health", SuccessStatuses: []int{200, 204}}
	q := CloneTargetHealthCheck(p)
	q.SuccessStatuses[0] = 205
	if p.SuccessStatuses[0] != 200 {
		t.Fatal("target slice shared")
	}
	n := 4
	h := &HealthChecksConfig{MaxConcurrent: &n, FailureThreshold: activeManagementInt(2), SuccessThreshold: activeManagementInt(1)}
	hc := CloneHealthChecksConfig(h)
	*hc.MaxConcurrent = 8
	*hc.FailureThreshold = 3
	*hc.SuccessThreshold = 2
	if *h.MaxConcurrent != 4 || *h.FailureThreshold != 2 || *h.SuccessThreshold != 1 {
		t.Fatal("health pointers shared")
	}
	shared := &SharedCircuitConfig{HalfOpenLease: "20s"}
	copy := CloneSharedCircuitConfig(shared)
	copy.HalfOpenLease = "30s"
	if shared.HalfOpenLease != "20s" {
		t.Fatal("shared settings pointer alias")
	}
	for _, p := range []*TargetHealthCheck{{Path: "https://private.invalid/health"}, {Path: "/a/../health"}, {Path: "/health%2fchild"}, {Path: "/health", Method: "POST"}, {Path: "/health", SuccessStatuses: []int{101}}, {Path: "/health", SuccessStatuses: []int{300}}} {
		if ValidateTargetHealthCheck(p) == nil {
			t.Fatal("unsafe target policy accepted")
		}
	}
}

func TestActiveResilienceManagementConfigMetadataAppendAndOwnership(t *testing.T) {
	old, next := ParameterDefinitionsV22(), ParameterDefinitionsV23()
	if next.Version != 23 || len(next.Parameters) != len(old.Parameters)+2 || !reflect.DeepEqual(old.Parameters, next.Parameters[:len(old.Parameters)]) {
		t.Fatal("historical metadata changed")
	}
	before, e := json.Marshal(next)
	if e != nil {
		t.Fatal(e)
	}
	target, ok := next.Parameters[len(old.Parameters)].(TargetHealthDefinition)
	if !ok {
		t.Fatal("missing target descriptor")
	}
	target.Method.Values[0] = "changed"
	target.SuccessStatuses.Default[0] = 299
	global, ok := next.Parameters[len(old.Parameters)+1].(ActiveResilienceDefinition)
	if !ok {
		t.Fatal("missing global descriptor")
	}
	global.Fields[0].Default = "changed"
	for i := range global.Fields {
		if len(global.Fields[i].Values) > 0 {
			global.Fields[i].Values[0] = "changed"
		}
	}
	again, _ := json.Marshal(ParameterDefinitionsV23())
	if !bytes.Equal(before, again) {
		t.Fatal("caller poisoned a later metadata response")
	}
}
