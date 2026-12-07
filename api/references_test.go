package api

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// Route parity alone cannot detect an unresolved schema/parameter reference.
func TestLocalOpenAPIReferencesResolve(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err = yaml.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	var walk func(any)
	walk = func(value any) {
		switch current := value.(type) {
		case map[string]any:
			for name, item := range current {
				if name == "$ref" {
					ref, ok := item.(string)
					if !ok {
						t.Errorf("non-string ref")
						continue
					}
					if strings.HasPrefix(ref, "#/") {
						if !resolvesOpenAPIReference(root, ref) {
							t.Errorf("unresolved ref %s", ref)
						}
					}
				}
				walk(item)
			}
		case []any:
			for _, item := range current {
				walk(item)
			}
		}
	}
	walk(root)
}

func TestOpenAPIComponentKinds(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err = yaml.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	components := root["components"].(map[string]any)
	for name, value := range components["responses"].(map[string]any) {
		if !validResponseObject(value) {
			t.Errorf("response %s is not a Response Object or valid Reference Object", name)
		}
	}
	for name, value := range components["parameters"].(map[string]any) {
		parameter, ok := value.(map[string]any)
		if !ok {
			t.Errorf("parameter %s not object", name)
			continue
		}
		if _, ok = parameter["name"].(string); !ok {
			t.Errorf("parameter %s lacks name", name)
		}
		switch parameter["in"] {
		case "path", "query", "header", "cookie":
		default:
			t.Errorf("parameter %s has invalid in", name)
		}
	}
	for name, value := range components["schemas"].(map[string]any) {
		switch value.(type) {
		case map[string]any, bool:
		default:
			t.Errorf("schema %s is not a 3.1 Schema Object/boolean", name)
		}
	}
}

func validResponseObject(value any) bool {
	response, ok := value.(map[string]any)
	if !ok {
		return false
	}
	_, ref := response["$ref"]
	if !ref {
		if _, ok := response["description"].(string); !ok {
			return false
		}
	}
	for name := range response {
		if ref {
			if name != "$ref" && name != "summary" && name != "description" {
				return false
			}
			continue
		}
		switch name {
		case "description", "headers", "content", "links":
		default:
			if !strings.HasPrefix(name, "x-") {
				return false
			}
		}
	}
	return true
}
func TestOpenAPIInlineResponseObjects(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err = yaml.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	for path, pathValue := range root["paths"].(map[string]any) {
		item := pathValue.(map[string]any)
		for method, operationValue := range item {
			switch method {
			case "get", "put", "post", "delete", "patch", "head", "options", "trace":
				operation := operationValue.(map[string]any)
				responses, ok := operation["responses"].(map[string]any)
				if !ok {
					t.Errorf("%s %s lacks responses", method, path)
					continue
				}
				for status, response := range responses {
					if !validResponseObject(response) {
						t.Errorf("%s %s %s is not a valid Response Object", method, path, status)
					}
				}
			}
		}
	}
}
func TestResponseObjectRejectsUnquotedCommaRegression(t *testing.T) {
	var value map[string]any
	if err := yaml.Unmarshal([]byte("{description: Source URL, fetched timestamp}"), &value); err != nil {
		t.Fatal(err)
	}
	if validResponseObject(value) {
		t.Fatal("YAML comma generated an unexpected property without detection")
	}
	if !validResponseObject(map[string]any{"description": "Source URL, fetched timestamp"}) {
		t.Fatal("quoted description should remain valid")
	}
}

// JSON Pointer indexes arrays as well as object properties. Metadata's
// immutable historical definitions deliberately share indexed constraints.
func resolvesOpenAPIReference(root any, ref string) bool {
	node := root
	for _, key := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		key = strings.ReplaceAll(strings.ReplaceAll(key, "~1", "/"), "~0", "~")
		switch current := node.(type) {
		case map[string]any:
			var ok bool
			node, ok = current[key]
			if !ok {
				return false
			}
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(current) || strconv.Itoa(i) != key {
				return false
			}
			node = current[i]
		default:
			return false
		}
	}
	return true
}
func TestOpenAPIPointerArraysAndEscapedKeys(t *testing.T) {
	root := map[string]any{"schemas": []any{map[string]any{"a/b~c": true}}}
	for _, ref := range []string{"#/schemas/0/a~1b~0c", "#/schemas/0"} {
		if !resolvesOpenAPIReference(root, ref) {
			t.Fatal("valid pointer rejected", ref)
		}
	}
	for _, ref := range []string{"#/schemas/01/a~1b~0c", "#/schemas/-1", "#/schemas/1", "#/schemas/-", "#/schemas/no-index", "#/missing/0", "#/schemas/0/missing"} {
		if resolvesOpenAPIReference(root, ref) {
			t.Fatal("invalid pointer accepted", ref)
		}
	}
}
