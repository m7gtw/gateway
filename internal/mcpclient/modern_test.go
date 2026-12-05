package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// fakeModern is a local 2026-07-28 server: stateless, per-request _meta,
// server/discover, mirrored headers checked against the body.
type fakeModern struct {
	mu        sync.Mutex
	t         *testing.T
	methods   []string
	sessions  int
	deletes   int
	params    http.Header
	supported []string
	result    map[string]any
	tools     []any
}

func (f *fakeModern) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method == http.MethodDelete {
		f.deletes++
		w.WriteHeader(405)
		return
	}
	if r.Header.Get("Mcp-Session-Id") != "" {
		f.sessions++
	}
	var req struct {
		JSONRPC string         `json:"jsonrpc"`
		ID      any            `json:"id"`
		Method  string         `json:"method"`
		Params  map[string]any `json:"params"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil {
		w.WriteHeader(400)
		return
	}
	f.methods = append(f.methods, req.Method)
	if req.ID == nil {
		w.WriteHeader(202)
		return
	}
	reply := func(status int, body map[string]any) {
		body["jsonrpc"] = "2.0"
		body["id"] = req.ID
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	meta, _ := req.Params["_meta"].(map[string]any)
	version, _ := meta["io.modelcontextprotocol/protocolVersion"].(string)
	if version == "" || meta["io.modelcontextprotocol/clientCapabilities"] == nil {
		reply(400, map[string]any{"error": map[string]any{"code": -32602, "message": "missing _meta"}})
		return
	}
	if r.Header.Get("MCP-Protocol-Version") != version || r.Header.Get("Mcp-Method") != req.Method {
		reply(400, map[string]any{"error": map[string]any{"code": CodeHeaderMismatch, "message": "header mismatch"}})
		return
	}
	supported := f.supported
	if supported == nil {
		supported = []string{ProtocolModern}
	}
	ok := false
	for _, v := range supported {
		ok = ok || v == version
	}
	if !ok {
		reply(400, map[string]any{"error": map[string]any{"code": CodeUnsupportedProtocolVersion, "message": "Unsupported protocol version", "data": map[string]any{"supported": supported, "requested": version}}})
		return
	}
	switch req.Method {
	case "server/discover":
		reply(200, map[string]any{"result": map[string]any{"resultType": "complete", "supportedVersions": supported, "capabilities": map[string]any{"tools": map[string]any{}}, "ttlMs": 0, "cacheScope": "private"}})
	case "tools/list":
		reply(200, map[string]any{"result": map[string]any{"resultType": "complete", "tools": f.tools, "ttlMs": 60000, "cacheScope": "private"}})
	case "tools/call":
		if r.Header.Get("Mcp-Name") != EncodeHeaderValue(req.Params["name"].(string)) {
			reply(400, map[string]any{"error": map[string]any{"code": CodeHeaderMismatch, "message": "name"}})
			return
		}
		f.params = http.Header{}
		for name, values := range r.Header {
			if strings.HasPrefix(name, "Mcp-Param-") {
				f.params[name] = values
			}
		}
		result := f.result
		if result == nil {
			result = map[string]any{"resultType": "complete", "content": []any{map[string]any{"type": "text", "text": "ok"}}}
		}
		reply(200, map[string]any{"result": result})
	default:
		reply(404, map[string]any{"error": map[string]any{"code": -32601, "message": "Method not found"}})
	}
}

var headerTool = map[string]any{"name": "query", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{
	"region": map[string]any{"type": "string", "x-mcp-header": "Region"},
	"limit":  map[string]any{"type": "integer", "x-mcp-header": "Limit"},
	"opts":   map[string]any{"type": "object", "properties": map[string]any{"dry": map[string]any{"type": "boolean", "x-mcp-header": "Dry"}}},
	"sql":    map[string]any{"type": "string"},
}, "required": []string{"sql"}}}

func TestModernClientIsStatelessAndMirrorsHeaders(t *testing.T) {
	f := &fakeModern{t: t, tools: []any{
		headerTool,
		// A header on a number, inside items, or duplicated excludes the tool.
		map[string]any{"name": "bad_number", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "number", "x-mcp-header": "N"}}}},
		map[string]any{"name": "bad_items", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"a": map[string]any{"type": "array", "items": map[string]any{"type": "string", "x-mcp-header": "A"}}}}},
		map[string]any{"name": "bad_dup", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"a": map[string]any{"type": "string", "x-mcp-header": "Same"}, "b": map[string]any{"type": "string", "x-mcp-header": "same"}}}},
	}}
	c, _ := testMCPClient(t, f.handler)
	c.SetMode(ModeModern)
	ctx := context.Background()
	if err := c.Initialize(ctx); err != nil || c.Negotiated() != ProtocolModern || c.Fallback() != "" {
		t.Fatal(err, c.Negotiated(), c.Fallback())
	}
	tools, err := c.Tools(ctx)
	if err != nil || len(tools) != 1 || tools[0].Name != "query" || len(c.Unsupported()) != 3 {
		t.Fatal(tools, c.Unsupported(), err)
	}
	if _, err := c.Call(ctx, tools[0], json.RawMessage(`{"sql":"x","region":"Hello, 世界","limit":42,"opts":{"dry":true}}`)); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	got := f.params
	f.mu.Unlock()
	if got.Get("Mcp-Param-Region") != "=?base64?SGVsbG8sIOS4lueVjA==?=" || got.Get("Mcp-Param-Limit") != "42" || got.Get("Mcp-Param-Dry") != "true" {
		t.Fatal(got)
	}
	if err := ValidateParamHeaders(tools[0], json.RawMessage(`{"sql":"x","region":"Hello, 世界","limit":42.0,"opts":{"dry":true}}`), got); err != nil {
		t.Fatal("numeric comparison", err)
	}
	// Absent value omits the header; an integer beyond 2^53-1 is refused before sending.
	if _, err := c.Call(ctx, tools[0], json.RawMessage(`{"sql":"x"}`)); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	if len(f.params) != 0 {
		t.Fatal(f.params)
	}
	f.mu.Unlock()
	if _, err := c.Call(ctx, tools[0], json.RawMessage(`{"sql":"x","limit":9007199254740993}`)); !errors.Is(err, ErrArguments) {
		t.Fatal(err)
	}
	c.Close(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sessions != 0 || f.deletes != 0 || strings.Join(f.methods, ",") != "server/discover,tools/list,tools/call,tools/call" {
		t.Fatal(f.sessions, f.deletes, f.methods)
	}
}

func TestModernClientResultTypes(t *testing.T) {
	for _, tc := range []struct {
		result map[string]any
		want   error
	}{
		{map[string]any{"content": []any{}}, nil}, // absent resultType is complete
		{map[string]any{"resultType": "input_required", "inputRequests": map[string]any{}}, ErrInputRequired},
		{map[string]any{"resultType": "surprise", "content": []any{}}, ErrProtocol},
	} {
		f := &fakeModern{t: t, tools: []any{map[string]any{"name": "t", "inputSchema": map[string]any{"type": "object"}}}, result: tc.result}
		c, _ := testMCPClient(t, f.handler)
		c.SetMode(ModeModern)
		ctx := context.Background()
		if err := c.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		tools, _ := c.Tools(ctx)
		_, err := c.Call(ctx, tools[0], json.RawMessage(`{}`))
		if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
			t.Fatal(tc.result, err)
		}
	}
}

// legacyServer answers like a 2025-11-25 server: a request without a
// session is a 400 that is not a modern JSON-RPC error.
func legacyServer(t *testing.T, methods *[]string, mu *sync.Mutex) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodDelete {
			w.WriteHeader(204)
			return
		}
		var req struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		*methods = append(*methods, req.Method)
		switch {
		case req.Method == "initialize":
			w.Header().Set("Mcp-Session-Id", "legacy-1")
			rpcResponse(w, req.ID, map[string]any{"protocolVersion": ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}}}, false)
		case r.Header.Get("Mcp-Session-Id") == "":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			w.Write([]byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32000,"message":"Bad Request: No valid session ID provided"}}`))
		case req.Method == "notifications/initialized":
			w.WriteHeader(202)
		case req.Method == "tools/list":
			rpcResponse(w, req.ID, map[string]any{"tools": []any{}}, false)
		}
	}
}

