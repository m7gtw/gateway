package gateway

import (
	"context"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"reflect"
	"strings"
	"testing"
)

func TestControlClonePreservesPrivateBootTrustWithoutAliasing(t *testing.T) {
	s, _, _ := mcpExecutionFixture(t)
	c := s.config.Load()
	c.PriceBookSource = "console"
	c.ResiliencySource = "console"
	c.Admin.OIDC = &config.OIDC{SessionEpoch: "epoch-one", Label: "Corporate", IssuerURL: "https://oidc.example", ClientID: "client-one", ClientSecretEnv: "PRIVATE_OIDC_SECRET", RedirectURL: "https://console.example/callback", AllowedEndpointOrigins: []string{"https://oidc.example"}, SubjectUsers: map[string]string{"person-one": gatewaytest.OIDCTestUser}}
	c.JWTAuth = &config.JWTAuthConfig{IssuerURL: "https://issuer.example", Audience: "gateway", JWKSURL: "https://issuer.example/keys", Algorithms: []string{"RS256"}, AllowedOrigins: []string{"https://issuer.example"}, AllowedPrivateCIDRs: []string{"10.0.0.0/8"}, Bindings: []config.JWTSubjectBinding{{Subject: "workload", KeyID: "key_one"}}}
	clone, err := cloneConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	if clone.JWTAuth == nil || clone.JWTAuth.BaseKey("workload") != "key_one" || clone.MCPExecution.ProtocolVersion != "2025-11-25" || clone.PriceBookSource != "console" || clone.ResiliencySource != "console" {
		t.Fatal("internal trust/source lost")
	}
	if err := clone.ValidateMCPExecution(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(clone.Admin.OIDC, c.Admin.OIDC) {
		t.Fatal("OIDC trust lost during clone")
	}
	clone.Admin.OIDC.AllowedEndpointOrigins[0] = "https://changed.example"
	clone.Admin.OIDC.SubjectUsers["person-one"] = "changed"
	clone.Admin.OIDC.SessionEpoch = "changed"
	if c.Admin.OIDC.AllowedEndpointOrigins[0] != "https://oidc.example" || c.Admin.OIDC.SubjectUsers["person-one"] != gatewaytest.OIDCTestUser || c.Admin.OIDC.SessionEpoch != "epoch-one" {
		t.Fatal("OIDC clone mutates source")
	}
	clone.MCPExecution.AllowedOrigins[0] = "https://changed.example"
	clone.MCPExecution.Servers[0].Tools[0].AllowedTeamIDs[0] = "changed"
	clone.MCPExecution.Servers[0].Tools[0].AllowedKeyIDs[0] = "changed"
	clone.JWTAuth.AllowedOrigins[0] = "https://changed.example"
	clone.JWTAuth.AllowedPrivateCIDRs[0] = "192.168.0.0/16"
	clone.JWTAuth.Algorithms[0] = "ES256"
	clone.JWTAuth.Bindings[0].Subject = "changed"
	if c.MCPExecution.Servers[0].Tools[0].AllowedTeamIDs[0] != "platform" || c.MCPExecution.Servers[0].Tools[0].AllowedKeyIDs[0] != "test" || c.JWTAuth.Algorithms[0] != "RS256" || c.JWTAuth.BaseKey("workload") != "key_one" || c.JWTAuth.AllowedOrigins[0] != "https://issuer.example" || c.JWTAuth.AllowedPrivateCIDRs[0] != "10.0.0.0/8" {
		t.Fatal("clone mutates source")
	}
	raw, _ := json.Marshal(c)
	if strings.Contains(string(raw), "issuer.example") || strings.Contains(string(raw), "TEST_MCP_SECRET") || strings.Contains(string(raw), "oidc.example") || strings.Contains(string(raw), "PRIVATE_OIDC_SECRET") || strings.Contains(string(raw), "person-one") {
		t.Fatal("boot trust escaped serialization")
	}
}

func TestMCPBootTrustSurvivesPersistedSnapshotRefresh(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, _, _ := mcpExecutionFixture(t)
	c := s.config.Load()
	c.Providers = []config.Provider{{ID: "provider", Protocol: "openai", BaseURL: "https://example.org/v1", APIKeyEnv: "TEST_PROVIDER_KEY"}}
	c.Models[0].Targets = []config.Target{{Provider: "provider", Model: "model"}}
	s.SetStore(db, 0)
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := call(s, "GET", "/v1/mcp/servers/internal/tools", testToken, ""); got.Code != 200 {
		t.Fatalf("refreshed MCP request %d", got.Code)
	}
}

func TestCloneKeepsYAMLOnlyVectorStoreAndAgentSettings(t *testing.T) {
	c := fixture(t, "http://localhost:1/v1").config.Load()
	c.VectorStores = config.VectorStoresConfig{MaxDocuments: 7, OCRModel: "reader", Stores: []config.DeclaredVectorStore{{ID: "vs-x", SharedWith: []string{"a"}}}}
	c.Agents = []config.Agent{{ID: "echo", Name: "Echo", URL: "https://a.example/rpc", AuthHeader: "Authorization", SecretEnv: "ECHO_TOKEN", Teams: []string{"platform"}}}
	out, err := cloneConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	if out.VectorStores.OCRModel != "reader" || out.VectorStores.MaxDocuments != 7 || len(out.VectorStores.Stores) != 1 || out.Agents[0].SecretEnv != "ECHO_TOKEN" {
		t.Fatalf("clone dropped YAML-only settings: %+v %+v", out.VectorStores, out.Agents)
	}
	out.Agents[0].Teams[0] = "changed"
	out.VectorStores.Stores[0].SharedWith[0] = "changed"
	if c.Agents[0].Teams[0] != "platform" || c.VectorStores.Stores[0].SharedWith[0] != "a" {
		t.Fatal("clone shares slices with the source")
	}
}

// Found on the local gateway, where the first console override
// after enabling secret_manager made the whole snapshot invalid.
func TestCloneKeepsSecretManagerBlock(t *testing.T) {
	c := fixture(t, "http://localhost:1/v1").config.Load()
	c.SecretManager = config.SecretManagerConfig{Kind: "cyberark_conjur", Address: "https://conjur.example", Account: "org", Login: "host/m7gtw", APIKeyEnv: "CONJUR_KEY", Names: []string{"A"}}
	out, err := cloneConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	if out.SecretManager.Kind != "cyberark_conjur" || out.SecretManager.APIKeyEnv != "CONJUR_KEY" || len(out.SecretManager.Names) != 1 {
		t.Fatalf("clone dropped the secret manager: %+v", out.SecretManager)
	}
	out.SecretManager.Names[0] = "changed"
	if c.SecretManager.Names[0] != "A" {
		t.Fatal("clone shares the allowlist")
	}
}
