package config

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func typedPromptFixture(t *testing.T, schema string) PromptDefinition {
	t.Helper()
	var input PromptInputSchema
	if err := json.Unmarshal([]byte(schema), &input); err != nil {
		t.Fatal(err)
	}
	return PromptDefinition{ID: "typed", Team: "team_example", Name: "Typed", SchemaProfile: PromptJSONSchemaProfile, Messages: []PromptMessage{{Role: "user", Content: "{{value}}"}}, InputSchema: input}
}
func TestPromptJSONSchemaTypedValidationAndSinglePass(t *testing.T) {
	schema := `{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","additionalProperties":false,"required":["value"],"properties":{"value":{"type":"object","additionalProperties":false,"required":["count"],"properties":{"count":{"type":"integer","minimum":1,"maximum":3},"note":{"type":["string","null"],"maxLength":3}}}}}`
	p := typedPromptFixture(t, schema)
	if err := ValidatePrompt(p); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		input, want string
		valid       bool
	}{
		{`{"value":{"count":1.0,"note":null}}`, `{"count":1,"note":null}`, true},
		{`{"value":{"count":1e0,"note":"🙂界"}}`, `{"count":1,"note":"🙂界"}`, true},
		{`{"value":{"count":1.5}}`, "", false}, {`{"value":{"count":4}}`, "", false}, {`{"value":{"count":1,"extra":true}}`, "", false}, {`{"value":{"count":1,"note":"abcd"}}`, "", false}, {`{"value":{}}`, "", false}, {`{}`, "", false},
	} {
		out, err := RenderPromptJSON(p, []byte(tc.input))
		if (err == nil) != tc.valid {
			t.Fatalf("valid=%v: %v", tc.valid, err)
		}
		if tc.valid && out[0].Content != tc.want {
			t.Fatalf("render %q", out[0].Content)
		}
	}
	p = typedPromptFixture(t, `{"type":"object","properties":{"value":{"type":["string","null"]}},"additionalProperties":false}`)
	for _, tc := range []struct{ raw, want string }{{`{}`, ""}, {`{"value":null}`, "null"}, {`{"value":"{{value}}"}`, "{{value}}"}} {
		out, err := RenderPromptJSON(p, []byte(tc.raw))
		if err != nil || out[0].Content != tc.want {
			t.Fatal(err, out)
		}
	}
}
func TestPromptJSONSchemaNumericDomainAndSourcePreservation(t *testing.T) {
	p := typedPromptFixture(t, `{"type":"object","properties":{"value":{"type":"number"}},"additionalProperties":false}`)
	for _, n := range []string{"0.1", "-0", "1.0", "1e0", "9007199254740991", "-9007199254740991"} {
		if _, err := RenderPromptJSON(p, []byte(`{"value":`+n+`}`)); err != nil {
			t.Fatalf("valid number %s: %v", n, err)
		}
	}
	for _, n := range []string{"0.10000000000000001", "9007199254740990.5", "9007199254740992", "-9007199254740992", "0e999", "1e-309", "1e-9999999999999999999999999999999999999999999999999999999999999999"} {
		if _, err := RenderPromptJSON(p, []byte(`{"value":`+n+`}`)); err == nil {
			t.Fatal("unsafe number accepted", n)
		}
	}
	for _, n := range []string{"0.10000000000000001", "9007199254740992", "0e999"} {
		raw := fmt.Sprintf(`{"type":"object","additionalProperties":false,"properties":{"value":{"type":"number","minimum":%s}}}`, n)
		var fromJSON PromptInputSchema
		if json.Unmarshal([]byte(raw), &fromJSON) != nil {
			t.Fatal("semantic numeric error discarded before validation")
		}
		p.InputSchema = fromJSON
		if ValidatePrompt(p) == nil {
			t.Fatal("unsafe JSON schema number accepted")
		}
		var fromYAML struct {
			Schema PromptInputSchema `yaml:"schema"`
		}
		y := "schema:\n  type: object\n  additionalProperties: false\n  properties:\n    value:\n      type: number\n      minimum: " + n + "\n"
		if err := yaml.Unmarshal([]byte(y), &fromYAML); err != nil {
			continue
		}
		p.InputSchema = fromYAML.Schema
		if ValidatePrompt(p) == nil {
			t.Fatal("unsafe YAML source number rounded")
		}
	}
	a := typedPromptFixture(t, `{"type":"object","additionalProperties":false,"properties":{"value":{"type":"number","minimum":1e2}}}`)
	b := typedPromptFixture(t, `{"type":"object","additionalProperties":false,"properties":{"value":{"type":"number","minimum":100.0}}}`)
	x, _ := PromptFingerprint(a)
	y, _ := PromptFingerprint(b)
	if x == "" || x != y {
		t.Fatal("noncanonical schema fingerprints")
	}
}
func TestPromptJSONSchemaClosedDialectAndResourceBounds(t *testing.T) {
	for _, schema := range []string{
		`{"type":["object","null"],"properties":{"value":{"type":"string"}},"additionalProperties":false}`,
		`{"type":"object","properties":{"value":{"type":"string","maxItems":1}},"additionalProperties":false}`,
		`{"type":"object","properties":{"value":{"type":"string","$ref":"https://example.invalid/schema"}},"additionalProperties":false}`,
		`{"type":"object","properties":{"value":{"type":"string","pattern":".*"}},"additionalProperties":false}`,
		`{"type":"object","properties":{"value":{"type":"array","items":{"type":"string"},"maxItems":65}},"additionalProperties":false}`,
		`{"type":"object","properties":{"value":{"type":"string","maxLength":8193}},"additionalProperties":false}`,
		`{"type":"object","properties":{"value":{"type":"string"}},"additionalProperties":true}`,
		`{"type":"object","properties":{"value":{"type":"boolean"}},"additionalProperties":false,"required":["unknown"]}`,
	} {
		p := typedPromptFixture(t, schema)
		if ValidatePrompt(p) == nil {
			t.Fatal("invalid schema accepted", schema)
		}
	}
	enum := []string{}
	for i := 0; i < 100; i++ {
		enum = append(enum, fmt.Sprintf(`"item%d"`, i))
	}
	p := typedPromptFixture(t, `{"type":"object","additionalProperties":false,"properties":{"value":{"type":"string","enum":[`+strings.Join(enum, ",")+`]}}}`)
	if ValidatePrompt(p) != nil {
		t.Fatal("enum metadata wrongly capped at value array limit")
	}
	p = typedPromptFixture(t, `{"type":"object","additionalProperties":false,"properties":{"value":{"type":"array","items":{"type":"integer"}}}}`)
	if _, err := RenderPromptJSON(p, []byte(`{"value":[`+strings.Repeat("1,", 64)+`1]}`)); err == nil {
		t.Fatal("unbounded value array")
	}
	for _, raw := range []string{`{"value":"\ud800"}`, `{"value":"\udfff"}`, `{"value":"a","value":"b"}`, `{"value":{"a":1,"a":2}}`} {
		if _, err := RenderPromptJSON(p, []byte(raw)); err == nil {
			t.Fatal("lossy or duplicate JSON accepted")
		}
	}
	var s PromptInputSchema
	if json.Unmarshal([]byte(`{"type":"object","type":"object"}`), &s) == nil {
		t.Fatal("duplicate schema keyword")
	}
}
func TestPromptJSONSchemaNaturalYAMLCloneAndFlatFingerprint(t *testing.T) {
	var p PromptDefinition
	raw := "id: typed\nteam: team_example\nname: Typed\nschema_profile: json_schema_v1\nmessages:\n  - role: user\n    content: '{{value}}'\ninput_schema:\n  type: object\n  additionalProperties: false\n  properties:\n    value:\n      type: integer\n      minimum: 100\n"
	if err := yaml.Unmarshal([]byte(raw), &p); err != nil || ValidatePrompt(p) != nil {
		t.Fatal("natural YAML schema", err)
	}
	clone := ClonePrompts([]PromptDefinition{p})[0]
	clone.InputSchema["properties"].(map[string]any)["value"].(map[string]any)["minimum"] = json.Number("101")
	if p.InputSchema["properties"].(map[string]any)["value"].(map[string]any)["minimum"] != json.Number("100") {
		t.Fatal("schema clone aliased")
	}
	// This is the exact earlier flat_strings_v1 canonical payload and digest.
	flat := promptFixture()
	body, err := json.Marshal(flat)
	if err != nil {
		t.Fatal(err)
	}
	const golden = `{"id":"support","team":"team_example","name":"Support","disabled":false,"schema_profile":"flat_strings_v1","messages":[{"role":"system","content":"Answer {{name}} in {{language}}. Literal \\{{escaped}}."}],"variables":{"language":{"required":true,"min_length":2,"max_length":10,"enum":["en","pt-BR"]},"name":{"required":true,"min_length":0,"max_length":100}}}`
	if string(body) != golden {
		t.Fatalf("v1 bytes changed %s", body)
	}
	typedBody, _ := json.Marshal(p)
	if strings.Contains(string(typedBody), `"variables"`) {
		t.Fatal("typed body has legacy variables")
	}
	for _, bad := range []string{strings.Replace(raw, "minimum: 100", "minimum: &n 100\n      maximum: *n", 1), strings.Replace(raw, "minimum: 100", "minimum: 100\n      minimum: 101", 1)} {
		if yaml.Unmarshal([]byte(bad), &p) == nil {
			t.Fatal("ambiguous YAML accepted")
		}
	}
}

