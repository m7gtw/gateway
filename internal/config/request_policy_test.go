package config

import (
	"encoding/json"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestRequestPolicyYAMLAndAPIShapesValidate(t *testing.T) {
	c := extensionConfig(t)
	var target Target
	err := yaml.Unmarshal([]byte(`
provider: openai
model: gpt-5-mini
request_defaults:
  reasoning_effort: {effort: high, summary: auto}
  service_tier: flex
  temperature: 1
  max_completion_tokens: 512
  seed: 42
request_overrides: {store: false, parallel_tool_calls: false}
max_output_tokens: 1024
drop_parameters: [logit_bias]
`), &target)
	if err != nil {
		t.Fatal(err)
	}
	c.Models[0].Targets = []Target{target}
	c.Models[0].UnsupportedParameters = UnsupportedParametersDrop
	if err := c.Validate(); err != nil {
		t.Fatal("YAML policy:", err)
	}
	// The admin API decodes the same model from JSON (numbers as float64)
	// and saves it through the same validation.
	raw, err := json.Marshal(c.Models[0])
	if err != nil {
		t.Fatal(err)
	}
	var fromAPI Model
	if err := json.Unmarshal(raw, &fromAPI); err != nil {
		t.Fatal(err)
	}
	c.Models[0] = fromAPI
	if err := c.Validate(); err != nil {
		t.Fatal("JSON round trip:", err)
	}
	for name, value := range fromAPI.Targets[0].RequestDefaults {
		if _, err := RequestParameterJSON(name, value); err != nil {
			t.Fatal(name, err)
		}
	}
	if got, _ := RequestParameterJSON("seed", fromAPI.Targets[0].RequestDefaults["seed"]); string(got) != "42" {
		t.Fatalf("integer kept its form: %s", got)
	}
}

func TestRequestPolicyValidationRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*Model)
		want   string
	}{
		{"unknown parameter", func(m *Model) { m.Targets[0].RequestDefaults = map[string]any{"logit_bias": map[string]any{}} }, "not an allowed request parameter"},
		{"wrong type", func(m *Model) { m.Targets[0].RequestDefaults = map[string]any{"temperature": "hot"} }, "temperature must be a number"},
		{"out of range", func(m *Model) { m.Targets[0].RequestOverrides = map[string]any{"top_p": 1.5} }, "between 0 and 1"},
		{"bool as string", func(m *Model) { m.Targets[0].RequestOverrides = map[string]any{"store": "false"} }, "store must be a boolean"},
		{"fractional limit", func(m *Model) { m.Targets[0].RequestDefaults = map[string]any{"max_tokens": 10.5} }, "whole number"},
		{"effort object member", func(m *Model) {
			m.Targets[0].RequestDefaults = map[string]any{"reasoning_effort": map[string]any{"budget": "x"}}
		}, "accepts only effort and summary"},
		{"verbosity value", func(m *Model) { m.Targets[0].RequestDefaults = map[string]any{"verbosity": "loud"} }, "low, medium or high"},
		{"two output limits", func(m *Model) {
			m.Targets[0].RequestDefaults = map[string]any{"max_tokens": 10, "max_completion_tokens": 10}
		}, "not both"},
		{"limit above ceiling", func(m *Model) {
			m.Targets[0].MaxOutputTokens = 100
			m.Targets[0].RequestOverrides = map[string]any{"max_tokens": 200}
		}, "exceeds max_output_tokens"},
		{"negative ceiling", func(m *Model) { m.Targets[0].MaxOutputTokens = -1 }, "max_output_tokens"},
		{"default and override", func(m *Model) {
			m.Targets[0].RequestDefaults = map[string]any{"seed": 1}
			m.Targets[0].RequestOverrides = map[string]any{"seed": 2}
		}, "both request_defaults and request_overrides"},
		{"drop protected", func(m *Model) { m.Targets[0].DropParameters = []string{"messages"} }, "cannot remove messages"},
		{"drop repeated", func(m *Model) { m.Targets[0].DropParameters = []string{"user", "user"} }, "repeats user"},
		{"drop and set", func(m *Model) {
			m.Targets[0].DropParameters = []string{"temperature"}
			m.Targets[0].RequestDefaults = map[string]any{"temperature": 1}
		}, "both dropped and set"},
		{"drop name shape", func(m *Model) { m.Targets[0].DropParameters = []string{"Temperature"} }, "lowercase"},
		{"unsupported mode", func(m *Model) { m.UnsupportedParameters = "ignore" }, "refuse or drop"},
		{"non-text alias", func(m *Model) {
			m.Capabilities = []string{"embeddings"}
			m.Targets[0].MaxOutputTokens = 10
		}, "applies only to chat"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := extensionConfig(t)
			tc.mutate(&c.Models[0])
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}
