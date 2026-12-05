package config

import (
	"os"
	"strings"
	"testing"
)

// The commented security.provider_errors block shipped in config/gateway.yaml
// decodes when uncommented, and the strict decoder refuses near misses.
func TestProviderErrorPolicyYAML(t *testing.T) {
	raw, err := os.ReadFile("../../config/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Replace(string(raw), "  # provider_errors: #", "  provider_errors: #", 1)
	s = strings.Replace(s, "  #   credential_field_names: [", "    credential_field_names: [", 1)
	c, err := decodeConfig([]byte(s), false)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Security.ProviderErrorPolicy().FieldNames(); strings.Join(got, ",") != strings.Join(ProviderErrorPolicy{}.FieldNames(), ",") {
		t.Fatalf("shipped list %v differs from the default", got)
	}
	for name, block := range map[string]string{
		"misspelled key": "security:\n  provider_errors:\n    credential_fields: [password]\n",
		"not a list":     "security:\n  provider_errors:\n    credential_field_names: password\n",
		"not strings":    "security:\n  provider_errors:\n    credential_field_names: [1, 2]\n",
		"not an object":  "security:\n  provider_errors: [password]\n",
	} {
		if _, err := decodeConfig([]byte(block), false); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	c, err = decodeConfig([]byte("security:\n  provider_errors:\n    credential_field_names: []\n"), false)
	if err != nil || len(c.Security.ProviderErrorPolicy().FieldNames()) != 0 {
		t.Fatalf("empty list: %v %v", err, c)
	}
	var p ProviderErrorPolicy
	if err := p.UnmarshalJSON([]byte(`{"credential_field_names":["X-Vendor-Secret"]}`)); err != nil || strings.Join(p.FieldNames(), ",") != "xvendorsecret" {
		t.Fatalf("json %v %v", err, p.FieldNames())
	}
	if err := p.UnmarshalJSON([]byte(`{"credential_field_names":null}`)); err == nil {
		t.Fatal("null list accepted")
	}
	for _, bad := range []string{`{"credential_field_names":["password"],"credential_field_names":[]}`, `{"credential_field_names":["password"]} {}`, `[]`, `{"other":[]}`} {
		if err := p.UnmarshalJSON([]byte(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}
