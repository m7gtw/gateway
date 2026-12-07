package api

import (
	"os"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// An unquoted comma inside a flow mapping ({description: a, b}) silently
// ends the string and adds a key named "b" with a null value: the published
// description is truncated and the object gains a meaningless member. The
// response-object check covers responses only; this one covers every mapping
// of the document.
func TestOpenAPIFlowMappingsHaveNoCommaFragments(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var root yaml.Node
	if err = yaml.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	for _, fragment := range commaFragments(&root) {
		t.Errorf("line %d: key %q has no value; quote the preceding flow-mapping string", fragment.Line, fragment.Value)
	}
}

func TestCommaFragmentsDetectsUnquotedFlowDescription(t *testing.T) {
	for source, want := range map[string]int{
		"{type: integer, description: Failures (transport, 401, 403) before cooldown}":     2,
		"{name: q, description: Search over name, ID and description}":                     1,
		"{type: integer, description: \"Failures (transport, 401, 403) before cooldown\"}": 0,
		"{default: null, example: null, nullable: }":                                       0,
	} {
		var node yaml.Node
		if err := yaml.Unmarshal([]byte(source), &node); err != nil {
			t.Fatal(err)
		}
		if got := len(commaFragments(&node)); got != want {
			t.Errorf("%s: %d fragments, want %d", source, got, want)
		}
	}
}

// commaFragments returns mapping keys with an empty plain value whose name
// cannot be an OpenAPI or JSON Schema keyword: words with spaces, bare
// numbers or trailing punctuation are what a split sentence leaves behind.
func commaFragments(node *yaml.Node) []*yaml.Node {
	var found []*yaml.Node
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			if value.Kind == yaml.ScalarNode && value.Tag == "!!null" && value.Value == "" && looksLikeFragment(key.Value) {
				found = append(found, key)
			}
		}
	}
	for _, child := range node.Content {
		found = append(found, commaFragments(child)...)
	}
	return found
}

func looksLikeFragment(name string) bool {
	if strings.ContainsAny(name, " \t") || strings.HasSuffix(name, ".") || strings.HasSuffix(name, ")") {
		return true
	}
	return name != "" && strings.Trim(name, "0123456789") == ""
}
