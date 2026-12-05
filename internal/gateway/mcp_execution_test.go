package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type mcpExecutionRecorder struct{ *httptest.ResponseRecorder }

func (mcpExecutionRecorder) SetReadDeadline(time.Time) error { return nil }
func mcpExecutionCall(s *Server, method, path, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(mcpExecutionRecorder{w}, r)
	return w
}

func mcpExecutionFixture(t *testing.T) (*Server, *atomic.Int32, *bytes.Buffer) {
	t.Helper()
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic-mcp-upstream-credential" || r.Header.Get("X-Request-Id") == "" || r.Header.Get("traceparent") == "" {
			t.Error("upstream auth/correlation missing")
		}
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		calls.Add(1)
		var q struct {
			ID     int             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.NewDecoder(r.Body).Decode(&q) != nil {
			t.Error("request JSON")
		}
		if q.Method == "notifications/initialized" {
			w.WriteHeader(202)
			return
		}
		var result any
		switch q.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "private-mcp-session")
			result = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "lookup", "description": "Untrusted tool description", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}, "required": []string{"city"}, "additionalProperties": false}}, map[string]any{"name": "forbidden", "inputSchema": map[string]any{"type": "object"}}}}
		case "tools/call":
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "synthetic-private-tool-result"}}}
		default:
			t.Error(q.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
	}))
	t.Cleanup(upstream.Close)
	s := fixture(t)
	c := s.config.Load()
	c.Features["mcp_execution"] = true
	c.Keys[0].Scopes = []string{"mcp:read", "mcp:execute"}
	c.Keys[0].Team = "platform"
	c.MCP = []config.MCPServer{{ID: "internal", Name: "Internal", URL: upstream.URL, Transport: "streamable_http", Scopes: []string{"team:platform"}}}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{upstream.URL}, AllowLoopbackHTTP: true, Servers: []config.MCPExecutionServer{{ID: "internal", EndpointURL: upstream.URL, CredentialEnv: "TEST_MCP_SECRET", Tools: []config.MCPToolGrant{{Name: "lookup", AllowedTeamIDs: []string{"platform"}, AllowedKeyIDs: []string{"test"}}}}}}
	t.Setenv("TEST_MCP_SECRET", "synthetic-mcp-upstream-credential")
	var logs bytes.Buffer
	s.log = slog.New(slog.NewJSONHandler(&logs, nil))
	return s, &calls, &logs
}
func TestMCPExecutionActualRoutesAndPayloadFreeMetadata(t *testing.T) {
	s, calls, logs := mcpExecutionFixture(t)
	list := mcpExecutionCall(s, "GET", "/v1/mcp/servers/internal/tools", testToken, "")
	if list.Code != 200 || !strings.Contains(list.Body.String(), `"name":"lookup"`) || strings.Contains(list.Body.String(), "forbidden") {
		t.Fatal(list.Code, list.Body.String())
	}
	// An authorized MCP execution is a request log row: an
	// operation of its own, no provider, zero model tokens.
	finished := make(chan *usageState, 1)
	s.finishedUsageHook = func(u *usageState) {
		select {
		case finished <- u:
		default:
		}
	}
	got := mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, `{"name":"lookup","arguments":{"city":"private-argument-city"}}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), "synthetic-private-tool-result") {
		t.Fatal(got.Code, got.Body.String())
	}
	s.finishedUsageHook = nil
	u := <-finished
	if u.operation != "mcp_tools_call" || u.provider != "" || u.inputTokens == nil || *u.inputTokens != 0 || u.outputTokens == nil || *u.outputTokens != 0 || u.keyID != "test" {
		t.Fatalf("MCP request log row %q %q %v %v", u.operation, u.provider, u.inputTokens, u.outputTokens)
	}
	if !strings.Contains(got.Header().Get("Cache-Control"), "no-store") || got.Header().Get("X-Request-Id") == "" || !strings.Contains(logs.String(), "mcp_operation") {
		t.Fatal("missing metadata/cache contract")
	}
	for _, secret := range []string{testToken, "synthetic-mcp-upstream-credential", "private-mcp-session", "private-argument-city", "synthetic-private-tool-result"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("payload or secret logged: %s", secret)
		}
		if secret != "synthetic-private-tool-result" && strings.Contains(got.Body.String(), secret) {
			t.Fatalf("credential/session leaked: %s", secret)
		}
	}
	if calls.Load() != 7 {
		t.Fatal("unexpected requests/retries", calls.Load())
	}
	before := calls.Load()
	bad := mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, `{"name":"forbidden","arguments":{}}`)
	if bad.Code != 404 || calls.Load() != before {
		t.Fatal("unauthorized tool reached network")
	}
	invalid := mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, `{"name":"lookup","arguments":{"city":"a","city":null}}`)
	if invalid.Code != 400 {
		t.Fatal("ambiguous arguments accepted", invalid.Code)
	}
}
func TestMCPExecutionDeniesBeforeNetwork(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*Server, *http.Request)
		want   int
	}{
		{"flag-off", func(s *Server, r *http.Request) { s.config.Load().Features["mcp_execution"] = false }, 404},
		{"registry-off", func(s *Server, r *http.Request) { s.config.Load().Features["mcp_registry"] = false }, 404},
		{"no-execute", func(s *Server, r *http.Request) { s.config.Load().Keys[0].Scopes = []string{"mcp:read", "route:*"} }, 403},
		{"no-read", func(s *Server, r *http.Request) { s.config.Load().Keys[0].Scopes = []string{"mcp:execute"} }, 403},
		{"wrong-team", func(s *Server, r *http.Request) { s.config.Load().Keys[0].Team = "other" }, 404},
		{"wrong-key-grant", func(s *Server, r *http.Request) {
			s.base.MCPExecution.Servers[0].Tools[0].AllowedKeyIDs = []string{"other"}
		}, 404},
		{"empty-grant", func(s *Server, r *http.Request) {
			s.base.MCPExecution.Servers[0].Tools[0].AllowedKeyIDs = nil
			s.base.MCPExecution.Servers[0].Tools[0].AllowedTeamIDs = nil
		}, 404},
		{"registry-disabled", func(s *Server, r *http.Request) { s.config.Load().MCP[0].Disabled = true }, 404},
		{"registry-drift", func(s *Server, r *http.Request) { s.config.Load().MCP[0].URL += "/untrusted" }, 404},
		{"cross-origin", func(s *Server, r *http.Request) { r.Header.Set("Origin", "https://attacker.invalid") }, 403},
		{"cross-site", func(s *Server, r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, 403},
		{"no-credential", func(s *Server, r *http.Request) { t.Setenv("TEST_MCP_SECRET", "") }, 503},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, calls, _ := mcpExecutionFixture(t)
			r := httptest.NewRequest("GET", "/v1/mcp/servers/internal/tools", nil)
			r.Header.Set("Authorization", "Bearer "+testToken)
			test.mutate(s, r)
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, r)
			if w.Code != test.want || calls.Load() != 0 {
				t.Fatal(w.Code, w.Body.String(), calls.Load())
			}
		})
	}
}
func TestMCPExecutionTeamPolicyWithPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, calls, _ := mcpExecutionFixture(t)
	s.SetStore(db, 0)
	c := s.config.Load()
	c.Features["team_policy_enforcement"] = true
	if e := db.EnsureDeclaredTeams(context.Background(), c.Keys); e != nil {
		t.Fatal(e)
	}
	for _, scopes := range [][]string{nil, {"mcp:read"}, {"mcp:execute"}, {"mcp:read", "mcp:execute"}} {
		c.TeamPolicies = []config.TeamPolicy{{Team: "platform", AllowedModels: []string{"public"}, Scopes: scopes}}
		before := calls.Load()
		got := mcpExecutionCall(s, "GET", "/v1/mcp/servers/internal/tools", testToken, "")
		want := 403
		if len(scopes) == 2 {
			want = 200
		}
		if got.Code != want || want != 200 && calls.Load() != before {
			t.Fatal(fmt.Sprint(scopes), got.Code, got.Body.String())
		}
	}
}

// A burst queues briefly for a slot; only a full wait answers 503.
func TestMCPExecutionWaitsForAdmissionSlot(t *testing.T) {
	s, _, _ := mcpExecutionFixture(t)
	old := mcpAdmissionWait
	t.Cleanup(func() { mcpAdmissionWait = old })
	for range cap(s.heavyLimit) {
		s.heavyLimit <- struct{}{}
	}
	mcpAdmissionWait = 2 * time.Second
	go func() { time.Sleep(100 * time.Millisecond); <-s.heavyLimit }()
	if got := mcpExecutionCall(s, "GET", "/v1/mcp/servers/internal/tools", testToken, ""); got.Code != 200 {
		t.Fatal("queued call did not get the freed slot", got.Code, got.Body.String())
	}
	s.heavyLimit <- struct{}{}
	mcpAdmissionWait = 50 * time.Millisecond
	if got := mcpExecutionCall(s, "GET", "/v1/mcp/servers/internal/tools", testToken, ""); got.Code != 503 || !strings.Contains(got.Body.String(), "mcp_busy") {
		t.Fatal(got.Code, got.Body.String())
	}
}
