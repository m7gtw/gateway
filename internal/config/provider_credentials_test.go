package config

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestProviderCredentialPoolDefaultsIsolationAndBounds(t *testing.T) {
	p := Provider{ID: "p", Protocol: "openai", BaseURL: "https://api.openai.com/v1", PrimaryCredentialID: "first", Credentials: []ProviderCredential{{ID: "first", APIKeyEnv: "CREDENTIALS_UNRESOLVED_FIRST"}, {ID: "second", APIKeyEnv: "CREDENTIALS_UNRESOLVED_SECOND"}}}
	if e := ValidateProviderCredentialPool(p, true); e != nil {
		t.Fatal(e)
	}
	if p.Credentials[0].EffectiveWeight() != 1 || p.Credentials[0].CooldownDuration().String() != "30s" || p.CredentialSelectionBodyLimit() != 65536 {
		t.Fatal("default")
	}
	statuses := []int{}
	p.CredentialCooldownStatuses = &statuses
	if len(p.EffectiveCredentialCooldownStatuses()) != 0 {
		t.Fatal("explicit empty")
	}
	weight := 2
	p.Credentials[0].Weight = &weight
	clone := CloneProviderCredentials(p.Credentials)
	*clone[0].Weight = 9
	if *p.Credentials[0].Weight != 2 {
		t.Fatal("weight alias")
	}
	cases := []func(*Provider){func(p *Provider) { p.APIKey = "scalar" }, func(p *Provider) { p.PrimaryCredentialID = "missing" }, func(p *Provider) { p.Credentials[1].ID = "first" }, func(p *Provider) { p.Credentials[0].Cooldown = "1ns" }, func(p *Provider) { p.Credentials[0].Cooldown = "1h1ms" }, func(p *Provider) { v := 0; p.Credentials[0].Weight = &v }, func(p *Provider) { p.CredentialSelectionMaxBodyBytes = 1023 }, func(p *Provider) { v := []int{401, 401}; p.CredentialCooldownStatuses = &v }, func(p *Provider) { p.Auth = &ProviderAuth{Type: "none"} }, func(p *Provider) { p.Credentials[0].APIKeyEnv = "not/a/ref" }, func(p *Provider) { p.Credentials[0].APIKeyEnv = "" }}
	for i, mutate := range cases {
		v := p
		v.Credentials = CloneProviderCredentials(p.Credentials)
		mutate(&v)
		if ValidateProviderCredentialPool(v, true) == nil {
			t.Fatalf("accepted%d", i)
		}
	}
	t.Setenv("CREDENTIALS_UNRESOLVED_FIRST", "same-synthetic")
	t.Setenv("CREDENTIALS_UNRESOLVED_SECOND", "same-synthetic")
	if ValidateProviderCredentialPool(p, true) == nil {
		t.Fatal("duplicate enabled values")
	}
	p.Credentials[1].Disabled = true
	if e := ValidateProviderCredentialPool(p, true); e != nil {
		t.Fatal(e)
	}
	p.Preset = "openai"
	if e := ApplyPreset(&p); e != nil || p.APIKeyEnv != "" {
		t.Fatal("preset injected scalar", e)
	}
	p.Credentials[0].APIKey = "secret-private"
	raw, _ := json.Marshal(p)
	if strings.Contains(string(raw), "secret-private") {
		t.Fatal("plaintext serialization")
	}
}
func TestProviderCredentialYAMLStrictNewShapes(t *testing.T) {
	for _, snippet := range []string{"credentials: null", "credentials: [null]", "credentials: [{id: a, weight: null}]", "credentials: [{id: a, weight: 1.5}]", "credentials: [{id: a, disabled: 'true'}]", "credential_cooldown_statuses: null", "credential_cooldown_statuses: [401.0]", "primary_credential_id: null", "credential_selection_max_body_bytes: null"} {
		raw := []byte("version: 1\nproviders:\n  - id: p\n    protocol: openai\n    base_url: https://api.openai.com/v1\n    " + snippet + "\n")
		if _, e := decodeConfig(raw, true); e == nil {
			t.Fatal("accepted", snippet)
		}
	}
	raw := []byte("version: 1\nproviders:\n - id: p\n   protocol: openai\n   base_url: https://api.openai.com/v1\n   credentials: [{id: a, api_key_env: CREDENTIALS_UNRESOLVED}]\n   primary_credential_id: a\n   credential_cooldown_statuses: []\n")
	c, e := decodeConfig(raw, true)
	if e != nil || c.Providers[0].CredentialCooldownStatuses == nil || len(*c.Providers[0].CredentialCooldownStatuses) != 0 {
		t.Fatal("valid explicitempty", e)
	}
}
func TestProviderCredentialMetadataV13PreservesHistoryAndOwnership(t *testing.T) {
	old, _ := json.Marshal(ParameterDefinitionsV12())
	next := ParameterDefinitionsV13()
	prefix, _ := json.Marshal(next.Parameters[:len(next.Parameters)-1])
	prior, _ := json.Marshal(ParameterDefinitionsV12().Parameters)
	if string(prefix) != string(prior) || next.Version != 13 {
		t.Fatal("history changed")
	}
	d := next.Parameters[len(next.Parameters)-1].(ProviderCredentialPoolDefinition)
	d.CooldownStatuses.Default[0] = 500
	d.Sources[0] = "invalid"
	fresh := ProviderCredentialPoolMetadata()
	if !reflect.DeepEqual(fresh.CooldownStatuses.Default, []int{401, 429}) || fresh.Sources[0] != "yaml" {
		t.Fatal("mutable metadata")
	}
	again, _ := json.Marshal(ParameterDefinitionsV12())
	if string(old) != string(again) {
		t.Fatal("old mutated")
	}
}

func TestProviderCredentialSecretHeaderValidity(t *testing.T) {
	for _, v := range []string{"synthetic\x01key", "synthetic\x7fkey", "synthetic\nkey", "synthetic\x00key", string([]byte{0xff})} {
		if ValidProviderCredentialSecret(v) {
			t.Fatal("invalid header material accepted")
		}
	}
	if !ValidProviderCredentialSecret("synthetic\tkey") {
		t.Fatal("valid HTTP tab refused")
	}
}
