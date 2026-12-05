package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// fakeToolServer serves the named tools; delay slows tools/list.
func fakeToolServer(t *testing.T, tools []string, delay time.Duration, calls *atomic.Int32) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		var q struct {
			ID     int             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		json.NewDecoder(r.Body).Decode(&q)
		var result any
		switch q.Method {
		case "notifications/initialized", "notifications/cancelled":
			w.WriteHeader(202)
			return
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
			list := []any{}
			for _, name := range tools {
				list = append(list, map[string]any{"name": name, "description": "tool " + name, "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}}})
			}
			result = map[string]any{"tools": list}
		case "tools/call":
			calls.Add(1)
			var p struct {
				Name string `json:"name"`
			}
			json.Unmarshal(q.Params, &p)
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "ran " + p.Name}}}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "upstream")
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func compositionFixture(t *testing.T) (*Server, map[string]*atomic.Int32) {
	t.Helper()
	db, _ := isolatedPostgresStore(t)
	calls := map[string]*atomic.Int32{"alpha": {}, "beta": {}, "gamma": {}, "slow": {}}
	long := strings.Repeat("x", 125)
	servers := map[string]*httptest.Server{
		"alpha": fakeToolServer(t, []string{"lookup", "forbidden", "b__c"}, 0, calls["alpha"]),
		"beta":  fakeToolServer(t, []string{"lookup", long}, 0, calls["beta"]),
		"gamma": fakeToolServer(t, []string{"secret"}, 0, calls["gamma"]),
		"slow":  fakeToolServer(t, []string{"late"}, 3*time.Second, calls["slow"]),
	}
	s := fixture(t)
	c := s.config.Load()
	for _, f := range []string{"mcp_execution", "mcp_ingress", "mcp_composition", "mcp_execution_audit"} {
		c.Features[f] = true
	}
	c.Keys[0].Scopes = []string{"mcp:read", "mcp:execute"}
	c.Keys[0].Team = "platform"
	c.MCP = nil
	x := config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowLoopbackHTTP: true}
	grants := map[string][]config.MCPToolGrant{
		"alpha": {{Name: "lookup", AllowedTeamIDs: []string{"platform"}}, {Name: "b__c", AllowedTeamIDs: []string{"platform"}}, {Name: "forbidden", AllowedTeamIDs: []string{"elsewhere"}}},
		"beta":  {{Name: "lookup", AllowedTeamIDs: []string{"platform"}}, {Name: long, AllowedTeamIDs: []string{"platform"}}},
		"gamma": {{Name: "secret", AllowedTeamIDs: []string{"elsewhere"}}},
		"slow":  {{Name: "late", AllowedTeamIDs: []string{"platform"}}},
	}
	for _, id := range []string{"alpha", "beta", "gamma", "slow"} {
		u := servers[id].URL
		c.MCP = append(c.MCP, config.MCPServer{ID: id, Name: id, URL: u, Transport: "streamable_http"})
		x.AllowedOrigins = append(x.AllowedOrigins, u)
		x.Servers = append(x.Servers, config.MCPExecutionServer{ID: id, EndpointURL: u, Tools: grants[id]})
	}
	x.Composition = config.MCPCompositionConfig{Servers: []string{"alpha", "beta", "gamma", "slow"}, DiscoveryTimeoutSeconds: 1, PageSize: 2}
	c.MCPExecution = x
	s.SetStore(db, 0)
	return s, calls
}

