package config

import (
	"bytes"
	"encoding/json"
	"go.yaml.in/yaml/v3"
	"strings"
	"testing"
)

func TestModelRatePolicyDomainAndIndependentFlags(t *testing.T) {
	c := &Config{Models: []Model{{ID: "base"}, {ID: "other", AliasOf: "base"}, {ID: "wild/*"}}, Features: map[string]bool{"rate_limits": true}}
	base := RatePolicy{ID: "model_limit", Subject: "model", SubjectID: "base", RequestsPerWindow: 3}
	for _, window := range []string{"", "1m", "1h", "1d"} {
		p := base
		p.Window = window
		c.RatePolicies = []RatePolicy{p}
		if err := c.ValidateRatePolicies(); err != nil {
			t.Fatal(err)
		}
	}
	for _, alter := range []func(*RatePolicy){
		func(p *RatePolicy) { p.RequestsPerWindow = 0 }, func(p *RatePolicy) { p.RequestsPerWindow = MaxRateRequestsPerWindow + 1 },
		func(p *RatePolicy) { p.Window = "60s" }, func(p *RatePolicy) { p.RPM = 1 }, func(p *RatePolicy) { p.MaxConcurrent = 1 },
		func(p *RatePolicy) { p.SubjectID = "other" }, func(p *RatePolicy) { p.SubjectID = "wild/*" }, func(p *RatePolicy) { p.SubjectID = "wild/model" },
		func(p *RatePolicy) { p.ModelID = "base" },
	} {
		p := base
		alter(&p)
		c.RatePolicies = []RatePolicy{p}
		if c.ValidateRatePolicies() == nil {
			t.Fatalf("invalid policy accepted: %+v", p)
		}
	}
	key := RatePolicy{ID: "key_model_limit", Subject: "key_model", SubjectID: "key-id", ModelID: "base", RequestsPerWindow: 2, Window: "1h"}
	c.RatePolicies = []RatePolicy{base, key}
	if err := c.ValidateRatePolicies(); err != nil {
		t.Fatal(err)
	}
	if c.ModelRatePolicyEnabled(base) || c.ModelRatePolicyEnabled(key) {
		t.Fatal("omitted flags enabled new behavior")
	}
	c.Features["key_model_rate_limits"] = true
	if c.ModelRatePolicyEnabled(key) {
		t.Fatal("long window activated without its flag")
	}
	c.Features["long_window_rate_limits"] = true
	if !c.ModelRatePolicyEnabled(key) || c.ModelRatePolicyEnabled(base) {
		t.Fatal("global model and key-model flags are not independent")
	}
	legacy := RatePolicy{ID: "old", Subject: "key", SubjectID: "key-id", RPM: 2, MaxConcurrent: 3}
	c.RatePolicies = []RatePolicy{legacy}
	if err := c.ValidateRatePolicies(); err != nil {
		t.Fatal("legacy changed", err)
	}
	legacy.RequestsPerWindow = 1
	c.RatePolicies = []RatePolicy{legacy}
	if c.ValidateRatePolicies() == nil {
		t.Fatal("new fields silently applied to legacy profile")
	}
}

func TestModelRateYAMLStrictTypesMergesAndLegacyCompatibility(t *testing.T) {
	valid := `rate_policies:
 - id: policy
   subject: model
   subject_id: base
   requests_per_window: 2
   window: 1h
`
	check := func(raw string) error {
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
			return err
		}
		return validateModelRateYAML(&doc)
	}
	if err := check(valid); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		strings.Replace(valid, "requests_per_window: 2", "requests_per_window: null", 1),
		strings.Replace(valid, "requests_per_window: 2", "requests_per_window: 2.0", 1),
		strings.Replace(valid, "requests_per_window: 2", "requests_per_window: 02", 1),
		strings.Replace(valid, "requests_per_window: 2", "requests_per_window: '2'", 1),
		strings.Replace(valid, "requests_per_window: 2", "requests_per_window: 2\n   requests_per_window: 3", 1),
		strings.Replace(valid, "window: 1h", "window: null", 1),
		"rate_policies:\n - &bad {id: policy, subject: model, subject_id: base, requests_per_window: null}\n - <<: *bad\n   id: second\n",
	} {
		if check(bad) == nil {
			t.Fatal("ambiguous/coerced new profile accepted")
		}
	}
	if err := check("rate_policies:\n - {id: old, subject: key, subject_id: k, rpm: 2, max_concurrent: 0}\n"); err != nil {
		t.Fatal("legacy shape changed", err)
	}
	merged := "rate_policies:\n - &base {id: first, subject: model, subject_id: base, requests_per_window: 2}\n - <<: *base\n   id: second\n   requests_per_window: 3\n"
	if err := check(merged); err != nil {
		t.Fatal("valid effective merge rejected", err)
	}
}

func TestModelRateMetadataV14PreservesPublishedCatalogs(t *testing.T) {
	prior := ParameterDefinitionsV13()
	next := ParameterDefinitionsV14()
	a, _ := json.Marshal(prior.Parameters)
	b, _ := json.Marshal(next.Parameters[:len(prior.Parameters)])
	if !bytes.Equal(a, b) || next.Version != 14 || len(next.Parameters) != len(prior.Parameters)+1 {
		t.Fatal("published metadata changed")
	}
	metadata := RatePolicyMetadata()
	if metadata.RequestsPerWindow.Default != nil || metadata.RequestsPerWindow.Maximum != MaxRateRequestsPerWindow || metadata.Window.Default != DefaultRateWindow {
		t.Fatal("fabricated runtime default")
	}
	metadata.Window.Values[0] = "corrupt"
	if RatePolicyMetadata().Window.Values[0] != "1m" {
		t.Fatal("descriptor aliases mutable state")
	}
}
