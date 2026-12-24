package config

import (
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// MCPExecutionConfig is immutable boot trust, separate from editable registry metadata.
type MCPExecutionConfig struct {
	// ProtocolVersion is the revision spoken to upstream servers: 2025-11-25
	// (initialize handshake), 2026-07-28 (stateless, no fallback) or auto
	// (2026-07-28 first, 2025-11-25 only for a legacy-era server). Values
	// other than 2025-11-25 take effect only with mcp_protocol_2026_07_28.
	ProtocolVersion     string               `yaml:"protocol_version" json:"protocol_version"`
	AllowedOrigins      []string             `yaml:"allowed_origins" json:"-"`
	AllowedPrivateCIDRs []string             `yaml:"allowed_private_cidrs" json:"-"`
	AllowLoopbackHTTP   bool                 `yaml:"allow_loopback_http" json:"-"`
	Servers             []MCPExecutionServer `yaml:"servers" json:"-"`
	// OAuthRedirectURL is the console-origin callback registered with every
	// authorization server for per-user OAuth.
	OAuthRedirectURL string `yaml:"oauth_redirect_url" json:"-"`
	// ClientIdentity names the gateway to those authorization servers, in
	// its client metadata document and in dynamic registration.
	ClientIdentity MCPClientIdentity `yaml:"client_identity" json:"-"`
	// ToolSearch bounds authorized tool search (mcp_tool_search).
	ToolSearch MCPToolSearchConfig `yaml:"tool_search" json:"tool_search"`
	// OpenAPI bounds generated API-operation tools.
	OpenAPI MCPOpenAPIConfig `yaml:"openapi" json:"openapi"`
	// Audit bounds the durable execution trail (mcp_execution_audit).
	Audit MCPAuditConfig `yaml:"audit" json:"audit"`
	// Ingress bounds the MCP ingress sessions (mcp_ingress).
	Ingress MCPIngressConfig `yaml:"ingress" json:"ingress"`
	// Composition lists the servers behind /v1/mcp.
	Composition MCPCompositionConfig `yaml:"composition" json:"composition"`
	// Apps is the content policy of relayed app documents (mcp_apps).
	Apps MCPAppsConfig `yaml:"apps" json:"apps"`
	// ScheduledHealthDefaults bounds the background health and discovery
	// checks (mcp_scheduled_health).
	ScheduledHealthDefaults MCPScheduledHealthConfig `yaml:"scheduled_health" json:"scheduled_health"`
}
type MCPExecutionServer struct {
	ID            string `yaml:"id"`
	EndpointURL   string `yaml:"endpoint_url"`
	CredentialEnv string `yaml:"credential_env"`
	// Auth "per_user_oauth" makes every call use the calling user's own
	// token; it never falls back to a team or boot credential.
	Auth  string          `yaml:"auth,omitempty"`
	OAuth *MCPOAuthClient `yaml:"oauth,omitempty"`
	// TokenExchange is the RFC 8693 profile of auth token_exchange
	// (mcp_token_exchange).
	TokenExchange *MCPTokenExchange `yaml:"token_exchange,omitempty"`
	// ClientCredentials and AWSSigV4 are the machine identities of auth
	// client_credentials and aws_sigv4.
	ClientCredentials *MCPClientCredentials `yaml:"client_credentials,omitempty"`
	AWSSigV4          *MCPAWSSigV4          `yaml:"aws_sigv4,omitempty"`
	// Managed and ApprovedSchemas describe a console-approved server (ADR
	// 0092); they are never read from YAML. A tool runs only while its live
	// inputSchema hash equals the approved one.
	Managed         bool              `yaml:"-"`
	ApprovedSchemas map[string]string `yaml:"-"`
	// Kind "openapi" marks a reviewed generated API source and
	// Snapshot its approved snapshot; never read from YAML.
	Kind     string         `yaml:"-"`
	Snapshot int64          `yaml:"-"`
	Tools    []MCPToolGrant `yaml:"tools"`
	// ProtocolVersion overrides mcp_execution.protocol_version for this
	// server; empty inherits it.
	ProtocolVersion string `yaml:"protocol_version,omitempty"`
	// ScheduledHealth opts this server in or out of the background checks;
	// nil inherits scheduled_health.default_enabled.
	ScheduledHealth *bool `yaml:"scheduled_health,omitempty"`
	// AllowUserCredential lets a console user's own static credential
	// (mcp_user_static_credentials) take precedence over the team and
	// boot credentials of a server with the default auth.
	AllowUserCredential bool `yaml:"allow_user_credential,omitempty"`
}

// MCP protocol policies: the two revisions and auto negotiation.
const (
	MCPProtocolLegacy = "2025-11-25"
	MCPProtocolModern = "2026-07-28"
	MCPProtocolAuto   = "auto"
)

func validMCPProtocolPolicy(v string) bool {
	return v == MCPProtocolLegacy || v == MCPProtocolModern || v == MCPProtocolAuto
}

// MCPUpstreamProtocol is the effective policy toward one server: 2025-11-25
// while the flag is off, else the server's override or the gateway value.
// flag is the live mcp_protocol_2026_07_28 state; x is boot trust.
func (x MCPExecutionConfig) UpstreamProtocol(flag bool, trust *MCPExecutionServer) string {
	if !flag {
		return MCPProtocolLegacy
	}
	if trust != nil && trust.ProtocolVersion != "" {
		return trust.ProtocolVersion
	}
	if validMCPProtocolPolicy(x.ProtocolVersion) {
		return x.ProtocolVersion
	}
	return MCPProtocolLegacy
}

type MCPToolGrant struct {
	Name           string   `yaml:"name"`
	AllowedTeamIDs []string `yaml:"allowed_team_ids"`
	AllowedKeyIDs  []string `yaml:"allowed_key_ids"`
	// Description is optional operator-reviewed text for tool search;
	// a boot grant never copies the upstream's own description.
	Description string `yaml:"description,omitempty"`
	// Arguments narrows the grant by the values of named arguments
	// (mcp_argument_conditions); every condition must hold.
	Arguments []MCPArgumentCondition `yaml:"arguments,omitempty"`
}

var mcpToolName = lazyregexp.New(`^[A-Za-z0-9_.-]{1,128}$`)
var mcpEnvName = lazyregexp.New(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

func ValidMCPToolName(name string) bool { return mcpToolName.MatchString(name) }

// ValidateMCPExecution validates latent trust too; flag off never permits malformed trust.
// MCPOAuthClient is a pre-registered client at the server's authorization
// server. Without it the gateway registers one dynamically (RFC 7591).
type MCPOAuthClient struct {
	ClientID        string   `yaml:"client_id,omitempty"`
	ClientSecretEnv string   `yaml:"client_secret_env,omitempty"`
	Scopes          []string `yaml:"scopes,omitempty"`
	// OmitResource drops the RFC 8707 resource parameter for authorization
	// servers that reject it; the MCP spec requires it, so it is opt-out.
	OmitResource bool `yaml:"omit_resource,omitempty"`
	// Audience replaces the server's own URL as the RFC 8707 resource of
	// its grants: servers that declare the same audience accept
	// the same tokens. Empty keeps the server URL.
	Audience string `yaml:"audience,omitempty"`
	// ReuseFrom names another per-user OAuth server whose consented grant
	// this server may use (mcp_credential_reuse). Both must
	// declare the same pre-registered client_id and audience, this server's
	// scopes must be a subset of the source's, and each user consents.
	ReuseFrom string `yaml:"reuse_from,omitempty"`
	// MetadataDocument overrides mcp_execution.client_identity.metadata_document
	// for this server's authorization server, either way; nil inherits it.
	// False registers dynamically even where the document is advertised.
	MetadataDocument *bool `yaml:"metadata_document,omitempty"`
}

const MCPAuthPerUserOAuth = "per_user_oauth"

// MCPAuthPerUserStatic makes every call use the calling user's own stored
// static credential; it never falls back to a team or boot one.
const MCPAuthPerUserStatic = "per_user_static"

var mcpOAuthScope = lazyregexp.New(`^[\x21\x23-\x5B\x5D-\x7E]{1,128}$`)

func (c *Config) validateMCPUserOAuth() error {
	x := c.MCPExecution
	if err := x.ClientIdentity.validate(); err != nil {
		return err
	}
	perUser := false
	for _, server := range x.Servers {
		if server.AllowUserCredential && server.Auth != "" {
			return fmt.Errorf("mcp_execution server %s: allow_user_credential applies only to the default auth", server.ID)
		}
		switch server.Auth {
		case "":
			if server.OAuth != nil {
				return fmt.Errorf("mcp_execution server %s: oauth requires auth: per_user_oauth", server.ID)
			}
		case MCPAuthPerUserStatic:
			if server.CredentialEnv != "" || server.OAuth != nil {
				return fmt.Errorf("mcp_execution server %s: per_user_static never falls back to credential_env and takes no oauth", server.ID)
			}
		case MCPAuthTokenExchange, MCPAuthClientCredentials, MCPAuthAWSSigV4:
			// Validated by validateMCPTokenExchange and validateMCPMachineAuth.
		case MCPAuthPerUserOAuth:
			perUser = true
			if server.CredentialEnv != "" {
				return fmt.Errorf("mcp_execution server %s: per_user_oauth never falls back to credential_env", server.ID)
			}
			if o := server.OAuth; o != nil {
				if len(o.ClientID) > 256 || strings.ContainsAny(o.ClientID, "\r\n ") || (o.ClientSecretEnv != "" && (o.ClientID == "" || !mcpEnvName.MatchString(o.ClientSecretEnv))) || len(o.Scopes) > 32 {
					return fmt.Errorf("mcp_execution server %s: invalid oauth client", server.ID)
				}
				for _, scope := range o.Scopes {
					if !mcpOAuthScope.MatchString(scope) {
						return fmt.Errorf("mcp_execution server %s: invalid oauth scope", server.ID)
					}
				}
			}
		default:
			return fmt.Errorf("mcp_execution server %s: auth must be empty, per_user_oauth, per_user_static, token_exchange, client_credentials or aws_sigv4", server.ID)
		}
	}
	if err := c.validateMCPCredentialReuse(); err != nil {
		return err
	}
	if err := c.validateMCPTokenExchange(); err != nil {
		return err
	}
	if err := c.validateMCPMachineAuth(); err != nil {
		return err
	}
	if c.Features["mcp_user_static_credentials"] && !c.Features["mcp_user_oauth"] {
		return fmt.Errorf("mcp_user_static_credentials requires mcp_user_oauth")
	}
	if c.Features["mcp_user_oauth"] && (!c.Features["mcp_execution"] || !c.Features["console_users"] || c.Storage.ProviderEncryptionKeyEnv == "") {
		return fmt.Errorf("mcp_user_oauth requires mcp_execution, console_users and the control-plane encryption key")
	}
	if !perUser && x.OAuthRedirectURL == "" {
		return nil
	}
	u, err := url.Parse(x.OAuthRedirectURL)
	if err != nil || u.Path != "/api/v1/admin/mcp/oauth/callback" || u.RawQuery != "" || u.Fragment != "" || u.User != nil || u.Host == "" {
		return fmt.Errorf("mcp_execution oauth_redirect_url must be <console origin>/api/v1/admin/mcp/oauth/callback")
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback())) {
		return fmt.Errorf("mcp_execution oauth_redirect_url must use https (http only on loopback)")
	}
	return nil
}

// ValidMCPEndpoint applies the boot endpoint rules to a console-managed
// server: absolute https (http only on loopback when allowed), no
// credentials, query or fragment.
func ValidMCPEndpoint(raw string, loopback bool) error {
	_, err := mcpEndpointURL(raw, loopback)
	return err
}

func (c *Config) ValidateMCPExecution() error {
	if err := c.validateMCPUserOAuth(); err != nil {
		return err
	}
	if c.Features["mcp_connect"] && (!c.Features["mcp_execution"] || !c.Features["mcp_registry"] || !c.Features["ui"]) {
		return fmt.Errorf("mcp_connect requires mcp_execution, mcp_registry and ui")
	}
	if c.Features["mcp_tool_search"] && (!c.Features["mcp_execution"] || !c.Features["mcp_registry"]) {
		return fmt.Errorf("mcp_tool_search requires mcp_execution and mcp_registry")
	}
	if err := c.MCPExecution.ToolSearch.validate(); err != nil {
		return err
	}
	if c.Features["mcp_openapi_tools"] && !c.Features["mcp_connect"] {
		return fmt.Errorf("mcp_openapi_tools requires mcp_connect")
	}
	if err := c.MCPExecution.OpenAPI.validate(); err != nil {
		return err
	}
	if c.Features["mcp_execution_chain"] && (!c.Features["mcp_execution_audit"] || !c.Features["audit_tamper_evidence"]) {
		return fmt.Errorf("mcp_execution_chain requires mcp_execution_audit and audit_tamper_evidence")
	}
	if c.Features["mcp_boot_discovery_history"] && !c.Features["mcp_health_checks"] {
		return fmt.Errorf("mcp_boot_discovery_history requires mcp_health_checks")
	}
	if c.Features["mcp_scheduled_health"] && !c.Features["mcp_health_checks"] {
		return fmt.Errorf("mcp_scheduled_health requires mcp_health_checks")
	}
	if err := c.MCPExecution.ScheduledHealthDefaults.validate(); err != nil {
		return err
	}
	if c.Features["mcp_protocol_2026_07_28"] && !c.Features["mcp_execution"] {
		return fmt.Errorf("mcp_protocol_2026_07_28 requires mcp_execution")
	}
	if c.Features["mcp_ingress"] && (!c.Features["mcp_execution"] || !c.Features["mcp_registry"]) {
		return fmt.Errorf("mcp_ingress requires mcp_execution and mcp_registry")
	}
	if err := c.MCPExecution.Ingress.validate(); err != nil {
		return err
	}
	if c.Features["mcp_submissions"] && !c.Features["mcp_connect"] {
		return fmt.Errorf("mcp_submissions requires mcp_connect")
	}
	if c.Features["mcp_session_management"] && !c.Features["mcp_ingress"] {
		return fmt.Errorf("mcp_session_management requires mcp_ingress")
	}
	if c.Features["mcp_progress_relay"] && !c.Features["mcp_ingress"] {
		return fmt.Errorf("mcp_progress_relay requires mcp_ingress")
	}
	if c.Features["mcp_composition"] && !c.Features["mcp_ingress"] {
		return fmt.Errorf("mcp_composition requires mcp_ingress")
	}
	if err := c.MCPExecution.Composition.validate(); err != nil {
		return err
	}
	if c.Features["mcp_apps"] && !c.Features["mcp_ingress"] {
		return fmt.Errorf("mcp_apps requires mcp_ingress")
	}
	if err := c.MCPExecution.Apps.validate(); err != nil {
		return err
	}
	if err := c.validateManagementMCP(); err != nil {
		return err
	}
	if err := c.validateArtifacts(); err != nil {
		return err
	}
	if err := c.validateGatewayServerID(); err != nil {
		return err
	}
	if c.Features["mcp_discovery_history"] && !c.Features["mcp_connect"] {
		return fmt.Errorf("mcp_discovery_history requires mcp_connect")
	}
	if c.Features["mcp_tool_scan"] && !c.Features["mcp_execution"] {
		return fmt.Errorf("mcp_tool_scan requires mcp_execution")
	}
	if c.Features["mcp_argument_conditions"] && !c.Features["mcp_execution"] {
		return fmt.Errorf("mcp_argument_conditions requires mcp_execution")
	}
	if c.Features["mcp_execution_audit"] && !c.Features["mcp_execution"] {
		return fmt.Errorf("mcp_execution_audit requires mcp_execution")
	}
	if err := c.MCPExecution.Audit.validate(); err != nil {
		return err
	}
	x := c.MCPExecution
	if x.ProtocolVersion == "" && len(x.Servers) == 0 && len(x.AllowedOrigins) == 0 && len(x.AllowedPrivateCIDRs) == 0 && !x.AllowLoopbackHTTP && !c.Features["mcp_execution"] {
		return nil
	}
	if x.ProtocolVersion != "" && !validMCPProtocolPolicy(x.ProtocolVersion) {
		return fmt.Errorf("mcp_execution protocol_version must be 2025-11-25, 2026-07-28 or auto")
	}
	if c.Features["mcp_execution"] && !c.Features["mcp_registry"] {
		return fmt.Errorf("mcp_execution requires mcp_registry")
	}
	if len(x.Servers) > 64 || len(x.AllowedOrigins) > 64 || len(x.AllowedPrivateCIDRs) > 32 {
		return fmt.Errorf("mcp_execution trust exceeds limits")
	}
	origins, err := validatePinnedNetwork(x.AllowedOrigins, x.AllowedPrivateCIDRs, x.AllowLoopbackHTTP)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, server := range x.Servers {
		if server.ID == "" || len(server.ID) > 128 || seen[server.ID] {
			return fmt.Errorf("mcp_execution server IDs must be unique")
		}
		seen[server.ID] = true
		u, e := mcpEndpointURL(server.EndpointURL, x.AllowLoopbackHTTP)
		if e != nil || !origins[u.Scheme+"://"+u.Host] {
			return fmt.Errorf("mcp_execution endpoint requires an allowed exact origin")
		}
		found := false
		for _, registry := range c.MCP {
			if registry.ID == server.ID && registry.URL == server.EndpointURL && registry.Transport == "streamable_http" {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("mcp_execution endpoint must match a boot registry entry")
		}
		if server.ProtocolVersion != "" && !validMCPProtocolPolicy(server.ProtocolVersion) {
			return fmt.Errorf("mcp_execution server %s: protocol_version must be 2025-11-25, 2026-07-28 or auto", server.ID)
		}
		if server.CredentialEnv != "" && !mcpEnvName.MatchString(server.CredentialEnv) {
			return fmt.Errorf("mcp_execution credential must be an environment reference")
		}
		if len(server.Tools) > 256 {
			return fmt.Errorf("mcp_execution tool grant limit exceeded")
		}
		names := map[string]bool{}
		for _, tool := range server.Tools {
			if !ValidMCPToolName(tool.Name) || names[tool.Name] {
				return fmt.Errorf("mcp_execution tool names must be unique ASCII identifiers")
			}
			names[tool.Name] = true
			if !ValidMCPToolDescription(tool.Description) {
				return fmt.Errorf("mcp_execution tool description must be at most 300 printable characters on one line")
			}
			if len(tool.AllowedTeamIDs)+len(tool.AllowedKeyIDs) == 0 || len(tool.AllowedTeamIDs) > 128 || len(tool.AllowedKeyIDs) > 128 {
				return fmt.Errorf("mcp_execution tool requires a bounded nonempty identity allowlist")
			}
			if len(tool.Arguments) > 0 && !c.Features["mcp_argument_conditions"] {
				// Refused, never ignored: a condition that silently did
				// nothing would leave the grant wider than it was written.
				return fmt.Errorf("mcp_execution server %s tool %s: arguments requires the mcp_argument_conditions feature", server.ID, tool.Name)
			}
			if err := ValidateMCPArgumentConditions(tool.Arguments); err != nil {
				return fmt.Errorf("mcp_execution server %s tool %s: %w", server.ID, tool.Name, err)
			}
			for _, list := range [][]string{tool.AllowedTeamIDs, tool.AllowedKeyIDs} {
				ids := map[string]bool{}
				for _, id := range list {
					if strings.TrimSpace(id) != id || id == "" || id == "*" || len(id) > 128 || strings.ContainsAny(id, "\r\n\x00") || ids[id] {
						return fmt.Errorf("mcp_execution identities must be explicit and unique")
					}
					ids[id] = true
				}
			}
		}
	}
	return nil
}
func mcpEndpointURL(raw string, loopback bool) (*url.URL, error) {
	u, e := url.Parse(raw)
	if e != nil || u == nil || u.Hostname() == "" || strings.Contains(u.Hostname(), "*") || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" || len(raw) > 2048 || strings.ContainsAny(raw, "\r\n\\") {
		return nil, fmt.Errorf("invalid MCP endpoint")
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if u.Scheme != "https" && !(loopback && u.Scheme == "http" && (host == "localhost" || ip != nil && ip.IsLoopback())) {
		return nil, fmt.Errorf("MCP endpoint requires HTTPS")
	}
	return u, nil
}