func TestPromptJSONSchemaMetadataVersionAndYAMLRoundTrip(t *testing.T) {
	old := ParameterDefinitionsV11()
	latest := ParameterDefinitionsV12()
	if old.Version != 11 || latest.Version != 12 || len(latest.Parameters) != len(old.Parameters) {
		t.Fatal("parameter version contract")
	}
	legacy := old.Parameters[99].(schemaEnumDefinition)
	current := latest.Parameters[99].(schemaEnumDefinition)
	if len(legacy.Values) != 1 || len(current.Values) != 2 || current.Values[1] != PromptJSONSchemaProfile {
		t.Fatal("profile metadata or old catalog changed")
	}
	p := typedPromptFixture(t, `{"type":"object","additionalProperties":false,"properties":{"value":{"type":"number","minimum":0.1,"maximum":1e2}}}`)
	before, _ := PromptFingerprint(p)
	raw, err := yaml.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var loaded PromptDefinition
	if err = yaml.Unmarshal(raw, &loaded); err != nil {
		t.Fatal(err)
	}
	after, err := PromptFingerprint(loaded)
	if err != nil || before != after {
		t.Fatal("YAML export lost numeric schema types", err)
	}
}

func TestPromptJSONSchemaDirectGoInputsFailSafely(t *testing.T) {
	p := typedPromptFixture(t, `{"type":"object","properties":{"value":{"type":"string"}},"additionalProperties":false}`)
	p.InputSchema["cycle"] = p.InputSchema
	if ValidatePrompt(p) == nil {
		t.Fatal("cyclic Go schema accepted")
	}
	p.InputSchema = PromptInputSchema{"type": "object", "additionalProperties": false, "properties": map[string]map[string]any{"value": {"type": "string"}}}
	if ValidatePrompt(p) == nil {
		t.Fatal("non JSON Go container shape accepted")
	}
}

