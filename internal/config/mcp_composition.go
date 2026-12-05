package config

import (
	"fmt"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// MCPCompositionConfig lists the upstream servers composed behind the single
// MCP ingress endpoint /v1/mcp (mcp_composition). Only listed
// servers are composed; each still needs its own trust and per-tool grants.
type MCPCompositionConfig struct {
	// Servers are the explicitly approved server IDs, boot or console-managed.
	Servers []string `yaml:"servers" json:"servers"`
	// DiscoveryTimeoutSeconds bounds one server's tool discovery; a slower
	// server is left out of that listing.
	DiscoveryTimeoutSeconds int `yaml:"discovery_timeout_seconds" json:"discovery_timeout_seconds"`
	// PageSize is the number of tools per composed tools/list page.
	PageSize int `yaml:"page_size" json:"page_size"`
}

// MCPToolSeparator joins a server ID and a tool name in a composed name.
const MCPToolSeparator = "__"

var composedServerID = lazyregexp.New(`^[A-Za-z0-9_.-]{1,64}$`)

// ComposableServerID reports whether a server ID can prefix composed tool
// names without ambiguity: the separator never appears inside it.
func ComposableServerID(id string) bool {
	// A path-like ID (only dots) never names a server.
	return composedServerID.MatchString(id) && !strings.Contains(id, MCPToolSeparator) && !strings.HasSuffix(id, "_") && strings.Trim(id, ".") != ""
}

// Effective returns the configuration with its defaults applied.
func (m MCPCompositionConfig) Effective() MCPCompositionConfig {
	if m.DiscoveryTimeoutSeconds == 0 {
		m.DiscoveryTimeoutSeconds = 10
	}
	if m.PageSize == 0 {
		m.PageSize = 100
	}
	if m.Servers == nil {
		m.Servers = []string{}
	}
	return m
}

func (m MCPCompositionConfig) validate() error {
	e := m.Effective()
	switch {
	case e.DiscoveryTimeoutSeconds < 1 || e.DiscoveryTimeoutSeconds > 30:
		return fmt.Errorf("mcp_execution.composition.discovery_timeout_seconds must be 1-30")
	case e.PageSize < 1 || e.PageSize > 500:
		return fmt.Errorf("mcp_execution.composition.page_size must be 1-500")
	case len(e.Servers) > 64:
		return fmt.Errorf("mcp_execution.composition.servers is limited to 64")
	}
	seen := map[string]bool{}
	for _, id := range e.Servers {
		if !ComposableServerID(id) || seen[id] {
			return fmt.Errorf("mcp_execution.composition.servers must be unique IDs of at most 64 characters [A-Za-z0-9_.-] without %q or a trailing underscore", MCPToolSeparator)
		}
		seen[id] = true
	}
	return nil
}
