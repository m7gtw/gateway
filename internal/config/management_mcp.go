package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
)

// Management MCP (flag management_mcp, operator control): the admin API as
// MCP tools the gateway serves itself, on the MCP ingress, to keys bound to
// a console user. Reads run the console's own GET routes as that user;
// writes are never run from MCP, only stored as proposals the user
// confirms in the console. The YAML block `management_mcp` is the base of a
// runtime policy the API and the console replace as a whole; it applies
// from the next request.

// GatewayMCPServerID is the reserved server ID of the tools the gateway
// serves itself on the MCP ingress: /v1/mcp/servers/m7gtw/mcp, and m7gtw__
// on the composed endpoint. With a flag that serves them on, no upstream
// server may take the ID.
const GatewayMCPServerID = "m7gtw"

// MCPKindGateway is the Kind of the trust the gateway builds for its own
// server: never read from YAML, never an upstream.
const MCPKindGateway = "gateway"

// Groups of management tools.
const (
	ManagementMCPGroupRead    = "read"
	ManagementMCPGroupPropose = "propose"
)

// Write modes of management_mcp.writes.
const (
	ManagementMCPWritesOff     = "off"
	ManagementMCPWritesPropose = "propose"
)

// Bounds and defaults of the management_mcp settings.
const (
	ManagementMCPDefaultMaxResultBytes = 64 << 10
	ManagementMCPMinMaxResultBytes     = 4 << 10
	ManagementMCPMaxMaxResultBytes     = 1 << 20
	ManagementMCPDefaultCallsPerMinute = 60
	ManagementMCPMaxCallsPerMinute     = 10000
	ManagementMCPDefaultProposalTTL    = 900
	ManagementMCPMinProposalTTL        = 60
	ManagementMCPMaxProposalTTL        = 86400
)

// managementMCPTools is every management tool and its group. The gateway
// implements exactly these (TestManagementMCPToolCatalog); an allowlist
// names a group or one of them.
var managementMCPTools = map[string]string{
	"whoami":                     ManagementMCPGroupRead,
	"list_models":                ManagementMCPGroupRead,
	"list_providers":             ManagementMCPGroupRead,
	"list_feature_flags":         ManagementMCPGroupRead,
	"list_keys":                  ManagementMCPGroupRead,
	"list_teams":                 ManagementMCPGroupRead,
	"usage_report":               ManagementMCPGroupRead,
	"usage_query":                ManagementMCPGroupRead,
	"search_request_logs":        ManagementMCPGroupRead,
	"get_request":                ManagementMCPGroupRead,
	"list_mcp_servers":           ManagementMCPGroupRead,
	"list_guardrails":            ManagementMCPGroupRead,
	"provider_health":            ManagementMCPGroupRead,
	"propose_create_key":         ManagementMCPGroupPropose,
	"propose_revoke_key":         ManagementMCPGroupPropose,
	"propose_create_team":        ManagementMCPGroupPropose,
	"propose_set_budget":         ManagementMCPGroupPropose,
	"propose_add_team_member":    ManagementMCPGroupPropose,
	"propose_remove_team_member": ManagementMCPGroupPropose,
}

