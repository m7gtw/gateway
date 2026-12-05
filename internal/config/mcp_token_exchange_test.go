package config

import "testing"

func TestMCPTokenExchangeDeclarationValidation(t *testing.T) {
	base := func() *Config {
		return &Config{Features: map[string]bool{}, MCPExecution: MCPExecutionConfig{AllowedOrigins: []string{"https://idp.example.com"}, Servers: []MCPExecutionServer{{ID: "a", Auth: MCPAuthTokenExchange, TokenExchange: &MCPTokenExchange{
			TokenEndpoint: "https://idp.example.com/token", Issuer: "https://idp.example.com", JWKSURL: "https://idp.example.com/certs", SubjectAudience: "gw", ClientID: "gw", ClientSecretEnv: "GW_SECRET", Audience: "res", Scopes: []string{"x"}, AllowedKeyIDs: []string{"k"}}}}}}
	}
	for name, mutate := range map[string]func(*MCPTokenExchange){
		"http endpoint":      func(te *MCPTokenExchange) { te.TokenEndpoint = "http://idp.example.com/token" },
		"origin not allowed": func(te *MCPTokenExchange) { te.JWKSURL = "https://keys.example.com/certs" },
		"same audiences":     func(te *MCPTokenExchange) { te.Audience = "gw" },
		"no scopes":          func(te *MCPTokenExchange) { te.Scopes = nil },
		"wildcard key":       func(te *MCPTokenExchange) { te.AllowedKeyIDs = []string{"*"} },
		"no keys":            func(te *MCPTokenExchange) { te.AllowedKeyIDs = nil },
		"inline secret":      func(te *MCPTokenExchange) { te.ClientSecretEnv = "not an env name" },
	} {
		c := base()
		mutate(c.MCPExecution.Servers[0].TokenExchange)
		if err := c.validateMCPTokenExchange(); err == nil {
			t.Fatal(name, "accepted")
		}
	}
	// An issued audience that is another server's subject audience would
	// make an issued token exchangeable again.
	chained := base()
	second := chained.MCPExecution.Servers[0]
	te := *second.TokenExchange
	te.SubjectAudience, te.Audience = "res", "other"
	second.ID, second.TokenExchange = "b", &te
	chained.MCPExecution.Servers = append(chained.MCPExecution.Servers, second)
	if err := chained.validateMCPTokenExchange(); err == nil {
		t.Fatal("chained audiences accepted")
	}
	if err := base().validateMCPTokenExchange(); err != nil {
		t.Fatal(err)
	}
}
