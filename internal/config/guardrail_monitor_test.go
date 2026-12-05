package config

import "testing"

func TestMonitorGuardrailValidation(t *testing.T) {
	pct := func(n int) *int { return &n }
	moderation := &GuardrailProvider{Type: "moderation", Model: "mod"}
	models := map[string]bool{"mod": true}
	for name, g := range map[string]Guardrail{
		"local monitor, defaults":      {Mode: "monitor", Detectors: []string{"email"}},
		"local monitor that masks":     {Mode: "monitor", MonitorAction: "mask", SamplePercent: pct(0), Detectors: []string{"email"}},
		"full sample":                  {Mode: "monitor", SamplePercent: pct(100), Detectors: []string{"email"}},
		"provider monitor":             {Mode: "monitor", Provider: moderation},
		"provider monitor, block":      {Mode: "monitor", MonitorAction: "block", Provider: moderation, SamplePercent: pct(10)},
		"refusal on a monitor block":   {Mode: "monitor", Stages: []string{"output"}, Refusal: "Withheld.", Provider: moderation},
		"refusal on a local monitor":   {Mode: "monitor", Stages: []string{"output"}, Refusal: "Withheld.", Detectors: []string{"email"}},
		"block keeps working":          {Mode: "block", Detectors: []string{"email"}},
		"provider block keeps working": {Mode: "block", Provider: moderation},
	} {
		g.ID, g.Name = "g", "G"
		if err := g.Validate(models); err != nil {
			t.Fatalf("%s refused: %v", name, err)
		}
	}
	for name, g := range map[string]Guardrail{
		"unknown mode":                    {Mode: "watch", Detectors: []string{"email"}},
		"sample on block":                 {Mode: "block", SamplePercent: pct(50), Detectors: []string{"email"}},
		"action on mask":                  {Mode: "mask", MonitorAction: "block", Detectors: []string{"email"}},
		"bad action":                      {Mode: "monitor", MonitorAction: "refuse", Detectors: []string{"email"}},
		"sample below zero":               {Mode: "monitor", SamplePercent: pct(-1), Detectors: []string{"email"}},
		"sample above 100":                {Mode: "monitor", SamplePercent: pct(101), Detectors: []string{"email"}},
		"provider monitor that masks":     {Mode: "monitor", MonitorAction: "mask", Provider: moderation},
		"refusal on a monitor that masks": {Mode: "monitor", MonitorAction: "mask", Stages: []string{"output"}, Refusal: "Withheld.", Detectors: []string{"email"}},
		"monitor without detectors":       {Mode: "monitor"},
	} {
		g.ID, g.Name = "g", "G"
		if g.Validate(models) == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	g := Guardrail{Mode: "monitor"}
	if g.EffectiveAction() != "block" || g.MonitorOutcome() != "would_block" || g.Sample() != 100 || !g.Monitor() {
		t.Fatalf("monitor defaults %q %q %d", g.EffectiveAction(), g.MonitorOutcome(), g.Sample())
	}
	g.MonitorAction, g.SamplePercent = "mask", pct(5)
	if g.MonitorOutcome() != "would_mask" || g.Sample() != 5 {
		t.Fatal("monitor fields")
	}
	if (Guardrail{Mode: "mask"}).EffectiveAction() != "mask" {
		t.Fatal("enforcing action")
	}
}
