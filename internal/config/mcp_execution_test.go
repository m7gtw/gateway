package config

import "testing"

func validMCPConfig() *Config {
	return &Config{Features: map[string]bool{"mcp_registry": true, "mcp_execution": true}, MCP: []MCPServer{{ID: "internal", URL: "https://mcp.example/tools", Transport: "streamable_http"}}, MCPExecution: MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{"https://mcp.example"}, Servers: []MCPExecutionServer{{ID: "internal", EndpointURL: "https://mcp.example/tools", CredentialEnv: "MCP_API_TOKEN", Tools: []MCPToolGrant{{Name: "lookup", AllowedTeamIDs: []string{"team_one"}}}}}}}
}
func TestMCPExecutionBootTrustValidation(t *testing.T) {
	if e := validMCPConfig().ValidateMCPExecution(); e != nil {
		t.Fatal(e)
	}
	for _, test := range []struct {
		name   string
		mutate func(*Config)
	}{
		{"unknown-version", func(c *Config) { c.MCPExecution.ProtocolVersion = "2099-01-01" }},
		{"unknown-server-version", func(c *Config) { c.MCPExecution.Servers[0].ProtocolVersion = "2024-11-05" }},
		{"scheduled-interval", func(c *Config) { c.MCPExecution.ScheduledHealthDefaults.IntervalSeconds = 30 }},
		{"scheduled-jitter", func(c *Config) {
			c.MCPExecution.ScheduledHealthDefaults.IntervalSeconds = 60
			c.MCPExecution.ScheduledHealthDefaults.JitterSeconds = 60
		}},
		{"scheduled-flag", func(c *Config) { c.Features["mcp_scheduled_health"] = true; c.Features["mcp_health_checks"] = false }},
		{"static-with-env", func(c *Config) { c.MCPExecution.Servers[0].Auth = MCPAuthPerUserStatic }},
		{"allow-user-on-oauth", func(c *Config) {
			c.MCPExecution.Servers[0].AllowUserCredential = true
			c.MCPExecution.Servers[0].Auth = MCPAuthPerUserOAuth
		}},
		{"static-flag", func(c *Config) { c.Features["mcp_user_static_credentials"] = true }},
		{"requires-registry", func(c *Config) { c.Features["mcp_registry"] = false }},
		{"endpoint-origin", func(c *Config) { c.MCPExecution.Servers[0].EndpointURL = "https://other.example/tools" }},
		{"endpoint-path", func(c *Config) { c.MCPExecution.Servers[0].EndpointURL = "https://mcp.example/other" }},
		{"no-wildcard-origin", func(c *Config) { c.MCPExecution.AllowedOrigins = []string{"https://*.example"} }},
		{"no-secret-in-url", func(c *Config) { c.MCPExecution.Servers[0].EndpointURL = "https://mcp.example/tools?token=private" }},
		{"no-metadata-cidr", func(c *Config) { c.MCPExecution.AllowedPrivateCIDRs = []string{"169.254.0.0/16"} }},
		{"no-public-cidr", func(c *Config) { c.MCPExecution.AllowedPrivateCIDRs = []string{"10.0.0.0/7"} }},
		{"explicit-identities", func(c *Config) { c.MCPExecution.Servers[0].Tools[0].AllowedTeamIDs = nil }},
		{"no-wildcard-key", func(c *Config) { c.MCPExecution.Servers[0].Tools[0].AllowedKeyIDs = []string{"*"} }},
		{"no-script-name", func(c *Config) { c.MCPExecution.Servers[0].Tools[0].Name = "<script>" }},
		{"env-reference", func(c *Config) { c.MCPExecution.Servers[0].CredentialEnv = "a real secret" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := validMCPConfig()
			test.mutate(c)
			if e := c.ValidateMCPExecution(); e == nil {
				t.Fatal("unsafe trust accepted")
			}
		})
	}
}
