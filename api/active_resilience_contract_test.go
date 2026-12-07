package api_test

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"go.yaml.in/yaml/v3"
)

// New metadata crosses Go, the generated console catalog and OpenAPI. Keep the
// finite constraints synchronized rather than merely checking reference names.
func TestActiveResilienceMetadataContract(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				AdditionalProperties any      `yaml:"additionalProperties"`
				Required             []string `yaml:"required"`
				Properties           map[string]struct {
					Const any `yaml:"const"`
				} `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err = yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	rows := []struct {
		name  string
		value any
	}{{"TargetHealthParameterDefinition", config.TargetHealthMetadata()}, {"ActiveResilienceParameterDefinition", config.ActiveResilienceMetadata()}}
	for _, row := range rows {
		schema, ok := spec.Components.Schemas[row.name]
		if !ok {
			t.Fatalf("missing finite descriptor %s", row.name)
		}
		wantJSON, _ := json.Marshal(row.value)
		var want map[string]any
		if err = json.Unmarshal(wantJSON, &want); err != nil {
			t.Fatal(err)
		}
		got := map[string]any{}
		for k, v := range schema.Properties {
			got[k] = v.Const
		}
		gotJSON, _ := json.Marshal(got)
		var normalized map[string]any
		if err = json.Unmarshal(gotJSON, &normalized); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(normalized, want) {
			t.Errorf("%s diverges from runtime metadata", row.name)
		}
		if schema.AdditionalProperties != false || len(schema.Required) != len(want) {
			t.Errorf("%s permits missing/unknown descriptor members", row.name)
		}
	}
}

// An open legacy projection must not accept a payload declaring a newer schema:
// otherwise a malformed newer response can fall back to the open V1 schema.
func TestResilienceNegotiatedResponseDiscriminators(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]any
	if err = yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/admin/resiliency", "/api/v1/admin/resilience"} {
		operation := spec["paths"].(map[string]any)[path].(map[string]any)["get"].(map[string]any)
		response := operation["responses"].(map[string]any)["200"].(map[string]any)
		schema := response["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
		branches, ok := schema["oneOf"].([]any)
		if !ok || len(branches) != 2 {
			t.Fatalf("%s lacks disjoint versioned projections", path)
		}
		legacy := branches[0].(map[string]any)
		constraints, ok := legacy["allOf"].([]any)
		if !ok {
			t.Fatalf("%s permits newer payloads through the open legacy schema", path)
		}
		fenced := false
		for _, constraint := range constraints {
			if deny, ok := constraint.(map[string]any)["not"].(map[string]any); ok {
				if fields, ok := deny["required"].([]any); ok && len(fields) == 1 && fields[0] == "schema_version" {
					fenced = true
				}
			}
		}
		if !fenced {
			t.Errorf("%s legacy branch accepts a declared schema version", path)
		}
	}
}
