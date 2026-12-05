package config

import (
	"strings"
	"testing"
)

// A judge guardrail names an evaluator and its bounds, takes no
// other provider's settings, and never inspects a stream.
func TestJudgeGuardrailValidation(t *testing.T) {
	base := func(p GuardrailProvider) Guardrail {
		p.Type = "judge"
		return Guardrail{ID: "judged", Name: "Judged", Mode: "block", Stages: []string{"input", "output"}, Provider: &p}
	}
	ok := base(GuardrailProvider{Evaluator: "ev_1"})
	if err := ok.Validate(nil); err != nil {
		t.Fatal(err)
	}
	if !ok.RefusesStreams() {
		t.Fatal("a judge guardrail must refuse streams")
	}
	if ok.Provider.JudgeMaxTokens() != DefaultJudgeGuardrailMaxTokens || ok.Provider.JudgeMaxInputChars() != DefaultJudgeGuardrailMaxInputChars {
		t.Fatal("defaults")
	}
	monitor := base(GuardrailProvider{Evaluator: "ev_1", MaxTokens: 600, MaxInputChars: 100, Timeout: "2s", OnError: "allow"})
	monitor.Mode = "monitor"
	if err := monitor.Validate(nil); err != nil {
		t.Fatal(err)
	}
	for name, g := range map[string]Guardrail{
		"no evaluator":     base(GuardrailProvider{}),
		"bad evaluator":    base(GuardrailProvider{Evaluator: "ev 1"}),
		"few tokens":       base(GuardrailProvider{Evaluator: "ev_1", MaxTokens: 15}),
		"many tokens":      base(GuardrailProvider{Evaluator: "ev_1", MaxTokens: 601}),
		"few characters":   base(GuardrailProvider{Evaluator: "ev_1", MaxInputChars: 99}),
		"many characters":  base(GuardrailProvider{Evaluator: "ev_1", MaxInputChars: 100001}),
		"an endpoint":      base(GuardrailProvider{Evaluator: "ev_1", Endpoint: "https://x.example"}),
		"a model":          base(GuardrailProvider{Evaluator: "ev_1", Model: "m"}),
		"bad on_error":     base(GuardrailProvider{Evaluator: "ev_1", OnError: "maybe"}),
		"a slow timeout":   base(GuardrailProvider{Evaluator: "ev_1", Timeout: "31s"}),
		"stream inspected": func() Guardrail { g := base(GuardrailProvider{Evaluator: "ev_1"}); g.Stream = "inspect"; return g }(),
		"a mask":           func() Guardrail { g := base(GuardrailProvider{Evaluator: "ev_1"}); g.Mode = "mask"; return g }(),
	} {
		if err := g.Validate(nil); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	other := Guardrail{ID: "mod", Name: "Mod", Mode: "block", Provider: &GuardrailProvider{Type: "moderation", Model: "m", Evaluator: "ev_1"}}
	if err := other.Validate(nil); err == nil || !strings.Contains(err.Error(), "judge") {
		t.Fatal("an evaluator on another provider type", err)
	}
}
