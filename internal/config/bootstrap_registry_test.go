package config

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestBootstrapV9FixedCompatibilityAndOwnership(t *testing.T) {
	b, _ := json.Marshal(ParameterDefinitionsV8())
	if fmt.Sprintf("%x", sha256.Sum256(b)) != "5bd7754d35168abd62b24a414ff2e968c8613f388045c65a0ca76a31c5f42d51" {
		t.Fatal("released V8 changed")
	}
	c := ParameterDefinitionsV9()
	if c.Version != 9 || len(c.Parameters) != 86 {
		t.Fatal("V9 cardinality")
	}
	for i, key := range []string{"storage.database.tls.mode", "providers[].protocol", "providers[].auth.type", "providers[].http_version"} {
		k, _ := c.Parameters[82+i].bootSpec()
		if k != key {
			t.Fatal("schema order")
		}
	}
	e := c.Parameters[82].(schemaEnumDefinition)
	if *e.Default != "dsn" || len(e.Values) != 3 || e.Values[1] != "verify_full" || !e.RestartRequired {
		t.Fatal("TLS schema")
	}
	*e.Default = "bad"
	e.Values[0] = "bad"
	if schemaEnumDefault("storage.database.tls.mode") != "dsn" || !validSchemaEnum("storage.database.tls.mode", "dsn") {
		t.Fatal("enum aliases authority")
	}
	protocol := c.Parameters[83].(schemaEnumDefinition)
	if protocol.Default != nil || protocol.Presence != "required" || len(protocol.Values) != 22 || protocol.RestartRequired {
		t.Fatal("protocol default invented")
	}
	a := c.Parameters[84].(providerAuthDefinition)
	if *a.Default != "bearer" || len(a.Contexts) != 10 {
		t.Fatal("auth default")
	}
	for i, typ := range []string{"bearer", "header", "none", "azure_entra", "gcp_adc", "aws_sigv4", "oci_api_key", "ibm_iam", "oauth_client_credentials", AuthClientSubscription} {
		if a.Contexts[i].Type != typ {
			t.Fatal("auth order")
		}
	}
	*a.Default = "changed"
	if (Provider{}).AuthType() != "bearer" {
		t.Fatal("auth default aliases authority")
	}
	aws := a.Contexts[5]
	if len(aws.Credentials) != 8 || aws.Credentials[6] != "process" || *aws.DefaultService != "bedrock" || aws.ServiceOverrides["sagemaker"] != "sagemaker" || aws.StaticSecret {
		t.Fatal("AWS policy")
	}
	a.Contexts[0].Protocols[0] = "bad"
	a.Contexts[3].Scopes[0] = "bad"
	*aws.DefaultService = "bad"
	aws.ServiceOverrides["sagemaker"] = "bad"
	fresh := ParameterDefinitionsV9().Parameters[84].(providerAuthDefinition)
	if fresh.Contexts[0].Protocols[0] != "openai" || fresh.Contexts[3].Scopes[0] != "" || *fresh.Contexts[5].DefaultService != "bedrock" || fresh.Contexts[5].ServiceOverrides["sagemaker"] != "sagemaker" {
		t.Fatal("nested authority aliased")
	}
	raw, _ := json.Marshal(ParameterDefinitionsV9())
	for _, private := range []string{"api_key_env", "key_env", "client_secret_env", "database_url_env", "PRIVATE_CANARY"} {
		if strings.Contains(string(raw), private) {
			t.Fatal("private reference projected")
		}
	}
}
func TestBootstrapDomainRequiredVersusRealZero(t *testing.T) {
	if jwtTTLDomain.defaultValue != nil || jwtSkewDomain.defaultValue == nil || *jwtSkewDomain.defaultValue != 0 {
		t.Fatal("invented domain default")
	}
	for _, n := range []int{60, 3600} {
		if !validBootstrapInteger(jwtTTLDomain, n) {
			t.Fatal("TTL valid bound")
		}
	}
	for _, n := range []int{0, 59, 3601} {
		if validBootstrapInteger(jwtTTLDomain, n) {
			t.Fatal("TTL required bound")
		}
	}
	for _, n := range []int{0, 60} {
		if !validBootstrapInteger(jwtSkewDomain, n) {
			t.Fatal("skew realzero")
		}
	}
	for _, n := range []int{-1, 61} {
		if validBootstrapInteger(jwtSkewDomain, n) {
			t.Fatal("skew bound")
		}
	}
}
func TestBootstrapSigningServicePreservesProtocolAndExplicitOverride(t *testing.T) {
	for _, c := range []struct{ protocol, raw, want string }{{"bedrock", "", "bedrock"}, {"sagemaker", "", "sagemaker"}, {"openai", "", "bedrock"}, {"sagemaker", "explicit", "explicit"}} {
		p := Provider{Protocol: c.protocol, Auth: &ProviderAuth{Service: c.raw}}
		if p.SigningService() != c.want {
			t.Fatal("signing selection")
		}
	}
}

var bootstrapAuthDefaultSink string

func TestBootstrapDefaultGetterHasNoHotAllocations(t *testing.T) {
	for _, p := range []Provider{{}, {Auth: &ProviderAuth{}}} {
		allocs := testing.AllocsPerRun(100, func() { bootstrapAuthDefaultSink = p.AuthType() })
		if allocs != 0 {
			t.Fatalf("default AuthType allocates %.0f times per request", allocs)
		}
		if bootstrapAuthDefaultSink != "bearer" {
			t.Fatal("default changed")
		}
	}
}
