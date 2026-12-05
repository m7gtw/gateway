package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"

	"github.com/coreos/go-oidc/v3/oidc"
)

// machineAuthFixture serves one MCP server whose every request must pass
// check, behind the execution fixture's grants.
func machineAuthFixture(t *testing.T, check func(*http.Request) bool) (*Server, *atomic.Int32) {
	t.Helper()
	var refused atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !check(r) {
			refused.Add(1)
			w.WriteHeader(401)
			return
		}
		if r.Method == http.MethodDelete {
			w.WriteHeader(204)
			return
		}
		var q struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		var result any
		switch q.Method {
		case "notifications/initialized":
			w.WriteHeader(202)
			return
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "machine-session")
			result = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "lookup", "inputSchema": map[string]any{"type": "object"}}}}
		case "tools/call":
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "machine-ok"}}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
	}))
	t.Cleanup(upstream.Close)
	s := fixture(t)
	c := s.config.Load()
	c.Features["mcp_execution"] = true
	c.Keys[0].Scopes = []string{"mcp:read", "mcp:execute"}
	c.Keys[0].Team = "platform"
	c.MCP = []config.MCPServer{{ID: "internal", Name: "Internal", URL: upstream.URL, Transport: "streamable_http", Scopes: []string{"team:platform"}}}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{upstream.URL}, AllowLoopbackHTTP: true, Servers: []config.MCPExecutionServer{{ID: "internal", EndpointURL: upstream.URL, Tools: []config.MCPToolGrant{{Name: "lookup", AllowedTeamIDs: []string{"platform"}}}}}}
	return s, &refused
}

func callLookup(s *Server) *httptest.ResponseRecorder {
	return mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, `{"name":"lookup","arguments":{}}`)
}

