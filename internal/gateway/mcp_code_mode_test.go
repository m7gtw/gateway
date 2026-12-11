package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

// codeModeMCP is a fake MCP server with many granted tools (to measure the
// context a full listing costs), an ungranted one and tools that fail,
// sleep or revoke the caller's key mid-run.
func codeModeMCP(t *testing.T, onCall func(name string)) (*httptest.Server, *sync.Map) {
	t.Helper()
	calls := &sync.Map{}
	tools := []any{}
	for _, name := range []string{"add", "fail", "slow", "revoke", "secret"} {
		tools = append(tools, map[string]any{"name": name, "description": "Tool " + name, "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer"}}, "additionalProperties": false}})
	}
	for i := range 40 {
		tools = append(tools, map[string]any{"name": fmt.Sprintf("report_%02d", i), "description": "Generates quarterly report section " + strings.Repeat("with many options ", 8),
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"region": map[string]any{"type": "string", "description": strings.Repeat("region code ", 10)}, "quarter": map[string]any{"type": "integer"}}}})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		var q struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		json.NewDecoder(r.Body).Decode(&q)
		if q.Method == "notifications/initialized" {
			w.WriteHeader(202)
			return
		}
		var result any
		switch q.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			result = map[string]any{"tools": tools}
		case "tools/call":
			v, _ := calls.LoadOrStore(q.Params.Name, new(atomic.Int32))
			v.(*atomic.Int32).Add(1)
			if onCall != nil {
				onCall(q.Params.Name)
			}
			n, _ := q.Params.Arguments["n"].(float64)
			switch q.Params.Name {
			case "fail":
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "error": map[string]any{"code": -32000, "message": "upstream exploded"}})
				return
			case "slow":
				time.Sleep(400 * time.Millisecond)
			}
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": fmt.Sprintf(`{"n":%d}`, int(n)+1)}}}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
	}))
	t.Cleanup(srv.Close)
	return srv, calls
}