// ManagementMCPToolNames lists the management tools, sorted.
func ManagementMCPToolNames() []string {
	out := make([]string, 0, len(managementMCPTools))
	for name := range managementMCPTools {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// KnownManagementMCPTools keeps the allowlist entries this release knows
// (groups and tool names), in order.
func KnownManagementMCPTools(entries []string) []string {
	out := []string{}
	for _, e := range entries {
		if e == ManagementMCPGroupRead || e == ManagementMCPGroupPropose || managementMCPTools[e] != "" {
			out = append(out, e)
		}
	}
	return out
}

// ManagementMCPToolGroup is a tool's group, "" for no management tool.
func ManagementMCPToolGroup(name string) string { return managementMCPTools[name] }

// ManagementMCPConfig is the YAML block. Zero fields take the defaults.
type ManagementMCPConfig struct {
	// Tools is the allowlist: group names (read, propose) and tool names.
	// Absent, every tool; an empty list offers none.
	Tools []string `yaml:"tools" json:"tools,omitempty"`
	// Writes is off (no proposal tool is offered) or propose (proposal
	// tools store a change the user confirms in the console).
	Writes string `yaml:"writes" json:"writes,omitempty"`
	// MaxResultBytes bounds the JSON text of one tool result; a larger
	// result has its longest lists halved and says so.
	MaxResultBytes int `yaml:"max_result_bytes" json:"max_result_bytes,omitempty"`
	// CallsPerMinute bounds the management tool calls of one key, on
	// every replica together, on top of the key's own limits.
	CallsPerMinute int `yaml:"calls_per_minute" json:"calls_per_minute,omitempty"`
	// ProposalTTLSeconds is how long a proposal waits for its confirmation.
	ProposalTTLSeconds int `yaml:"proposal_ttl_seconds" json:"proposal_ttl_seconds,omitempty"`
	// override is the runtime policy, nil while the YAML is in force. It is
	// not serialized: the configuration copy carries it over by hand.
	override *ManagementMCPPolicy
}

// ManagementMCPPolicy is the runtime half: what the API and the console
// replace as a whole.
type ManagementMCPPolicy struct {
	Tools              []string `json:"tools"`
	Writes             string   `json:"writes"`
	MaxResultBytes     int      `json:"max_result_bytes"`
	CallsPerMinute     int      `json:"calls_per_minute"`
	ProposalTTLSeconds int      `json:"proposal_ttl_seconds"`
}

var managementMCPPolicyFields = []string{"tools", "writes", "max_result_bytes", "calls_per_minute", "proposal_ttl_seconds"}

// UnmarshalJSON accepts exactly the five settings, each once and none
// null: an override is a whole policy, never a partial patch.
func (p *ManagementMCPPolicy) UnmarshalJSON(raw []byte) error {
	fields, err := realtimeObject(raw)
	if err != nil {
		return errors.New("management_mcp must be one JSON object")
	}
	for name, value := range fields {
		if !slices.Contains(managementMCPPolicyFields, name) {
			return fmt.Errorf("unknown management_mcp setting %q", name)
		}
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("management_mcp.%s must not be null", name)
		}
	}
	if len(fields) != len(managementMCPPolicyFields) {
		return errors.New("management_mcp requires every setting")
	}
	type plain ManagementMCPPolicy
	var v plain
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&v); err != nil {
		return errors.New("management_mcp settings have the wrong types")
	}
	*p = ManagementMCPPolicy(v)
	return nil
}

// Validate checks a whole policy: every setting explicit and in bounds.
func (p ManagementMCPPolicy) Validate() error {
	if p.Tools == nil {
		return errors.New("management_mcp.tools must be a list")
	}
	return ManagementMCPConfig{Tools: p.Tools, Writes: p.Writes, MaxResultBytes: p.MaxResultBytes, CallsPerMinute: p.CallsPerMinute, ProposalTTLSeconds: p.ProposalTTLSeconds}.validate(true)
}

// Offers reports whether the policy offers a management tool: its group or
// its name is allowed, and a proposal tool only while writes is propose.
func (p ManagementMCPPolicy) Offers(name string) bool {
	group := managementMCPTools[name]
	if group == "" || group == ManagementMCPGroupPropose && p.Writes != ManagementMCPWritesPropose {
		return false
	}
	return slices.Contains(p.Tools, group) || slices.Contains(p.Tools, name)
}

// Base is the YAML policy with defaults filled.
func (m ManagementMCPConfig) Base() ManagementMCPPolicy {
	tools := slices.Clone(m.Tools)
	if tools == nil {
		tools = []string{ManagementMCPGroupRead, ManagementMCPGroupPropose}
	}
	return ManagementMCPPolicy{Tools: tools, Writes: orText(m.Writes, ManagementMCPWritesOff), MaxResultBytes: orDefault(m.MaxResultBytes, ManagementMCPDefaultMaxResultBytes),
		CallsPerMinute: orDefault(m.CallsPerMinute, ManagementMCPDefaultCallsPerMinute), ProposalTTLSeconds: orDefault(m.ProposalTTLSeconds, ManagementMCPDefaultProposalTTL)}
}

// Effective is the policy in force: the runtime policy, else the YAML
// block with its defaults.
func (m ManagementMCPConfig) Effective() ManagementMCPPolicy {
	if m.override != nil {
		return m.override.clone()
	}
	return m.Base()
}

func (p ManagementMCPPolicy) clone() ManagementMCPPolicy {
	p.Tools = slices.Clone(p.Tools)
	return p
}

