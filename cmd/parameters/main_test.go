package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"go.yaml.in/yaml/v3"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestParameterSnapshotGenerationAndDrift(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshot.json")
	var output bytes.Buffer
	if err := execute(nil, &output); err != nil {
		t.Fatal(err)
	}
	want, _ := config.ParameterDefinitionsJSON()
	if !bytes.Equal(output.Bytes(), want) {
		t.Fatal("stdout snapshot differs")
	}
	if err := execute([]string{"-write", "-out", path}, &output); err != nil {
		t.Fatal(err)
	}
	if err := execute([]string{"-check", "-out", path}, &output); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`{}`, `{"version":2,"parameters":[]}`, `{"version":1,"parameters":[{"key":"private-canary"}]}`, string(want) + "\n"} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if err := execute([]string{"-check", "-out", path}, &output); err == nil || strings.Contains(err.Error(), "private-canary") {
			t.Fatal("stale snapshot accepted or disclosed")
		}
	}
	if err := execute([]string{"-check", "-write"}, &output); err == nil {
		t.Fatal("ambiguous modes accepted")
	}
	if err := execute([]string{"-check", "-out", path + "missing"}, &output); err == nil {
		t.Fatal("missing snapshot accepted")
	}
}

func TestParameterOpenAPIDefinitions(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	catalog := schemas["ParameterCatalogV1"].(map[string]any)
	properties := catalog["properties"].(map[string]any)
	if properties["version"].(map[string]any)["const"] != 1 {
		t.Fatal("catalog version drift")
	}
	params := properties["parameters"].(map[string]any)
	if params["minItems"] != 5 || params["maxItems"] != 5 {
		t.Fatal("catalog cardinality drift")
	}
	variants := schemas["DurationParameterDefinition"].(map[string]any)["oneOf"].([]any)
	contains := params["allOf"].([]any)
	defs := config.ParameterDefinitions().Parameters
	if len(variants) != len(defs) || len(contains) != len(defs) {
		t.Fatal("definition count drift")
	}
	for i, d := range defs {
		p := variants[i].(map[string]any)["properties"].(map[string]any)
		want := map[string]string{"key": d.Key, "group": d.Group, "default": d.Default, "minimum": d.Minimum, "maximum": d.Maximum}
		for k, v := range want {
			if p[k].(map[string]any)["const"] != v {
				t.Fatalf("OpenAPI %s/%s drift", d.Key, k)
			}
		}
		src := p["sources"].(map[string]any)
		if src["minItems"] != len(d.Sources) || src["maxItems"] != len(d.Sources) {
			t.Fatal("source count drift")
		}
		values := src["items"].(map[string]any)["enum"].([]any)
		wantValues := make([]any, len(d.Sources))
		for j, s := range d.Sources {
			wantValues[j] = s
		}
		if !reflect.DeepEqual(values, wantValues) {
			t.Fatal("source membership drift")
		}
		rule := contains[i].(map[string]any)
		if rule["minContains"] != 1 || rule["maxContains"] != 1 || rule["contains"].(map[string]any)["properties"].(map[string]any)["key"].(map[string]any)["const"] != d.Key {
			t.Fatal("definition uniqueness drift")
		}
	}
	infra := schemas["InfrastructureSnapshot"].(map[string]any)["properties"].(map[string]any)
	if infra["parameter_catalog"].(map[string]any)["$ref"] != "#/components/schemas/ParameterCatalog" {
		t.Fatal("catalog consumer drift")
	}
}

