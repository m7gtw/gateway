package api

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestOpenAPIReviewOperationIDsAndPathParameters(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := yaml.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	methods := map[string]bool{"get": true, "post": true, "put": true, "delete": true, "patch": true, "options": true, "head": true, "trace": true}
	paths, ok := root["paths"].(map[string]any)
	if !ok {
		t.Fatal("paths object absent")
	}
	ids := map[string]string{}
	variables := regexp.MustCompile(`\{([^{}]+)\}`)
	for path, value := range paths {
		item, ok := value.(map[string]any)
		if !ok {
			t.Errorf("invalid path item %s", path)
			continue
		}
		expected := map[string]bool{}
		for _, match := range variables.FindAllStringSubmatch(path, -1) {
			if expected[match[1]] {
				t.Errorf("duplicate template parameter %s in %s", match[1], path)
			}
			expected[match[1]] = true
		}
		for method, operationValue := range item {
			if !methods[method] {
				continue
			}
			operation, ok := operationValue.(map[string]any)
			if !ok {
				t.Errorf("invalid operation %s %s", method, path)
				continue
			}
			location := strings.ToUpper(method) + " " + path
			id, _ := operation["operationId"].(string)
			if id == "" {
				t.Errorf("missing operationId: %s", location)
			} else if previous := ids[id]; previous != "" {
				t.Errorf("duplicate operationId %s: %s and %s", id, previous, location)
			} else {
				ids[id] = location
			}
			actual := map[string]bool{}
			for _, source := range []any{item["parameters"], operation["parameters"]} {
				parameters, _ := source.([]any)
				within := map[string]bool{}
				for _, parameter := range parameters {
					p, err := openAPIReviewParameter(root, parameter)
					if err != nil {
						t.Errorf("%s: %v", location, err)
						continue
					}
					name, _ := p["name"].(string)
					in, _ := p["in"].(string)
					key := in + ":" + name
					if within[key] {
						t.Errorf("duplicate parameter %s in %s", key, location)
					}
					within[key] = true
					if in != "path" {
						continue
					}
					actual[name] = true
					if p["required"] != true {
						t.Errorf("path parameter %s not required in %s", name, location)
					}
					if !expected[name] {
						t.Errorf("path parameter %s absent from template %s", name, location)
					}
				}
			}
			for name := range expected {
				if !actual[name] {
					t.Errorf("template parameter %s missing definition in %s", name, location)
				}
			}
		}
	}
	if len(ids) == 0 {
		t.Fatal("no operations checked")
	}
}
func openAPIReviewParameter(root map[string]any, value any) (map[string]any, error) {
	for depth := 0; depth < 8; depth++ {
		current, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("parameter is not an object")
		}
		ref, present := current["$ref"]
		if !present {
			return current, nil
		}
		pointer, ok := ref.(string)
		if !ok || !strings.HasPrefix(pointer, "#/") {
			return nil, fmt.Errorf("nonlocal/invalid parameter ref")
		}
		var next any = root
		for _, part := range strings.Split(strings.TrimPrefix(pointer, "#/"), "/") {
			key := strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
			object, ok := next.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("unresolved parameter ref %s", pointer)
			}
			next, ok = object[key]
			if !ok {
				return nil, fmt.Errorf("unresolved parameter ref %s", pointer)
			}
		}
		value = next
	}
	return nil, fmt.Errorf("parameter ref depth exceeded")
}
