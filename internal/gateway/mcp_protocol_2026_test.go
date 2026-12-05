package gateway

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// modernUpstream is a local 2026-07-28 MCP server (stateless, server/discover,
// mirrored headers) used to certify the gateway as a client of that revision.
type modernUpstream struct {
	mu       sync.Mutex
	methods  []string
	sessions int
	calls    int
	params   http.Header
}

func (u *modernUpstream) serve(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		defer u.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer synthetic-mcp-upstream-credential" {
			w.WriteHeader(401)
			return
		}
		if r.Header.Get("Mcp-Session-Id") != "" {
			u.sessions++
		}
		var q struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		u.methods = append(u.methods, q.Method)
		reply := func(status int, body map[string]any) {
			body["jsonrpc"], body["id"] = "2.0", q.ID
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(body)
		}
		meta, _ := q.Params["_meta"].(map[string]any)
		if meta["io.modelcontextprotocol/protocolVersion"] != "2026-07-28" || r.Header.Get("MCP-Protocol-Version") != "2026-07-28" || r.Header.Get("Mcp-Method") != q.Method {
			// Legacy-era answer to anything else.
			reply(400, map[string]any{"error": map[string]any{"code": -32000, "message": "Bad Request"}})
			return
		}
		switch q.Method {
		case "server/discover":
			reply(200, map[string]any{"result": map[string]any{"resultType": "complete", "supportedVersions": []string{"2026-07-28"}, "capabilities": map[string]any{"tools": map[string]any{}}, "ttlMs": 0, "cacheScope": "private"}})
		case "tools/list":
			reply(200, map[string]any{"result": map[string]any{"resultType": "complete", "ttlMs": 1000, "cacheScope": "private", "tools": []any{
				map[string]any{"name": "lookup", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string", "x-mcp-header": "City"}}, "required": []string{"city"}, "additionalProperties": false}},
			}}})
		case "tools/call":
			u.calls++
			u.params = r.Header.Clone()
			reply(200, map[string]any{"result": map[string]any{"resultType": "complete", "content": []any{map[string]any{"type": "text", "text": "synthetic-private-tool-result"}}}})
		default:
			reply(404, map[string]any{"error": map[string]any{"code": -32601, "message": "Method not found"}})
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func pointAt(s *Server, url string) {
	c := s.config.Load()
	c.MCP[0].URL = url
	c.MCPExecution.AllowedOrigins = []string{originOf(url)}
	c.MCPExecution.Servers[0].EndpointURL = url
	s.base.MCP = c.MCP
	s.base.MCPExecution = c.MCPExecution
}

func TestMCPUpstreamProtocolNegotiationPostgres(t *testing.T) {
	s := ingressFixture(t)
	up := &modernUpstream{}
	pointAt(s, up.serve(t).URL)
	c := s.config.Load()
	c.Features["mcp_protocol_2026_07_28"] = true
	s.base.MCPExecution.ProtocolVersion = "2026-07-28"

	list := mcpExecutionCall(s, "GET", "/v1/mcp/servers/internal/tools", testToken, "")
	if list.Code != 200 || !strings.Contains(list.Body.String(), `"upstream_protocol_version":"2026-07-28"`) || !strings.Contains(list.Body.String(), `"protocol_version":"2025-11-25"`) {
		t.Fatal(list.Code, list.Body.String())
	}
	call := mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, `{"name":"lookup","arguments":{"city":"Lisbon"}}`)
	if call.Code != 200 || !strings.Contains(call.Body.String(), "synthetic-private-tool-result") {
		t.Fatal(call.Code, call.Body.String())
	}
	up.mu.Lock()
	if up.sessions != 0 || up.calls != 1 || up.params.Get("Mcp-Param-City") != "Lisbon" || up.params.Get("Mcp-Name") != "lookup" || strings.Join(up.methods, ",") != "server/discover,tools/list,server/discover,tools/list,tools/call" {
		t.Fatal(up.sessions, up.calls, up.methods, up.params)
	}
	up.mu.Unlock()
	rows, _, _ := s.store.ListMCPExecutions(context.Background(), store.MCPExecutionFilter{Operation: "tools/call"}, mcpAuditOpenAfter)
	if len(rows) != 1 || rows[0].UpstreamProtocolVersion != "2026-07-28" || rows[0].ProtocolVersion != "" {
		t.Fatal(rows)
	}

	// Flag off: the same policy speaks 2025-11-25 and never probes.
	c.Features["mcp_protocol_2026_07_28"] = false
	up.mu.Lock()
	up.methods = nil
	up.mu.Unlock()
	if got := mcpExecutionCall(s, "GET", "/v1/mcp/servers/internal/tools", testToken, ""); got.Code != 502 {
		t.Fatal("flag off still spoke 2026-07-28", got.Code)
	}
	up.mu.Lock()
	if strings.Join(up.methods, ",") != "initialize" {
		t.Fatal(up.methods)
	}
	up.mu.Unlock()
}

func TestMCPUpstreamAutoFallbackIsRecordedAndPinnedRefusesPostgres(t *testing.T) {
	s := ingressFixture(t)
	// A stateless 2025-11-25 server: unknown methods get -32601 with 200.
	legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		var q struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		if q.Method == "notifications/initialized" {
			w.WriteHeader(202)
			return
		}
		body := map[string]any{"jsonrpc": "2.0", "id": q.ID}
		switch q.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "legacy-session")
			body["result"] = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			body["result"] = map[string]any{"tools": []any{map[string]any{"name": "lookup", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}}}}}
		case "tools/call":
			t.Error("a pinned server was called")
			body["result"] = map[string]any{"content": []any{}}
		default:
			body["error"] = map[string]any{"code": -32601, "message": "Method not found"}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(legacy.Close)
	pointAt(s, legacy.URL)
	c := s.config.Load()
	c.Features["mcp_protocol_2026_07_28"] = true
	s.base.MCPExecution.ProtocolVersion = "auto"
	list := mcpExecutionCall(s, "GET", "/v1/mcp/servers/internal/tools", testToken, "")
	if list.Code != 200 || !strings.Contains(list.Body.String(), `"upstream_protocol_version":"2025-11-25"`) {
		t.Fatal(list.Code, list.Body.String())
	}
	var metrics strings.Builder
	s.metrics.Write(&metrics)
	if !strings.Contains(metrics.String(), `gateway_mcp_protocol_negotiations_total{side="upstream",version="2025-11-25",fallback="legacy_server"} 1`) {
		t.Fatal(metrics.String())
	}
	// A per-server pin to 2026-07-28 refuses the legacy server; no call is sent.
	s.base.MCPExecution.Servers[0].ProtocolVersion = "2026-07-28"
	got := mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, `{"name":"lookup","arguments":{"city":"Lisbon"}}`)
	if got.Code != 502 || !strings.Contains(got.Body.String(), "mcp_upstream_protocol_version") {
		t.Fatal(got.Code, got.Body.String())
	}
	rows, _, _ := s.store.ListMCPExecutions(context.Background(), store.MCPExecutionFilter{Operation: "tools/call"}, mcpAuditOpenAfter)
	if len(rows) != 1 || rows[0].Sent || rows[0].State != "refused" {
		t.Fatal(rows)
	}
}

