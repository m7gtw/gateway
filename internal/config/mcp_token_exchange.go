package config

import (
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
)

// MCPAuthTokenExchange makes every call exchange the end user's token for a
// downscoped token of the server's audience (RFC 8693).
const MCPAuthTokenExchange = "token_exchange"

// MCPTokenExchange is the boot profile of one server's delegated workload
// identity: which workloads (keys) may act for a user, which subject tokens
// are accepted, and exactly what the exchange may request.
type MCPTokenExchange struct {
	// TokenEndpoint of the authorization server performing RFC 8693.
	TokenEndpoint string `yaml:"token_endpoint"`
	// Issuer and JWKSURL verify both the subject token and the issued token.
	Issuer  string `yaml:"issuer"`
	JWKSURL string `yaml:"jwks_url"`
	// SubjectAudience must be in the subject token's aud: the token was
	// issued for the gateway, not for another party.
	SubjectAudience string `yaml:"subject_audience"`
	// ClientID and ClientSecretEnv authenticate the gateway at the token
	// endpoint; the issued token's azp must be this client.
	ClientID        string `yaml:"client_id"`
	ClientSecretEnv string `yaml:"client_secret_env"`
	// Audience and Scopes are requested in the exchange; the issued token
	// must carry the audience and no scope outside Scopes plus the
	// subject's own.
	Audience string   `yaml:"audience"`
	Scopes   []string `yaml:"scopes"`
	// AllowedKeyIDs are the workload keys that may act for a user.
	AllowedKeyIDs []string `yaml:"allowed_key_ids"`
}

func validExchangeURL(raw string, loopback bool) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || len(raw) > 2048 {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Scheme == "https" || loopback && u.Scheme == "http" && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback())
}

func exchangeOrigin(raw string) string {
	u, _ := url.Parse(raw)
	return u.Scheme + "://" + u.Host
}

func (c *Config) validateMCPTokenExchange() error {
	x := c.MCPExecution
	for _, s := range x.Servers {
		te := s.TokenExchange
		if s.Auth != MCPAuthTokenExchange {
			if te != nil {
				return fmt.Errorf("mcp_execution server %s: token_exchange requires auth: token_exchange", s.ID)
			}
			continue
		}
		if te == nil || s.CredentialEnv != "" || s.OAuth != nil {
			return fmt.Errorf("mcp_execution server %s: auth token_exchange needs a token_exchange block and no credential_env or oauth", s.ID)
		}
		for _, u := range []string{te.TokenEndpoint, te.Issuer, te.JWKSURL} {
			if !validExchangeURL(u, x.AllowLoopbackHTTP) {
				return fmt.Errorf("mcp_execution server %s: token_exchange URLs must be absolute https URLs", s.ID)
			}
		}
		for _, u := range []string{te.TokenEndpoint, te.JWKSURL} {
			if !slices.Contains(x.AllowedOrigins, exchangeOrigin(u)) {
				return fmt.Errorf("mcp_execution server %s: token_exchange endpoints must be in mcp_execution.allowed_origins", s.ID)
			}
		}
		if te.SubjectAudience == "" || te.Audience == "" || te.ClientID == "" || len(te.SubjectAudience) > 256 || len(te.Audience) > 256 || len(te.ClientID) > 256 || strings.ContainsAny(te.ClientID+te.Audience+te.SubjectAudience, " \r\n") {
			return fmt.Errorf("mcp_execution server %s: token_exchange needs client_id, subject_audience and audience", s.ID)
		}
		if te.Audience == te.SubjectAudience {
			// The issued token must not be usable as a subject token again.
			return fmt.Errorf("mcp_execution server %s: token_exchange audience must differ from subject_audience", s.ID)
		}
		if te.ClientSecretEnv == "" || !mcpEnvName.MatchString(te.ClientSecretEnv) {
			return fmt.Errorf("mcp_execution server %s: token_exchange client_secret_env must be an environment reference", s.ID)
		}
		if len(te.Scopes) == 0 || len(te.Scopes) > 32 {
			return fmt.Errorf("mcp_execution server %s: token_exchange needs 1-32 explicit scopes", s.ID)
		}
		for _, scope := range te.Scopes {
			if !mcpOAuthScope.MatchString(scope) {
				return fmt.Errorf("mcp_execution server %s: invalid token_exchange scope", s.ID)
			}
		}
		if len(te.AllowedKeyIDs) == 0 || len(te.AllowedKeyIDs) > 128 {
			return fmt.Errorf("mcp_execution server %s: token_exchange needs 1-128 allowed_key_ids", s.ID)
		}
		for _, id := range te.AllowedKeyIDs {
			if id == "" || id == "*" || strings.TrimSpace(id) != id || len(id) > 128 {
				return fmt.Errorf("mcp_execution server %s: token_exchange allowed_key_ids must be explicit", s.ID)
			}
		}
	}
	// No server's issued audience may be another server's subject audience:
	// an issued token must never be exchangeable again.
	subjectAudiences := map[string]bool{}
	for _, s := range x.Servers {
		if s.Auth == MCPAuthTokenExchange && s.TokenExchange != nil {
			subjectAudiences[s.TokenExchange.SubjectAudience] = true
		}
	}
	for _, s := range x.Servers {
		if s.Auth == MCPAuthTokenExchange && s.TokenExchange != nil && subjectAudiences[s.TokenExchange.Audience] {
			return fmt.Errorf("mcp_execution server %s: token_exchange audience is another server's subject_audience", s.ID)
		}
	}
	if c.Features["mcp_token_exchange"] && !c.Features["mcp_execution"] {
		return fmt.Errorf("mcp_token_exchange requires mcp_execution")
	}
	return nil
}
