package gateway

import (
	"net/http"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/api"
	"go.yaml.in/yaml/v3"
)

// Registration does not prove that authorization was reviewed. Keep published
// administrative operations synchronized with the default-deny policy table.
func TestEveryDocumentedControlRouteHasAnAuthorizationDecision(t *testing.T) {
	var spec struct {
		Paths map[string]map[string]yaml.Node `yaml:"paths"`
	}
	if err := yaml.Unmarshal(api.OpenAPI, &spec); err != nil {
		t.Fatal(err)
	}
	for path, methods := range spec.Paths {
		if !strings.HasPrefix(path, "/api/v1/admin/") {
			continue
		}
		for method, node := range methods {
			if method == "parameters" {
				continue
			}
			var operation struct {
				Security []map[string]any `yaml:"security"`
			}
			if err := node.Decode(&operation); err != nil {
				t.Fatal(err)
			}
			if len(operation.Security) == 0 {
				continue
			}
			pattern := strings.ToUpper(method) + " " + strings.Replace(path, "/api/v1/admin/", "/api/admin/", 1)
			if !consoleRouteAllowed("admin", &http.Request{Pattern: pattern}) {
				t.Errorf("documented protected operation has no authorization decision: %s", pattern)
			}
		}
	}
}

// Swagger UI hides untagged operations once any operation has a tag, so every
// operation must carry exactly one tag declared at the top of the contract.
func TestEveryOperationHasADeclaredTag(t *testing.T) {
	var spec struct {
		Tags  []struct{ Name string }         `yaml:"tags"`
		Paths map[string]map[string]yaml.Node `yaml:"paths"`
	}
	if err := yaml.Unmarshal(api.OpenAPI, &spec); err != nil {
		t.Fatal(err)
	}
	declared := map[string]bool{}
	for _, tag := range spec.Tags {
		declared[tag.Name] = true
	}
	for path, methods := range spec.Paths {
		for method, node := range methods {
			if method == "parameters" {
				continue
			}
			var op struct {
				Tags []string `yaml:"tags"`
			}
			if err := node.Decode(&op); err != nil {
				t.Fatal(err)
			}
			if len(op.Tags) != 1 || !declared[op.Tags[0]] {
				t.Errorf("%s %s: needs exactly one declared tag, has %v", method, path, op.Tags)
			}
		}
	}
}
