package config

import (
	"fmt"
	"net/netip"
)

// Shared boot trust for fixed network destinations. Protocol semantics and
// identity grants stay in their own configuration validators.
func validatePinnedNetwork(allowedOrigins, allowedPrivateCIDRs []string, loopback bool) (map[string]bool, error) {
	if len(allowedOrigins) > 64 || len(allowedPrivateCIDRs) > 32 {
		return nil, fmt.Errorf("network trust exceeds limits")
	}
	origins := map[string]bool{}
	for _, origin := range allowedOrigins {
		u, e := mcpEndpointURL(origin, loopback)
		if e != nil || (u != nil && u.Path != "" && u.Path != "/") {
			return nil, fmt.Errorf("mcp_execution origin must be an exact HTTPS origin")
		}
		if origin != u.Scheme+"://"+u.Host || origins[origin] {
			return nil, fmt.Errorf("mcp_execution origins must be canonical and unique")
		}
		origins[origin] = true
	}
	for _, raw := range allowedPrivateCIDRs {
		p, e := netip.ParsePrefix(raw)
		if e != nil || p != p.Masked() || !p.Addr().IsPrivate() {
			return nil, fmt.Errorf("mcp_execution CIDR must be canonical private address space")
		}
		end := p.Addr() // Prefix must not encompass public addresses.
		if p.Addr().Is4() {
			if p.Bits() < 8 || !(netip.MustParsePrefix("10.0.0.0/8").Contains(end) && p.Bits() >= 8 || netip.MustParsePrefix("172.16.0.0/12").Contains(end) && p.Bits() >= 12 || netip.MustParsePrefix("192.168.0.0/16").Contains(end) && p.Bits() >= 16) {
				return nil, fmt.Errorf("mcp_execution CIDR must stay inside RFC1918")
			}
		} else if p.Bits() < 7 {
			return nil, fmt.Errorf("mcp_execution IPv6 CIDR must stay inside ULA")
		}
	}

	return origins, nil
}
