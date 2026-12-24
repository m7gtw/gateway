package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// server.response_headers.body_cost is off unless set, is read from
// YAML, and is refused without cost, like stream_cost.
func TestResponseHeadersBodyCostRequiresCost(t *testing.T) {
	t.Setenv("RESPONSE_HEADERS_TEST_KEY", "synthetic-key")
	t.Setenv(DefaultDatabaseURLEnv, "postgres://127.0.0.1:1/gateway")
	load := func(headers string) (*Config, error) {
		raw := `version: 1
listen: ":8080"
server: {response_headers: ` + headers + `}
features: {chat_completions: true}
providers: [{id: p, protocol: openai, base_url: "https://example.com/v1", api_key_env: RESPONSE_HEADERS_TEST_KEY}]
models: [{id: public, capabilities: [chat], targets: [{provider: p, model: upstream}]}]
keys: [{id: k, principal: app, team: platform, kind: service_account, scopes: ["route:chat"], sha256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", allowed_models: [public]}]
`
		path := filepath.Join(t.TempDir(), "gateway.yaml")
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	c, err := load(`{cost: true}`)
	if err != nil || c.Server.ResponseHeaders.BodyCost {
		t.Fatalf("default: %v %+v", err, c)
	}
	if c, err = load(`{cost: true, body_cost: true}`); err != nil || !c.Server.ResponseHeaders.BodyCost {
		t.Fatalf("on: %v", err)
	}
	if _, err = load(`{body_cost: true}`); err == nil || !strings.Contains(err.Error(), "server.response_headers.body_cost requires server.response_headers.cost") {
		t.Fatalf("without cost: %v", err)
	}
}

// The runtime policy is the whole block: every part once, a boolean; cost
// in streams and bodies still requires cost. In force it replaces the
// YAML's parts, reports console for each, and survives a copy; nil gives
// the YAML back.
func TestResponseHeadersPolicyAtRunTime(t *testing.T) {
	whole := `{"provider_rate_limits":false,"attempts":true,"served_target":false,"cost":false,"stream_cost":false,"body_cost":false,"quota_remaining":true}`
	var p ResponseHeadersPolicy
	if err := json.Unmarshal([]byte(whole), &p); err != nil || !p.Attempts || !p.QuotaRemaining || p.Cost {
		t.Fatalf("%+v %v", p, err)
	}
	for name, body := range map[string]string{
		"a part missing": `{"provider_rate_limits":false,"attempts":true}`,
		"an extra part":  strings.Replace(whole, `"cost":false`, `"cost":false,"latency":true`, 1),
		"a null part":    strings.Replace(whole, `"cost":false`, `"cost":null`, 1),
		"a string part":  strings.Replace(whole, `"cost":false`, `"cost":"false"`, 1),
		"not an object":  `[]`,
	} {
		var bad ResponseHeadersPolicy
		if err := json.Unmarshal([]byte(body), &bad); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := (ResponseHeadersPolicy{StreamCost: true}).Validate(); err == nil || !strings.Contains(err.Error(), "stream_cost requires") {
		t.Fatal("stream_cost without cost:", err)
	}
	if err := (ResponseHeadersPolicy{BodyCost: true}).Validate(); err == nil || !strings.Contains(err.Error(), "body_cost requires") {
		t.Fatal("body_cost without cost:", err)
	}
	yaml := ResponseHeaders{Cost: true, ServedTarget: true}
	if src := yaml.Sources(); src["cost"] != "yaml" || src["served_target"] != "yaml" || src["quota_remaining"] != "default" || yaml.Override() != nil {
		t.Fatal("YAML sources", src)
	}
	if _, err := yaml.WithPolicy(&ResponseHeadersPolicy{BodyCost: true}); err == nil {
		t.Fatal("an invalid policy was put in force")
	}
	live, err := yaml.WithPolicy(&p)
	if err != nil || live.Cost || live.ServedTarget || !live.Attempts || !live.QuotaRemaining || live.Policy() != p {
		t.Fatalf("in force: %+v %v", live, err)
	}
	if o := live.Override(); o == nil || *o != p {
		t.Fatal("override", o)
	}
	for name, source := range live.Sources() {
		if source != "console" {
			t.Fatal(name, source)
		}
	}
	copied := live.Clone()
	if o := copied.Override(); o == nil || *o != p || copied.Policy() != p {
		t.Fatal("the copy lost the policy")
	}
	if back, err := yaml.WithPolicy(nil); err != nil || back.Override() != nil || back.Policy() != yaml.Policy() {
		t.Fatal("revert", back, err)
	}
}
