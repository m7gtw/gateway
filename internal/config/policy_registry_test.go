package config

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

func TestPolicyV10FixedLiteralsOwnershipAndLegacy(t *testing.T) {
	old, _ := json.Marshal(ParameterDefinitionsV9())
	if fmt.Sprintf("%x", sha256.Sum256(old)) != "59bf70b0aff718c31d8907f11791657efbb6e1d94099d38936930f512835afc0" {
		t.Fatal("released V9 changed")
	}
	c := ParameterDefinitionsV10()
	if c.Version != 10 || len(c.Parameters) != 96 {
		t.Fatal("V10 size")
	}
	raw, _ := json.Marshal(c)
	var wire struct{ Parameters []map[string]any }
	json.Unmarshal(raw, &wire)
	expected := [][4]string{{"max_input_tokens", "2000000", "1", "100000000"}, {"max_items", "1024", "1", "100000"}, {"max_tools", "128", "1", "4096"}, {"max_content_parts", "128", "1", "4096"}, {"overrun_alert_tolerance_percent", "0", "0", "1000"}, {"overrun_alert_dedupe_seconds", "0", "0", "86400"}}
	for i, w := range expected {
		d := wire.Parameters[86+i]
		if d["key"] != "quotas.settings."+w[0] || d["group"] != "quota" || d["default"] != w[1] || d["minimum"] != w[2] || d["maximum"] != w[3] || d["restart_required"] != false || d["yaml_requires_restart"] != true {
			t.Fatal("quota literal", i, d)
		}
		if i < 4 {
			if d["zero_is_default"] != true || len(d) != 10 {
				t.Fatal("defaulted shape")
			}
		} else {
			if d["presence"] != "default" || d["creation_preset"] != nil || len(d) != 11 {
				t.Fatal("real zero shape")
			}
		}
	}
	for i, w := range []struct {
		key      string
		fallback any
		values   []string
	}{{"models[].routing_strategy", "ordered", []string{"ordered", "cost", "least_busy"}}, {"models[].auto_route.strategy", "semantic", []string{"semantic", "complexity"}}, {"guardrails[].mode", nil, []string{"mask", "block"}}, {"guardrails[].provider.on_error", "block", []string{"block", "allow"}}} {
		d := wire.Parameters[92+i]
		b, _ := json.Marshal(d["values"])
		want, _ := json.Marshal(w.values)
		if d["key"] != w.key || d["default"] != w.fallback || string(b) != string(want) || len(d) != 9 {
			t.Fatal("enum literal", i)
		}
		e := c.Parameters[92+i].(schemaEnumDefinition)
		e.Values[0] = "changed"
		e.Sources[0] = "changed"
		if e.Default != nil {
			*e.Default = "changed"
		}
		c.Parameters[92+i] = e
	}
	fresh, _ := json.Marshal(ParameterDefinitionsV10())
	if string(fresh) != string(raw) {
		t.Fatal("owned descriptors mutated authority")
	}
	prefix, _ := json.Marshal(ParameterDefinitionsV10().Parameters[:86])
	prior, _ := json.Marshal(ParameterDefinitionsV9().Parameters)
	if string(prefix) != string(prior) {
		t.Fatal("prefix changed")
	}
}
func TestPolicyHotGettersHaveNoAllocations(t *testing.T) {
	var result QuotaSettings
	var mode string
	if n := testing.AllocsPerRun(100, func() { result = (QuotaSettings{}).Effective(); mode = (GuardrailProvider{}).FailureMode() }); n != 0 {
		t.Fatal("hot getter allocation", n)
	}
	if result.MaxInputTokens != 2000000 || result.MaxItems != 1024 || result.MaxTools != 128 || result.MaxContentParts != 128 || mode != "block" {
		t.Fatal("actual defaults")
	}
	if (GuardrailProvider{OnError: "allow"}).FailureMode() != "allow" {
		t.Fatal("allow lost")
	}
	if !reflect.DeepEqual(ParameterDefinitionsV9().Parameters, ParameterDefinitionsV10().Parameters[:86]) {
		t.Fatal("legacy shape")
	}
}
