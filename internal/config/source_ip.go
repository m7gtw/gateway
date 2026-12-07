package config

import (
	"errors"
	"net/netip"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Source CIDRs are literal prefixes, not DNS names. Host bits and IPv6 spelling
// normalize once so equivalent prefixes cannot evade duplicate detection.
func NormalizeSourceCIDRs(values []string) ([]string, error) {
	if len(values) > 64 {
		return nil, errors.New("source policy allows at most 64 CIDR prefixes")
	}
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, raw := range values {
		if len(raw) > 64 || strings.TrimSpace(raw) != raw {
			return nil, errors.New("source policy requires literal CIDR prefixes")
		}
		p, e := netip.ParsePrefix(raw)
		if e != nil || p.Addr().Zone() != "" || p.Addr().Is4In6() {
			return nil, errors.New("source policy requires unmapped IP CIDR prefixes")
		}
		canonical := p.Masked().String()
		if seen[canonical] {
			return nil, errors.New("source policy contains duplicate CIDR prefixes")
		}
		seen[canonical] = true
		out = append(out, canonical)
	}
	return out, nil
}
func (c *Config) ValidateSourceIP() error {
	if c.Features["client_ip_logging"] && !c.Features["source_ip_controls"] {
		return errors.New("client_ip_logging requires source_ip_controls")
	}
	trusted, e := NormalizeSourceCIDRs(c.Server.TrustedProxies)
	if e != nil {
		return e
	}
	for _, raw := range trusted {
		p, _ := netip.ParsePrefix(raw)
		if p.Bits() == 0 {
			return errors.New("trusted_proxies cannot trust every peer with a /0 prefix")
		}
	}
	allowed, e := NormalizeSourceCIDRs(c.Admin.AllowedSourceCIDRs)
	if e != nil {
		return e
	}
	if c.Server.ForwardedForMaxHops < 0 || c.Server.ForwardedForMaxHops > 128 || c.Server.ForwardedForMaxBytes < 0 || c.Server.ForwardedForMaxBytes > 16384 || (c.Server.ForwardedForMaxBytes > 0 && c.Server.ForwardedForMaxBytes < 64) {
		return errors.New("source forwarding requires max_hops 1..128 and max_bytes 64..16384, or zero defaults")
	}
	for i := range c.Keys {
		normalized, e := NormalizeSourceCIDRs(c.Keys[i].AllowedSourceCIDRs)
		if e != nil {
			return e
		}
		c.Keys[i].AllowedSourceCIDRs = normalized
	}
	if c.Features["source_ip_controls"] {
		for _, p := range c.Providers {
			if p.AuthType() == "header" && p.Auth != nil && SourceIdentityHeader(p.Auth.Header) {
				return errors.New("source identity headers cannot authenticate providers while source_ip_controls is enabled")
			}
			for header := range p.Headers {
				if SourceIdentityHeader(header) {
					return errors.New("source identity headers cannot be configured while source_ip_controls is enabled")
				}
			}
			for _, header := range p.ForwardClientHeaders {
				if SourceIdentityHeader(header) {
					return errors.New("source identity headers cannot be forwarded while source_ip_controls is enabled")
				}
			}
		}
	}
	c.Server.TrustedProxies = trusted
	c.Admin.AllowedSourceCIDRs = allowed
	return nil
}
func SourceIdentityHeader(name string) bool {
	switch strings.ToLower(name) {
	case "x-forwarded-for", "x-real-ip", "forwarded":
		return true
	}
	return false
}
func (s ServerConfig) SourceForwardingLimits() (hops, bytes int) {
	hops = s.ForwardedForMaxHops
	if hops == 0 {
		hops = 32
	}
	bytes = s.ForwardedForMaxBytes
	if bytes == 0 {
		bytes = 4096
	}
	return
}

func validateSourceIPYAML(doc *yaml.Node) error {
	var root map[string]promptYAMLField
	if doc.Decode(&root) != nil {
		return errors.New("invalid source IP configuration")
	}
	mapping := func(n *yaml.Node) (map[string]promptYAMLField, error) {
		var out map[string]promptYAMLField
		if n == nil || n.Kind != yaml.MappingNode || n.Decode(&out) != nil {
			return nil, errors.New("invalid source IP configuration object")
		}
		return out, nil
	}
	list := func(n *yaml.Node) error {
		if n == nil || n.Kind != yaml.SequenceNode || len(n.Content) > 64 {
			return errors.New("source CIDRs require an array of at most 64 strings")
		}
		for _, v := range n.Content {
			if v.Kind != yaml.ScalarNode || v.Tag != "!!str" {
				return errors.New("source CIDRs require literal strings")
			}
		}
		return nil
	}
	if v, ok := root["server"]; ok && v.node != nil && v.node.Tag != "!!null" {
		fields, e := mapping(v.node)
		if e != nil {
			return e
		}
		if f, ok := fields["trusted_proxies"]; ok {
			if e = list(f.node); e != nil {
				return e
			}
		}
		for _, name := range []string{"forwarded_for_max_hops", "forwarded_for_max_bytes"} {
			if f, ok := fields[name]; ok {
				if f.node == nil || f.node.Kind != yaml.ScalarNode || f.node.Tag != "!!int" {
					return errors.New("forwarding limits require exact decimal integers")
				}
				n, e := strconv.Atoi(f.node.Value)
				if e != nil || strconv.Itoa(n) != f.node.Value {
					return errors.New("forwarding limits require exact decimal integers")
				}
			}
		}
	}
	if v, ok := root["admin"]; ok && v.node != nil && v.node.Tag != "!!null" {
		fields, e := mapping(v.node)
		if e != nil {
			return e
		}
		if f, ok := fields["allowed_source_cidrs"]; ok {
			if e = list(f.node); e != nil {
				return e
			}
		}
	}
	if v, ok := root["keys"]; ok && v.node != nil && v.node.Kind == yaml.SequenceNode {
		for _, key := range v.node.Content {
			fields, e := mapping(key)
			if e != nil {
				return e
			}
			if f, ok := fields["allowed_source_cidrs"]; ok {
				if e = list(f.node); e != nil {
					return e
				}
			}
		}
	}
	return nil
}