// Override is the runtime policy, nil while the YAML is in force.
func (m ManagementMCPConfig) Override() *ManagementMCPPolicy {
	if m.override == nil {
		return nil
	}
	v := m.override.clone()
	return &v
}

// WithPolicy returns the block with p as its runtime policy, or the YAML
// alone for nil.
func (m ManagementMCPConfig) WithPolicy(p *ManagementMCPPolicy) (ManagementMCPConfig, error) {
	m.override = nil
	if p != nil {
		if err := p.Validate(); err != nil {
			return m, err
		}
		v := p.clone()
		m.override = &v
	}
	return m, nil
}

// Sources names where each setting comes from: console, yaml or default.
func (m ManagementMCPConfig) Sources() map[string]string {
	declared := map[string]bool{"tools": m.Tools != nil, "writes": m.Writes != "", "max_result_bytes": m.MaxResultBytes != 0, "calls_per_minute": m.CallsPerMinute != 0, "proposal_ttl_seconds": m.ProposalTTLSeconds != 0}
	out := map[string]string{}
	for _, name := range managementMCPPolicyFields {
		switch {
		case m.override != nil:
			out[name] = "console"
		case declared[name]:
			out[name] = "yaml"
		default:
			out[name] = "default"
		}
	}
	return out
}

// Validate checks the YAML block, with the flag on or off.
func (m ManagementMCPConfig) Validate() error { return m.validate(false) }

// validate checks the block; whole requires every setting (a policy).
func (m ManagementMCPConfig) validate(whole bool) error {
	for _, v := range []struct {
		name          string
		value         int
		min, max, def int
	}{
		{"max_result_bytes", m.MaxResultBytes, ManagementMCPMinMaxResultBytes, ManagementMCPMaxMaxResultBytes, ManagementMCPDefaultMaxResultBytes},
		{"calls_per_minute", m.CallsPerMinute, 1, ManagementMCPMaxCallsPerMinute, ManagementMCPDefaultCallsPerMinute},
		{"proposal_ttl_seconds", m.ProposalTTLSeconds, ManagementMCPMinProposalTTL, ManagementMCPMaxProposalTTL, ManagementMCPDefaultProposalTTL},
	} {
		if (v.value != 0 || whole) && (v.value < v.min || v.value > v.max) {
			return fmt.Errorf("management_mcp.%s must be %d to %d (default %d)", v.name, v.min, v.max, v.def)
		}
	}
	if (m.Writes != "" || whole) && m.Writes != ManagementMCPWritesOff && m.Writes != ManagementMCPWritesPropose {
		return errors.New("management_mcp.writes must be off or propose")
	}
	if len(m.Tools) > len(managementMCPTools)+2 {
		return fmt.Errorf("management_mcp.tools lists at most %d entries", len(managementMCPTools)+2)
	}
	seen := map[string]bool{}
	for _, entry := range m.Tools {
		known := entry == ManagementMCPGroupRead || entry == ManagementMCPGroupPropose || managementMCPTools[entry] != ""
		if !known || seen[entry] {
			return fmt.Errorf("management_mcp.tools entries are read, propose or a management tool name, each once; %q is not", entry)
		}
		seen[entry] = true
	}
	return nil
}

// validateManagementMCP checks the flag's dependencies and its block.
func (c *Config) validateManagementMCP() error {
	if err := c.ManagementMCP.Validate(); err != nil {
		return err
	}
	if c.Features["management_mcp"] && (!c.Features["mcp_ingress"] || !c.Features["console_users"] || !c.Features["identity_ownership"]) {
		return errors.New("management_mcp requires mcp_ingress, console_users and identity_ownership")
	}
	return nil
}

// validateGatewayServerID keeps every upstream server off the reserved ID
// while a flag that serves the gateway's own tools is on.
func (c *Config) validateGatewayServerID() error {
	if !c.GatewayToolsOn() {
		return nil
	}
	for _, m := range c.MCP {
		if m.ID == GatewayMCPServerID {
			return fmt.Errorf("mcp server ID %q is reserved for the gateway's own tools while management_mcp or artifacts is on", GatewayMCPServerID)
		}
	}
	for _, m := range c.MCPExecution.Servers {
		if m.ID == GatewayMCPServerID {
			return fmt.Errorf("mcp_execution server ID %q is reserved for the gateway's own tools while management_mcp or artifacts is on", GatewayMCPServerID)
		}
	}
	return nil
}
