package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testwait"
)

const otherIngressToken = "gw_other_ingress_token_with_enough_entropy"

func ingressFixture(t *testing.T) *Server {
	t.Helper()
	db, _ := isolatedPostgresStore(t)
	s, _, _ := mcpExecutionFixture(t)
	s.SetStore(db, 0)
	c := s.config.Load()
	c.Features["mcp_ingress"], c.Features["mcp_execution_audit"] = true, true
	hash := sha256.Sum256([]byte(otherIngressToken))
	c.Keys = append(c.Keys, config.Key{ID: "other", Principal: "other", Kind: "service_account", SHA256: hex.EncodeToString(hash[:]), Team: "platform", AllowedModels: []string{"public"}, Scopes: []string{"mcp:read", "mcp:execute"}})
	return s
}

func rpcCall(s *Server, ctx context.Context, method, path, token, session, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	if session != "" {
		r.Header.Set("Mcp-Session-Id", session)
		r.Header.Set("MCP-Protocol-Version", "2025-11-25")
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

type rpcReply struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

func decodeRPC(t *testing.T, w *httptest.ResponseRecorder) rpcReply {
	t.Helper()
	var out rpcReply
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	return out
}

const ingressPath = "/v1/mcp/servers/internal/mcp"
const initializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test-client","version":"0.1"}}}`

func initSession(t *testing.T, s *Server, token string) string {
	t.Helper()
	w := rpcCall(s, context.Background(), "POST", ingressPath, token, "", initializeBody)
	reply := decodeRPC(t, w)
	if w.Code != 200 || reply.Error != nil || w.Header().Get("Mcp-Session-Id") == "" {
		t.Fatal(w.Code, w.Body.String())
	}
	return w.Header().Get("Mcp-Session-Id")
}

func TestMCPIngressProtocolSessionsAndGrantsPostgres(t *testing.T) {
	s := ingressFixture(t)
	ctx := context.Background()
	init := rpcCall(s, ctx, "POST", ingressPath, testToken, "", initializeBody)
	reply := decodeRPC(t, init)
	var result struct {
		ProtocolVersion string                     `json:"protocolVersion"`
		Capabilities    map[string]json.RawMessage `json:"capabilities"`
	}
	json.Unmarshal(reply.Result, &result)
	if result.ProtocolVersion != "2025-11-25" || len(result.Capabilities) != 1 || result.Capabilities["tools"] == nil {
		t.Fatalf("capabilities: %s", reply.Result)
	}
	session := init.Header().Get("Mcp-Session-Id")
	if len(session) != 64 || !strings.Contains(init.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("session token", session)
	}
	if got := rpcCall(s, ctx, "POST", ingressPath, testToken, session, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); got.Code != 202 || got.Body.Len() != 0 {
		t.Fatal(got.Code, got.Body.String())
	}
	list := decodeRPC(t, rpcCall(s, ctx, "POST", ingressPath, testToken, session, `{"jsonrpc":"2.0","id":"l1","method":"tools/list"}`))
	if list.Error != nil || !strings.Contains(string(list.Result), `"lookup"`) || strings.Contains(string(list.Result), "forbidden") || string(list.ID) != `"l1"` {
		t.Fatal(string(list.Result), list.Error)
	}
	called := decodeRPC(t, rpcCall(s, ctx, "POST", ingressPath, testToken, session, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"lookup","arguments":{"city":"Lisbon"}}}`))
	if called.Error != nil || !strings.Contains(string(called.Result), "synthetic-private-tool-result") {
		t.Fatal(string(called.Result), called.Error)
	}
	// The trail records the ingress surface and the owned session.
	rows, _, _ := s.store.ListMCPExecutions(ctx, store.MCPExecutionFilter{Surface: "mcp", Operation: "tools/call"}, mcpAuditOpenAfter)
	if len(rows) != 1 || !strings.HasPrefix(rows[0].SessionID, "mcs_") || rows[0].State != "succeeded" {
		t.Fatal(rows)
	}
	// A tool outside the grants is unknown; unsupported methods are refused.
	for body, code := range map[string]int{
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"forbidden","arguments":{}}}`:      rpcInvalidParams,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"lookup","arguments":{"city":7}}}`: rpcInvalidParams,
		`{"jsonrpc":"2.0","id":5,"method":"resources/list"}`:                                               rpcMethodNotFound,
		`{"jsonrpc":"2.0","id":6,"method":"prompts/list"}`:                                                 rpcMethodNotFound,
		`{"jsonrpc":"2.0","id":7,"method":"sampling/createMessage"}`:                                       rpcMethodNotFound,
		`{"jsonrpc":"2.0","id":8,"method":"tools/list","params":{"cursor":"x"}}`:                           rpcInvalidParams,
	} {
		if got := decodeRPC(t, rpcCall(s, ctx, "POST", ingressPath, testToken, session, body)); got.Error == nil || got.Error.Code != code {
			t.Fatal(body, got.Error)
		}
	}
	if got := decodeRPC(t, rpcCall(s, ctx, "POST", ingressPath, testToken, session, `{"jsonrpc":"2.0","id":9,"method":"ping"}`)); got.Error != nil || string(got.Result) != "{}" {
		t.Fatal("ping", got.Error)
	}
	// Transport refusals.
	for _, tc := range []struct {
		body, session string
		want          int
	}{
		{`[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, session, 400},
		{`{"jsonrpc":"1.0","id":1,"method":"ping"}`, session, 400},
		{`{"jsonrpc":"2.0","id":{"x":1},"method":"ping"}`, session, 400},
		{`not json`, session, 400},
		{`{"jsonrpc":"2.0","id":1,"method":"ping"}`, "", 400},
		{`{"jsonrpc":"2.0","id":1,"method":"ping"}`, strings.Repeat("0", 64), 404},
		{initializeBody, session, 400},
		{`{"jsonrpc":"2.0","id":1,"method":"ping"}]]`, session, 400},
	} {
		if got := rpcCall(s, ctx, "POST", ingressPath, testToken, tc.session, tc.body); got.Code != tc.want {
			t.Fatal(tc.body, got.Code, got.Body.String())
		}
	}
	noVersion := httptest.NewRequest("POST", ingressPath, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	noVersion.Header.Set("Authorization", "Bearer "+testToken)
	noVersion.Header.Set("Mcp-Session-Id", session)
	nv := httptest.NewRecorder()
	s.Handler().ServeHTTP(nv, noVersion)
	if nv.Code != 400 {
		t.Fatal("missing protocol header", nv.Code)
	}
	// Session ownership: another key cannot drive or end this session.
	if got := rpcCall(s, ctx, "POST", ingressPath, otherIngressToken, session, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); got.Code != 404 {
		t.Fatal("foreign key drove the session", got.Code)
	}
	if got := rpcCall(s, ctx, "DELETE", ingressPath, otherIngressToken, session, ""); got.Code != 404 {
		t.Fatal("foreign key ended the session", got.Code)
	}
	// A key without a grant on the server cannot even open a session.
	if got := rpcCall(s, ctx, "POST", ingressPath, otherIngressToken, "", initializeBody); got.Code != 404 {
		t.Fatal("ungranted key initialized", got.Code)
	}
	// No server-initiated stream.
	if got := rpcCall(s, ctx, "GET", ingressPath, testToken, session, ""); got.Code != 405 || got.Header().Get("Allow") != "POST, DELETE" {
		t.Fatal(got.Code)
	}
	// Termination ends the session for good.
	if got := rpcCall(s, ctx, "DELETE", ingressPath, testToken, session, ""); got.Code != 204 {
		t.Fatal(got.Code)
	}
	if got := rpcCall(s, ctx, "POST", ingressPath, testToken, session, `{"jsonrpc":"2.0","id":1,"method":"ping"}`); got.Code != 404 {
		t.Fatal("terminated session used", got.Code)
	}
	// Revocation: a revoked key is refused with the bearer challenge.
	second := initSession(t, s, testToken)
	c := s.config.Load()
	c.Keys = c.Keys[1:]
	if got := rpcCall(s, ctx, "POST", ingressPath, testToken, second, `{"jsonrpc":"2.0","id":1,"method":"ping"}`); got.Code != 401 || !strings.HasPrefix(got.Header().Get("WWW-Authenticate"), "Bearer ") {
		t.Fatal("revoked key", got.Code, got.Header())
	}
}

