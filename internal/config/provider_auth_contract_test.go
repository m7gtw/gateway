package config

import (
	"os"
	"reflect"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestProviderAuthConsumedOptions(t *testing.T) {
	modes := []struct {
		auth          ProviderAuth
		protocol, url string
		allowed       map[string]bool
	}{
		{ProviderAuth{}, "openai", "https://example.com/v1", nil},
		{ProviderAuth{Type: "bearer"}, "openai", "https://example.com/v1", nil},
		{ProviderAuth{Type: "none"}, "openai", "https://example.com/v1", nil},
		{ProviderAuth{Type: "header", Header: "api-key"}, "openai", "https://example.com/v1", map[string]bool{"Header": true}},
		{ProviderAuth{Type: "azure_entra"}, "openai", "https://sample.openai.azure.com", map[string]bool{"Credential": true, "Scope": true}},
		{ProviderAuth{Type: "gcp_adc"}, "openai", "https://aiplatform.googleapis.com", map[string]bool{"Credential": true, "Scope": true}},
		{ProviderAuth{Type: "aws_sigv4", Region: "us-east-1"}, "bedrock", "https://bedrock-runtime.us-east-1.amazonaws.com", map[string]bool{"Credential": true, "Region": true, "Service": true, "Profile": true}},
		{ProviderAuth{Type: "oci_api_key"}, "oci", "https://inference.generativeai.us-chicago-1.oci.oraclecloud.com", map[string]bool{"Region": true, "Profile": true, "Compartment": true}},
	}
	for _, mode := range modes {
		t.Run(mode.auth.Type, func(t *testing.T) {
			p := Provider{ID: "p", Protocol: mode.protocol, BaseURL: mode.url, Auth: &mode.auth}
			if err := ValidateProviderAuth(p); err != nil {
				t.Fatal(err)
			}
			typ := reflect.TypeOf(mode.auth)
			for i := 1; i < typ.NumField(); i++ {
				name := typ.Field(i).Name
				if mode.allowed[name] {
					continue
				}
				t.Run(name, func(t *testing.T) {
					a := mode.auth
					reflect.ValueOf(&a).Elem().FieldByName(name).SetString("unused")
					p.Auth = &a
					if ValidateProviderAuth(p) == nil {
						t.Fatal("unconsumed option accepted")
					}
				})
			}
		})
	}
}

func TestProviderProtocolCatalogParity(t *testing.T) {
	protocols := SupportedProviderProtocols()
	if len(protocols) != 22 {
		t.Fatalf("protocol count %d", len(protocols))
	}
	original := protocols[0]
	protocols[0] = "changed"
	if !KnownProviderProtocol(original) || KnownProviderProtocol("changed") {
		t.Fatal("caller mutated catalog")
	}
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	type operation struct {
		RequestBody struct {
			Ref string `yaml:"$ref"`
		} `yaml:"requestBody"`
	}
	var doc struct {
		Paths map[string]struct {
			Put  operation `yaml:"put"`
			Post operation `yaml:"post"`
		} `yaml:"paths"`
		Components struct {
			RequestBodies map[string]struct {
				Content map[string]struct {
					Schema struct {
						Properties map[string]struct {
							Properties map[string]struct {
								Enum []string `yaml:"enum"`
							} `yaml:"properties"`
						} `yaml:"properties"`
					} `yaml:"schema"`
				} `yaml:"content"`
			} `yaml:"requestBodies"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	const requestBody = "ProviderWriteInput"
	const ref = "#/components/requestBodies/" + requestBody
	if got := doc.Paths["/api/v1/admin/providers/{id}"].Put.RequestBody.Ref; got != ref {
		t.Fatalf("provider write request body = %q, want %q", got, ref)
	}
	if got := doc.Paths["/api/v1/admin/catalog/models"].Post.RequestBody.Ref; got != ref {
		t.Fatalf("draft provider discovery request body = %q, want %q", got, ref)
	}
	got := doc.Components.RequestBodies[requestBody].Content["application/json"].Schema.Properties["provider"].Properties["protocol"].Enum
	if !reflect.DeepEqual(got, SupportedProviderProtocols()) {
		t.Fatalf("OpenAPI/catalog mismatch %v", got)
	}
	for _, bad := range []string{"", "OpenAI", "other"} {
		if KnownProviderProtocol(bad) {
			t.Fatal("unknown protocol accepted")
		}
	}
}

func TestProviderAuthYAMLConsumedOptions(t *testing.T) {
	t.Setenv("TEST_AUTH_YAML_KEY", "synthetic-key")
	for _, tc := range []struct {
		name, provider string
		want           bool
	}{
		{"header-valid", `{id: v, protocol: openai, base_url: "https://example.com/v1", api_key_env: TEST_AUTH_YAML_KEY, auth: {type: header, header: api-key, scope: "", credential: ""}}`, true},
		{"header-unused-credential", `{id: v, protocol: openai, base_url: "https://example.com/v1", api_key_env: TEST_AUTH_YAML_KEY, auth: {type: header, header: api-key, credential: auto}}`, false},
		{"aws-valid", `{id: v, protocol: bedrock, base_url: "https://bedrock-runtime.us-east-1.amazonaws.com", auth: {type: aws_sigv4, region: us-east-1, credential: cli, profile: dev, scope: ""}}`, true},
		{"aws-unused-scope", `{id: v, protocol: bedrock, base_url: "https://bedrock-runtime.us-east-1.amazonaws.com", auth: {type: aws_sigv4, region: us-east-1, scope: ignored}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := loadVertexYAML(t, tc.provider, "chat", "sample-model")
			if (err == nil) != tc.want {
				t.Fatalf("YAML acceptance %v", err)
			}
		})
	}
}

func TestBootstrapIntrinsicOptionsDoNotGrantOrTightenProtocolTrust(t *testing.T) {
	p := Provider{ID: "p", Protocol: "cohere", BaseURL: "https://example.com", Auth: &ProviderAuth{Type: "azure_entra"}}
	if ValidateProviderAuthOptions(p) != nil || ValidateProviderAuth(p) == nil {
		t.Fatal("intrinsic/full distinction")
	}
	p = Provider{ID: "p", Protocol: "gemini", BaseURL: "https://generativelanguage.googleapis.com", HTTPVersion: "auto"}
	if validateHTTPVersion(p) != nil || !p.UsesHTTP1() {
		t.Fatal("auto host exception")
	}
	p.HTTPVersion = "http2"
	if p.UsesHTTP1() {
		t.Fatal("explicit HTTP2 ignored")
	}
	p.HTTPVersion = ""
	if !p.UsesHTTP1() {
		t.Fatal("empty auto")
	}
}
