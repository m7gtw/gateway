package config

import (
	"fmt"
	"net"
	"net/url"
)

// MCPIngressConfig bounds the standards-based MCP ingress
// (mcp_ingress): owned sessions over Streamable HTTP, protocol 2025-11-25.
// Boot configuration under mcp_execution, shown read-only by the API and
// console; zero takes the default.
type MCPIngressConfig struct {
	// SessionTTLSeconds is the idle lifetime of a session; every request
	// extends it.
	SessionTTLSeconds int `yaml:"session_ttl_seconds" json:"session_ttl_seconds"`
	// MaxSessionsPerKey bounds the open sessions of one key.
	MaxSessionsPerKey int `yaml:"max_sessions_per_key" json:"max_sessions_per_key"`
	// SessionRetentionDays keeps ended sessions this long for review.
	SessionRetentionDays int `yaml:"session_retention_days" json:"session_retention_days"`
	// PublicURL is the gateway's external origin (https, or loopback http),
	// used for RFC 9728 protected-resource metadata. Empty publishes none:
	// the request Host never becomes an authority.
	PublicURL string `yaml:"public_url" json:"public_url"`
	// ProtocolVersions are the revisions the ingress serves while
	// mcp_protocol_2026_07_28 is on: 2025-11-25 (initialize and
	// sessions) and 2026-07-28 (stateless). Empty serves both; with the flag
	// off only 2025-11-25 is served.
	ProtocolVersions []string `yaml:"protocol_versions" json:"protocol_versions"`
}

// Served lists the revisions the ingress answers, newest first.
func (m MCPIngressConfig) Served(flag bool) []string {
	if !flag {
		return []string{MCPProtocolLegacy}
	}
	e := m.Effective()
	out := []string{}
	for _, v := range []string{MCPProtocolModern, MCPProtocolLegacy} {
		for _, configured := range e.ProtocolVersions {
			if configured == v {
				out = append(out, v)
			}
		}
	}
	return out
}

// Effective returns the configuration with its defaults applied.
func (m MCPIngressConfig) Effective() MCPIngressConfig {
	if m.SessionTTLSeconds == 0 {
		m.SessionTTLSeconds = 3600
	}
	if m.MaxSessionsPerKey == 0 {
		m.MaxSessionsPerKey = 16
	}
	if m.SessionRetentionDays == 0 {
		m.SessionRetentionDays = 7
	}
	if len(m.ProtocolVersions) == 0 {
		m.ProtocolVersions = []string{MCPProtocolLegacy, MCPProtocolModern}
	} else {
		m.ProtocolVersions = append([]string(nil), m.ProtocolVersions...)
	}
	return m
}

func (m MCPIngressConfig) validate() error {
	e := m.Effective()
	switch {
	case e.SessionTTLSeconds < 60 || e.SessionTTLSeconds > 86400:
		return fmt.Errorf("mcp_execution.ingress.session_ttl_seconds must be 60-86400")
	case e.MaxSessionsPerKey < 1 || e.MaxSessionsPerKey > 256:
		return fmt.Errorf("mcp_execution.ingress.max_sessions_per_key must be 1-256")
	case e.SessionRetentionDays < 1 || e.SessionRetentionDays > 365:
		return fmt.Errorf("mcp_execution.ingress.session_retention_days must be 1-365")
	}
	if len(e.ProtocolVersions) > 2 {
		return fmt.Errorf("mcp_execution.ingress.protocol_versions lists at most 2025-11-25 and 2026-07-28")
	}
	seen := map[string]bool{}
	for _, v := range e.ProtocolVersions {
		if v != MCPProtocolLegacy && v != MCPProtocolModern || seen[v] {
			return fmt.Errorf("mcp_execution.ingress.protocol_versions must list distinct 2025-11-25 or 2026-07-28")
		}
		seen[v] = true
	}
	if e.PublicURL == "" {
		return nil
	}
	u, err := url.Parse(e.PublicURL)
	if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("mcp_execution.ingress.public_url must be an origin such as https://gateway.example.com")
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback())) {
		return fmt.Errorf("mcp_execution.ingress.public_url must use https (http only on loopback)")
	}
	return nil
}

// Origin is the public URL without a trailing slash, or empty.
func (m MCPIngressConfig) Origin() string {
	u, err := url.Parse(m.PublicURL)
	if m.PublicURL == "" || err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}