func TestMCPIngressLimitsFlagAndMetadataPostgres(t *testing.T) {
	s := ingressFixture(t)
	ctx := context.Background()
	c := s.config.Load()
	c.MCPExecution.Ingress.MaxSessionsPerKey = 1
	s.base.MCPExecution.Ingress.MaxSessionsPerKey = 1
	initSession(t, s, testToken)
	if got := rpcCall(s, ctx, "POST", ingressPath, testToken, "", initializeBody); got.Code != 429 {
		t.Fatal("session bound", got.Code)
	}
	if got := rpcCall(s, ctx, "GET", "/.well-known/oauth-protected-resource"+ingressPath, "", "", ""); got.Code != 404 {
		t.Fatal("metadata without public_url", got.Code)
	}
	s.base.MCPExecution.Ingress.PublicURL = "https://gateway.example.com"
	meta := rpcCall(s, ctx, "GET", "/.well-known/oauth-protected-resource"+ingressPath, "", "", "")
	if meta.Code != 200 || !strings.Contains(meta.Body.String(), `"resource":"https://gateway.example.com/v1/mcp/servers/internal/mcp"`) {
		t.Fatal(meta.Code, meta.Body.String())
	}
	anon := rpcCall(s, ctx, "POST", ingressPath, "", "", initializeBody)
	if anon.Code != 401 || anon.Header().Get("WWW-Authenticate") != `Bearer resource_metadata="https://gateway.example.com/.well-known/oauth-protected-resource/v1/mcp/servers/internal/mcp"` {
		t.Fatal(anon.Code, anon.Header())
	}
	// An ID that could escape the challenge or metadata never reaches them.
	injected := rpcCall(s, ctx, "POST", "/v1/mcp/servers/x%22,%20resource_metadata=%22https:%2F%2Fevil.example%2Fm/mcp", "", "", initializeBody)
	if injected.Code != 404 || strings.Contains(injected.Header().Get("WWW-Authenticate"), "evil") {
		t.Fatal("challenge injection", injected.Code, injected.Header())
	}
	if got := rpcCall(s, ctx, "GET", "/.well-known/oauth-protected-resource/v1/mcp/servers/a%22b/mcp", "", "", ""); got.Code != 404 {
		t.Fatal("metadata for an invalid id", got.Code)
	}
	cross := httptest.NewRequest("POST", ingressPath, strings.NewReader(initializeBody))
	cross.Header.Set("Authorization", "Bearer "+testToken)
	cross.Header.Set("Origin", "https://attacker.invalid")
	cw := httptest.NewRecorder()
	s.Handler().ServeHTTP(cw, cross)
	if cw.Code != 403 {
		t.Fatal("cross origin", cw.Code)
	}
	c.Features["mcp_ingress"] = false
	if got := rpcCall(s, ctx, "POST", ingressPath, testToken, "", initializeBody); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
}

func TestMCPIngressCancellationPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	release := make(chan struct{})
	defer close(release)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		var q struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		json.NewDecoder(r.Body).Decode(&q)
		var result any
		switch q.Method {
		case "notifications/initialized", "notifications/cancelled":
			w.WriteHeader(202)
			return
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "up")
			result = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "slow", "inputSchema": map[string]any{"type": "object"}}}}
		case "tools/call":
			holdLimit := testwait.NewDeadline(t, r, "release")
			defer holdLimit.Stop()
			select {
			case <-release:
			case <-r.Context().Done():
			case <-holdLimit.C:
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
	}))
	defer upstream.Close()
	s := fixture(t)
	c := s.config.Load()
	for _, f := range []string{"mcp_execution", "mcp_ingress", "mcp_execution_audit"} {
		c.Features[f] = true
	}
	c.Keys[0].Scopes = []string{"mcp:read", "mcp:execute"}
	c.Keys[0].Team = "platform"
	c.MCP = []config.MCPServer{{ID: "internal", Name: "Internal", URL: upstream.URL, Transport: "streamable_http"}}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{upstream.URL}, AllowLoopbackHTTP: true, Servers: []config.MCPExecutionServer{{ID: "internal", EndpointURL: upstream.URL, Tools: []config.MCPToolGrant{{Name: "slow", AllowedTeamIDs: []string{"platform"}}}}}}
	s.SetStore(db, 0)
	session := initSession(t, s, testToken)
	done := make(chan rpcReply, 1)
	go func() {
		w := rpcCall(s, context.Background(), "POST", ingressPath, testToken, session, `{"jsonrpc":"2.0","id":"slow-1","method":"tools/call","params":{"name":"slow","arguments":{}}}`)
		var out rpcReply
		json.Unmarshal(w.Body.Bytes(), &out)
		done <- out
	}()
	// Wait until the call is in flight, then cancel it from the same session.
	deadline := time.Now().Add(5 * time.Second)
	for {
		rows, _, _ := s.store.ListMCPExecutions(context.Background(), store.MCPExecutionFilter{State: "dispatched"}, mcpAuditOpenAfter)
		if len(rows) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("call never dispatched")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Another session cannot cancel it.
	other := initSession(t, s, testToken)
	rpcCall(s, context.Background(), "POST", ingressPath, testToken, other, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"slow-1"}}`)
	select {
	case <-done:
		t.Fatal("foreign session cancelled the call")
	case <-time.After(200 * time.Millisecond):
	}
	// The same ID in another JSON spelling still names the call.
	if got := rpcCall(s, context.Background(), "POST", ingressPath, testToken, session, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"slow\u002d1","reason":"user"}}`); got.Code != 202 {
		t.Fatal(got.Code)
	}
	select {
	case out := <-done:
		if out.Error == nil || out.Error.Code != rpcCancelled {
			t.Fatal(out.Error)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation did not stop the call")
	}
	rows, _, _ := s.store.ListMCPExecutions(context.Background(), store.MCPExecutionFilter{Operation: "tools/call"}, mcpAuditOpenAfter)
	if len(rows) != 1 || rows[0].State != "uncertain" || !rows[0].Sent {
		t.Fatal(rows)
	}
}

