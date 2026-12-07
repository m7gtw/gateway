package config

import (
	"go.yaml.in/yaml/v3"
	"strings"
	"testing"
)

func TestSourceCIDRNormalizationAndFinitePolicy(t *testing.T) {
	normalized, e := NormalizeSourceCIDRs([]string{"198.51.100.42/24", "2001:0DB8::1/32"})
	if e != nil || strings.Join(normalized, ",") != "198.51.100.0/24,2001:db8::/32" {
		t.Fatal("normalization", normalized, e)
	}
	for _, values := range [][]string{{"198.51.100.1"}, {"host.example/24"}, {"198.51.100.1:1/32"}, {"::ffff:198.51.100.1/120"}, {"fe80::1%eth0/64"}, {"10.0.0.1/8", "10.9.9.9/8"}, {" 10.0.0.0/8"}, make([]string, 65)} {
		if _, e = NormalizeSourceCIDRs(values); e == nil {
			t.Fatal("unsafe prefixes accepted")
		}
	}
	c := &Config{Features: map[string]bool{}, Server: ServerConfig{TrustedProxies: []string{"0.0.0.0/0"}}}
	if c.ValidateSourceIP() == nil {
		t.Fatal("universal proxy trust accepted")
	}
	c.Server.TrustedProxies = []string{"::/0"}
	if c.ValidateSourceIP() == nil {
		t.Fatal("universal IPv6 trust accepted")
	}
	c.Server.TrustedProxies = nil
	c.Admin.AllowedSourceCIDRs = []string{"0.0.0.0/0", "::/0"}
	if e = c.ValidateSourceIP(); e != nil {
		t.Fatal("explicit unrestricted admin", e)
	}
	c.Features["client_ip_logging"] = true
	if c.ValidateSourceIP() == nil {
		t.Fatal("logging without resolver accepted")
	}
	c.Features["source_ip_controls"] = true
	if e = c.ValidateSourceIP(); e != nil {
		t.Fatal(e)
	}
	for _, limits := range [][2]int{{-1, 0}, {129, 0}, {0, 63}, {0, 16385}} {
		c.Server.ForwardedForMaxHops = limits[0]
		c.Server.ForwardedForMaxBytes = limits[1]
		if c.ValidateSourceIP() == nil {
			t.Fatal("unsafe header budget")
		}
	}
	c.Server.ForwardedForMaxHops = 0
	c.Server.ForwardedForMaxBytes = 0
	if hops, bytes := c.Server.SourceForwardingLimits(); hops != 32 || bytes != 4096 {
		t.Fatal("defaults")
	}
	c.Providers = []Provider{{ForwardClientHeaders: []string{"X-Forwarded-For"}}}
	if c.ValidateSourceIP() == nil {
		t.Fatal("identity forwarding accepted")
	}
	c.Providers[0].ForwardClientHeaders = nil
	c.Providers[0].Headers = map[string]string{"fOrWaRdEd": "for=synthetic"}
	if c.ValidateSourceIP() == nil {
		t.Fatal("fixed identity forwarding accepted")
	}
	c.Providers[0].Headers = nil
	c.Providers[0].Auth = &ProviderAuth{Type: "header", Header: "X-Real-IP"}
	if c.ValidateSourceIP() == nil {
		t.Fatal("source identity authentication header accepted")
	}
	c.Features["client_ip_logging"] = false
	c.Features["source_ip_controls"] = false
	if e = c.ValidateSourceIP(); e != nil {
		t.Fatal("flagoff changed header contract", e)
	}
}
func TestSourceIPYAMLRejectsAmbiguity(t *testing.T) {
	for _, raw := range []string{"server:\n  trusted_proxies: null", "server:\n  trusted_proxies: ['10.0.0.0/8', 123]", "server:\n  forwarded_for_max_hops: 1.0", "server:\n  forwarded_for_max_hops: 040", "server:\n  forwarded_for_max_bytes: null", "admin:\n  allowed_source_cidrs: false", "keys:\n  - allowed_source_cidrs: 123"} {
		var doc yaml.Node
		if yaml.Unmarshal([]byte(raw), &doc) != nil {
			continue
		}
		if validateSourceIPYAML(&doc) == nil {
			t.Fatal("ambiguous source configuration accepted")
		}
	}
}
