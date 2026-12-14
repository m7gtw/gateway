package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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

// guardedMCP is an MCP server, registered twice (internal and other), whose
// lookup tool keeps the arguments it got and answers reply as text, as an
// embedded text resource and in structuredContent, beside an image.
type guardedMCP struct {
	mu    sync.Mutex
	args  []string
	reply string
}

func (g *guardedMCP) calls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.args)
}

func (g *guardedMCP) last() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.args[len(g.args)-1]
}

func guardedMCPFixture(t *testing.T) (*Server, *config.Config, *guardedMCP) {
	t.Helper()
	g := &guardedMCP{reply: "fine"}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		var q struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Arguments json.RawMessage `json:"arguments"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		var result any
		switch q.Method {
		case "notifications/initialized":
			w.WriteHeader(202)
			return
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "lookup", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}, "note": map[string]any{"type": []string{"string", "null"}}}, "required": []string{"city"}, "additionalProperties": false}}}}
		case "tools/call":
			g.mu.Lock()
			g.args = append(g.args, string(q.Params.Arguments))
			reply := g.reply
			g.mu.Unlock()
			result = map[string]any{"content": []any{
				map[string]any{"type": "text", "text": reply},
				map[string]any{"type": "image", "mimeType": "image/png", "data": "AAAA"},
				map[string]any{"type": "resource", "resource": map[string]any{"uri": "file:///r.txt", "mimeType": "text/plain", "text": reply}},
			}, "structuredContent": map[string]any{"summary": reply, "n": 1}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
	}))
	t.Cleanup(upstream.Close)
	s := fixture(t, "http://localhost:1/v1")
	c := s.config.Load()
	c.Features["mcp_execution"], c.Features["guardrails"] = true, true
	c.Keys[0].Scopes = []string{"mcp:read", "mcp:execute"}
	c.Keys[0].Team = "platform"
	grant := []config.MCPToolGrant{{Name: "lookup", AllowedTeamIDs: []string{"platform"}}}
	c.MCP = []config.MCPServer{{ID: "internal", Name: "Internal", URL: upstream.URL, Transport: "streamable_http"}, {ID: "other", Name: "Other", URL: upstream.URL, Transport: "streamable_http"}}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{upstream.URL}, AllowLoopbackHTTP: true, Servers: []config.MCPExecutionServer{
		{ID: "internal", EndpointURL: upstream.URL, CredentialEnv: "TEST_MCP_SECRET", Tools: grant},
		{ID: "other", EndpointURL: upstream.URL, CredentialEnv: "TEST_MCP_SECRET", Tools: grant},
	}}
	t.Setenv("TEST_MCP_SECRET", "synthetic-mcp-upstream-credential")
	return s, c, g
}

// An MCP server's input guardrails read every string of a call's arguments:
// a mask rewrites exactly what the server gets (a null stays null), a block
// refuses before the call, and a guardrail scoped to mcp:internal leaves
// another server alone.
func TestMCPExecutionInputGuardrails(t *testing.T) {
	s, c, upstream := guardedMCPFixture(t)
	c.Guardrails = []config.Guardrail{
		{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Models: []string{"mcp:internal"}},
		{ID: "blk", Name: "Codeword", Mode: "block", Patterns: []config.GuardrailPattern{{Name: "codeword", Regex: "forbidden-codeword"}}},
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	args := `{"name":"lookup","arguments":{"city":"near ana@example.com","note":null}}`
	masked := mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, args)
	if masked.Code != 200 || masked.Header().Get("X-Gateway-Guardrails") != "pii=1" || upstream.last() != `{"city":"near [REDACTED:email]","note":null}` {
		t.Fatal(masked.Code, masked.Header(), masked.Body.String(), upstream.last())
	}
	if got := mcpExecutionCall(s, "POST", "/v1/mcp/servers/other/tools/call", testToken, args); got.Code != 200 || upstream.last() != `{"city":"near ana@example.com","note":null}` {
		t.Fatal("uncovered server", got.Code, upstream.last())
	}
	before := upstream.calls()
	blocked := mcpExecutionCall(s, "POST", "/v1/mcp/servers/other/tools/call", testToken, `{"name":"lookup","arguments":{"city":"forbidden-codeword"}}`)
	if blocked.Code != 400 || !strings.Contains(blocked.Body.String(), `"guardrail_blocked"`) || !strings.Contains(blocked.Body.String(), "blk") || upstream.calls() != before {
		t.Fatal(blocked.Code, blocked.Body.String())
	}
}

// An MCP server's output guardrails read the tool's text, a text resource
// and every string of structuredContent; an image is not text. A block
// withholds the answer (502, or the refusal as an isError result), and the
// call keeps its request row of zero model tokens.
func TestMCPExecutionOutputGuardrails(t *testing.T) {
	s, c, upstream := guardedMCPFixture(t)
	upstream.reply = "found ana@example.com"
	c.Guardrails = []config.Guardrail{{ID: "out-pii", Name: "PII out", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}, Models: []string{"mcp:internal"}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	finished := make(chan *usageState, 1)
	s.finishedUsageHook = func(u *usageState) {
		select {
		case finished <- u:
		default:
		}
	}
	got := mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, `{"name":"lookup","arguments":{"city":"x"}}`)
	s.finishedUsageHook = nil
	var answer struct {
		Result struct {
			Content           []map[string]any `json:"content"`
			StructuredContent map[string]any   `json:"structuredContent"`
		} `json:"result"`
	}
	const want = "found [REDACTED:email]"
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &answer) != nil || got.Header().Get("X-Gateway-Guardrails-Output") != "out-pii=3" || strings.Contains(got.Body.String(), "ana@") {
		t.Fatal(got.Code, got.Header(), got.Body.String())
	}
	content := answer.Result.Content
	if content[0]["text"] != want || content[1]["data"] != "AAAA" || content[2]["resource"].(map[string]any)["text"] != want || answer.Result.StructuredContent["summary"] != want || answer.Result.StructuredContent["n"] != 1.0 {
		t.Fatal(got.Body.String())
	}
	if u := <-finished; u.operation != "mcp_tools_call" || u.inputTokens == nil || *u.inputTokens != 0 || u.outputTokens == nil || *u.outputTokens != 0 {
		t.Fatalf("request row %q %v %v", u.operation, u.inputTokens, u.outputTokens)
	}
	if plain := mcpExecutionCall(s, "POST", "/v1/mcp/servers/other/tools/call", testToken, `{"name":"lookup","arguments":{"city":"x"}}`); !strings.Contains(plain.Body.String(), "ana@example.com") {
		t.Fatal("uncovered server's answer rewritten", plain.Body.String())
	}

	upstream.reply = "the forbidden-codeword"
	block := config.Guardrail{ID: "out-block", Name: "Block out", Mode: "block", Patterns: []config.GuardrailPattern{{Name: "codeword", Regex: "forbidden-codeword"}}, Stages: []string{"output"}}
	c.Guardrails = []config.Guardrail{block}
	blocked := mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, `{"name":"lookup","arguments":{"city":"x"}}`)
	if blocked.Code != 502 || !strings.Contains(blocked.Body.String(), `"guardrail_blocked_output"`) || strings.Contains(blocked.Body.String(), "forbidden") {
		t.Fatal(blocked.Code, blocked.Body.String())
	}
	block.Refusal = "Withheld by policy."
	c.Guardrails = []config.Guardrail{block}
	refused := mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, `{"name":"lookup","arguments":{"city":"x"}}`)
	if refused.Code != 200 || refused.Body.String() != `{"protocol_version":"2025-11-25","result":{"content":[{"text":"Withheld by policy.","type":"text"}],"isError":true},"upstream_protocol_version":"2025-11-25"}` {
		t.Fatal(refused.Code, refused.Body.String())
	}
}

// BenchmarkMCPToolCallBody serves one REST facade tools/call of a tool the
// key is not granted: the call is admitted, its body read and decoded, then
// refused before anything is sent. It measures what reading a call costs
// on the path every upstream server's calls take, where only the
// gateway's own artifact_publish may be read into memory whole.
func BenchmarkMCPToolCallBody(b *testing.B) {
	hash := sha256.Sum256([]byte(testToken))
	upstream := "http://127.0.0.1:9"
	c := &config.Config{Version: 1, Features: map[string]bool{"mcp_registry": true, "mcp_execution": true},
		Keys: []config.Key{{ID: "test", Principal: "app", Kind: "service_account", SHA256: hex.EncodeToString(hash[:]), Team: "platform", Scopes: []string{"mcp:read", "mcp:execute"}}},
		MCP:  []config.MCPServer{{ID: "internal", Name: "Internal", URL: upstream, Transport: "streamable_http", Scopes: []string{"team:platform"}}},
		MCPExecution: config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{upstream}, AllowLoopbackHTTP: true,
			Servers: []config.MCPExecutionServer{{ID: "internal", EndpointURL: upstream, CredentialEnv: "TEST_MCP_SECRET", Tools: []config.MCPToolGrant{{Name: "lookup", AllowedKeyIDs: []string{"test"}}}}}}}
	b.Setenv("TEST_MCP_SECRET", "synthetic-mcp-upstream-credential")
	s := New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h := s.Handler()
	body := `{"name":"forbidden","arguments":{"city":"` + strings.Repeat("a", 1024) + `"}}`
	b.ReportAllocs()
	for b.Loop() {
		r := httptest.NewRequest("POST", "/v1/mcp/servers/internal/tools/call", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(mcpExecutionRecorder{w}, r)
		if w.Code != 404 {
			b.Fatalf("status %d %s", w.Code, w.Body.String())
		}
	}
}