func modernRPC(s *Server, path, token string, headers map[string]string, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("MCP-Protocol-Version", "2026-07-28")
	for k, v := range headers {
		if v == "" {
			r.Header.Del(k)
		} else {
			r.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

const modernMeta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"modern-client","version":"1"}}`

func TestMCPIngressServesBothRevisionsPostgres(t *testing.T) {
	s := ingressFixture(t)
	up := &modernUpstream{}
	pointAt(s, up.serve(t).URL)
	c := s.config.Load()
	c.Features["mcp_protocol_2026_07_28"] = true
	s.base.MCPExecution.ProtocolVersion = "auto"

	discover := modernRPC(s, ingressPath, testToken, map[string]string{"Mcp-Method": "server/discover"}, `{"jsonrpc":"2.0","id":"d","method":"server/discover","params":{`+modernMeta+`}}`)
	reply := decodeRPC(t, discover)
	if discover.Code != 200 || reply.Error != nil || !strings.Contains(string(reply.Result), `"supportedVersions":["2026-07-28","2025-11-25"]`) || !strings.Contains(string(reply.Result), `"resultType":"complete"`) || discover.Header().Get("Mcp-Session-Id") != "" {
		t.Fatal(discover.Code, discover.Body.String())
	}
	list := decodeRPC(t, modernRPC(s, ingressPath, testToken, map[string]string{"Mcp-Method": "tools/list"}, `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{`+modernMeta+`}}`))
	if list.Error != nil || !strings.Contains(string(list.Result), `"cacheScope":"private"`) || !strings.Contains(string(list.Result), `"x-mcp-header":"City"`) || !strings.Contains(string(list.Result), `"io.modelcontextprotocol/serverInfo"`) {
		t.Fatal(string(list.Result), list.Error)
	}
	callBody := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"lookup","arguments":{"city":"Lisbon"},` + modernMeta + `}}`
	// The annotated parameter must be mirrored; nothing is sent otherwise.
	missing := modernRPC(s, ingressPath, testToken, map[string]string{"Mcp-Method": "tools/call", "Mcp-Name": "lookup"}, callBody)
	if r := decodeRPC(t, missing); missing.Code != 400 || r.Error == nil || r.Error.Code != -32020 {
		t.Fatal(missing.Code, missing.Body.String())
	}
	wrong := modernRPC(s, ingressPath, testToken, map[string]string{"Mcp-Method": "tools/call", "Mcp-Name": "lookup", "Mcp-Param-City": "Porto"}, callBody)
	if r := decodeRPC(t, wrong); wrong.Code != 400 || r.Error == nil || r.Error.Code != -32020 {
		t.Fatal(wrong.Code, wrong.Body.String())
	}
	up.mu.Lock()
	if up.calls != 0 {
		t.Fatal("a mismatched call reached the upstream")
	}
	up.mu.Unlock()
	called := modernRPC(s, ingressPath, testToken, map[string]string{"Mcp-Method": "tools/call", "Mcp-Name": "lookup", "Mcp-Param-City": "Lisbon"}, callBody)
	if r := decodeRPC(t, called); called.Code != 200 || r.Error != nil || !strings.Contains(string(r.Result), `"resultType":"complete"`) || !strings.Contains(string(r.Result), "synthetic-private-tool-result") {
		t.Fatal(called.Code, called.Body.String())
	}
	rows, _, err := s.store.ListMCPExecutions(context.Background(), store.MCPExecutionFilter{Surface: "mcp", Operation: "tools/call", State: "succeeded"}, mcpAuditOpenAfter)
	if err != nil {
		t.Fatal(err)
	}
	if all, _, _ := s.store.ListMCPExecutions(context.Background(), store.MCPExecutionFilter{}, mcpAuditOpenAfter); len(rows) != 1 {
		t.Log(all)
	}
	if len(rows) != 1 || rows[0].ProtocolVersion != "2026-07-28" || rows[0].UpstreamProtocolVersion != "2026-07-28" || rows[0].SessionID != "" {
		t.Fatal(rows)
	}

	for _, tc := range []struct {
		name    string
		headers map[string]string
		body    string
		status  int
		code    int
	}{
		{"missing _meta", map[string]string{"Mcp-Method": "tools/list"}, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`, 400, rpcInvalidParams},
		{"version header mismatch", map[string]string{"Mcp-Method": "tools/list", "MCP-Protocol-Version": "2025-11-25"}, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{` + modernMeta + `}}`, 400, -32020},
		{"method header mismatch", map[string]string{"Mcp-Method": "tools/call"}, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{` + modernMeta + `}}`, 400, -32020},
		{"missing name header", map[string]string{"Mcp-Method": "tools/call"}, callBody, 400, -32020},
		{"name header mismatch", map[string]string{"Mcp-Method": "tools/call", "Mcp-Name": "other"}, callBody, 400, -32020},
		{"unsupported version", map[string]string{"Mcp-Method": "tools/list", "MCP-Protocol-Version": "2099-01-01"}, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2099-01-01","io.modelcontextprotocol/clientCapabilities":{}}}}`, 400, -32022},
		{"ping removed", map[string]string{"Mcp-Method": "ping"}, `{"jsonrpc":"2.0","id":1,"method":"ping","params":{` + modernMeta + `}}`, 404, rpcMethodNotFound},
		{"subscriptions not offered", map[string]string{"Mcp-Method": "subscriptions/listen"}, `{"jsonrpc":"2.0","id":1,"method":"subscriptions/listen","params":{` + modernMeta + `}}`, 404, rpcMethodNotFound},
	} {
		w := modernRPC(s, ingressPath, testToken, tc.headers, tc.body)
		if r := decodeRPC(t, w); w.Code != tc.status || r.Error == nil || r.Error.Code != tc.code {
			t.Fatal(tc.name, w.Code, w.Body.String())
		}
		if tc.code == -32022 && !strings.Contains(w.Body.String(), `"supported":["2026-07-28","2025-11-25"]`) {
			t.Fatal(w.Body.String())
		}
	}
	// A stateless request by a key without grants learns nothing.
	if w := modernRPC(s, ingressPath, otherIngressToken, map[string]string{"Mcp-Method": "tools/list"}, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{`+modernMeta+`}}`); w.Code != 404 {
		t.Fatal("ungranted stateless listing", w.Code, w.Body.String())
	}

	// The legacy revision keeps working beside it.
	session := initSession(t, s, testToken)
	if got := decodeRPC(t, rpcCall(s, context.Background(), "POST", ingressPath, testToken, session, `{"jsonrpc":"2.0","id":9,"method":"ping"}`)); got.Error != nil {
		t.Fatal("legacy ping", got.Error)
	}

	// Modern only: initialize names the served revision.
	s.base.MCPExecution.Ingress.ProtocolVersions = []string{config.MCPProtocolModern}
	w := rpcCall(s, context.Background(), "POST", ingressPath, testToken, "", initializeBody)
	if r := decodeRPC(t, w); w.Code != 400 || r.Error == nil || r.Error.Code != -32022 || !strings.Contains(w.Body.String(), `"supported":["2026-07-28"]`) {
		t.Fatal(w.Code, w.Body.String())
	}

	// Flag off: the ingress is 2025-11-25 only, as before.
	s.base.MCPExecution.Ingress.ProtocolVersions = nil
	c.Features["mcp_protocol_2026_07_28"] = false
	if w := modernRPC(s, ingressPath, testToken, map[string]string{"Mcp-Method": "tools/list"}, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{`+modernMeta+`}}`); w.Code != 400 || !strings.Contains(w.Body.String(), "Unsupported or missing MCP-Protocol-Version") {
		t.Fatal("flag off served 2026-07-28", w.Code, w.Body.String())
	}
}

