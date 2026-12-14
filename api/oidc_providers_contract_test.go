package api_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestNamedOIDCContractMatchesPolicyAndPrivateProducer(t *testing.T) {
	spec := keyLifecycleContract(t)
	schemas := spec["components"].(map[string]any)["schemas"].(map[string]any)
	for _, tc := range []struct {
		name  string
		value any
		// optional names a member the producer omits while empty (so the
		// fingerprints stored before it existed stay the same): published,
		// never required. The value sets it, so it is in the projection.
		optional string
	}{
		{"NamedOIDCPolicy", config.OIDCProviderPolicy{Scopes: []string{"openid"}}, "scopes"},
		{"NamedOIDCGroupPolicy", config.OIDCGroupPolicy{}, ""},
		{"NamedOIDCTrust", store.OIDCProviderTrust{}, ""},
		{"NamedOIDCProvider", store.OIDCProviderItem{}, ""},
		{"NamedOIDCLimits", config.OIDCProviderLimits(), ""},
	} {
		raw, err := json.Marshal(tc.value)
		if err != nil {
			t.Fatal(err)
		}
		var wire map[string]any
		if err = json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		schema := schemas[tc.name].(map[string]any)
		props := schema["properties"].(map[string]any)
		if schema["additionalProperties"] != false || len(props) != len(wire) {
			t.Fatalf("%s is not the closed actual producer projection", tc.name)
		}
		required := map[string]bool{}
		for _, field := range schema["required"].([]any) {
			required[field.(string)] = true
		}
		if tc.optional != "" && (required[tc.optional] || wire[tc.optional] == nil) {
			t.Fatalf("%s: %s must be published, set by the producer and not required", tc.name, tc.optional)
		}
		for field, value := range wire {
			if props[field] == nil || !required[field] && field != tc.optional {
				t.Fatalf("%s omitted canonical producer field %s", tc.name, field)
			}
			if tc.name == "NamedOIDCLimits" && fmt.Sprint(props[field].(map[string]any)["const"]) != fmt.Sprint(value) {
				t.Fatalf("published limit differs from runtime: %s", field)
			}
		}
	}
	for _, name := range []string{"NamedOIDCGuard", "NamedOIDCWrite"} {
		schema := schemas[name].(map[string]any)
		props := schema["properties"].(map[string]any)
		if schema["additionalProperties"] != false || props["version"] == nil || props["expected_base_fingerprint"] == nil || props["issuer_url"] != nil || props["trust"] != nil || props["client_secret"] != nil {
			t.Fatal("writer loses CAS or admits trust/secret input", name)
		}
	}
}