func TestMCPCodeModeGrantsQuotasAndAuditPostgres(t *testing.T) {
	var revoke func()
	mcp, upstreamCalls := codeModeMCP(t, func(name string) {
		if name == "revoke" && revoke != nil {
			revoke()
		}
	})
	db, url := isolatedPostgresStore(t)
	s := fixture(t)
	s.SetStore(db, 0)
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	c := s.config.Load()
	c.Features["mcp_execution"] = true
	c.Features["mcp_execution_audit"] = true
	c.Keys[0].Scopes = []string{"mcp:read", "mcp:execute"}
	c.Keys[0].Team = "platform"
	grants := []config.MCPToolGrant{}
	for _, name := range []string{"add", "fail", "slow", "revoke"} {
		grants = append(grants, config.MCPToolGrant{Name: name, AllowedTeamIDs: []string{"platform"}})
	}
	for i := range 40 {
		grants = append(grants, config.MCPToolGrant{Name: fmt.Sprintf("report_%02d", i), Description: "Generates quarterly report section", AllowedTeamIDs: []string{"platform"}})
	}
	c.MCP = []config.MCPServer{{ID: "tools", Name: "Tools", URL: mcp.URL, Transport: "streamable_http"}}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{mcp.URL}, AllowLoopbackHTTP: true, Servers: []config.MCPExecutionServer{{ID: "tools", EndpointURL: mcp.URL, CredentialEnv: "TEST_CODE_MCP_SECRET", Tools: grants}}}
	c.Extensions = config.ExtensionsConfig{CodeMode: config.CodeModeConfig{MaxSteps: 12, TimeoutMS: 1500, TeamConcurrency: 1, SearchLimit: 5}}
	t.Setenv("TEST_CODE_MCP_SECRET", "synthetic-code-mode-upstream-credential")
	run := func(path, body string) *httptest.ResponseRecorder {
		return mcpExecutionCall(s, "POST", path, testToken, body)
	}
	execute := func(program string) (int, map[string]any) {
		b, _ := json.Marshal(map[string]string{"program": program})
		got := run("/v1/mcp/code/execute", string(b))
		var out map[string]any
		json.Unmarshal(got.Body.Bytes(), &out)
		return got.Code, out
	}
	if got := run("/v1/mcp/code/search", `{"query":"add"}`); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	for _, f := range []string{"extensions", "extension_javascript", "mcp_code_mode"} {
		c.Features[f] = true
	}

	// Discovery is bounded and filtered by grants before ranking.
	got := run("/v1/mcp/code/search", `{"query":"secret add","limit":3}`)
	var search struct {
		Data            []codeTool `json:"data"`
		AuthorizedTools int        `json:"authorized_tools"`
	}
	json.Unmarshal(got.Body.Bytes(), &search)
	if got.Code != 200 || len(search.Data) == 0 || search.Data[0].Tool != "add" || search.AuthorizedTools != 44 || strings.Contains(got.Body.String(), `"secret"`) {
		t.Fatal(got.Code, got.Body.String())
	}
	schema := run("/v1/mcp/code/schema", `{"server_id":"tools","tool":"add"}`)
	if schema.Code != 200 || !strings.Contains(schema.Body.String(), `"input_schema"`) {
		t.Fatal(schema.Code, schema.Body.String())
	}
	if got := run("/v1/mcp/code/schema", `{"server_id":"tools","tool":"secret"}`); got.Code != 404 {
		t.Fatal("ungranted schema", got.Code)
	}
	// Measured, not promised: what the bounded path costs against the full
	// listing a client would otherwise put in the model's context.
	listing := mcpExecutionCall(s, "GET", "/v1/mcp/servers/tools/tools", testToken, "")
	t.Logf("context bytes: full listing %d, search(3)+schema %d", listing.Body.Len(), got.Body.Len()+schema.Body.Len())
	if listing.Body.Len() <= got.Body.Len()+schema.Body.Len() {
		t.Fatal("bounded discovery is not smaller than the listing")
	}

	// A program loops over a granted tool; each step is an audited call.
	code, out := execute(`let n = 0;
for (let i = 0; i < 5; i++) { n = JSON.parse(tools.call("tools", "add", {n}).content[0].text).n; }
return {n};`)
	if code != 200 || out["status"] != "ok" || fmt.Sprint(out["result"]) != "map[n:5]" {
		t.Fatal(code, out)
	}
	runID := out["run_id"].(string)
	rows, _, err := s.store.ListMCPExecutions(context.Background(), store.MCPExecutionFilter{Surface: "code_mode", SessionID: runID}, mcpAuditOpenAfter)
	if err != nil || len(rows) != 5 {
		t.Fatal(len(rows), err)
	}
	for _, step := range out["steps"].([]any) {
		if step.(map[string]any)["execution_id"] == "" {
			t.Fatal("step without execution id", step)
		}
	}
	// Latency of the same five calls made one by one over REST.
	started := time.Now()
	for range 5 {
		mcpExecutionCall(s, "POST", "/v1/mcp/servers/tools/tools/call", testToken, `{"name":"add","arguments":{"n":1}}`)
	}
	t.Logf("five calls: code mode run %v ms, five REST round trips %v", out["metrics"].(map[string]any)["duration_ms"], time.Since(started).Round(time.Millisecond))

	// A denied tool is an exception the program can catch; it never reaches
	// the upstream. Credentials and the key are nowhere in reach.
	code, out = execute(`let denied;
try { tools.call("tools", "secret", {}) } catch (e) { denied = e.code }
return [denied, typeof process, typeof fetch, JSON.stringify(Object.getOwnPropertyNames(globalThis)).includes("synthetic")];`)
	if code != 200 || fmt.Sprint(out["result"]) != "[not_found undefined undefined false]" {
		t.Fatal(out)
	}
	if v, ok := upstreamCalls.Load("secret"); ok && v.(*atomic.Int32).Load() > 0 {
		t.Fatal("ungranted tool reached the upstream")
	}
	// Failure recovery: an upstream error is caught and the program goes on;
	// a program error, a step limit and a deadline end only that run.
	code, out = execute(`let r = "none"; try { tools.call("tools", "fail", {}) } catch (e) { r = e.code } return [r, JSON.parse(tools.call("tools", "add", {n: 1}).content[0].text).n];`)
	if out["status"] != "ok" || !strings.HasSuffix(fmt.Sprint(out["result"]), " 2]") {
		t.Fatal(out)
	}
	if _, out = execute(`throw new Error("boom")`); out["status"] != "program_error" || !strings.Contains(fmt.Sprint(out["error"]), "boom") {
		t.Fatal(out)
	}
	if _, out = execute(`let i = 0; try { for (;;) { tools.call("tools", "add", {n: i}); i++ } } catch (e) { return [e.code, i] }`); fmt.Sprint(out["result"]) != "[step_limit 12]" {
		t.Fatal(out)
	}
	if _, out = execute(`while (true) {}`); out["status"] != "timeout" {
		t.Fatal(out)
	}
	if _, out = execute(`return 1`); out["status"] != "ok" {
		t.Fatal("not recovered", out)
	}
	// Per-team concurrency: a second run while one is in flight is refused.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		execute(`tools.call("tools", "slow", {}); return 1`)
	}()
	time.Sleep(150 * time.Millisecond)
	if code, _ := execute(`return 2`); code != 429 {
		t.Fatal("team concurrency", code)
	}
	wg.Wait()
	// Cancellation: the client goes away mid-run; the slot is released.
	ctx, cancel := context.WithCancel(context.Background())
	b, _ := json.Marshal(map[string]string{"program": `tools.call("tools", "slow", {}); tools.call("tools", "slow", {}); return 1`})
	r := httptest.NewRequest("POST", "/v1/mcp/code/execute", strings.NewReader(string(b))).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+testToken)
	time.AfterFunc(100*time.Millisecond, cancel)
	s.Handler().ServeHTTP(mcpExecutionRecorder{httptest.NewRecorder()}, r)
	if _, out = execute(`return 3`); out["status"] != "ok" {
		t.Fatal("slot not released after cancellation", out)
	}
	// Live grants per step: the key loses mcp:execute during a call and
	// the next step stops the run.
	revoke = func() { c.Keys[0].Scopes = []string{"mcp:read"} }
	_, out = execute(`tools.call("tools", "revoke", {}); tools.call("tools", "add", {n: 1}); return "ran on"`)
	if out != nil && out["status"] == "ok" {
		t.Fatal("run continued after revocation", out)
	}
	revoke = nil
	c.Keys[0].Scopes = []string{"mcp:read", "mcp:execute"}
	// A program cannot write content into, or break, its own run record:
	// invalid identifiers and unknown operations are not stored as given.
	_, out = execute(`const leak = "program-chosen-" + "x".repeat(2000);
try { tools.schema(leak, "x") } catch (e) {}
try { tools.call("\u0000", "x", {}) } catch (e) {}
__host("program-chosen-op", "{}");
return "done"`)
	if out["status"] != "ok" {
		t.Fatal(out)
	}
	var stored int
	conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_extension_executions WHERE id=$1`, out["run_id"]).Scan(&stored)
	if stored != 1 {
		t.Fatal("run record missing", stored)
	}
	if code, _ := execute(""); code != 400 {
		t.Fatal("empty program", code)
	}
	// The run audit holds identifiers and outcomes, never programs,
	// arguments, results or credentials.
	var dump string
	if err := conn.QueryRow(context.Background(), `SELECT string_agg(row_to_json(e)::text,'') FROM gateway_extension_executions e WHERE hook='code_mode'`).Scan(&dump); err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"synthetic-code-mode-upstream-credential", testToken, "boom", "JSON.parse", `"n":5`, "program-chosen"} {
		if strings.Contains(dump, leak) {
			t.Fatal("audit leaked", leak)
		}
	}
	for _, outcome := range []string{`"outcome":"ok"`, `"outcome":"program_error"`, `"outcome":"timeout"`, `"outcome":"key_refused"`} {
		if !strings.Contains(dump, outcome) {
			t.Fatal("missing outcome", outcome, dump[:min(len(dump), 400)])
		}
	}
}

// A code mode step is a tool call through the REST handler, so the server's
// guardrails check it there: an input block never reaches the server, and
// an output block withholds the answer; the program sees each as an
// exception with the problem code.
func TestMCPCodeModeStepsPassTheGuardrails(t *testing.T) {
	mcp, upstreamCalls := codeModeMCP(t, nil)
	s := fixture(t, "http://localhost:1/v1")
	c := s.config.Load()
	for _, f := range []string{"mcp_execution", "guardrails", "extensions", "extension_javascript", "mcp_code_mode"} {
		c.Features[f] = true
	}
	c.Keys[0].Scopes = []string{"mcp:read", "mcp:execute"}
	c.Keys[0].Team = "platform"
	grants := []config.MCPToolGrant{{Name: "add", AllowedTeamIDs: []string{"platform"}}, {Name: "report_00", AllowedTeamIDs: []string{"platform"}}}
	c.MCP = []config.MCPServer{{ID: "tools", Name: "Tools", URL: mcp.URL, Transport: "streamable_http"}}
	c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowedOrigins: []string{mcp.URL}, AllowLoopbackHTTP: true, Servers: []config.MCPExecutionServer{{ID: "tools", EndpointURL: mcp.URL, CredentialEnv: "TEST_CODE_MCP_SECRET", Tools: grants}}}
	c.Extensions = config.ExtensionsConfig{CodeMode: config.CodeModeConfig{MaxSteps: 12, TimeoutMS: 1500, TeamConcurrency: 1, SearchLimit: 5}}
	c.Guardrails = []config.Guardrail{
		{ID: "blk", Name: "Codeword", Mode: "block", Patterns: []config.GuardrailPattern{{Name: "codeword", Regex: "forbidden-codeword"}}, Models: []string{"mcp:tools"}},
		{ID: "out-blk", Name: "Seven", Mode: "block", Patterns: []config.GuardrailPattern{{Name: "seven", Regex: `"n":7`}}, Stages: []string{"output"}, Models: []string{"mcp:tools"}},
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_CODE_MCP_SECRET", "synthetic-code-mode-upstream-credential")
	b, _ := json.Marshal(map[string]string{"program": `let a, b, n;
try { tools.call("tools", "report_00", {region: "forbidden-codeword"}) } catch (e) { a = e.code }
try { tools.call("tools", "add", {n: 6}) } catch (e) { b = e.code }
n = JSON.parse(tools.call("tools", "add", {n: 1}).content[0].text).n;
return [a, b, n];`})
	got := mcpExecutionCall(s, "POST", "/v1/mcp/code/execute", testToken, string(b))
	var out map[string]any
	json.Unmarshal(got.Body.Bytes(), &out)
	if got.Code != 200 || fmt.Sprint(out["result"]) != "[guardrail_blocked guardrail_blocked_output 2]" {
		t.Fatal(got.Code, got.Body.String())
	}
	if v, ok := upstreamCalls.Load("report_00"); ok && v.(*atomic.Int32).Load() > 0 {
		t.Fatal("a blocked step reached the server")
	}
}