// TestMCPIngressOfficialSDK2026 runs the official MCP Python SDK (2.x, which
// negotiates 2026-07-28) against the dual-era ingress, in its auto mode
// (server/discover, stateless) and its legacy mode (initialize, session),
// with an upstream that also speaks 2026-07-28 and annotates a parameter
// with x-mcp-header. It is skipped unless GATEWAY_MCP_SDK_PYTHON_2026 names
// a Python with that SDK (no network in the gate).
func TestMCPIngressOfficialSDK2026(t *testing.T) {
	python := os.Getenv("GATEWAY_MCP_SDK_PYTHON_2026")
	if python == "" {
		t.Skip("set GATEWAY_MCP_SDK_PYTHON_2026 to a Python with the official mcp 2.x SDK")
	}
	s := ingressFixture(t)
	up := &modernUpstream{}
	pointAt(s, up.serve(t).URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["mcp_protocol_2026_07_28"] = true })
	s.base.MCPExecution.ProtocolVersion = "auto"
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	for mode, want := range map[string]string{"auto": "2026-07-28", "legacy": "2025-11-25"} {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		cmd := exec.CommandContext(ctx, python, "-I", "testdata/mcp_sdk_client_2026.py", srv.URL+ingressPath, mode, "lookup")
		cmd.Env = append(os.Environ(), "MCP_TEST_KEY="+testToken)
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatal(mode, err, string(out))
		}
		t.Log(string(lastLine(out)))
		var report struct {
			ProtocolVersion string            `json:"protocol_version"`
			Tools           []string          `json:"tools"`
			Calls           map[string]string `json:"calls"`
			UnknownTool     string            `json:"unknown_tool_error"`
		}
		if json.Unmarshal(lastLine(out), &report) != nil || report.ProtocolVersion != want || len(report.Tools) != 1 || report.Calls["lookup"] != "synthetic-private-tool-result" || report.UnknownTool != "-32602" {
			t.Fatal(mode, string(out))
		}
	}
	rows, _, _ := s.store.ListMCPExecutions(context.Background(), store.MCPExecutionFilter{Surface: "mcp", Operation: "tools/call", State: "succeeded"}, mcpAuditOpenAfter)
	versions := map[string]int{}
	for _, row := range rows {
		versions[row.ProtocolVersion]++
		if row.UpstreamProtocolVersion != "2026-07-28" {
			t.Fatal("upstream revision", row)
		}
	}
	if versions["2026-07-28"] != 1 || versions["2025-11-25"] != 1 {
		t.Fatal(versions)
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	if up.params.Get("Mcp-Param-City") != "Lisbon" {
		t.Fatal("the gateway did not mirror the annotated parameter upstream")
	}
}