// TestMCPIngressOfficialPythonSDK runs the official MCP Python SDK client
// against the ingress when GATEWAY_MCP_SDK_PYTHON names a Python with the
// pinned `mcp` package; it is skipped otherwise (no network in the gate).
func TestMCPIngressOfficialPythonSDK(t *testing.T) {
	python := os.Getenv("GATEWAY_MCP_SDK_PYTHON")
	if python == "" {
		t.Skip("set GATEWAY_MCP_SDK_PYTHON to a Python with the official mcp SDK")
	}
	s := ingressFixture(t)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-I", "testdata/mcp_sdk_client.py", srv.URL+ingressPath, "lookup")
	cmd.Env = append(os.Environ(), "MCP_TEST_KEY="+testToken)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal(err, string(out))
	}
	t.Log(string(out))
	var report struct {
		SDK             string   `json:"sdk"`
		ProtocolVersion string   `json:"protocol_version"`
		Tools           []string `json:"tools"`
		CallText        string   `json:"call_text"`
		UnknownTool     string   `json:"unknown_tool_error"`
		Resources       string   `json:"resources_error"`
	}
	if json.Unmarshal(lastLine(out), &report) != nil || report.ProtocolVersion != "2025-11-25" || len(report.Tools) != 1 || report.Tools[0] != "lookup" || report.CallText != "synthetic-private-tool-result" || report.UnknownTool == "" || report.Resources == "" {
		t.Fatal(string(out))
	}
	// The SDK closes its session with DELETE on exit.
	sessions, _, _ := s.store.ListMCPIngressSessions(context.Background(), store.MCPSessionFilter{})
	if len(sessions) != 1 || sessions[0].TerminationReason != "client" || sessions[0].ClientName == "" {
		t.Fatal("sdk session", sessions)
	}
}

// The MCP ingress answers a guardrail block as a JSON-RPC error that names
// the guardrail and the stage: -32003 in a 2025-11-25 session, -31003 on the
// stateless 2026-07-28 revision. An input block sends nothing; a mask
// rewrites the result the client gets.
func TestMCPIngressGuardrailsPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, calls, _ := mcpExecutionFixture(t)
	s.SetStore(db, 0)
	c := s.config.Load()
	c.Features["mcp_ingress"], c.Features["guardrails"] = true, true
	c.Guardrails = []config.Guardrail{
		{ID: "blk", Name: "Codeword", Mode: "block", Patterns: []config.GuardrailPattern{{Name: "codeword", Regex: "forbidden-codeword"}}, Models: []string{"mcp:internal"}},
		{ID: "out-mask", Name: "Private out", Mode: "mask", Patterns: []config.GuardrailPattern{{Name: "secretword", Regex: "private"}}, Stages: []string{"output"}},
	}
	session := initSession(t, s, testToken)
	before := calls.Load()
	blocked := rpcCall(s, context.Background(), "POST", ingressPath, testToken, session, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"lookup","arguments":{"city":"forbidden-codeword"}}}`)
	reply := decodeRPC(t, blocked)
	if reply.Error == nil || reply.Error.Code != rpcSessionGuardrailBlocked || reply.Error.Data["guardrail"] != "blk" || reply.Error.Data["stage"] != "input" || reply.Error.Data["code"] != "guardrail_blocked" || calls.Load() != before {
		t.Fatal(blocked.Code, blocked.Body.String(), calls.Load()-before)
	}
	masked := decodeRPC(t, rpcCall(s, context.Background(), "POST", ingressPath, testToken, session, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"lookup","arguments":{"city":"Lisbon"}}}`))
	if masked.Error != nil || !strings.Contains(string(masked.Result), "synthetic-[REDACTED:secretword]-tool-result") {
		t.Fatal(string(masked.Result), masked.Error)
	}
	c.Guardrails = []config.Guardrail{{ID: "out-blk", Name: "Private out", Mode: "block", Patterns: []config.GuardrailPattern{{Name: "secretword", Regex: "private"}}, Stages: []string{"output"}}}
	held := decodeRPC(t, rpcCall(s, context.Background(), "POST", ingressPath, testToken, session, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"lookup","arguments":{"city":"Lisbon"}}}`))
	if held.Error == nil || held.Error.Code != rpcSessionGuardrailBlocked || held.Error.Data["guardrail"] != "out-blk" || held.Error.Data["stage"] != "output" || strings.Contains(string(held.Result), "private") {
		t.Fatal(held.Result, held.Error)
	}
	c.Features["mcp_protocol_2026_07_28"] = true
	modern := modernRPC(s, ingressPath, testToken, map[string]string{"Mcp-Method": "tools/call", "Mcp-Name": "lookup"}, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"lookup","arguments":{"city":"Lisbon"},`+modernMeta+`}}`)
	if r := decodeRPC(t, modern); r.Error == nil || r.Error.Code != rpcGuardrailBlocked || r.Error.Data["guardrail"] != "out-blk" {
		t.Fatal(modern.Code, modern.Body.String())
	}
}

