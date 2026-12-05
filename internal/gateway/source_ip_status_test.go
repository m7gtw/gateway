package gateway

import (
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestSourceIPViewUsesEffectiveLimitsAndOwnsConfiguration(t *testing.T) {
	c := &config.Config{Features: map[string]bool{}}
	view := sourceIPView(c)
	if view["enabled"] != false || view["client_ip_logging_enabled"] != false || view["source"] != "default" || view["forwarded_for_max_hops"] != 32 || view["forwarded_for_max_bytes"] != 4096 || view["recording_scope"] != "stdout_and_otlp_only" {
		t.Fatal("default inspection misrepresents applied source policy")
	}
	if len(view["trusted_proxies"].([]string)) != 0 || view["trusted_proxies"].([]string) == nil || view["admin"].(map[string]any)["allowed_source_cidrs"].([]string) == nil {
		t.Fatal("empty CIDR configuration must be arrays, not null")
	}
	c.Server.TrustedProxies = []string{"192.0.2.0/24"}
	c.Admin.AllowedSourceCIDRs = []string{"198.51.100.0/24"}
	c.Server.ForwardedForMaxHops = 2
	c.Server.ForwardedForMaxBytes = 128
	c.Features["source_ip_controls"] = true
	view = sourceIPView(c)
	if view["source"] != "yaml" || view["enabled"] != true || view["forwarded_for_max_hops"] != 2 || view["forwarded_for_max_bytes"] != 128 || view["restart_required"] != true || view["client_ip_logging_restart_required"] != false {
		t.Fatal("startup inspection loses explicit policy or restart scope")
	}
	view["trusted_proxies"].([]string)[0] = "0.0.0.0/0"
	view["admin"].(map[string]any)["allowed_source_cidrs"].([]string)[0] = "0.0.0.0/0"
	if c.Server.TrustedProxies[0] != "192.0.2.0/24" || c.Admin.AllowedSourceCIDRs[0] != "198.51.100.0/24" {
		t.Fatal("inspection aliases authorization configuration")
	}
}
