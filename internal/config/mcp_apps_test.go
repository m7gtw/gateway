package config

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestMCPAppsDefaultsAndBounds(t *testing.T) {
	d := MCPAppsConfig{}.Effective()
	if d.MaxResourceBytes != 1<<20 || d.Permissions != MCPAppsPermissionsStrip || d.AllowedDomains == nil || len(d.AllowedDomains) != 0 || d.ComposedAppOnlyTools != MCPAppsComposedRefuse {
		t.Fatalf("defaults %+v", d)
	}
	for name, bad := range map[string]MCPAppsConfig{
		"too small":         {MaxResourceBytes: 1023},
		"too large":         {MaxResourceBytes: 2<<20 + 1},
		"unknown policy":    {Permissions: "allow"},
		"unknown composed":  {ComposedAppOnlyTools: "pass"},
		"a path":            {AllowedDomains: []string{"https://example.com/app"}},
		"no scheme":         {AllowedDomains: []string{"example.com"}},
		"bare wildcard":     {AllowedDomains: []string{"*"}},
		"inner wildcard":    {AllowedDomains: []string{"https://api.*.example.com"}},
		"other scheme":      {AllowedDomains: []string{"ftp://example.com"}},
		"duplicate by case": {AllowedDomains: []string{"https://example.com", "HTTPS://EXAMPLE.COM/"}},
	} {
		if err := bad.validate(); err == nil {
			t.Errorf("%s: %+v was accepted", name, bad)
		}
	}
	ok := MCPAppsConfig{MaxResourceBytes: 2 << 20, Permissions: MCPAppsPermissionsPass, ComposedAppOnlyTools: MCPAppsComposedAllow, AllowedDomains: []string{"https://api.example.com", "wss://*.example.com:8443"}}
	if err := ok.validate(); err != nil {
		t.Fatal(err)
	}
}

func TestMCPAppsAllowsDomain(t *testing.T) {
	policy := MCPAppsConfig{AllowedDomains: []string{"https://api.example.com", "https://*.cdn.example.com", "wss://*.live.example.com:8443"}}
	for declared, want := range map[string]bool{
		"https://api.example.com":           true,
		"https://API.example.com/":          true,
		"http://api.example.com":            false,
		"https://api.example.com:8443":      false,
		"https://a.cdn.example.com":         true,
		"https://a.b.cdn.example.com":       true,
		"https://*.eu.cdn.example.com":      true,
		"https://*.cdn.example.com":         true,
		"https://cdn.example.com":           false,
		"https://evilcdn.example.com":       false,
		"https://*.example.com":             false,
		"wss://a.live.example.com:8443":     true,
		"wss://a.live.example.com":          false,
		"https://api.example.com/path":      false,
		"https://user@api.example.com":      false,
		"*":                                 false,
		"":                                  false,
		"https://api.example.com.evil.test": false,
	} {
		if got := policy.AllowsDomain(declared); got != want {
			t.Errorf("AllowsDomain(%q) = %v, want %v", declared, got, want)
		}
	}
	if (MCPAppsConfig{}).AllowsDomain("https://api.example.com") {
		t.Error("the empty default allowed an external origin")
	}
}

func TestMCPAppsRequiresIngress(t *testing.T) {
	c := &Config{Features: map[string]bool{"mcp_apps": true}}
	if err := c.ValidateMCPExecution(); err == nil || err.Error() != "mcp_apps requires mcp_ingress" {
		t.Fatalf("mcp_apps without mcp_ingress: %v", err)
	}
}

// The runtime policy of mcp_execution.apps is a whole policy: every setting,
// each once, none null, the YAML's bounds. It replaces the YAML block while
// it is set, and each setting names its source.
func TestMCPAppsRuntimePolicy(t *testing.T) {
	const whole = `{"max_resource_bytes":4096,"allowed_domains":["https://api.example.com"],"permissions":"pass","composed_app_only_tools":"allow"}`
	var p MCPAppsPolicy
	if err := json.Unmarshal([]byte(whole), &p); err != nil || p.Validate() != nil {
		t.Fatal(err, p.Validate())
	}
	for name, raw := range map[string]string{
		"missing":       `{"max_resource_bytes":4096,"allowed_domains":[],"permissions":"pass"}`,
		"unknown":       `{"max_resource_bytes":4096,"allowed_domains":[],"permissions":"pass","composed_app_only_tools":"allow","domain":"x"}`,
		"null list":     `{"max_resource_bytes":4096,"allowed_domains":null,"permissions":"pass","composed_app_only_tools":"allow"}`,
		"wrong type":    `{"max_resource_bytes":"4096","allowed_domains":[],"permissions":"pass","composed_app_only_tools":"allow"}`,
		"exact names":   `{"Max_Resource_Bytes":4096,"allowed_domains":[],"permissions":"pass","composed_app_only_tools":"allow"}`,
		"not an object": `[]`,
	} {
		var bad MCPAppsPolicy
		if err := json.Unmarshal([]byte(raw), &bad); err == nil {
			t.Errorf("%s was decoded: %+v", name, bad)
		}
	}
	for name, bad := range map[string]MCPAppsPolicy{
		"zero size":    {AllowedDomains: []string{}, Permissions: "strip", ComposedAppOnlyTools: "refuse"},
		"too small":    {MaxResourceBytes: 1023, AllowedDomains: []string{}, Permissions: "strip", ComposedAppOnlyTools: "refuse"},
		"no list":      {MaxResourceBytes: 4096, Permissions: "strip", ComposedAppOnlyTools: "refuse"},
		"empty policy": {MaxResourceBytes: 4096, AllowedDomains: []string{}, ComposedAppOnlyTools: "refuse"},
		"bad domain":   {MaxResourceBytes: 4096, AllowedDomains: []string{"example.com"}, Permissions: "strip", ComposedAppOnlyTools: "refuse"},
		"bad composed": {MaxResourceBytes: 4096, AllowedDomains: []string{}, Permissions: "strip", ComposedAppOnlyTools: "maybe"},
	} {
		if bad.Validate() == nil {
			t.Errorf("%s was valid", name)
		}
	}
	yaml := MCPAppsConfig{MaxResourceBytes: 2048}
	if got := yaml.Sources(); !reflect.DeepEqual(got, map[string]string{"max_resource_bytes": "yaml", "allowed_domains": "default", "permissions": "default", "composed_app_only_tools": "default"}) {
		t.Fatalf("YAML sources %v", got)
	}
	set, err := yaml.WithPolicy(&p)
	if err != nil {
		t.Fatal(err)
	}
	p.AllowedDomains[0] = "https://changed.example.com"
	if e := set.Effective(); e.MaxResourceBytes != 4096 || e.Permissions != MCPAppsPermissionsPass || !reflect.DeepEqual(e.AllowedDomains, []string{"https://api.example.com"}) || !e.AllowsDomain("https://api.example.com") {
		t.Fatalf("effective under the override: %+v", e)
	}
	if set.Base().MaxResourceBytes != 2048 || set.Sources()["permissions"] != "console" || set.Override() == nil {
		t.Fatalf("base %+v, sources %v", set.Base(), set.Sources())
	}
	if back, _ := set.WithPolicy(nil); back.Override() != nil || back.Effective().MaxResourceBytes != 2048 {
		t.Fatalf("reverted %+v", back.Effective())
	}
	if _, err := yaml.WithPolicy(&MCPAppsPolicy{MaxResourceBytes: 1}); err == nil {
		t.Fatal("an invalid policy was set")
	}
}
