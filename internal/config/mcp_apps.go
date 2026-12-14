package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// MCPAppsConfig is the content policy of the app documents (ui:// HTML
// resources of the MCP Apps extension) the gateway hands to a client
// (mcp_apps). A document the policy refuses is never served.
type MCPAppsConfig struct {
	// MaxResourceBytes is the largest HTML document served, measured on the
	// decoded text.
	MaxResourceBytes int `yaml:"max_resource_bytes" json:"max_resource_bytes"`
	// AllowedDomains are the origins a document may declare in its
	// _meta.ui.csp (connectDomains, resourceDomains, frameDomains,
	// baseUriDomains). A document that declares an origin outside the list
	// is refused; the empty default allows no external origin at all.
	AllowedDomains []string `yaml:"allowed_domains" json:"allowed_domains"`
	// Permissions decides what happens to the browser permissions a
	// document asks for in _meta.ui.permissions (camera, microphone,
	// geolocation, clipboardWrite): strip removes the request, pass relays
	// it to the host.
	Permissions string `yaml:"permissions" json:"permissions"`
	// ComposedAppOnlyTools decides whether the composed endpoint /v1/mcp
	// lists app-only tools (a _meta.ui.visibility without "model") to, and
	// lets them be called by, a client that declared the extension. The
	// extension lets an app call them on its own server's connection only
	// ("cross-server tool calls are always blocked for app-only tools"),
	// and /v1/mcp is one connection to several servers: refuse keeps them
	// to /v1/mcp/servers/{id}/mcp; allow serves them on /v1/mcp too.
	ComposedAppOnlyTools string `yaml:"composed_app_only_tools" json:"composed_app_only_tools"`
	// override is the runtime policy the admin API and the console set,
	// nil while the YAML is in force. It is not serialized: the
	// configuration copy carries it over by hand.
	override *MCPAppsPolicy
}

// MCPAppsPolicy is the runtime half of mcp_execution.apps: the whole
// policy, as the admin API and the console replace it. It applies from the
// next request; one already running keeps the policy it started with.
type MCPAppsPolicy struct {
	MaxResourceBytes     int      `json:"max_resource_bytes"`
	AllowedDomains       []string `json:"allowed_domains"`
	Permissions          string   `json:"permissions"`
	ComposedAppOnlyTools string   `json:"composed_app_only_tools"`
}

var mcpAppsPolicyFields = []string{"max_resource_bytes", "allowed_domains", "permissions", "composed_app_only_tools"}

// UnmarshalJSON accepts exactly the four settings, each once and none
// null: an override is a whole policy, never a partial patch.
func (p *MCPAppsPolicy) UnmarshalJSON(raw []byte) error {
	fields, err := realtimeObject(raw)
	if err != nil {
		return errors.New("mcp_execution.apps must be one JSON object")
	}
	for name, value := range fields {
		if !slices.Contains(mcpAppsPolicyFields, name) {
			return fmt.Errorf("unknown mcp_execution.apps setting %q", name)
		}
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("mcp_execution.apps.%s must not be null", name)
		}
	}
	if len(fields) != len(mcpAppsPolicyFields) {
		return errors.New("mcp_execution.apps requires every setting")
	}
	type plain MCPAppsPolicy
	var v plain
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&v); err != nil {
		return errors.New("mcp_execution.apps settings have the wrong types")
	}
	*p = MCPAppsPolicy(v)
	return nil
}

// config is the policy as a block, with nothing left to default.
func (p MCPAppsPolicy) config() MCPAppsConfig {
	return MCPAppsConfig{MaxResourceBytes: p.MaxResourceBytes, AllowedDomains: slices.Clone(p.AllowedDomains), Permissions: p.Permissions, ComposedAppOnlyTools: p.ComposedAppOnlyTools}
}

// Validate checks the bounds of a whole policy: every setting explicit.
func (p MCPAppsPolicy) Validate() error {
	switch {
	case p.MaxResourceBytes == 0:
		return fmt.Errorf("mcp_execution.apps.max_resource_bytes must be 1024-2097152")
	case p.AllowedDomains == nil:
		return fmt.Errorf("mcp_execution.apps.allowed_domains must be a list")
	case p.Permissions == "":
		return fmt.Errorf("mcp_execution.apps.permissions must be strip or pass")
	case p.ComposedAppOnlyTools == "":
		return fmt.Errorf("mcp_execution.apps.composed_app_only_tools must be refuse or allow")
	}
	return p.config().validate()
}

// Base is the YAML block with its defaults applied.
func (m MCPAppsConfig) Base() MCPAppsConfig {
	m.override = nil
	if m.MaxResourceBytes == 0 {
		m.MaxResourceBytes = 1 << 20
	}
	if m.AllowedDomains == nil {
		m.AllowedDomains = []string{}
	}
	if m.Permissions == "" {
		m.Permissions = MCPAppsPermissionsStrip
	}
	if m.ComposedAppOnlyTools == "" {
		m.ComposedAppOnlyTools = MCPAppsComposedRefuse
	}
	return m
}