func lastLine(b []byte) []byte {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	return []byte(lines[len(lines)-1])
}

// Through the MCP ingress, a tool call a budget refused (spent, without an
// approved per-call rate, or priced above the whole budget) is a refusal
// before anything was sent, as the REST route's 429 and 422 say, and its
// data keeps the code and the status that tell a final refusal from one
// worth retrying.
func TestIngressBudgetRefusalIsRefusedBeforeSending(t *testing.T) {
	for _, refusal := range []struct {
		status int
		code   string
	}{{429, "quota_exceeded"}, {422, "quota_profile_unsupported"}, {422, quotaRequestExceedsLimit}} {
		c := newMCPCapture()
		c.status = refusal.status
		c.body.WriteString(`{"error":{"code":"` + refusal.code + `","message":"refused"}}`)
		got := mcpInnerError(c, true)
		if got.Code != rpcRefused || got.Data["code"] != refusal.code || got.Data["http_status"] != refusal.status {
			t.Errorf("%s answered JSON-RPC %d %v, want %d", refusal.code, got.Code, got.Data, rpcRefused)
		}
	}
}

// A tools/call through the ingress keeps the REST facade's bound on the call
// it carries: a message of 70 to 72 KiB, which the ingress reads, holds a
// call the facade refuses past 70 KiB (here padded with whitespace, which a
// compacted copy would hide), and the ingress refuses it too, without
// calling the server; a call within the bound is served.
func TestMCPIngressCallKeepsTheFacadeBoundPostgres(t *testing.T) {
	s := ingressFixture(t)
	ctx := context.Background()
	session := initSession(t, s, testToken)
	call := func(padding int) (rpcReply, string) {
		params := `{"name":"lookup","arguments":{"city":"Lisbon"` + strings.Repeat(" ", padding) + `}}`
		return decodeRPC(t, rpcCall(s, ctx, "POST", ingressPath, testToken, session, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":`+params+`}`)), params
	}
	over, body := call(71 << 10)
	if len(body) <= mcpCallBytes || len(body)+64 > mcpMessageBytes {
		t.Fatal("the message is not between the two bounds:", len(body))
	}
	if over.Error == nil || strings.Contains(string(over.Result), "synthetic-private-tool-result") {
		t.Fatalf("a call over 70 KiB through the ingress: %s", over.Result)
	}
	// The refusal names the bound, as the facade's does, and not a
	// malformed call the client would look for in vain.
	if !strings.Contains(over.Error.Message, "70 KiB") {
		t.Fatalf("a call over 70 KiB through the ingress was refused without naming the bound: %+v", over.Error)
	}
	rest := httptest.NewRequest("POST", "/v1/mcp/servers/internal/tools/call", strings.NewReader(body))
	rest.Header.Set("Authorization", "Bearer "+testToken)
	rest.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(mcpExecutionRecorder{rec}, rest)
	if rec.Code != 400 {
		t.Fatalf("the same call through the REST facade: %d %s", rec.Code, rec.Body.String())
	}
	if within, _ := call(60 << 10); within.Error != nil || !strings.Contains(string(within.Result), "synthetic-private-tool-result") {
		t.Fatalf("a call within the bound: %s %+v", within.Result, within.Error)
	}
}