func TestAutoFallsBackOnlyForLegacyServersAndSaysSo(t *testing.T) {
	var mu sync.Mutex
	methods := []string{}
	c, _ := testMCPClient(t, legacyServer(t, &methods, &mu))
	c.SetMode(ModeAuto)
	ctx := context.Background()
	if err := c.Initialize(ctx); err != nil || c.Negotiated() != ProtocolVersion || c.Fallback() != "legacy_server" {
		t.Fatal(err, c.Negotiated(), c.Fallback())
	}
	if _, err := c.Tools(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if strings.Join(methods, ",") != "server/discover,initialize,notifications/initialized,tools/list" {
		t.Fatal(methods)
	}
	mu.Unlock()

	// Pinned to 2026-07-28, the same server is refused, never downgraded.
	methods = methods[:0]
	pinned, _ := testMCPClient(t, legacyServer(t, &methods, &mu))
	pinned.SetMode(ModeModern)
	if err := pinned.Initialize(ctx); !errors.Is(err, ErrVersion) || pinned.Negotiated() != "" {
		t.Fatal(err, pinned.Negotiated())
	}
	mu.Lock()
	if strings.Join(methods, ",") != "server/discover" {
		t.Fatal("pinned mode fell back", methods)
	}
	mu.Unlock()
}

func TestModernServerVersionListDecidesWithoutSilentDowngrade(t *testing.T) {
	ctx := context.Background()
	// A modern server listing only an unknown future version: no common version.
	f := &fakeModern{t: t, supported: []string{"2099-01-01"}}
	c, _ := testMCPClient(t, f.handler)
	c.SetMode(ModeAuto)
	if err := c.Initialize(ctx); !errors.Is(err, ErrVersion) {
		t.Fatal(err)
	}
	// A modern server whose only common version is 2025-11-25: auto uses
	// it and reports the advertised fallback; pinned mode refuses.
	var mu sync.Mutex
	methods := []string{}
	legacy := legacyServer(t, &methods, &mu)
	dual := func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Mcp-Method") == "server/discover" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			w.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32022,"message":"Unsupported protocol version","data":{"supported":["2025-11-25"],"requested":"2026-07-28"}}}`))
			return
		}
		legacy(w, r)
	}
	auto, _ := testMCPClient(t, dual)
	auto.SetMode(ModeAuto)
	if err := auto.Initialize(ctx); err != nil || auto.Negotiated() != ProtocolVersion || auto.Fallback() != "server_advertised" {
		t.Fatal(err, auto.Negotiated(), auto.Fallback())
	}
	pinned, _ := testMCPClient(t, dual)
	pinned.SetMode(ModeModern)
	if err := pinned.Initialize(ctx); !errors.Is(err, ErrVersion) {
		t.Fatal(err)
	}
	// A modern HeaderMismatch is a modern server: never a fallback.
	mismatch, _ := testMCPClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32020,"message":"Header mismatch"}}`))
	})
	mismatch.SetMode(ModeAuto)
	if err := mismatch.Initialize(ctx); !errors.Is(err, ErrProtocol) || errors.Is(err, ErrVersion) || mismatch.Fallback() != "" {
		t.Fatal(err, mismatch.Fallback())
	}
	// A refused credential never falls back either.
	refused, _ := testMCPClient(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) })
	refused.SetMode(ModeAuto)
	if err := refused.Initialize(ctx); !errors.Is(err, ErrUnauthorized) || refused.Fallback() != "" {
		t.Fatal(err)
	}
}

func TestHeaderValueEncoding(t *testing.T) {
	for in, want := range map[string]string{
		"us-west1":           "us-west1",
		"Hello, 世界":          "=?base64?SGVsbG8sIOS4lueVjA==?=",
		" padded ":           "=?base64?IHBhZGRlZCA=?=",
		"line1\nline2":       "=?base64?bGluZTEKbGluZTI=?=",
		"=?base64?literal?=": "=?base64?PT9iYXNlNjQ/bGl0ZXJhbD89?=",
	} {
		if got := EncodeHeaderValue(in); got != want {
			t.Fatal(in, got)
		}
		if back, ok := DecodeHeaderValue(want); !ok || back != in {
			t.Fatal(want, back)
		}
	}
	if _, ok := DecodeHeaderValue("=?base64?***?="); ok {
		t.Fatal("malformed sentinel accepted")
	}
}

func TestAuthorizationResponseIssuer(t *testing.T) {
	as := AuthServer{Issuer: "https://as.example"}
	if !ValidResponseIssuer(as, as.Issuer, "") || !ValidResponseIssuer(as, as.Issuer, "https://as.example") {
		t.Fatal("matching or absent iss refused")
	}
	if ValidResponseIssuer(as, as.Issuer, "https://attacker.example") {
		t.Fatal("mix-up accepted")
	}
	as.IssParameter = true
	if ValidResponseIssuer(as, as.Issuer, "") {
		t.Fatal("missing iss accepted although advertised")
	}
}

// Regressions: a stateless legacy server answering over SSE still gets the
// auto fallback; a -32022 that lists 2026-07-28 is refused; Mcp-Param
// integers must be canonical decimals.
func TestModernRegressions(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	methods := []string{}
	legacy := legacyServer(t, &methods, &mu)
	sse, _ := testMCPClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Mcp-Method") == "server/discover" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Write([]byte("event: message\r\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"error\":{\"code\":-32601,\"message\":\"Method not found\"}}\r\n\r\n"))
			return
		}
		legacy(w, r)
	})
	sse.SetMode(ModeAuto)
	if err := sse.Initialize(ctx); err != nil || sse.Negotiated() != ProtocolVersion || sse.Fallback() != "legacy_server" {
		t.Fatal(err, sse.Negotiated(), sse.Fallback())
	}
	odd, _ := testMCPClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32022,"message":"Unsupported","data":{"supported":["2026-07-28","2025-11-25"]}}}`))
	})
	odd.SetMode(ModeAuto)
	if err := odd.Initialize(ctx); !errors.Is(err, ErrProtocol) || odd.Fallback() != "" {
		t.Fatal("self-contradicting -32022", err, odd.Fallback())
	}
	f := &fakeModern{t: t, tools: []any{headerTool}}
	c, _ := testMCPClient(t, f.handler)
	c.SetMode(ModeModern)
	if err := c.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	tools, _ := c.Tools(ctx)
	args := json.RawMessage(`{"sql":"x","limit":16}`)
	for _, v := range []string{"0x10", "16.0", "1.6e1", "016", "+16"} {
		if ValidateParamHeaders(tools[0], args, http.Header{"Mcp-Param-Limit": []string{v}}) == nil {
			t.Fatal("non-canonical integer accepted", v)
		}
	}
	if err := ValidateParamHeaders(tools[0], args, http.Header{"Mcp-Param-Limit": []string{"16"}}); err != nil {
		t.Fatal(err)
	}
}
