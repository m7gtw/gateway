package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// GET /config serves the mcp_execution block under its YAML names, effective,
// and never the trust half: endpoint, OAuth, token exchange, grants, credential
// names.
func TestMCPExecutionViewServesSettingsWithoutTrust(t *testing.T) {
	off := false
	s := &Server{base: &config.Config{MCPExecution: config.MCPExecutionConfig{
		ProtocolVersion:  "auto",
		OAuthRedirectURL: "https://console.example.com/callback",
		Servers: []config.MCPExecutionServer{{
			ID: "crm", EndpointURL: "https://crm.internal/mcp", CredentialEnv: "CRM_SECRET_ENV", Auth: config.MCPAuthPerUserOAuth,
			OAuth:           &config.MCPOAuthClient{ClientID: "client-123", ClientSecretEnv: "CRM_OAUTH_SECRET"},
			Tools:           []config.MCPToolGrant{{Name: "lookup", AllowedKeyIDs: []string{"key-secret-id"}}},
			ProtocolVersion: "2026-07-28", ScheduledHealth: &off, AllowUserCredential: true,
		}},
	}}}
	raw, err := json.Marshal(s.mcpExecutionView(&config.Config{Features: map[string]bool{}}))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		ProtocolVersion string `json:"protocol_version"`
		ToolSearch      struct {
			MaxResults   int  `json:"max_results"`
			CacheEntries *int `json:"cache_entries"`
		} `json:"tool_search"`
		Audit struct {
			RequireRecord bool `json:"require_record"`
		} `json:"audit"`
		Ingress struct {
			ProtocolVersions []string `json:"protocol_versions"`
		} `json:"ingress"`
		Servers []struct {
			ID                  string `json:"id"`
			Auth                string `json:"auth"`
			ProtocolVersion     string `json:"protocol_version"`
			AllowUserCredential bool   `json:"allow_user_credential"`
			ScheduledHealth     *bool  `json:"scheduled_health"`
		} `json:"servers"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.ProtocolVersion != "auto" || got.ToolSearch.MaxResults != 10 || got.ToolSearch.CacheEntries == nil || *got.ToolSearch.CacheEntries != 4096 || !got.Audit.RequireRecord || len(got.Ingress.ProtocolVersions) != 2 {
		t.Fatalf("effective values: %s", raw)
	}
	if len(got.Servers) != 1 || got.Servers[0].ID != "crm" || got.Servers[0].Auth != "per_user_oauth" || got.Servers[0].ProtocolVersion != "2026-07-28" || !got.Servers[0].AllowUserCredential || got.Servers[0].ScheduledHealth == nil || *got.Servers[0].ScheduledHealth {
		t.Fatalf("servers: %s", raw)
	}
	// The client identity is served with its public metadata document URL
	// (the client_id every authorization server sees); the callback itself
	// stays unserved.
	if !strings.Contains(string(raw), `"client_identity":{"name":"m7gtw","name_source":"default"`) || !strings.Contains(string(raw), `"metadata_document_url":"https://console.example.com/mcp/oauth/client-metadata.json"`) {
		t.Fatalf("client identity: %s", raw)
	}
	for _, secret := range []string{"crm.internal", "CRM_SECRET_ENV", "client-123", "CRM_OAUTH_SECRET", "key-secret-id", "lookup", "/callback", "oauth_redirect_url", "endpoint_url", `"oauth"`, "token_exchange"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("trust leaked %q: %s", secret, raw)
		}
	}
}

// The extensions echo carries the ceilings under their YAML names and none of
// the egress trust.
func TestExtensionsViewOmitsEgressTrust(t *testing.T) {
	raw, err := json.Marshal(extensionsView(config.ExtensionsConfig{HTTP: config.ExtensionHTTPConfig{AllowLoopback: true, AllowedPrivate: []string{"10.0.0.0/8"}}}))
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{"allow_loopback_http", "allowed_private_cidrs", "10.0.0.0", "trusted_keys"} {
		if strings.Contains(string(raw), leaked) {
			t.Fatalf("trust leaked %q: %s", leaked, raw)
		}
	}
	for _, want := range []string{`"max_module_bytes":16777216`, `"audit_retention_days":30`, `"http":{"max_calls":4`, `"code_mode":{"max_program_bytes":16384`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("missing %s in %s", want, raw)
		}
	}
}
