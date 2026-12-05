package config

import (
	"strings"
	"testing"
)

func TestParseDropParameterGrammar(t *testing.T) {
	for entry, steps := range map[string]int{
		"temperature":                          1,
		"metadata.user_id":                     2,
		"tools[*].input_examples":              3,
		"tools[*].function.parameters.$defs":   5,
		"response_format.json_schema.strict":   3,
		"a[*][*].b":                            4,
		"tools[*].input_schema.properties.a-b": 5,
		"a.b.c.d.e.f.g.h":                      8,
	} {
		got, ok := ParseDropParameter(entry)
		if !ok || len(got) != steps {
			t.Errorf("%q: steps %d ok %v, want %d", entry, len(got), ok, steps)
		}
	}
	for _, entry := range []string{
		"", "Temperature", "tools[*]", "tools[0].a", "tools[*]a", "tools..a", "tools.", ".a", "tools[*].", "a.b c", "a.b.c.d.e.f.g.h.i",
		"tools[*].a[", "a[*", `a."b"`, strings.Repeat("a", 65), "a." + strings.Repeat("b", 65), "a." + strings.Repeat("b.", 100) + "c",
	} {
		if _, ok := ParseDropParameter(entry); ok {
			t.Errorf("%q was accepted", entry)
		}
	}
}

func TestDropParameterPathsAndReasoningSummaryValidation(t *testing.T) {
	valid := Target{DropParameters: []string{"temperature", "tools[*].input_examples", "metadata.user_id"}, RequestDefaults: map[string]any{"reasoning_summary": "auto", "temperature": 0.2}}
	if err := validateTargetRequestPolicy(valid); err == nil || !strings.Contains(err.Error(), "temperature is both dropped and set") {
		t.Fatalf("a dropped and defaulted name: %v", err)
	}
	valid.DropParameters = valid.DropParameters[1:]
	if err := validateTargetRequestPolicy(valid); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		target Target
		want   string
	}{
		{Target{DropParameters: []string{"messages[*].content"}}, "cannot remove messages or anything below it"},
		{Target{DropParameters: []string{"stream_options.include_usage"}}, "cannot remove stream_options or anything below it"},
		{Target{DropParameters: []string{"tools[0].name"}}, "drop_parameters entries are lowercase top-level request fields, or paths"},
		{Target{DropParameters: []string{"metadata.user_id", "metadata.user_id"}}, "repeats metadata.user_id"},
		{Target{RequestDefaults: map[string]any{"reasoning_summary": "summarized"}}, "reasoning_summary must be auto, concise or detailed"},
		{Target{RequestOverrides: map[string]any{"reasoning_summary": true}}, "reasoning_summary must be auto, concise or detailed"},
	} {
		if err := validateTargetRequestPolicy(c.target); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v, want %q", c.target, err, c.want)
		}
	}
}

func TestAttemptTimeoutValidationAndFlag(t *testing.T) {
	c := &Config{Features: map[string]bool{}}
	m := Model{ID: "m", AttemptTimeout: "5s", Targets: []Target{{Provider: "a", Model: "x"}}}
	if err := validateAttemptTimeout(c, m); err != nil {
		t.Fatal(err)
	}
	if d := c.AttemptTimeout(&m); d != 0 {
		t.Fatalf("flag off must not apply the value, got %s", d)
	}
	c.Features["attempt_timeouts"] = true
	if d := c.AttemptTimeout(&m); d.String() != "5s" {
		t.Fatalf("attempt timeout = %s", d)
	}
	if d := c.AttemptTimeout(&Model{ID: "n"}); d != 0 {
		t.Fatalf("an alias without the field has no attempt bound, got %s", d)
	}
	for value, want := range map[string]string{
		"50ms": "between 100ms and 30m", "31m": "between 100ms and 30m", "soon": "between 100ms and 30m", "-1s": "between 100ms and 30m",
		"2m": "must be below the request timeout 2m0s", "5m": "must be below the request timeout",
	} {
		m.AttemptTimeout = value
		if err := validateAttemptTimeout(c, m); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", value, err, want)
		}
	}
	m.AttemptTimeout, m.RequestTimeout = "2m", "10m"
	if err := validateAttemptTimeout(c, m); err != nil {
		t.Errorf("below the alias's own request timeout: %v", err)
	}
	m.AliasOf = "other"
	if err := validateAttemptTimeout(c, m); err == nil {
		t.Error("an alias_of entry takes its timeouts from its canonical model")
	}
}

func TestThinkingModeAndDropPresetValidation(t *testing.T) {
	c := &Config{Providers: []Provider{{ID: "claude", Protocol: "anthropic"}, {ID: "aws", Protocol: "bedrock"}, {ID: "oai", Protocol: "openai"}}}
	chat := Model{ID: "m"}
	for _, ok := range []Target{{Provider: "claude"}, {Provider: "claude", ThinkingMode: ThinkingModeBudget}, {Provider: "claude", ThinkingMode: ThinkingModeAdaptive}, {Provider: "aws", Model: "us.anthropic.claude-test-v1:0", ThinkingMode: ThinkingModeAdaptive}, {Provider: "oai"}, {Provider: "missing"}} {
		if err := c.validateThinkingMode(chat, ok); err != nil {
			t.Errorf("%+v: %v", ok, err)
		}
	}
	// Refused wherever the value would do nothing.
	for _, bad := range []struct {
		model  Model
		target Target
		want   string
	}{
		{chat, Target{Provider: "oai", ThinkingMode: ThinkingModeAdaptive}, "applies only to anthropic and bedrock targets"},
		{chat, Target{Provider: "claude", ThinkingMode: "catalog"}, "must be budget or adaptive"},
		{chat, Target{Provider: "aws", Model: "amazon.nova-pro-v1:0", ThinkingMode: ThinkingModeAdaptive}, "applies only to a Claude model"},
		{chat, Target{Provider: "missing", ThinkingMode: ThinkingModeAdaptive}, "provider is not configured"},
		{Model{ID: "e", Capabilities: []string{"embeddings"}}, Target{Provider: "claude", ThinkingMode: ThinkingModeAdaptive}, "applies only to chat, messages, responses and generate_content aliases"},
	} {
		if err := c.validateThinkingMode(bad.model, bad.target); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("%+v: %v, want %q", bad.target, err, bad.want)
		}
	}
	if !(Target{ThinkingMode: ThinkingModeAdaptive}).AdaptiveThinking() || (Target{}).AdaptiveThinking() || (Target{ThinkingMode: ThinkingModeBudget}).AdaptiveThinking() {
		t.Error("adaptive is opt-in")
	}
	// A preset adds its names after the configured ones, once each.
	got := Target{DropParameters: []string{"top_p", "metadata.user_id"}, DropPresets: []string{"sampling"}}.EffectiveDropParameters()
	if strings.Join(got, ",") != "top_p,metadata.user_id,temperature,top_k" {
		t.Errorf("effective drops: %v", got)
	}
	if !(Target{DropPresets: []string{"sampling"}}).HasRequestPolicy() {
		t.Error("a preset is a request policy")
	}
}