func TestPromptJSONSchemaFlatProfileRejectsInputSchemaPresence(t *testing.T) {
	flat := promptFixture()
	body, err := json.Marshal(flat)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{`{}`, `null`, `{"type":"object","properties":{},"additionalProperties":false}`} {
		raw := string(body[:len(body)-1]) + `,"input_schema":` + value + `}`
		var p PromptDefinition
		if err := json.Unmarshal([]byte(raw), &p); err == nil && ValidatePrompt(p) == nil {
			t.Fatal("flat JSON accepted input_schema", value)
		}
	}
	flat.InputSchema = PromptInputSchema{}
	if ValidatePrompt(flat) == nil {
		t.Fatal("flat Go definition accepted empty schema")
	}
	yamlBase := "prompts:\n  - id: flat\n    team: team_example\n    name: Flat\n    schema_profile: flat_strings_v1\n    messages:\n      - role: user\n        content: plain\n    variables: {}\n"
	for _, field := range []string{"    input_schema: {}\n", "    input_schema: null\n", "    input_schema: ~\n", "    input_schema:\n"} {
		if _, err := decodeConfig([]byte(yamlBase+field), true); err == nil {
			t.Fatal("flat YAML accepted explicit schema field", field)
		}
	}
	// Effective YAML merges must not hide null presence; strict unknown nested
	// fields retain their original rejection through KnownFields(true).
	merged := strings.Replace(yamlBase, "    schema_profile: flat_strings_v1\n", "    schema_profile: flat_strings_v1\n    <<: {input_schema: null}\n", 1)
	if _, err := decodeConfig([]byte(merged), true); err == nil {
		t.Fatal("flat YAML merge hid null schema field")
	}
	if _, err := decodeConfig([]byte(strings.Replace(yamlBase, "        content: plain", "        content: plain\n        unknown: forbidden", 1)), true); err == nil {
		t.Fatal("strict nested YAML fields weakened")
	}
	if _, err := decodeConfig([]byte(yamlBase), true); err != nil {
		t.Fatal("flat YAML omission stopped working", err)
	}
}
