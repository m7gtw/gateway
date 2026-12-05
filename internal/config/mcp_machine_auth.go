package config

import (
	"fmt"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Machine identities toward upstream MCP servers: the gateway itself
// authenticates, with one identity shared by every caller the tool grants
// admit. Neither falls back to credential_env or a user credential.
const (
	// MCPAuthClientCredentials mints a bearer with the OAuth 2.0 client
	// credentials grant (RFC 6749 section 4.4); mcp_client_credentials.
	MCPAuthClientCredentials = "client_credentials"
	// MCPAuthAWSSigV4 signs every request with the gateway's AWS identity;
	// mcp_aws_sigv4.
	MCPAuthAWSSigV4 = "aws_sigv4"
)

// MCPClientCredentials is the token request of auth client_credentials.
type MCPClientCredentials struct {
	// TokenEndpoint of the authorization server; its origin must be in
	// mcp_execution.allowed_origins.
	TokenEndpoint string `yaml:"token_endpoint"`
	// ClientID and ClientSecretEnv authenticate the gateway.
	ClientID        string `yaml:"client_id"`
	ClientSecretEnv string `yaml:"client_secret_env"`
	// ClientAuth is client_secret_basic (the default) or client_secret_post.
	ClientAuth string `yaml:"client_auth,omitempty"`
	// Scopes requested, space-joined; empty sends no scope.
	Scopes []string `yaml:"scopes,omitempty"`
	// Resource is the RFC 8707 resource indicator; empty sends none.
	Resource string `yaml:"resource,omitempty"`
	// Audience is sent as the audience parameter, which some identity
	// providers require to issue a token for an API; with Resource both are
	// sent. Empty sends none.
	Audience string `yaml:"audience,omitempty"`
}

// MCPAWSSigV4 is the signing identity of auth aws_sigv4.
type MCPAWSSigV4 struct {
	// Region of the signed service, such as us-east-1.
	Region string `yaml:"region"`
	// Service is the SigV4 signing name; empty means bedrock-agentcore.
	Service string `yaml:"service,omitempty"`
	// Credential picks the AWS credential source as for aws_sigv4
	// providers: empty or auto, env, web_identity, container, instance,
	// process or cli.
	Credential string `yaml:"credential,omitempty"`
	// Profile is the AWS CLI profile for credential process or cli.
	Profile string `yaml:"profile,omitempty"`
}

// DefaultMCPSigV4Service is the signing name of Amazon Bedrock AgentCore
// Gateway, the common IAM-protected MCP server.
const DefaultMCPSigV4Service = "bedrock-agentcore"

// EffectiveService is the signing name sent.
func (a MCPAWSSigV4) EffectiveService() string {
	if a.Service == "" {
		return DefaultMCPSigV4Service
	}
	return a.Service
}

var (
	awsRegionName   = lazyregexp.New(`^[a-z]{2}(-[a-z]+)+-[0-9]$`)
	awsSigningName  = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,62}$`)
	mcpAWSCredModes = []string{"", "auto", "env", "web_identity", "container", "instance", "process", "cli"}
)

func (c *Config) validateMCPMachineAuth() error {
	x := c.MCPExecution
	for _, s := range x.Servers {
		cc, sig := s.ClientCredentials, s.AWSSigV4
		if s.Auth != MCPAuthClientCredentials && cc != nil {
			return fmt.Errorf("mcp_execution server %s: client_credentials requires auth: client_credentials", s.ID)
		}
		if s.Auth != MCPAuthAWSSigV4 && sig != nil {
			return fmt.Errorf("mcp_execution server %s: aws_sigv4 requires auth: aws_sigv4", s.ID)
		}
		if s.Auth != MCPAuthClientCredentials && s.Auth != MCPAuthAWSSigV4 {
			continue
		}
		if s.CredentialEnv != "" || s.OAuth != nil || s.TokenExchange != nil {
			return fmt.Errorf("mcp_execution server %s: auth %s takes no credential_env, oauth or token_exchange", s.ID, s.Auth)
		}
		switch s.Auth {
		case MCPAuthClientCredentials:
			if cc == nil {
				return fmt.Errorf("mcp_execution server %s: auth client_credentials needs a client_credentials block", s.ID)
			}
			if !validExchangeURL(cc.TokenEndpoint, x.AllowLoopbackHTTP) || !slices.Contains(x.AllowedOrigins, exchangeOrigin(cc.TokenEndpoint)) {
				return fmt.Errorf("mcp_execution server %s: client_credentials.token_endpoint must be an absolute https URL whose origin is in mcp_execution.allowed_origins", s.ID)
			}
			if cc.ClientID == "" || len(cc.ClientID) > 256 || strings.ContainsAny(cc.ClientID, " \r\n") {
				return fmt.Errorf("mcp_execution server %s: client_credentials needs a client_id", s.ID)
			}
			if !mcpEnvName.MatchString(cc.ClientSecretEnv) {
				return fmt.Errorf("mcp_execution server %s: client_credentials.client_secret_env must be an environment reference", s.ID)
			}
			if cc.ClientAuth != "" && cc.ClientAuth != "client_secret_basic" && cc.ClientAuth != "client_secret_post" {
				return fmt.Errorf("mcp_execution server %s: client_credentials.client_auth must be client_secret_basic or client_secret_post", s.ID)
			}
			if len(cc.Scopes) > 32 {
				return fmt.Errorf("mcp_execution server %s: client_credentials takes at most 32 scopes", s.ID)
			}
			for _, scope := range cc.Scopes {
				if !mcpOAuthScope.MatchString(scope) {
					return fmt.Errorf("mcp_execution server %s: invalid client_credentials scope", s.ID)
				}
			}
			if cc.Resource != "" && !validExchangeURL(cc.Resource, x.AllowLoopbackHTTP) {
				return fmt.Errorf("mcp_execution server %s: client_credentials.resource must be an absolute https URL", s.ID)
			}
			if cc.Audience != "" && !mcpAudience.MatchString(cc.Audience) {
				return fmt.Errorf("mcp_execution server %s: client_credentials.audience must be 1-512 visible ASCII characters without spaces", s.ID)
			}
		case MCPAuthAWSSigV4:
			if sig == nil {
				return fmt.Errorf("mcp_execution server %s: auth aws_sigv4 needs an aws_sigv4 block", s.ID)
			}
			if !awsRegionName.MatchString(sig.Region) {
				return fmt.Errorf("mcp_execution server %s: aws_sigv4.region must be an AWS region such as us-east-1", s.ID)
			}
			if sig.Service != "" && !awsSigningName.MatchString(sig.Service) {
				return fmt.Errorf("mcp_execution server %s: aws_sigv4.service must be a SigV4 signing name", s.ID)
			}
			if !slices.Contains(mcpAWSCredModes, sig.Credential) {
				return fmt.Errorf("mcp_execution server %s: aws_sigv4.credential must be auto, env, web_identity, container, instance, process or cli", s.ID)
			}
			if sig.Profile != "" && (sig.Credential != "process" && sig.Credential != "cli" || !awsProfileName.MatchString(sig.Profile)) {
				return fmt.Errorf("mcp_execution server %s: aws_sigv4.profile applies only to credential process or cli", s.ID)
			}
		}
	}
	if c.Features["mcp_client_credentials"] && !c.Features["mcp_execution"] {
		return fmt.Errorf("mcp_client_credentials requires mcp_execution")
	}
	if c.Features["mcp_aws_sigv4"] && !c.Features["mcp_execution"] {
		return fmt.Errorf("mcp_aws_sigv4 requires mcp_execution")
	}
	return nil
}

// mcpAudience is one audience value: a URI or a logical name, as identity
// providers use either.
var mcpAudience = lazyregexp.New(`^[\x21-\x7E]{1,512}$`)

var awsProfileName = lazyregexp.New(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)

// ValidateMCPMachineAuth checks only the machine-identity blocks; full
// configuration validation runs it too.
func (c *Config) ValidateMCPMachineAuth() error { return c.validateMCPMachineAuth() }
