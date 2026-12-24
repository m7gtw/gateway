package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"go.yaml.in/yaml/v3"
	"reflect"
	"strings"
	"testing"
)

func TestPassthroughStrictConfig(t *testing.T) {
	valid := `{"method":"POST","upstream_path":"/native/action"}`
	var p PassthroughPolicy
	if err := json.Unmarshal([]byte(valid), &p); err != nil || p.UsageProfile != "none" || p.AllowedQueryParams == nil {
		t.Fatal("defaults", err)
	}
	for _, raw := range []string{`null`, `{}`, `{"method":"POST","Method":"GET","upstream_path":"/x"}`, `{"method":"POST","method":"GET","upstream_path":"/x"}`, `{"method":"POST","upstream_path":"/x","usage_profile":""}`, `{"method":"POST","upstream_path":"/x","include_subpath":null}`, `{"method":"POST","upstream_path":"/x","allowed_query_params":null}`, `{"method":"POST","upstream_path":"/x","unknown":1}`} {
		if json.Unmarshal([]byte(raw), new(PassthroughPolicy)) == nil {
			t.Fatal("admitted malformed JSON", raw)
		}
	}
	for _, raw := range []string{`{method: POST, upstream_path: /x, include_subpath: 1}`, `{method: POST, upstream_path: /x, usage_profile: null}`, `{method: POST, Method: GET, upstream_path: /x}`, `{method: POST, upstream_path: /x, include_subpath: True}`, `{method: POST, upstream_path: /x, allowed_query_params: [1]}`} {
		if yaml.Unmarshal([]byte(raw), new(PassthroughPolicy)) == nil {
			t.Fatal("admitted malformed YAML", raw)
		}
	}
	for _, path := range []string{"", "https://evil/x", "//evil", "/a/../b", "/a/./b", "/a//b", "/x%2fy", "/x%252f", "/x?key=x", "/x#x", "/x\\y", "/x y", "/" + strings.Repeat("a", 2048)} {
		p.UpstreamPath = path
		if _, err := NormalizePassthroughPolicy(&p); err == nil {
			t.Fatal("unsafe path", path)
		}
	}
	for _, name := range []string{"api_key", "Authorization", "access-token", "X-Forwarded-For", "proxy", "cookie", "Connection", "signature", "key", "bad name", "1bad"} {
		if ValidPassthroughQueryName(name) {
			t.Fatal("protected query", name)
		}
	}
	p.UpstreamPath = "/x"
	p.AllowedQueryParams = []string{"alt", "page_size"}
	copy := ClonePassthroughPolicy(&p)
	copy.AllowedQueryParams[0] = "changed"
	if p.AllowedQueryParams[0] != "alt" {
		t.Fatal("aliasing")
	}
}
func TestPassthroughProfilesAndMetadata(t *testing.T) {
	policy := &PassthroughPolicy{Method: "POST", UpstreamPath: "/native"}
	m := Model{ID: "raw", Capabilities: []string{"passthrough"}, Targets: []Target{{Provider: "origin", Model: "reporting-only"}}, Passthrough: policy}
	if ValidateModelPassthrough(m) != nil {
		t.Fatal("valid profile")
	}
	for _, change := range []func(*Model){func(v *Model) { v.Capabilities = []string{"chat", "passthrough"} }, func(v *Model) { v.Targets = append(v.Targets, v.Targets[0]) }, func(v *Model) { v.Targets[0].RequestDefaults = map[string]any{"x": 1} }, func(v *Model) { v.Cache = &ExactCachePolicy{} }, func(v *Model) { v.ID = "path/alias" }, func(v *Model) { v.SystemPrompt = &SystemPromptPolicy{} }, func(v *Model) { v.ContextWindowFallback = "other" }} {
		v := m
		v.Targets = append([]Target(nil), m.Targets...)
		change(&v)
		if ValidateModelPassthrough(v) == nil {
			t.Fatal("incompatible profile admitted")
		}
	}
	c := &Config{Models: []Model{m}, Providers: []Provider{{ID: "origin", Protocol: "anthropic", BaseURL: "https://provider.test"}}}
	if err := c.ValidatePassthrough(); err != nil {
		t.Fatal("bare native base", err)
	}
	c.Models[0].Passthrough = ClonePassthroughPolicy(policy)
	c.Models[0].Passthrough.UsageProfile = "openai_chat"
	if c.ValidatePassthrough() == nil {
		t.Fatal("incompatible measurement protocol")
	}
	old, next := ParameterDefinitionsV21(), ParameterDefinitionsV22()
	if next.Version != 22 || len(next.Parameters) != len(old.Parameters)+1 || !reflect.DeepEqual(old.Parameters, next.Parameters[:len(old.Parameters)]) {
		t.Fatal("catalog changed predecessors")
	}
	if !TenantPlanFeature("provider_passthrough") || !TenantPlanFeature("provider_passthrough_usage") {
		t.Fatal("unpackageable feature")
	}
}

func TestPassthroughFullConfigAndAliases(t *testing.T) {
	t.Setenv("TEST_RAW_SECRET", "synthetic-secret")
	hash := sha256.Sum256([]byte("synthetic-client"))
	c := &Config{Version: 1, Features: map[string]bool{"provider_passthrough": true, "provider_passthrough_usage": true, "model_aliases": true}, Keys: fixtureKeys(Key{ID: "key", Principal: "app", Kind: "virtual", SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"raw"}, Scopes: []string{"route:passthrough"}}), Providers: []Provider{{ID: "origin", Protocol: "openai", BaseURL: "https://provider.test/base", APIKeyEnv: "TEST_RAW_SECRET"}}, Models: []Model{{ID: "raw", Capabilities: []string{"passthrough"}, Targets: []Target{{Provider: "origin", Model: "reporting"}}, Passthrough: &PassthroughPolicy{Method: "POST", UpstreamPath: "/native"}}, {ID: "raw-alias", AliasOf: "raw"}}}
	for _, protocol := range []string{"openai", "anthropic", "gemini"} {
		c.Providers[0].Protocol = protocol
		if err := c.Validate(); err != nil {
			t.Fatal("full snapshot protocol", protocol, err)
		}
	}
	served, ok := c.ServedModel(c.Models[1])
	if !ok || served.Passthrough == nil {
		t.Fatal("alias policy lost")
	}
	served.Passthrough.UpstreamPath = "/changed"
	if c.Models[0].Passthrough.UpstreamPath != "/native" {
		t.Fatal("alias mutable policy")
	}
	c.Features["model_aliases"] = false
	c.Models[1].ID = "unsafe/alias"
	if c.ValidatePassthrough() == nil {
		t.Fatal("staged alias can become an ambiguous URL")
	}
}