// BasePolicy is Base as a policy, the form the admin API serves.
func (m MCPAppsConfig) BasePolicy() MCPAppsPolicy {
	b := m.Base()
	return MCPAppsPolicy{MaxResourceBytes: b.MaxResourceBytes, AllowedDomains: slices.Clone(b.AllowedDomains), Permissions: b.Permissions, ComposedAppOnlyTools: b.ComposedAppOnlyTools}
}

// Override is the runtime policy, nil while the YAML is in force.
func (m MCPAppsConfig) Override() *MCPAppsPolicy {
	if m.override == nil {
		return nil
	}
	v := *m.override
	v.AllowedDomains = slices.Clone(v.AllowedDomains)
	return &v
}

// WithPolicy returns the block with p as its runtime policy, or the YAML
// alone for nil.
func (m MCPAppsConfig) WithPolicy(p *MCPAppsPolicy) (MCPAppsConfig, error) {
	m.override = nil
	if p != nil {
		if err := p.Validate(); err != nil {
			return m, err
		}
		v := *p
		v.AllowedDomains = slices.Clone(v.AllowedDomains)
		m.override = &v
	}
	return m, nil
}

// Sources names where each setting comes from: console, yaml or default.
func (m MCPAppsConfig) Sources() map[string]string {
	declared := map[string]bool{"max_resource_bytes": m.MaxResourceBytes != 0, "allowed_domains": m.AllowedDomains != nil, "permissions": m.Permissions != "", "composed_app_only_tools": m.ComposedAppOnlyTools != ""}
	out := map[string]string{}
	for _, name := range mcpAppsPolicyFields {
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

// MCP Apps permission policies.
const (
	MCPAppsPermissionsStrip = "strip"
	MCPAppsPermissionsPass  = "pass"
)

// Policies of app-only tools on the composed endpoint.
const (
	MCPAppsComposedRefuse = "refuse"
	MCPAppsComposedAllow  = "allow"
)

// Effective returns the policy in force: the runtime policy, else the YAML
// block with its defaults applied.
func (m MCPAppsConfig) Effective() MCPAppsConfig {
	if m.override != nil {
		return m.override.config()
	}
	return m.Base()
}

// mcpAppDomain is one origin of a content security policy: a scheme, a host
// that may start with one wildcard label, and an optional port. No path,
// query or credentials.
var mcpAppDomain = lazyregexp.New(`^(https|http|wss|ws)://(\*\.)?[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*(:[0-9]{1,5})?$`)

// mcpAppOrigin is the comparable form of a declared or allowed origin:
// lower case, without a trailing slash. ok is false for anything that is not
// one origin.
func mcpAppOrigin(raw string) (string, bool) {
	v := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "/"))
	return v, len(v) <= 253 && mcpAppDomain.MatchString(v)
}

func (m MCPAppsConfig) validate() error {
	e := m.Base()
	switch {
	case e.MaxResourceBytes < 1024 || e.MaxResourceBytes > 2<<20:
		return fmt.Errorf("mcp_execution.apps.max_resource_bytes must be 1024-2097152")
	case e.Permissions != MCPAppsPermissionsStrip && e.Permissions != MCPAppsPermissionsPass:
		return fmt.Errorf("mcp_execution.apps.permissions must be strip or pass")
	case e.ComposedAppOnlyTools != MCPAppsComposedRefuse && e.ComposedAppOnlyTools != MCPAppsComposedAllow:
		return fmt.Errorf("mcp_execution.apps.composed_app_only_tools must be refuse or allow")
	case len(e.AllowedDomains) > 64:
		return fmt.Errorf("mcp_execution.apps.allowed_domains is limited to 64")
	}
	seen := map[string]bool{}
	for _, raw := range e.AllowedDomains {
		origin, ok := mcpAppOrigin(raw)
		if !ok || seen[origin] {
			return fmt.Errorf("mcp_execution.apps.allowed_domains must be unique origins such as https://api.example.com or https://*.example.com")
		}
		seen[origin] = true
	}
	return nil
}

// AllowsDomain reports whether an origin a document declares falls within
// allowed_domains: it equals an entry, or an entry is a wildcard of the same
// scheme and port whose suffix the declared host ends with. A declared
// wildcard is covered only by a wildcard at least as wide.
func (m MCPAppsConfig) AllowsDomain(declared string) bool {
	origin, ok := mcpAppOrigin(declared)
	if !ok {
		return false
	}
	scheme, host, port := splitAppOrigin(origin)
	for _, raw := range m.AllowedDomains {
		allowed, ok := mcpAppOrigin(raw)
		if !ok {
			continue
		}
		if allowed == origin {
			return true
		}
		s, h, p := splitAppOrigin(allowed)
		if suffix, wild := strings.CutPrefix(h, "*"); wild && s == scheme && p == port && strings.HasSuffix(strings.TrimPrefix(host, "*"), suffix) {
			return true
		}
	}
	return false
}

func splitAppOrigin(origin string) (scheme, host, port string) {
	scheme, rest, _ := strings.Cut(origin, "://")
	host, port, _ = strings.Cut(rest, ":")
	return scheme, host, port
}
