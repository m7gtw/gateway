package api_test

import (
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"go.yaml.in/yaml/v3"
)

// Both plan writes and catalog reads use this vocabulary. A stale enum or a
// smaller maxItems makes a fully entitled plan impossible for generated clients.
func TestEntitlementRightsContractMatchesRuntime(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]yaml.Node `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	want := config.EntitlementRights()
	for _, name := range []string{"EntitlementPlan", "EntitlementPlanView", "EntitlementCatalog"} {
		node := spec.Components.Schemas[name].Properties["rights"]
		var rights struct {
			MaxItems *int `yaml:"maxItems"`
			Items    struct {
				Enum []string `yaml:"enum"`
			} `yaml:"items"`
		}
		if err := node.Decode(&rights); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := entitlementRightsContract(rights.Items.Enum, rights.MaxItems, want); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// These reproduce the drift found when adding the fourth right. Keep the
	// checker itself honest rather than accepting an empty schema as compatible.
	three := len(want) - 1
	if entitlementRightsContract(want, &three, want) == nil {
		t.Fatal("an enum accepting all rights still cannot limit the array below its size")
	}
	if entitlementRightsContract(want[:three], nil, want) == nil {
		t.Fatal("a stale catalog enum was accepted")
	}
}

func entitlementRightsContract(actual []string, maxItems *int, want []string) error {
	a, w := slices.Clone(actual), slices.Clone(want)
	slices.Sort(a)
	slices.Sort(w)
	if !slices.Equal(a, w) {
		return fmt.Errorf("rights enum %v differs from runtime %v", a, w)
	}
	if maxItems != nil && *maxItems < len(w) {
		return fmt.Errorf("maxItems %d rejects a plan with all %d rights", *maxItems, len(w))
	}
	return nil
}