// TestMCPUpstreamOfficialSDK2026 makes the gateway a client of a server
// built with the official MCP Python SDK (2.x): auto negotiates 2026-07-28
// statelessly and a 2025-11-25 pin uses the initialize handshake. Skipped
// unless GATEWAY_MCP_SDK_PYTHON_2026 is set.
func TestMCPUpstreamOfficialSDK2026(t *testing.T) {
	python := os.Getenv("GATEWAY_MCP_SDK_PYTHON_2026")
	if python == "" {
		t.Skip("set GATEWAY_MCP_SDK_PYTHON_2026 to a Python with the official mcp 2.x SDK")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, python, "-I", "testdata/mcp_sdk_server_2026.py", strconv.Itoa(port))
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })
	url := "http://127.0.0.1:" + strconv.Itoa(port) + "/mcp"
	deadline := time.Now().Add(60 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), time.Second)
		if err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("SDK server did not start")
		}
		time.Sleep(500 * time.Millisecond)
	}
	s := ingressFixture(t)
	pointAt(s, url)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["mcp_protocol_2026_07_28"] = true })
	for policy, want := range map[string]string{"auto": "2026-07-28", "2026-07-28": "2026-07-28", "2025-11-25": "2025-11-25"} {
		s.base.MCPExecution.ProtocolVersion = policy
		got := mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, `{"name":"lookup","arguments":{"city":"Lisbon"}}`)
		if got.Code != 200 || !strings.Contains(got.Body.String(), "synthetic-sdk-tool-result") || !strings.Contains(got.Body.String(), `"upstream_protocol_version":"`+want+`"`) {
			t.Fatal(policy, got.Code, got.Body.String())
		}
		t.Log(policy, "negotiated", want)
	}
}