func TestParameterV2OpenAPITypedDefinitions(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if yaml.Unmarshal(raw, &doc) != nil {
		t.Fatal("invalid schema")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	var catalog struct {
		Version    int
		Parameters []map[string]any
	}
	generated, _ := json.Marshal(config.ParameterDefinitionsV2())
	if json.Unmarshal(generated, &catalog) != nil || catalog.Version != 2 || len(catalog.Parameters) != 14 {
		t.Fatal("producer version drift")
	}
	props := schemas["ParameterCatalogV2"].(map[string]any)["properties"].(map[string]any)
	if props["version"].(map[string]any)["const"] != 2 {
		t.Fatal("OAS version drift")
	}
	array := props["parameters"].(map[string]any)
	if array["minItems"] != 14 || array["maxItems"] != 14 {
		t.Fatal("OAS cardinality drift")
	}
	rules := array["allOf"].([]any)
	if len(rules) != 14 {
		t.Fatal("OAS unique keys drift")
	}
	for i, d := range catalog.Parameters {
		r := rules[i].(map[string]any)
		if r["minContains"] != 1 || r["maxContains"] != 1 || r["contains"].(map[string]any)["properties"].(map[string]any)["key"].(map[string]any)["const"] != d["key"] {
			t.Fatal("OAS unique key drift")
		}
	}
	for _, d := range catalog.Parameters[5:] {
		name := map[string]string{"duration": "NetworkDurationParameterDefinition", "integer": "NetworkIntegerParameterDefinition", "boolean": "NetworkBooleanParameterDefinition"}[d["kind"].(string)]
		spec := schemas[name].(map[string]any)
		base := spec["properties"].(map[string]any)
		p := make(map[string]any)
		for k, v := range base {
			p[k] = v
		}
		if variants, ok := spec["oneOf"].([]any); ok {
			found := false
			for _, v := range variants {
				vp := v.(map[string]any)["properties"].(map[string]any)
				if vp["key"].(map[string]any)["const"] == d["key"] {
					for k, x := range vp {
						p[k] = x
					}
					found = true
					break
				}
			}
			if !found {
				t.Fatal("missing typed variant")
			}
		}
		for _, k := range []string{"key", "kind", "default", "minimum", "maximum", "restart_required"} {
			want := d[k]
			field := p[k].(map[string]any)
			if want == nil {
				if field["type"] != "null" {
					t.Fatal("boolean bound not null")
				}
			} else if field["const"] != want {
				t.Fatalf("typed schema drift %s/%s", d["key"], k)
			}
		}
		if d["kind"] == "integer" && p["zero_is_default"].(map[string]any)["const"] != true {
			t.Fatal("zero normalization missing")
		}
	}
}

func TestParameterV3OpenAPIPoolDefinitionsAndLegacyScope(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if yaml.Unmarshal(raw, &doc) != nil {
		t.Fatal("invalid schema")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	props := schemas["ParameterCatalogV3"].(map[string]any)["properties"].(map[string]any)
	array := props["parameters"].(map[string]any)
	if props["version"].(map[string]any)["const"] != 3 || array["minItems"] != 17 || array["maxItems"] != 17 || len(array["allOf"].([]any)) != 17 {
		t.Fatal("V3 schema scope drift")
	}
	generated, _ := json.Marshal(config.ParameterDefinitionsV3())
	var wire struct {
		Version    int
		Parameters []map[string]any
	}
	if json.Unmarshal(generated, &wire) != nil || wire.Version != 3 || len(wire.Parameters) != 17 {
		t.Fatal("V3 generator scope drift")
	}
	definition := schemas["PoolIntegerParameterDefinition"].(map[string]any)
	if definition["additionalProperties"] != false || len(definition["required"].([]any)) != 9 {
		t.Fatal("pool schema is not closed")
	}
	base := definition["properties"].(map[string]any)
	variants := definition["oneOf"].([]any)
	if len(variants) != 3 {
		t.Fatal("pool variants drift")
	}
	for i, d := range wire.Parameters[14:] {
		p := variants[i].(map[string]any)["properties"].(map[string]any)
		for _, key := range []string{"key", "group", "default", "minimum", "maximum", "zero_is_default"} {
			if p[key].(map[string]any)["const"] != d[key] {
				t.Fatal("pool typed schema drift", key)
			}
		}
		if base["kind"].(map[string]any)["const"] != d["kind"] || base["restart_required"].(map[string]any)["const"] != true {
			t.Fatal("common pool schema drift")
		}
		r := array["allOf"].([]any)[i+14].(map[string]any)
		if r["minContains"] != 1 || r["maxContains"] != 1 || r["contains"].(map[string]any)["properties"].(map[string]any)["key"].(map[string]any)["const"] != d["key"] {
			t.Fatal("pool uniqueness drift")
		}
	}
}

func TestParameterV4OpenAPIDatabaseDurationDefinitions(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if yaml.Unmarshal(raw, &doc) != nil {
		t.Fatal("invalid schema")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	props := schemas["ParameterCatalogV4"].(map[string]any)["properties"].(map[string]any)
	array := props["parameters"].(map[string]any)
	if props["version"].(map[string]any)["const"] != 4 || array["minItems"] != 26 || array["maxItems"] != 26 || len(array["allOf"].([]any)) != 26 {
		t.Fatal("V4 catalog scope drift")
	}
	generated, _ := json.Marshal(config.ParameterDefinitionsV4())
	var wire struct {
		Version    int
		Parameters []map[string]any
	}
	if json.Unmarshal(generated, &wire) != nil || wire.Version != 4 || len(wire.Parameters) != 26 {
		t.Fatal("V4 generator scope drift")
	}
	for i, d := range wire.Parameters[17:] {
		unlimited := i >= 7
		name := "DatabaseDurationParameterDefinition"
		wantCount := 8
		if unlimited {
			name = "DatabaseUnlimitedDurationParameterDefinition"
			wantCount = 9
		}
		spec := schemas[name].(map[string]any)
		if spec["additionalProperties"] != false || len(spec["required"].([]any)) != wantCount {
			t.Fatal("Database duration schema not closed")
		}
		base := spec["properties"].(map[string]any)
		p := make(map[string]any)
		for k, v := range base {
			p[k] = v
		}
		found := false
		for _, v := range spec["oneOf"].([]any) {
			vp := v.(map[string]any)["properties"].(map[string]any)
			if vp["key"].(map[string]any)["const"] == d["key"] {
				for k, x := range vp {
					p[k] = x
				}
				found = true
				break
			}
		}
		if !found {
			t.Fatal("missing PostgreSQL duration variant")
		}
		for _, key := range []string{"key", "group", "kind", "default", "minimum", "maximum", "restart_required"} {
			if p[key].(map[string]any)["const"] != d[key] {
				t.Fatal("Database duration schema drift", key)
			}
		}
		if unlimited {
			if p["zero_is_unlimited"].(map[string]any)["const"] != true || d["zero_is_unlimited"] != true {
				t.Fatal("missing special zero")
			}
		} else if _, ok := p["zero_is_unlimited"]; ok {
			t.Fatal("ordinary duration allows zero marker")
		}
		r := array["allOf"].([]any)[17+i].(map[string]any)
		if r["minContains"] != 1 || r["maxContains"] != 1 || r["contains"].(map[string]any)["properties"].(map[string]any)["key"].(map[string]any)["const"] != d["key"] {
			t.Fatal("Database duration unique key drift")
		}
	}
}

func TestParameterV5OpenAPIAdmissionRuntimeClosedDefinitions(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if yaml.Unmarshal(raw, &doc) != nil {
		t.Fatal("invalid schema")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	props := schemas["ParameterCatalogV5"].(map[string]any)["properties"].(map[string]any)
	array := props["parameters"].(map[string]any)
	if props["version"].(map[string]any)["const"] != 5 || array["minItems"] != 35 || array["maxItems"] != 35 || len(array["allOf"].([]any)) != 35 {
		t.Fatal("V5 cardinality")
	}
	generated, _ := json.Marshal(config.ParameterDefinitionsV5())
	var wire struct {
		Version    int
		Parameters []map[string]any
	}
	if json.Unmarshal(generated, &wire) != nil || wire.Version != 5 || len(wire.Parameters) != 35 {
		t.Fatal("V5 generation")
	}
	names := map[string]string{"admission_integer": "AdmissionIntegerParameterDefinition", "runtime_integer": "RuntimeIntegerParameterDefinition", "fraction": "FractionParameterDefinition"}
	for i, d := range wire.Parameters[26:] {
		spec := schemas[names[d["kind"].(string)]].(map[string]any)
		if spec["additionalProperties"] != false || len(spec["required"].([]any)) != len(d) {
			t.Fatal("V5 descriptor not closed")
		}
		p := map[string]any{}
		for k, v := range spec["properties"].(map[string]any) {
			p[k] = v
		}
		if variants, ok := spec["oneOf"].([]any); ok {
			found := false
			for _, v := range variants {
				vp := v.(map[string]any)["properties"].(map[string]any)
				if vp["key"].(map[string]any)["const"] == d["key"] {
					for k, x := range vp {
						p[k] = x
					}
					found = true
					break
				}
			}
			if !found {
				t.Fatal("missing V5 key")
			}
		}
		for k, value := range d {
			if k == "sources" || k == "sentinels" {
				continue
			}
			if p[k].(map[string]any)["const"] != value {
				t.Fatal("V5 fixed schema drift", d["key"], k)
			}
		}
		if sentinels, ok := d["sentinels"].([]any); ok {
			ss := p["sentinels"].(map[string]any)
			if ss["minItems"] != len(sentinels) || ss["maxItems"] != len(sentinels) {
				t.Fatal("sentinel count")
			}
			prefix := ss["prefixItems"].([]any)
			for j, s := range sentinels {
				v := s.(map[string]any)
				fixed := prefix[j].(map[string]any)["properties"].(map[string]any)
				if fixed["value"].(map[string]any)["const"] != v["value"] || fixed["behavior"].(map[string]any)["const"] != v["behavior"] {
					t.Fatal("ordered sentinel drift")
				}
			}
		}
		r := array["allOf"].([]any)[26+i].(map[string]any)
		if r["minContains"] != 1 || r["maxContains"] != 1 || r["contains"].(map[string]any)["properties"].(map[string]any)["key"].(map[string]any)["const"] != d["key"] {
			t.Fatal("V5 uniqueness")
		}
	}
}

func TestParameterV6OpenAPIManagedClosedVariants(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if yaml.Unmarshal(raw, &doc) != nil {
		t.Fatal("invalid OAS")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	p := schemas["ParameterCatalogV6"].(map[string]any)["properties"].(map[string]any)
	a := p["parameters"].(map[string]any)
	if p["version"].(map[string]any)["const"] != 6 || a["minItems"] != 54 || a["maxItems"] != 54 || len(a["allOf"].([]any)) != 54 {
		t.Fatal("V6 cardinality")
	}
	b, _ := json.Marshal(config.ParameterDefinitionsV6())
	var w struct{ Parameters []map[string]any }
	_ = json.Unmarshal(b, &w)
	for _, d := range w.Parameters[35:] {
		name := "ManagedDurationParameterDefinition"
		if d["kind"] == "managed_integer" {
			name = "ManagedIntegerParameterDefinition"
		}
		found := false
		for _, v := range schemas[name].(map[string]any)["oneOf"].([]any) {
			s := v.(map[string]any)
			props := s["properties"].(map[string]any)
			if props["key"].(map[string]any)["const"] != d["key"] {
				continue
			}
			found = true
			if s["additionalProperties"] != false || len(s["required"].([]any)) != len(d) || len(props) != len(d) {
				t.Fatal("open variant")
			}
			for k, val := range d {
				if k == "sources" {
					continue
				}
				field := props[k].(map[string]any)
				if val == nil {
					if field["type"] != "null" {
						t.Fatal("not explicit null")
					}
				} else if fmt.Sprint(field["const"]) != fmt.Sprint(val) {
					t.Fatal("managed OAS drift", k)
				}
			}
		}
		if !found {
			t.Fatal("missing variant")
		}
	}
}

func TestParameterV7OpenAPICacheClosedDefinitions(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if yaml.Unmarshal(raw, &doc) != nil {
		t.Fatal("OAS parse")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	p := schemas["ParameterCatalogV7"].(map[string]any)["properties"].(map[string]any)
	a := p["parameters"].(map[string]any)
	if p["version"].(map[string]any)["const"] != 7 || a["minItems"] != 65 || a["maxItems"] != 65 || len(a["allOf"].([]any)) != 65 {
		t.Fatal("V7 size")
	}
	b, _ := json.Marshal(config.ParameterDefinitionsV7())
	var wire struct{ Parameters []map[string]any }
	_ = json.Unmarshal(b, &wire)
	names := map[string]string{"managed_duration": "CacheManagedDurationParameterDefinition", "defaulted_integer": "DefaultedIntegerParameterDefinition", "managed_enum": "ManagedEnumParameterDefinition", "conditional_fraction": "ConditionalFractionParameterDefinition"}
	for _, d := range wire.Parameters[54:] {
		found := false
		for _, v := range schemas[names[d["kind"].(string)]].(map[string]any)["oneOf"].([]any) {
			s := v.(map[string]any)
			props := s["properties"].(map[string]any)
			if props["key"].(map[string]any)["const"] != d["key"] {
				continue
			}
			found = true
			if s["additionalProperties"] != false || len(s["required"].([]any)) != len(d) || len(props) != len(d) {
				t.Fatal("open cache shape")
			}
			for k, val := range d {
				field := props[k].(map[string]any)
				if k == "sources" {
					continue
				}
				if val == nil {
					if field["type"] != "null" {
						t.Fatal("not null")
					}
				} else {
					b, _ := json.Marshal(field["const"])
					var actual any
					_ = json.Unmarshal(b, &actual)
					if !reflect.DeepEqual(actual, val) {
						t.Fatal("cache typed OAS drift", k)
					}
				}
			}
		}
		if !found {
			t.Fatal("missing cache schema")
		}
	}
}

func TestParameterV8OpenAPIApplicationClosedDefinitions(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if yaml.Unmarshal(raw, &doc) != nil {
		t.Fatal("OAS parse")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	p := schemas["ParameterCatalogV8"].(map[string]any)["properties"].(map[string]any)
	a := p["parameters"].(map[string]any)
	if p["version"].(map[string]any)["const"] != 8 || a["minItems"] != 82 || a["maxItems"] != 82 || len(a["allOf"].([]any)) != 82 {
		t.Fatal("V8 size")
	}
	b, _ := json.Marshal(config.ParameterDefinitionsV8())
	var wire struct{ Parameters []map[string]any }
	_ = json.Unmarshal(b, &wire)
	names := map[string]string{"managed_duration": "ApplicationDurationParameterDefinition", "defaulted_integer": "ApplicationDefaultedIntegerParameterDefinition", "managed_enum": "ApplicationEnumParameterDefinition", "preserving_integer": "PreservingIntegerParameterDefinition", "vector_integer": "VectorIntegerParameterDefinition", "bounded_map": "BoundedMapParameterDefinition"}
	for _, d := range wire.Parameters[65:] {
		found := false
		name := names[d["kind"].(string)]
		if d["key"] == "secret_manager.refresh_seconds" {
			name = "ApplicationConditionalIntegerParameterDefinition"
		}
		for _, v := range schemas[name].(map[string]any)["oneOf"].([]any) {
			s := v.(map[string]any)
			props := s["properties"].(map[string]any)
			if props["key"].(map[string]any)["const"] != d["key"] {
				continue
			}
			found = true
			if s["additionalProperties"] != false || len(s["required"].([]any)) != len(d) || len(props) != len(d) {
				t.Fatal("open cache shape")
			}
			for k, val := range d {
				field := props[k].(map[string]any)
				if k == "sources" {
					continue
				}
				if val == nil {
					if field["type"] != "null" {
						t.Fatal("not null")
					}
				} else {
					b, _ := json.Marshal(field["const"])
					var actual any
					_ = json.Unmarshal(b, &actual)
					if !reflect.DeepEqual(actual, val) {
						t.Fatal("cache typed OAS drift", k)
					}
				}
			}
		}
		if !found {
			t.Fatal("missing cache schema")
		}
	}
}

func TestParameterV9OpenAPIBootstrapClosedDefinitions(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if yaml.Unmarshal(raw, &doc) != nil {
		t.Fatal("OAS parse")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	p := schemas["ParameterCatalogV9"].(map[string]any)["properties"].(map[string]any)
	a := p["parameters"].(map[string]any)
	if p["version"].(map[string]any)["const"] != 9 || a["minItems"] != 86 || a["maxItems"] != 86 || len(a["allOf"].([]any)) != 86 {
		t.Fatal("V9 size")
	}
	b, _ := json.Marshal(config.ParameterDefinitionsV9())
	var wire struct{ Parameters []map[string]any }
	_ = json.Unmarshal(b, &wire)
	names := map[string]string{"schema_enum": "BootstrapSchemaEnumParameterDefinition", "provider_auth": "ProviderAuthParameterDefinition"}
	for _, d := range wire.Parameters[82:] {
		found := false
		name := names[d["kind"].(string)]

		for _, v := range schemas[name].(map[string]any)["oneOf"].([]any) {
			s := v.(map[string]any)
			props := s["properties"].(map[string]any)
			if props["key"].(map[string]any)["const"] != d["key"] {
				continue
			}
			found = true
			if s["additionalProperties"] != false || len(s["required"].([]any)) != len(d) || len(props) != len(d) {
				t.Fatal("open cache shape")
			}
			for k, val := range d {
				field := props[k].(map[string]any)
				if k == "sources" {
					continue
				}
				if val == nil {
					if field["type"] != "null" {
						t.Fatal("not null")
					}
				} else {
					b, _ := json.Marshal(field["const"])
					var actual any
					_ = json.Unmarshal(b, &actual)
					if !reflect.DeepEqual(actual, val) {
						t.Fatal("cache typed OAS drift", k)
					}
				}
			}
		}
		if !found {
			t.Fatal("missing cache schema")
		}
	}
}

func TestParameterV10OpenAPIPolicyClosedDefinitions(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if yaml.Unmarshal(raw, &doc) != nil {
		t.Fatal("OAS parse")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	p := schemas["ParameterCatalogV10"].(map[string]any)["properties"].(map[string]any)
	a := p["parameters"].(map[string]any)
	if p["version"].(map[string]any)["const"] != 10 || a["minItems"] != 96 || a["maxItems"] != 96 || len(a["allOf"].([]any)) != 96 {
		t.Fatal("V10 size")
	}
	b, _ := json.Marshal(config.ParameterDefinitionsV10())
	var wire struct{ Parameters []map[string]any }
	_ = json.Unmarshal(b, &wire)
	names := map[string]string{"schema_enum": "PolicySchemaEnumParameterDefinition", "defaulted_integer": "QuotaDefaultedIntegerParameterDefinition", "managed_integer": "QuotaManagedIntegerParameterDefinition"}
	for _, d := range wire.Parameters[86:] {
		found := false
		name := names[d["kind"].(string)]

		for _, v := range schemas[name].(map[string]any)["oneOf"].([]any) {
			s := v.(map[string]any)
			props := s["properties"].(map[string]any)
			if props["key"].(map[string]any)["const"] != d["key"] {
				continue
			}
			found = true
			if s["additionalProperties"] != false || len(s["required"].([]any)) != len(d) || len(props) != len(d) {
				t.Fatal("open cache shape")
			}
			for k, val := range d {
				field := props[k].(map[string]any)
				if k == "sources" {
					continue
				}
				if val == nil {
					if field["type"] != "null" {
						t.Fatal("not null")
					}
				} else {
					b, _ := json.Marshal(field["const"])
					var actual any
					_ = json.Unmarshal(b, &actual)
					if !reflect.DeepEqual(actual, val) {
						t.Fatal("cache typed OAS drift", k)
					}
				}
			}
		}
		if !found {
			t.Fatal("missing cache schema")
		}
	}
}

func TestParameterV11OpenAPIEntityClosedDefinitions(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if yaml.Unmarshal(raw, &doc) != nil {
		t.Fatal("OAS parse")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	p := schemas["ParameterCatalogV11"].(map[string]any)["properties"].(map[string]any)
	a := p["parameters"].(map[string]any)
	if p["version"].(map[string]any)["const"] != 11 || a["minItems"] != 100 || a["maxItems"] != 100 || len(a["allOf"].([]any)) != 100 {
		t.Fatal("V11 size")
	}
	b, _ := json.Marshal(config.ParameterDefinitionsV11())
	var wire struct{ Parameters []map[string]any }
	_ = json.Unmarshal(b, &wire)
	names := map[string]string{"schema_enum": "EntitySchemaEnumParameterDefinition"}
	for _, d := range wire.Parameters[96:] {
		found := false
		name := names[d["kind"].(string)]

		for _, v := range schemas[name].(map[string]any)["oneOf"].([]any) {
			s := v.(map[string]any)
			props := s["properties"].(map[string]any)
			if props["key"].(map[string]any)["const"] != d["key"] {
				continue
			}
			found = true
			if s["additionalProperties"] != false || len(s["required"].([]any)) != len(d) || len(props) != len(d) {
				t.Fatal("open cache shape")
			}
			for k, val := range d {
				field := props[k].(map[string]any)
				if k == "sources" {
					continue
				}
				if val == nil {
					if field["type"] != "null" {
						t.Fatal("not null")
					}
				} else {
					b, _ := json.Marshal(field["const"])
					var actual any
					_ = json.Unmarshal(b, &actual)
					if !reflect.DeepEqual(actual, val) {
						t.Fatal("cache typed OAS drift", k)
					}
				}
			}
		}
		if !found {
			t.Fatal("missing cache schema")
		}
	}
}

// V25 appends only the listen backlog; its closed OpenAPI definition must
// match the producer field for field, and the HTTP row/policy schemas carry
// the fourth setting.
func TestParameterV25OpenAPIListenBacklogDefinition(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if yaml.Unmarshal(raw, &doc) != nil {
		t.Fatal("OAS parse")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	p := schemas["ParameterCatalogV25"].(map[string]any)["properties"].(map[string]any)
	a := p["parameters"].(map[string]any)
	if p["version"].(map[string]any)["const"] != 25 || a["minItems"] != 116 || a["maxItems"] != 116 || len(a["allOf"].([]any)) != 116 {
		t.Fatal("V25 size")
	}
	for i, rule := range a["allOf"].([]any)[:115] {
		if rule.(map[string]any)["$ref"] != fmt.Sprintf("#/components/schemas/ParameterCatalogV24/properties/parameters/allOf/%d", i) {
			t.Fatal("V24 uniqueness rule not preserved", i)
		}
	}
	listed := false
	for _, v := range schemas["ParameterCatalog"].(map[string]any)["oneOf"].([]any) {
		listed = listed || v.(map[string]any)["$ref"] == "#/components/schemas/ParameterCatalogV25"
	}
	if !listed {
		t.Fatal("V25 not a catalog variant")
	}
	b, _ := json.Marshal(config.ParameterDefinitionsV25())
	var wire struct{ Parameters []map[string]any }
	_ = json.Unmarshal(b, &wire)
	d := wire.Parameters[115]
	s := schemas["ServerListenBacklogParameterDefinition"].(map[string]any)
	props := s["properties"].(map[string]any)
	if s["additionalProperties"] != false || len(s["required"].([]any)) != len(d) || len(props) != len(d) {
		t.Fatal("open backlog shape")
	}
	for k, val := range d {
		if k == "sources" {
			continue
		}
		if props[k].(map[string]any)["const"] != val {
			t.Fatal("backlog OAS drift", k)
		}
	}
	policy := schemas["HTTPBootPolicy"].(map[string]any)
	if _, ok := policy["properties"].(map[string]any)["listen_backlog"]; !ok || len(policy["required"].([]any)) != 3 {
		t.Fatal("policy backlog must be optional on the wire")
	}
	// Without the V25 selector /boot-settings keeps the three-duration
	// sources, so the backlog member is optional in the schema.
	sources := schemas["HTTPBootSources"].(map[string]any)
	if _, ok := sources["properties"].(map[string]any)["listen_backlog"]; !ok || len(sources["required"].([]any)) != 3 {
		t.Fatal("sources backlog must be optional")
	}
	keys := schemas["HTTPBootSetting"].(map[string]any)["properties"].(map[string]any)["key"].(map[string]any)["enum"].([]any)
	if len(keys) != 4 || keys[3] != "server.listen_backlog" {
		t.Fatal("HTTP row keys", keys)
	}
	settings := schemas["InfrastructureSnapshot"].(map[string]any)["properties"].(map[string]any)["settings"].(map[string]any)
	if settings["minItems"] != 3 || settings["maxItems"] != 4 {
		t.Fatal("HTTP row cardinality")
	}
	// The backlog value pattern is exactly the decimal text 200-65535.
	var pattern string
	for _, rule := range schemas["HTTPBootSetting"].(map[string]any)["allOf"].([]any) {
		then := rule.(map[string]any)["then"].(map[string]any)["properties"].(map[string]any)
		if value, ok := then["value"]; ok {
			pattern = value.(map[string]any)["oneOf"].([]any)[1].(map[string]any)["pattern"].(string)
		}
	}
	re := regexp.MustCompile(pattern)
	for n := 0; n <= 99999; n++ {
		if re.MatchString(strconv.Itoa(n)) != (n >= 200 && n <= 65535) {
			t.Fatal("backlog pattern bound", n)
		}
	}
	for _, text := range []string{"0200", "+300", "4096.0", "4e3", " 4096", ""} {
		if re.MatchString(text) {
			t.Fatal("non-canonical backlog text", text)
		}
	}
	get := doc["paths"].(map[string]any)["/api/v1/admin/boot-settings"].(map[string]any)["get"].(map[string]any)
	selector := get["parameters"].([]any)[0].(map[string]any)
	if selector["name"] != "parameter_catalog_version" || len(selector["schema"].(map[string]any)["enum"].([]any)) != 27 {
		t.Fatal("restart DTO selector", selector)
	}
}

// V26 appends only storage.database.admission_timeout; its closed
// OpenAPI definition matches the producer field for field, and the database
// rows carry the twelfth setting only from V26.
func TestParameterV26OpenAPIAdmissionTimeoutDefinition(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if yaml.Unmarshal(raw, &doc) != nil {
		t.Fatal("OAS parse")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	p := schemas["ParameterCatalogV26"].(map[string]any)["properties"].(map[string]any)
	a := p["parameters"].(map[string]any)
	if p["version"].(map[string]any)["const"] != 26 || a["minItems"] != 117 || a["maxItems"] != 117 || len(a["allOf"].([]any)) != 117 {
		t.Fatal("V26 size")
	}
	for i, rule := range a["allOf"].([]any)[:116] {
		if rule.(map[string]any)["$ref"] != fmt.Sprintf("#/components/schemas/ParameterCatalogV25/properties/parameters/allOf/%d", i) {
			t.Fatal("V25 uniqueness rule not preserved", i)
		}
	}
	listed := false
	for _, v := range schemas["ParameterCatalog"].(map[string]any)["oneOf"].([]any) {
		listed = listed || v.(map[string]any)["$ref"] == "#/components/schemas/ParameterCatalogV26"
	}
	if !listed {
		t.Fatal("V26 not a catalog variant")
	}
	b, _ := json.Marshal(config.ParameterDefinitionsV26())
	var wire struct{ Parameters []map[string]any }
	_ = json.Unmarshal(b, &wire)
	d := wire.Parameters[116]
	s := schemas["DatabaseAdmissionTimeoutParameterDefinition"].(map[string]any)
	props := s["properties"].(map[string]any)
	if s["additionalProperties"] != false || len(s["required"].([]any)) != len(d) || len(props) != len(d) {
		t.Fatal("open admission shape")
	}
	for k, val := range d {
		if k == "sources" {
			continue
		}
		if props[k].(map[string]any)["const"] != val {
			t.Fatal("admission OAS drift", k)
		}
	}
	rows := schemas["DatabaseBootSummary"].(map[string]any)["properties"].(map[string]any)["configured"].(map[string]any)
	keys := schemas["DatabasePolicySetting"].(map[string]any)["properties"].(map[string]any)["key"].(map[string]any)["enum"].([]any)
	if rows["minItems"] != 11 || rows["maxItems"] != 12 || len(keys) != 12 || keys[11] != "storage.database.admission_timeout" {
		t.Fatal("database row cardinality", rows, keys)
	}
	get := doc["paths"].(map[string]any)["/api/v1/admin/config"].(map[string]any)["get"].(map[string]any)
	selector := get["parameters"].([]any)[0].(map[string]any)
	if selector["name"] != "parameter_catalog_version" || len(selector["schema"].(map[string]any)["enum"].([]any)) != 27 {
		t.Fatal("config selector", selector)
	}
}

// V27 appends only models[].attempt_timeout; its closed OpenAPI
// definition matches the producer field for field.
func TestParameterV27OpenAPIAttemptTimeoutDefinition(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if yaml.Unmarshal(raw, &doc) != nil {
		t.Fatal("OAS parse")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	p := schemas["ParameterCatalogV27"].(map[string]any)["properties"].(map[string]any)
	a := p["parameters"].(map[string]any)
	if p["version"].(map[string]any)["const"] != 27 || a["minItems"] != 118 || a["maxItems"] != 118 || len(a["allOf"].([]any)) != 118 {
		t.Fatal("V27 size")
	}
	for i, rule := range a["allOf"].([]any)[:117] {
		if rule.(map[string]any)["$ref"] != fmt.Sprintf("#/components/schemas/ParameterCatalogV26/properties/parameters/allOf/%d", i) {
			t.Fatal("V26 uniqueness rule not preserved", i)
		}
	}
	listed := false
	for _, v := range schemas["ParameterCatalog"].(map[string]any)["oneOf"].([]any) {
		listed = listed || v.(map[string]any)["$ref"] == "#/components/schemas/ParameterCatalogV27"
	}
	if !listed {
		t.Fatal("V27 not a catalog variant")
	}
	b, _ := json.Marshal(config.ParameterDefinitionsV27())
	var wire struct{ Parameters []map[string]any }
	_ = json.Unmarshal(b, &wire)
	if len(wire.Parameters) != 118 {
		t.Fatal("V27 producer size")
	}
	d := wire.Parameters[117]
	s := schemas["ModelAttemptTimeoutParameterDefinition"].(map[string]any)
	props := s["properties"].(map[string]any)
	if s["additionalProperties"] != false || len(s["required"].([]any)) != len(d) || len(props) != len(d) {
		t.Fatal("open attempt timeout shape", len(d), len(props))
	}
	for k, val := range d {
		if k == "sources" {
			continue
		}
		prop := props[k].(map[string]any)
		if val == nil {
			if prop["type"] != "null" {
				t.Fatal("attempt timeout OAS drift", k)
			}
			continue
		}
		if prop["const"] != val {
			t.Fatal("attempt timeout OAS drift", k, prop["const"], val)
		}
	}
	// The released V26 projection keeps its exact size.
	if len(config.ParameterDefinitionsV26().Parameters) != 117 {
		t.Fatal("V26 changed")
	}
}
