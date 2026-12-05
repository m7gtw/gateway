package config

import (
	"strings"
	"testing"
)

// YAML requirements are checked for shape only, so the flags and the tag
// taxonomy they depend on stay switchable at runtime.
func TestAttributionRequirementsValidateShapeOnly(t *testing.T) {
	c := &Config{Features: map[string]bool{}, Keys: []Key{{ID: "k", Require: AttributionRequirement{EndUser: true, Tags: []string{"project"}}}}, TeamRequirements: []TeamRequirement{{Team: "platform", Require: AttributionRequirement{EndUser: true}}}}
	if err := c.validateAttributionRequirements(); err != nil {
		t.Fatal("flags off and a tag outside the taxonomy must not fail validation:", err)
	}
	for label, bad := range map[string]*Config{
		"duplicate team": {TeamRequirements: []TeamRequirement{{Team: "platform"}, {Team: "platform"}}},
		"invalid team":   {TeamRequirements: []TeamRequirement{{Team: "Bad Team"}}},
		"duplicate tag":  {Keys: []Key{{ID: "k", Require: AttributionRequirement{Tags: []string{"a", "a"}}}}},
		"invalid tag":    {Keys: []Key{{ID: "k", Require: AttributionRequirement{Tags: []string{"bad tag"}}}}},
		"too many tags":  {TeamRequirements: []TeamRequirement{{Team: "platform", Require: AttributionRequirement{Tags: strings.Split("a,b,c,d,e,f,g,h,i", ",")}}}},
	} {
		if err := bad.validateAttributionRequirements(); err == nil {
			t.Errorf("%s accepted", label)
		}
	}
}
