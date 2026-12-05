package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
)

// sourceIPView is privileged configuration inspection. It does not report a
// client's address or claim that a proxy, network policy or IdP is healthy.
func sourceIPView(c *config.Config) map[string]any {
	hops, size := c.Server.SourceForwardingLimits()
	source := "default"
	if c.DeclaredFeatures["source_ip_controls"] || c.DeclaredFeatures["client_ip_logging"] || len(c.Server.TrustedProxies) != 0 || len(c.Admin.AllowedSourceCIDRs) != 0 || c.Server.ForwardedForMaxHops != 0 || c.Server.ForwardedForMaxBytes != 0 {
		source = "yaml"
	}
	return map[string]any{
		"enabled":                            c.Features["source_ip_controls"],
		"client_ip_logging_enabled":          c.Features["client_ip_logging"],
		"trusted_proxies":                    append([]string{}, c.Server.TrustedProxies...),
		"admin":                              map[string]any{"allowed_source_cidrs": append([]string{}, c.Admin.AllowedSourceCIDRs...)},
		"forwarded_for_max_hops":             hops,
		"forwarded_for_max_bytes":            size,
		"source":                             source,
		"restart_required":                   true,
		"client_ip_logging_restart_required": false,
		"recording_scope":                    "stdout_and_otlp_only",
	}
}
