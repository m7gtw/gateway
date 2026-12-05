package config

import (
	"strings"
	"testing"
)

func policyConfig() *Config {
	off := false
	return &Config{
		Features: map[string]bool{"guardrail_policies": true},
		Guardrails: []Guardrail{
			{ID: "pii", Mode: "mask", Detectors: []string{"email"}},
			{ID: "secrets", Mode: "block", Detectors: []string{"secret_key"}, DefaultOn: &off},
			{ID: "injection", Mode: "block", Detectors: []string{"prompt_injection"}, DefaultOn: &off},
			{ID: "chat-only", Mode: "block", Detectors: []string{"email"}, Models: []string{"chat"}, DefaultOn: &off},
			{ID: "old", Mode: "mask", Detectors: []string{"email"}, Disabled: true},
		},
		GuardrailPolicies: []GuardrailPolicy{
			{ID: "base", Name: "Base", Guardrails: []string{"secrets", "injection"}},
			{ID: "team-blue", Name: "Blue", Inherit: "base", Remove: []string{"injection", "pii"}, Teams: []string{"blue"}},
			{ID: "key-x", Name: "Key", Guardrails: []string{"chat-only"}, Keys: []string{"key-x"}},
			{ID: "everyone", Name: "All", Guardrails: []string{"injection"}, Models: []string{"*"}},
		},
	}
}

func reasons(steps []PolicyStep) string {
	out := []string{}
	for _, s := range steps {
		out = append(out, s.Guardrail+"="+s.Reason+":"+s.Policy)
	}
	return strings.Join(out, ",")
}

func TestActiveGuardrailsResolution(t *testing.T) {
	c := policyConfig()
	if err := c.ValidateGuardrailPolicies(); err != nil {
		t.Fatal(err)
	}
	// No team or key: default-on guardrails plus the "*" policy.
	on, steps, matched := c.ActiveGuardrails("", "", "chat")
	if !on["pii"] || on["secrets"] || !on["injection"] || on["chat-only"] || on["old"] || strings.Join(matched, ",") != "everyone" {
		t.Fatalf("%v %s", on, reasons(steps))
	}
	// Team blue inherits secrets and injection from base (the step names the
	// policy in the chain that added it), then removes
	// injection and the default pii; removal wins over the "*" policy too.
	on, steps, _ = c.ActiveGuardrails("blue", "", "chat")
	if on["pii"] || !on["secrets"] || on["injection"] {
		t.Fatalf("blue %v %s", on, reasons(steps))
	}
	if !strings.Contains(reasons(steps), "injection=removed by policy:team-blue") || !strings.Contains(reasons(steps), "secrets=added by policy:base") {
		t.Fatal(reasons(steps))
	}
	// A key policy adds a guardrail that is still limited to its models.
	on, _, _ = c.ActiveGuardrails("", "key-x", "chat")
	if !on["chat-only"] {
		t.Fatal("key policy")
	}
	on, steps, _ = c.ActiveGuardrails("", "key-x", "embed")
	if on["chat-only"] || !strings.Contains(reasons(steps), "chat-only=not for this model") || !strings.Contains(reasons(steps), "old=disabled") {
		t.Fatal(reasons(steps))
	}
	// Without the flag, policies do nothing and default_on still holds.
	c.Features["guardrail_policies"] = false
	on, _, matched = c.ActiveGuardrails("blue", "key-x", "chat")
	if !on["pii"] || on["secrets"] || on["chat-only"] || len(matched) != 0 {
		t.Fatalf("flag off %v", on)
	}
}

func TestGuardrailPolicyValidation(t *testing.T) {
	for name, mutate := range map[string]func(*Config){
		"unknown guardrail": func(c *Config) { c.GuardrailPolicies[0].Guardrails = []string{"ghost"} },
		"unknown remove":    func(c *Config) { c.GuardrailPolicies[1].Remove = []string{"ghost"} },
		"unknown parent":    func(c *Config) { c.GuardrailPolicies[1].Inherit = "ghost" },
		"cycle":             func(c *Config) { c.GuardrailPolicies[0].Inherit = "team-blue" },
		"self":              func(c *Config) { c.GuardrailPolicies[0].Inherit = "base" },
		"duplicate":         func(c *Config) { c.GuardrailPolicies[1].ID = "base" },
		"bad id":            func(c *Config) { c.GuardrailPolicies[0].ID = "Base" },
		"no name":           func(c *Config) { c.GuardrailPolicies[0].Name = "" },
		"empty attachment":  func(c *Config) { c.GuardrailPolicies[0].Teams = []string{""} },
	} {
		c := policyConfig()
		mutate(c)
		if c.ValidateGuardrailPolicies() == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}
