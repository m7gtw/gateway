package config

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestProviderNetworkNoProxyBoundedMatching(t *testing.T) {
	p := &ProviderNetwork{NoProxy: []string{"EXAMPLE.com", ".example.org", "127.0.0.1:443", "10.0.0.0/8", "2001:db8::/32", "[::1]:443", "::ffff:192.0.2.1"}}
	normalized, err := NormalizeProviderNetwork(p)
	if err != nil || normalized.NoProxy[0] != "example.com" || normalized.NoProxy[6] != "192.0.2.1" {
		t.Fatal("canonicalization rejected", err)
	}
	for _, tc := range []struct {
		rule, url string
		want      bool
	}{{"example.com", "https://example.com", true}, {"example.com", "https://a.example.com", false}, {".example.org", "https://a.example.org", true}, {".example.org", "https://example.org", false}, {".example.org", "https://badexample.org", false}, {"127.0.0.1:443", "https://127.0.0.1", true}, {"127.0.0.1:443", "http://127.0.0.1", false}, {"10.0.0.0/8", "https://10.1.2.3", true}, {"10.0.0.0/8", "https://localhost", false}, {"2001:db8::/32", "https://[2001:db8::2]", true}, {"[::1]:443", "https://[::1]", true}, {"192.0.2.1", "https://[::ffff:192.0.2.1]", true}} {
		_, r, err := parseProviderProxyRule(tc.rule)
		req, _ := http.NewRequest("GET", tc.url, nil)
		if err != nil || r.matches(req.URL) != tc.want {
			t.Fatal("incorrect literal rule match", tc.rule, tc.url, err)
		}
	}
	for _, raw := range []string{"", " ", "example.com ", "example .com", "*", "*.example.com", "http://example.com", "user@example.com", "example.com/path", "example.com?x", "example.com#x", "example.com:0", "example.com:65536", "example.com:abc", "[fe80::1%zone]:443", "fe80::1%zone", "10.1.0.0/8", "::ffff:192.0.2.0/120", "10.0.0.0/8:443", "10.0.0.0/08", strings.Repeat("a", 257)} {
		if _, err := NormalizeProviderNetwork(&ProviderNetwork{NoProxy: []string{raw}}); err == nil {
			t.Fatal("invalid proxy bypass rule accepted", raw)
		}
	}
	for _, p := range []*ProviderNetwork{{NoProxy: []string{"EXAMPLE.com", "example.com"}}, {NoProxy: make([]string, 65)}, {ClientCertFileEnv: "CERT_ONLY"}, {CAFileEnv: "bad-ref"}} {
		if _, err := NormalizeProviderNetwork(p); err == nil {
			t.Fatal("invalid profile accepted")
		}
	}
}
func TestProviderNetworkStrictInputsAndMetadata(t *testing.T) {
	for _, raw := range []string{`null`, `[]`, `{"CA_File_Env":"NAME"}`, `{"ca_file_env":null}`, `{"ca_file_env":1}`, `{"ca_file_env":"NAME","ca_file_env":"OTHER"}`, `{"no_proxy":null}`, `{"no_proxy":[1]}`, `{"unknown":true}`} {
		if json.Unmarshal([]byte(raw), new(ProviderNetwork)) == nil {
			t.Fatal("invalid JSON profile admitted", raw)
		}
	}
	for _, raw := range []string{"{ca_file_env: null}", "{ca_file_env: 1}", "{no_proxy: null}", "{no_proxy: [1]}", "{CA_file_env: NAME}", "{ca_file_env: A, ca_file_env: B}"} {
		if _, err := decodeConfig([]byte("providers:\n  - id: a\n    network: "+raw+"\n"), true); err == nil {
			t.Fatal("invalid YAML profile admitted", raw)
		}
	}
	for _, raw := range []string{"null", "{}", "{no_proxy: []}"} {
		if _, err := decodeConfig([]byte("providers:\n  - id: a\n    network: "+raw+"\n"), true); err != nil {
			t.Fatal("valid empty/inherited YAML rejected", raw, err)
		}
	}
	old, next := ParameterDefinitionsV20(), ParameterDefinitionsV21()
	a, _ := json.Marshal(old.Parameters)
	b, _ := json.Marshal(next.Parameters[:len(old.Parameters)])
	if next.Version != 21 || len(next.Parameters) != 109 || !bytes.Equal(a, b) {
		t.Fatal("previous metadata changed")
	}
}
func TestProviderNetworkAdmittedSameSlotAuthorityAndFacts(t *testing.T) {
	c := &Config{Network: Network{CAFileEnv: "GLOBAL_CA", ClientCertFileEnv: "GLOBAL_CERT", ClientKeyFileEnv: "GLOBAL_KEY", ProxyURLEnv: "GLOBAL_PROXY"}, Providers: []Provider{{ID: "one", Network: &ProviderNetwork{CAFileEnv: "ONE_CA", ClientCertFileEnv: "ONE_CERT", ClientKeyFileEnv: "ONE_KEY"}}, {ID: "two", Network: &ProviderNetwork{CAFileEnv: "TWO_CA"}}}}
	c.CaptureProviderNetworkGrants()
	for _, p := range []*ProviderNetwork{{CAFileEnv: "ONE_CA"}, {CAFileEnv: "GLOBAL_CA"}, {ClientCertFileEnv: "ONE_CERT", ClientKeyFileEnv: "GLOBAL_KEY"}, {}, {ProxyURLEnv: "GLOBAL_PROXY"}} {
		if err := c.ValidateProviderNetworkRefs("one", p); err != nil {
			t.Fatal("admitted same/global slot refused", err)
		}
	}
	for _, p := range []*ProviderNetwork{{CAFileEnv: "TWO_CA"}, {CAFileEnv: "ONE_CERT"}, {ClientCertFileEnv: "GLOBAL_CA", ClientKeyFileEnv: "ONE_KEY"}, {ProxyURLEnv: "UNKNOWN"}} {
		if c.ValidateProviderNetworkRefs("one", p) == nil {
			t.Fatal("borrowed host identity accepted")
		}
	}
	returned := c.AdmittedProviderNetworkRefs("one")
	returned["ca_file_env"][0] = "ATTACKER"
	if c.ValidateProviderNetworkRefs("one", &ProviderNetwork{CAFileEnv: "ATTACKER"}) == nil {
		t.Fatal("writer mutated private reference admission")
	}
	c.Providers[0].Network.CAFileEnv = "NEW_UNADMITTED"
	c.CaptureProviderNetworkGrants()
	if c.ValidateProviderNetworkRefs("one", c.Providers[0].Network) == nil {
		t.Fatal("recapture broadened boot authority")
	}
	clone := CloneProviderNetwork(c.Providers[0].Network)
	clone.NoProxy = []string{"example.com"}
	if len(c.Providers[0].Network.NoProxy) != 0 {
		t.Fatal("clone aliases no_proxy")
	}
	for _, provider := range []Provider{{ID: "plain"}, {ID: "yaml", Network: &ProviderNetwork{}}, {ID: "console", Source: "console", Network: &ProviderNetwork{ProxyURLEnv: "GLOBAL_PROXY"}}} {
		facts := c.ProviderNetworkPolicy(provider)
		if facts.Source != "global" && facts.Source != "yaml" && facts.Source != "console" {
			t.Fatal("unapproved fact source")
		}
		raw, _ := json.Marshal(facts)
		if bytes.Contains(raw, []byte("GLOBAL_")) {
			t.Fatal("safe reader facts disclose refs")
		}
	}
}

func TestProviderNetworkProxyCapturePortsAndNormalizedDestination(t *testing.T) {
	t.Setenv("NETWORK_PROXY", "http://proxy.invalid:99999")
	for _, value := range []string{"http://proxy.invalid:99999", "http://proxy.invalid:0"} {
		t.Setenv("NETWORK_PROXY", value)
		if (&ProviderNetwork{ProxyURLEnv: "NETWORK_PROXY"}).Capture() == nil {
			t.Fatal("invalid proxy port captured", value)
		}
	}
	_, rule, err := parseProviderProxyRule("example.com:0443")
	req, _ := http.NewRequest("GET", "https://example.com:0443", nil)
	if err != nil || !rule.matches(req.URL) {
		t.Fatal("equal numeric destination port differs", err)
	}
}