const composedInit = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"composed","version":"1"}}}`

func TestMCPCompositionNamespacesGrantsAndPartialDiscoveryPostgres(t *testing.T) {
	s, calls := compositionFixture(t)
	ctx := context.Background()
	init := rpcCall(s, ctx, "POST", "/v1/mcp", testToken, "", composedInit)
	session := init.Header().Get("Mcp-Session-Id")
	if init.Code != 200 || session == "" {
		t.Fatal(init.Code, init.Body.String())
	}
	names := []string{}
	cursor := ""
	var meta map[string]any
	for page := 0; page < 5; page++ {
		params := `{}`
		if cursor != "" {
			params = `{"cursor":"` + cursor + `"}`
		}
		reply := decodeRPC(t, rpcCall(s, ctx, "POST", "/v1/mcp", testToken, session, `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":`+params+`}`))
		if reply.Error != nil {
			t.Fatal(reply.Error)
		}
		var result struct {
			Tools []struct {
				Name string         `json:"name"`
				Meta map[string]any `json:"_meta"`
			} `json:"tools"`
			NextCursor string         `json:"nextCursor"`
			Meta       map[string]any `json:"_meta"`
		}
		json.Unmarshal(reply.Result, &result)
		if len(result.Tools) > 2 {
			t.Fatal("page size", len(result.Tools))
		}
		for _, tool := range result.Tools {
			names = append(names, tool.Name)
			if tool.Meta["m7gtw/server"] == nil {
				t.Fatal("provenance missing", tool)
			}
		}
		meta = result.Meta
		cursor = result.NextCursor
		if cursor == "" {
			break
		}
	}
	// Only granted tools of reachable servers; the separator splits at the
	// first "__"; a name too long once namespaced is omitted, not shortened.
	want := []string{"alpha__b__c", "alpha__lookup", "beta__lookup"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatal(names)
	}
	if meta == nil || !strings.Contains(strings.Join(composedStrings(meta["m7gtw/unavailable_servers"]), ","), "slow") || len(composedStrings(meta["m7gtw/omitted_tools"])) != 1 {
		t.Fatal("partial discovery not reported", meta)
	}
	for _, leak := range []string{"gamma", "secret", "forbidden"} {
		if strings.Contains(strings.Join(names, ","), leak) {
			t.Fatal("inaccessible tool composed", leak)
		}
	}
	// A cursor is bound to its session.
	other := rpcCall(s, ctx, "POST", "/v1/mcp", testToken, "", composedInit).Header().Get("Mcp-Session-Id")
	if got := decodeRPC(t, rpcCall(s, ctx, "POST", "/v1/mcp", testToken, other, `{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{"cursor":"eyJzIjoibWNzX3giLCJhIjoiYWxwaGFfX2xvb2t1cCJ9"}}`)); got.Error == nil || got.Error.Code != rpcInvalidParams {
		t.Fatal("foreign cursor", got.Error)
	}
	// Calls route by prefix and run under that server's grants, once.
	called := decodeRPC(t, rpcCall(s, ctx, "POST", "/v1/mcp", testToken, session, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"alpha__b__c","arguments":{"city":"x"}}}`))
	if called.Error != nil || !strings.Contains(string(called.Result), "ran b__c") || calls["alpha"].Load() != 1 {
		t.Fatal(called.Error, string(called.Result))
	}
	// A listed server the key cannot use answers like an unlisted one.
	unlisted := decodeRPC(t, rpcCall(s, ctx, "POST", "/v1/mcp", testToken, session, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"unlisted__x","arguments":{}}}`))
	ungranted := decodeRPC(t, rpcCall(s, ctx, "POST", "/v1/mcp", testToken, session, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"gamma__secret","arguments":{}}}`))
	if unlisted.Error == nil || ungranted.Error == nil || unlisted.Error.Message != ungranted.Error.Message || ungranted.Error.Data != nil {
		t.Fatal("composition list probe", unlisted.Error, ungranted.Error)
	}
	for _, name := range []string{"gamma__secret", "alpha__forbidden", "unlisted__x", "alpha", "alpha__", "__lookup", "beta__" + strings.Repeat("x", 125)} {
		before := calls["gamma"].Load() + calls["alpha"].Load()
		got := decodeRPC(t, rpcCall(s, ctx, "POST", "/v1/mcp", testToken, session, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"`+name+`","arguments":{}}}`))
		if got.Error == nil || got.Error.Code != rpcInvalidParams || calls["gamma"].Load()+calls["alpha"].Load() != before {
			t.Fatal(name, got.Error)
		}
	}
	// A per-server session cannot drive the composed endpoint, nor the reverse.
	if got := rpcCall(s, ctx, "POST", "/v1/mcp/servers/alpha/mcp", testToken, session, `{"jsonrpc":"2.0","id":6,"method":"ping"}`); got.Code != 404 {
		t.Fatal("composed session on a server endpoint", got.Code)
	}
	// Composition off: the endpoint is gone, per-server ingress stays.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["mcp_composition"] = false })
	if got := rpcCall(s, ctx, "POST", "/v1/mcp", testToken, session, `{"jsonrpc":"2.0","id":7,"method":"ping"}`); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
}

func TestMCPCompositionRefusesKeyWithoutServersPostgres(t *testing.T) {
	s, _ := compositionFixture(t)
	c := s.config.Load()
	c.Keys[0].Team = "nobody"
	if got := rpcCall(s, context.Background(), "POST", "/v1/mcp", testToken, "", composedInit); got.Code != 404 {
		t.Fatal("key without any composed server initialized", got.Code)
	}
}

func composedStrings(v any) []string {
	out := []string{}
	if list, ok := v.([]any); ok {
		for _, x := range list {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

func TestMCPComposedOfficialPythonSDK(t *testing.T) {
	python := os.Getenv("GATEWAY_MCP_SDK_PYTHON")
	if python == "" {
		t.Skip("set GATEWAY_MCP_SDK_PYTHON to a Python with the official mcp SDK")
	}
	s, _ := compositionFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.MCPExecution.Composition.Servers = []string{"alpha", "beta", "gamma"} })
	s.base.MCPExecution.Composition.Servers = []string{"alpha", "beta", "gamma"}
	// The SDK's list_tools reads one page; fit the composition in it.
	s.base.MCPExecution.Composition.PageSize = 100
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-I", "testdata/mcp_sdk_client.py", srv.URL+"/v1/mcp", "alpha__lookup", "beta__lookup")
	cmd.Env = append(os.Environ(), "MCP_TEST_KEY="+testToken)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal(err, string(out))
	}
	t.Log(string(out))
	var report struct {
		Tools []string                  `json:"tools"`
		Calls map[string]map[string]any `json:"calls"`
	}
	if json.Unmarshal(lastLine(out), &report) != nil || strings.Join(report.Tools, ",") != "alpha__b__c,alpha__lookup,beta__lookup" || report.Calls["beta__lookup"]["text"] != "ran lookup" {
		t.Fatal(string(out))
	}
}