func TestMCPClientCredentialsMintCacheRenewAndBackOff(t *testing.T) {
	var minted, refuse atomic.Int32
	var form atomic.Value
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		form.Store(r.PostForm.Encode() + "|" + r.Header.Get("Authorization"))
		if refuse.Load() == 1 {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
			return
		}
		n := minted.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"minted-token-` + string(rune('0'+n)) + `","token_type":"Bearer","expires_in":600}`))
	}))
	defer tokens.Close()
	var lastBearer, revoked atomic.Value
	revoked.Store("")
	s, _ := machineAuthFixture(t, func(r *http.Request) bool {
		lastBearer.Store(r.Header.Get("Authorization"))
		return strings.HasPrefix(r.Header.Get("Authorization"), "Bearer minted-token-") && r.Header.Get("Authorization") != revoked.Load()
	})
	t.Setenv("TEST_MCP_CLIENT_SECRET", "synthetic-client-secret")
	c := s.config.Load()
	c.MCPExecution.AllowedOrigins = append(c.MCPExecution.AllowedOrigins, tokens.URL)
	c.MCPExecution.Servers[0].Auth = config.MCPAuthClientCredentials
	c.MCPExecution.Servers[0].ClientCredentials = &config.MCPClientCredentials{TokenEndpoint: tokens.URL + "/token", ClientID: "gateway", ClientSecretEnv: "TEST_MCP_CLIENT_SECRET", Scopes: []string{"tools.read", "tools.call"}, Resource: "https://mcp.example.com/mcp", Audience: "https://api.example.com/"}
	if err := c.ValidateMCPMachineAuth(); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	s.mcpClock = func() time.Time { return now }

	// Flag off: nothing is minted or sent.
	if w := callLookup(s); w.Code != 503 || !strings.Contains(w.Body.String(), "mcp_client_credentials_disabled") || minted.Load() != 0 {
		t.Fatal(w.Code, w.Body.String())
	}
	c.Features["mcp_client_credentials"] = true
	for i := 0; i < 2; i++ {
		if w := callLookup(s); w.Code != 200 || !strings.Contains(w.Body.String(), "machine-ok") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if minted.Load() != 1 || lastBearer.Load() != "Bearer minted-token-1" {
		t.Fatalf("minted %d, bearer %v", minted.Load(), lastBearer.Load())
	}
	got := form.Load().(string)
	// audience and resource are both sent when both are set.
	if !strings.Contains(got, "grant_type=client_credentials") || !strings.Contains(got, "scope=tools.read+tools.call") || !strings.Contains(got, "resource=https%3A%2F%2Fmcp.example.com%2Fmcp") || !strings.Contains(got, "audience=https%3A%2F%2Fapi.example.com%2F") || strings.Contains(got, "client_secret=") || !strings.HasPrefix(strings.SplitN(got, "|", 2)[1], "Basic ") {
		t.Fatal(got)
	}
	// Within a minute of expiry the token is renewed.
	now = now.Add(9*time.Minute + 30*time.Second)
	if w := callLookup(s); w.Code != 200 || minted.Load() != 2 || lastBearer.Load() != "Bearer minted-token-2" {
		t.Fatal(w.Code, minted.Load(), lastBearer.Load())
	}
	// A refusal backs off: the next call within the window does not ask again.
	now = now.Add(time.Hour)
	refuse.Store(1)
	form.Store("")
	if w := callLookup(s); w.Code != 503 || !strings.Contains(w.Body.String(), "mcp_client_credentials_refused") {
		t.Fatal(w.Code, w.Body.String())
	}
	form.Store("untouched")
	if w := callLookup(s); w.Code != 503 || form.Load() != "untouched" {
		t.Fatal("asked again inside the back-off", w.Code)
	}
	now = now.Add(31 * time.Second)
	refuse.Store(0)
	if w := callLookup(s); w.Code != 200 || minted.Load() != 3 {
		t.Fatal(w.Code, minted.Load())
	}
	// The server revoking a token before it expires: that call fails, the
	// next one mints a new token.
	revoked.Store("Bearer minted-token-3")
	if w := callLookup(s); w.Code == 200 {
		t.Fatal("a revoked token was accepted")
	}
	if w := callLookup(s); w.Code != 200 || minted.Load() != 4 {
		t.Fatal(w.Code, minted.Load())
	}
	// client_secret_post sends the client in the form instead.
	c.MCPExecution.Servers[0].ClientCredentials.ClientAuth = "client_secret_post"
	if w := callLookup(s); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if got := form.Load().(string); !strings.Contains(got, "client_id=gateway") || !strings.Contains(got, "client_secret=synthetic-client-secret") || !strings.HasSuffix(got, "|") {
		t.Fatal(got)
	}
	// Without an audience none is sent; the cached token of the other
	// audience is not reused.
	before := minted.Load()
	c.MCPExecution.Servers[0].ClientCredentials.Audience = ""
	if w := callLookup(s); w.Code != 200 || minted.Load() != before+1 {
		t.Fatal("token of another audience reused", w.Code, minted.Load())
	}
	if got := form.Load().(string); strings.Contains(got, "audience=") || !strings.Contains(got, "resource=") {
		t.Fatal(got)
	}
}

func TestMCPClientCredentialsUnavailableEndpointWaits(t *testing.T) {
	var asked atomic.Int32
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		w.WriteHeader(502)
	}))
	defer tokens.Close()
	s, _ := machineAuthFixture(t, func(*http.Request) bool { return true })
	t.Setenv("TEST_MCP_CLIENT_SECRET", "synthetic-client-secret")
	c := s.config.Load()
	c.Features["mcp_client_credentials"] = true
	c.MCPExecution.AllowedOrigins = append(c.MCPExecution.AllowedOrigins, tokens.URL)
	c.MCPExecution.Servers[0].Auth = config.MCPAuthClientCredentials
	c.MCPExecution.Servers[0].ClientCredentials = &config.MCPClientCredentials{TokenEndpoint: tokens.URL + "/token", ClientID: "gateway", ClientSecretEnv: "TEST_MCP_CLIENT_SECRET"}
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	s.mcpClock = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if w := callLookup(s); w.Code != 503 || !strings.Contains(w.Body.String(), "mcp_client_credentials_unavailable") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if asked.Load() != 1 {
		t.Fatalf("asked %d times inside the wait", asked.Load())
	}
	now = now.Add(6 * time.Second)
	callLookup(s)
	if asked.Load() != 2 {
		t.Fatalf("asked %d times after the wait", asked.Load())
	}
}

func TestMCPAWSSigV4SignsEveryRequest(t *testing.T) {
	var signed atomic.Int32
	s, refused := machineAuthFixture(t, func(r *http.Request) bool {
		auth := r.Header.Get("Authorization")
		ok := strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIDSYNTHETIC/20261129/us-east-1/bedrock-agentcore/aws4_request, SignedHeaders=host;x-amz-date;x-amz-security-token, Signature=") &&
			r.Header.Get("X-Amz-Date") == "20261129T120000Z" && r.Header.Get("X-Amz-Security-Token") == "synthetic-session"
		if ok {
			signed.Add(1)
		}
		return ok
	})
	env := map[string]string{"AWS_ACCESS_KEY_ID": "AKIDSYNTHETIC", "AWS_SECRET_ACCESS_KEY": "synthetic-secret", "AWS_SESSION_TOKEN": "synthetic-session"}
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	s.mcpClock = func() time.Time { return now }
	s.mcpAWSEnv = cloudauth.Env{Getenv: func(k string) string { return env[k] }, Now: s.mcpClock}
	c := s.config.Load()
	c.MCPExecution.Servers[0].Auth = config.MCPAuthAWSSigV4
	c.MCPExecution.Servers[0].AWSSigV4 = &config.MCPAWSSigV4{Region: "us-east-1"}
	if err := c.ValidateMCPMachineAuth(); err != nil {
		t.Fatal(err)
	}
	if w := callLookup(s); w.Code != 503 || !strings.Contains(w.Body.String(), "mcp_aws_sigv4_disabled") || signed.Load() != 0 {
		t.Fatal(w.Code, w.Body.String())
	}
	c.Features["mcp_aws_sigv4"] = true
	if w := callLookup(s); w.Code != 200 || !strings.Contains(w.Body.String(), "machine-ok") {
		t.Fatal(w.Code, w.Body.String())
	}
	// initialize, notifications/initialized, tools/list, tools/call, DELETE.
	if signed.Load() < 4 || refused.Load() != 0 {
		t.Fatalf("signed %d, refused %d", signed.Load(), refused.Load())
	}
}

func TestMCPMachineAuthValidation(t *testing.T) {
	base := func() *config.Config {
		c := &config.Config{Features: map[string]bool{}}
		c.MCPExecution = config.MCPExecutionConfig{AllowedOrigins: []string{"https://auth.example.com", "https://mcp.example.com"}, Servers: []config.MCPExecutionServer{{ID: "a", EndpointURL: "https://mcp.example.com/mcp"}}}
		return c
	}
	for name, mutate := range map[string]func(*config.MCPExecutionServer){
		"cc without block":   func(s *config.MCPExecutionServer) { s.Auth = config.MCPAuthClientCredentials },
		"block without auth": func(s *config.MCPExecutionServer) { s.ClientCredentials = &config.MCPClientCredentials{} },
		"endpoint off origins": func(s *config.MCPExecutionServer) {
			s.Auth = config.MCPAuthClientCredentials
			s.ClientCredentials = &config.MCPClientCredentials{TokenEndpoint: "https://other.example.com/t", ClientID: "g", ClientSecretEnv: "S"}
		},
		"bad client auth": func(s *config.MCPExecutionServer) {
			s.Auth = config.MCPAuthClientCredentials
			s.ClientCredentials = &config.MCPClientCredentials{TokenEndpoint: "https://auth.example.com/t", ClientID: "g", ClientSecretEnv: "S", ClientAuth: "private_key_jwt"}
		},
		"with credential_env": func(s *config.MCPExecutionServer) {
			s.Auth = config.MCPAuthClientCredentials
			s.CredentialEnv = "X"
			s.ClientCredentials = &config.MCPClientCredentials{TokenEndpoint: "https://auth.example.com/t", ClientID: "g", ClientSecretEnv: "S"}
		},
		"audience with a space": func(s *config.MCPExecutionServer) {
			s.Auth = config.MCPAuthClientCredentials
			s.ClientCredentials = &config.MCPClientCredentials{TokenEndpoint: "https://auth.example.com/t", ClientID: "g", ClientSecretEnv: "S", Audience: "my api"}
		},
		"audience too long": func(s *config.MCPExecutionServer) {
			s.Auth = config.MCPAuthClientCredentials
			s.ClientCredentials = &config.MCPClientCredentials{TokenEndpoint: "https://auth.example.com/t", ClientID: "g", ClientSecretEnv: "S", Audience: strings.Repeat("a", 513)}
		},
		"sigv4 without block": func(s *config.MCPExecutionServer) { s.Auth = config.MCPAuthAWSSigV4 },
		"sigv4 bad region": func(s *config.MCPExecutionServer) {
			s.Auth = config.MCPAuthAWSSigV4
			s.AWSSigV4 = &config.MCPAWSSigV4{Region: "mars"}
		},
		"sigv4 bad mode": func(s *config.MCPExecutionServer) {
			s.Auth = config.MCPAuthAWSSigV4
			s.AWSSigV4 = &config.MCPAWSSigV4{Region: "us-east-1", Credential: "static"}
		},
		"sigv4 profile on env": func(s *config.MCPExecutionServer) {
			s.Auth = config.MCPAuthAWSSigV4
			s.AWSSigV4 = &config.MCPAWSSigV4{Region: "us-east-1", Credential: "env", Profile: "dev"}
		},
	} {
		c := base()
		mutate(&c.MCPExecution.Servers[0])
		if err := c.ValidateMCPMachineAuth(); err == nil {
			t.Error(name, "accepted")
		}
	}
	c := base()
	c.MCPExecution.Servers[0].Auth = config.MCPAuthAWSSigV4
	c.MCPExecution.Servers[0].AWSSigV4 = &config.MCPAWSSigV4{Region: "eu-west-1", Credential: "cli", Profile: "dev"}
	if err := c.ValidateMCPMachineAuth(); err != nil {
		t.Fatal(err)
	}
}

// TestMCPClientCredentialsAudienceHydra mints client-credentials tokens at
// a real Ory Hydra, which issues a token for an API only when the
// audience parameter names one the client may request: the MCP server
// verifies the JWT's signature and aud. Skipped unless
// GATEWAY_MCP_CLIENT_CREDENTIALS_HYDRA names Hydra's public URL and
// GATEWAY_MCP_CLIENT_CREDENTIALS_HYDRA_ADMIN its admin URL (Hydra v2 with
// the jwt access token strategy, in memory).
func TestMCPClientCredentialsAudienceHydra(t *testing.T) {
	public, adminURL := os.Getenv("GATEWAY_MCP_CLIENT_CREDENTIALS_HYDRA"), os.Getenv("GATEWAY_MCP_CLIENT_CREDENTIALS_HYDRA_ADMIN")
	if public == "" || adminURL == "" {
		t.Skip("set GATEWAY_MCP_CLIENT_CREDENTIALS_HYDRA and GATEWAY_MCP_CLIENT_CREDENTIALS_HYDRA_ADMIN to an Ory Hydra with the jwt access token strategy")
	}
	const audience = "https://api.example.test/mcp"
	// A client that may request that audience, created for this run.
	body, _ := json.Marshal(map[string]any{"client_name": "gateway machine identity", "grant_types": []string{"client_credentials"}, "audience": []string{audience}, "scope": "tools", "token_endpoint_auth_method": "client_secret_basic"})
	resp, err := http.Post(adminURL+"/admin/clients", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	var client struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	json.NewDecoder(resp.Body).Decode(&client)
	resp.Body.Close()
	if resp.StatusCode != 201 || client.ClientID == "" {
		t.Fatal("client", resp.StatusCode)
	}
	t.Cleanup(func() {
		req, _ := http.NewRequest("DELETE", adminURL+"/admin/clients/"+client.ClientID, nil)
		if r, err := http.DefaultClient.Do(req); err == nil {
			r.Body.Close()
		}
	})
	t.Setenv("TEST_MCP_HYDRA_SECRET", client.ClientSecret)
	verifier := oidc.NewVerifier(public, oidc.NewRemoteKeySet(context.Background(), public+"/.well-known/jwks.json"), &oidc.Config{SkipClientIDCheck: true})
	var lastAudience atomic.Value
	lastAudience.Store([]string(nil))
	s, refused := machineAuthFixture(t, func(r *http.Request) bool {
		tok, err := verifier.Verify(r.Context(), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if err != nil {
			return false
		}
		lastAudience.Store(tok.Audience)
		return slices.Contains(tok.Audience, audience)
	})
	c := s.config.Load()
	c.Features["mcp_client_credentials"] = true
	c.MCPExecution.AllowedOrigins = append(c.MCPExecution.AllowedOrigins, public)
	c.MCPExecution.Servers[0].Auth = config.MCPAuthClientCredentials
	cc := &config.MCPClientCredentials{TokenEndpoint: public + "/oauth2/token", ClientID: client.ClientID, ClientSecretEnv: "TEST_MCP_HYDRA_SECRET", Scopes: []string{"tools"}, Audience: audience, Resource: "https://mcp.example.test/mcp"}
	c.MCPExecution.Servers[0].ClientCredentials = cc
	if err := c.ValidateMCPMachineAuth(); err != nil {
		t.Fatal(err)
	}
	// audience and resource together: Hydra issues a token for the API.
	if w := callLookup(s); w.Code != 200 || !strings.Contains(w.Body.String(), "machine-ok") {
		t.Fatal("with audience", w.Code, w.Body.String(), lastAudience.Load())
	}
	if aud := lastAudience.Load().([]string); !slices.Contains(aud, audience) {
		t.Fatal("aud", aud)
	}
	// Without the audience Hydra's token names none, and the MCP server
	// refuses it: the parameter is what makes the token usable.
	cc.Audience = ""
	before := refused.Load()
	if w := callLookup(s); w.Code == 200 || refused.Load() != before+1 {
		t.Fatal("token without the audience accepted", w.Code, w.Body.String())
	}
	// An audience the client may not request is refused by Hydra, and
	// nothing is sent to the MCP server.
	cc.Audience = "https://other.example.test/api"
	before = refused.Load()
	if w := callLookup(s); w.Code != 503 || !strings.Contains(w.Body.String(), "mcp_client_credentials_refused") || refused.Load() != before {
		t.Fatal("foreign audience", w.Code, w.Body.String())
	}
}
