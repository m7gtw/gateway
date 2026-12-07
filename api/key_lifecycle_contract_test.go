package api_test

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"go.yaml.in/yaml/v3"
)

func keyLifecycleContract(t *testing.T) map[string]any {
	t.Helper()
	raw, e := os.ReadFile("openapi.yaml")
	if e != nil {
		t.Fatal(e)
	}
	var spec map[string]any
	if yaml.Unmarshal(raw, &spec) != nil {
		t.Fatal("invalid OpenAPI")
	}
	return spec
}
func TestKeyLifecycleFiniteMetadataAndV24Contract(t *testing.T) {
	spec := keyLifecycleContract(t)
	schemas := spec["components"].(map[string]any)["schemas"].(map[string]any)
	for _, row := range []struct {
		name  string
		value any
	}{{"BootstrapKeyExpiryParameterDefinition", config.BootstrapExpiryMetadata()}, {"ManagedKeyPolicyParameterDefinition", config.KeyPolicyMetadata()}, {"KeyLifecycleParameterDefinition", config.KeyLifecycleMetadata()}} {
		schema := schemas[row.name].(map[string]any)
		if schema["additionalProperties"] != false {
			t.Fatal("open descriptor", row.name)
		}
		wire, _ := json.Marshal(row.value)
		var want map[string]any
		_ = json.Unmarshal(wire, &want)
		properties := schema["properties"].(map[string]any)
		got := map[string]any{}
		for k, v := range properties {
			got[k] = v.(map[string]any)["const"]
		}
		normalized, _ := json.Marshal(got)
		var equal map[string]any
		_ = json.Unmarshal(normalized, &equal)
		if !reflect.DeepEqual(want, equal) || len(schema["required"].([]any)) != len(want) {
			t.Fatal("producer/contract descriptor drift", row.name)
		}
	}
	c := schemas["ParameterCatalogV24"].(map[string]any)["properties"].(map[string]any)
	if c["version"].(map[string]any)["const"] != 24 {
		t.Fatal("V24 discriminator")
	}
	p := c["parameters"].(map[string]any)
	if p["minItems"] != 115 || p["maxItems"] != 115 || len(p["allOf"].([]any)) != 115 {
		t.Fatal("V24 lost exact append-only cardinality")
	}
	prior := schemas["ParameterCatalogV23"].(map[string]any)["properties"].(map[string]any)["parameters"].(map[string]any)
	if prior["minItems"] != 112 || prior["maxItems"] != 112 {
		t.Fatal("historical V23 changed")
	}
}
func TestKeyLifecycleExpiryIntentAndScopedDTOContract(t *testing.T) {
	spec := keyLifecycleContract(t)
	paths := spec["paths"].(map[string]any)
	schemas := spec["components"].(map[string]any)["schemas"].(map[string]any)
	for _, path := range []string{"/api/v1/admin/keys", "/api/v1/admin/keys/{id}/rotate"} {
		op := paths[path].(map[string]any)["post"].(map[string]any)
		body := op["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
		for _, name := range body["required"].([]any) {
			if name == "expires_at" || name == "expires_in" {
				t.Fatal("expiry became mandatory", path)
			}
		}
		deny := body["not"].(map[string]any)["required"].([]any)
		if !reflect.DeepEqual(deny, []any{"expires_at", "expires_in"}) {
			t.Fatal("dual intent not refused", path)
		}
		props := body["properties"].(map[string]any)
		for _, field := range []string{"expires_at", "expires_in"} {
			branches := props[field].(map[string]any)["anyOf"].([]any)
			if branches[1].(map[string]any)["type"] != "null" {
				t.Fatal("Never null missing", path)
			}
		}
	}
	for _, name := range []string{"KeyApplicablePolicy", "KeyFeatureAccess", "KeyRotationScheduleState", "KeyTagsState"} {
		if schemas[name].(map[string]any)["additionalProperties"] != false {
			t.Fatal("new authority projection is open", name)
		}
	}
	// Runtime record JSON and its public schema must agree exactly. In particular,
	// private authority Team/lineage hashes and one-time nonce never join GETs.
	raw, _ := json.Marshal(identityrepo.KeyRotationSchedule{})
	var record map[string]any
	_ = json.Unmarshal(raw, &record)
	schema := schemas["KeyRotationSchedule"].(map[string]any)
	properties := schema["properties"].(map[string]any)
	if len(record) != len(properties) || len(record) != len(schema["required"].([]any)) {
		t.Fatal("schedule field cardinality drift")
	}
	for k := range record {
		if properties[k] == nil {
			t.Fatal("missing runtime schedule field", k)
		}
	}
	for _, name := range []string{"expires_at", "confirmed_at", "activated_at", "cancelled_at"} {
		types := properties[name].(map[string]any)["type"].([]any)
		if !reflect.DeepEqual(types, []any{"string", "null"}) {
			t.Fatal("missing explicit nullable date", name)
		}
	}
	for _, path := range []string{"/api/v1/admin/keys/{id}/rotation-schedule", "/api/v1/admin/keys/{id}/tags"} {
		get := paths[path].(map[string]any)["get"].(map[string]any)
		if get["operationId"] == nil {
			t.Fatal("historical recovery read missing")
		}
	}
}

func TestKeyLifecycleNonceAndOneTimeSecretExactLengths(t *testing.T) {
	spec := keyLifecycleContract(t)
	schemas := spec["components"].(map[string]any)["schemas"].(map[string]any)
	prepared := schemas["KeyRotationSchedulePrepared"].(map[string]any)["properties"].(map[string]any)
	for _, row := range []struct {
		name   string
		length int
	}{{"secret", 67}, {"confirmation_nonce", 64}} {
		property := prepared[row.name].(map[string]any)
		if property["minLength"] != row.length || property["maxLength"] != row.length {
			t.Fatal("one-time handoff length is not exact", row.name)
		}
	}
	paths := spec["paths"].(map[string]any)
	confirm := paths["/api/v1/admin/keys/{id}/rotation-schedule/confirm"].(map[string]any)["post"].(map[string]any)["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["properties"].(map[string]any)["confirmation_nonce"].(map[string]any)
	if confirm["minLength"] != 64 || confirm["maxLength"] != 64 {
		t.Fatal("confirmation permits trailing newline despite anchored pattern")
	}
}
