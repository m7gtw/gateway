package guardrailpolicies

import (
	"slices"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Every template is a set of guardrails the configuration accepts as it
// ships, and none lists the opt-in generic_secret detector: a heuristic
// with false positives is never part of a preset.
func TestPolicyTemplatesAreValidAndLeaveGenericSecretOut(t *testing.T) {
	c := &config.Config{Models: []config.Model{{ID: "moderate", Capabilities: []string{"moderations"}}}}
	templates := policyTemplates(c)
	if len(templates) == 0 {
		t.Fatal("no template")
	}
	seen := map[string]bool{}
	for _, tpl := range templates {
		if seen[tpl.ID] || tpl.Name == "" || tpl.Description == "" || len(tpl.Guardrails) == 0 {
			t.Fatalf("template %+v", tpl)
		}
		seen[tpl.ID] = true
		for _, g := range tpl.Guardrails {
			if err := g.Validate(nil); err != nil {
				t.Errorf("%s: %v", tpl.ID, err)
			}
			if slices.Contains(g.Detectors, config.GenericSecretDetector) {
				t.Errorf("%s: guardrail %s lists %s", tpl.ID, g.ID, config.GenericSecretDetector)
			}
			if g.DefaultOn == nil || *g.DefaultOn {
				t.Errorf("%s: guardrail %s must run only through its policy", tpl.ID, g.ID)
			}
		}
	}
}

// The presets named after a regulation select detectors and say what they
// are: a preset, never a claim of compliance, with what they leave out.
func TestRegulationPresetsSelectDetectorsAndClaimNothing(t *testing.T) {
	want := map[string][]string{
		"gdpr-preset":  {"email", "phone", "iban", "credit_card", "dni_nie", "ipv4", "ipv6"},
		"pci-preset":   {"credit_card"},
		"hipaa-preset": {"email", "phone", "us_ssn", "credit_card", "iban", "ipv4", "ipv6"},
	}
	found := 0
	for _, tpl := range policyTemplates(&config.Config{}) {
		detectors, ok := want[tpl.ID]
		if !ok {
			continue
		}
		found++
		if !tpl.Available || len(tpl.Guardrails) != 1 || tpl.Guardrails[0].Mode != "mask" || !slices.Equal(tpl.Guardrails[0].Detectors, detectors) {
			t.Errorf("%s: %+v", tpl.ID, tpl.Guardrails)
		}
		text := strings.ToLower(tpl.Name + " " + tpl.Description + " " + tpl.Guardrails[0].Name)
		if !strings.Contains(text, "preset") || !strings.Contains(text, "not a compliance statement") || !strings.Contains(text, "does not find") {
			t.Errorf("%s must say it is a preset and what it leaves out: %q", tpl.ID, text)
		}
		for _, claim := range []string{"compliant", "certified", "ensures", "guarantee", "meets"} {
			if strings.Contains(text, claim) {
				t.Errorf("%s claims %q: %q", tpl.ID, claim, text)
			}
		}
	}
	if found != len(want) {
		t.Fatalf("found %d of %d regulation presets", found, len(want))
	}
}
