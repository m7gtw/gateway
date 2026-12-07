package mcpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/testwait"
)

const fakeCredential = "mcp-upstream-test-credential"

func testMCPClient(t *testing.T, handler http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(handler)
	httpClient, e := NewHTTPClient(server.URL, NetworkPolicy{AllowedOrigins: []string{server.URL}, AllowLoopbackHTTP: true})
	if e != nil {
		server.Close()
		t.Fatal(e)
	}
	client := New(server.URL, fakeCredential, httpClient, http.Header{"X-Request-Id": []string{"request-mcp"}, "Traceparent": []string{"00-11111111111111111111111111111111-2222222222222222-01"}})
	t.Cleanup(func() { client.Close(context.Background()); server.Close() })
	return client, server
}
func rpcResponse(w http.ResponseWriter, id int, result any, sse bool) {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	if sse {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, ": keepalive\r\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{}}\r\n\r\ndata: %s\r\n\r\n", body)
	} else {
		w.Header().Set("Content-Type", "application/json")
		w.Write(body)
	}
}
func TestClientInitializePaginatedSchemaCheckedCallAndSession(t *testing.T) {
	var mu sync.Mutex
	methods := []string{}
	calls := 0
	deletes := 0
	c, _ := testMCPClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+fakeCredential || r.Header.Get("X-Request-Id") != "request-mcp" || r.Header.Get("traceparent") == "" {
			t.Error("credential/correlation headers")
		}
		if r.Method == http.MethodDelete {
			deletes++
			w.WriteHeader(204)
			return
		}
		var request struct {
			ID     int                        `json:"id"`
			Method string                     `json:"method"`
			Params map[string]json.RawMessage `json:"params"`
		}
		if json.NewDecoder(r.Body).Decode(&request) != nil {
			t.Error("JSON")
		}
		methods = append(methods, request.Method)
		if request.Method != "initialize" && (r.Header.Get("Mcp-Session-Id") != "session-one" || r.Header.Get("MCP-Protocol-Version") != ProtocolVersion) {
			t.Error("missing protocol/session binding")
		}
		switch request.Method {
		case "initialize":
			if r.Header.Get("MCP-Protocol-Version") != "" {
				t.Error("version before initialize")
			}
			w.Header().Set("Mcp-Session-Id", "session-one")
			rpcResponse(w, request.ID, map[string]any{"protocolVersion": ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}}}, false)
		case "notifications/initialized":
			w.WriteHeader(202)
		case "tools/list":
			if request.Params["cursor"] == nil {
				rpcResponse(w, request.ID, map[string]any{"tools": []any{map[string]any{"name": "unsupported", "inputSchema": map[string]any{"type": "object", "$ref": "https://attacker.invalid"}}}, "nextCursor": "second"}, true)
			} else {
				rpcResponse(w, request.ID, map[string]any{"tools": []any{map[string]any{"name": "lookup", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}, "required": []string{"city"}, "additionalProperties": false}}}}, true)
			}
		case "tools/call":
			calls++
			if string(request.Params["name"]) != `"lookup"` || string(request.Params["arguments"]) != `{"city":"SP"}` {
				t.Error("call payload")
			}
			rpcResponse(w, request.ID, map[string]any{"content": []any{map[string]any{"type": "text", "text": "sunny"}}, "isError": false}, true)
		default:
			t.Error(request.Method)
		}
	})
	if e := c.Initialize(context.Background()); e != nil {
		t.Fatal(e)
	}
	tools, e := c.Tools(context.Background())
	if e != nil || len(tools) != 1 {
		t.Fatal(tools, e)
	}
	if _, e = c.Call(context.Background(), tools[0], json.RawMessage(`{}`)); e == nil {
		t.Fatal("invalid args sent")
	}
	result, e := c.Call(context.Background(), tools[0], json.RawMessage(`{"city":"SP"}`))
	if e != nil || !strings.Contains(string(result), "sunny") {
		t.Fatal(string(result), e)
	}
	c.Close(context.Background())
	c.session = "" // cleanup above should not send DELETE twice.
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 || deletes != 1 || !reflect.DeepEqual(methods, []string{"initialize", "notifications/initialized", "tools/list", "tools/list", "tools/call"}) {
		t.Fatal(methods, calls, deletes)
	}
}
func TestClientRefusesRedirectWithoutCredentialOrPayloadLeak(t *testing.T) {
	var leaked atomic.Int32
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked.Add(1) }))
	defer trap.Close()
	c, _ := testMCPClient(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, trap.URL, 307) })
	if e := c.Initialize(context.Background()); e == nil {
		t.Fatal("redirect accepted")
	}
	if leaked.Load() != 0 {
		t.Fatal("redirect followed")
	}
}
func TestClientRejectsWrongVersionResponseShapeAndSecretEcho(t *testing.T) {
	for _, variant := range []string{"version", "request", "wrongid", "oversize", "secret", "cursor"} {
		t.Run(variant, func(t *testing.T) {
			c, _ := testMCPClient(t, func(w http.ResponseWriter, r *http.Request) {
				var q struct {
					ID     int    `json:"id"`
					Method string `json:"method"`
				}
				json.NewDecoder(r.Body).Decode(&q)
				if q.Method == "notifications/initialized" {
					w.WriteHeader(202)
					return
				}
				if q.Method == "initialize" {
					version := ProtocolVersion
					if variant == "version" {
						version = "2026-07-28"
					}
					rpcResponse(w, q.ID, map[string]any{"protocolVersion": version, "capabilities": map[string]any{"tools": map[string]any{}}}, false)
					return
				}
				switch variant {
				case "request":
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\"id\":100,\"method\":\"sampling/createMessage\"}\n\n")
				case "wrongid":
					rpcResponse(w, 999, map[string]any{"tools": []any{}}, false)
				case "oversize":
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, strings.Repeat(" ", maxResponse+1))
				case "secret":
					rpcResponse(w, q.ID, map[string]any{"tools": []any{}, "private": fakeCredential}, false)
				case "cursor":
					rpcResponse(w, q.ID, map[string]any{"tools": []any{}, "nextCursor": "repeat"}, false)
				}
			})
			e := c.Initialize(context.Background())
			if variant == "version" {
				if e == nil {
					t.Fatal("wrong version accepted")
				}
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			if _, e = c.Tools(context.Background()); e == nil {
				t.Fatal("bad upstream accepted")
			}
		})
	}
}
func TestClientCancellationIsBoundedNoRetryAndDeletesSession(t *testing.T) {
	started := make(chan struct{})
	cancelled := make(chan struct{}, 1)
	deleted := make(chan struct{}, 1)
	var callCount atomic.Int32
	c, _ := testMCPClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleted <- struct{}{}
			w.WriteHeader(204)
			return
		}
		var q struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		json.NewDecoder(r.Body).Decode(&q)
		switch q.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "cancel-session")
			rpcResponse(w, q.ID, map[string]any{"protocolVersion": ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}}}, false)
		case "notifications/initialized":
			w.WriteHeader(202)
		case "tools/list":
			rpcResponse(w, q.ID, map[string]any{"tools": []any{map[string]any{"name": "slow", "inputSchema": map[string]any{"type": "object"}}}}, false)
		case "tools/call":
			callCount.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			close(started)
			testwait.Gone(t, r)
		case "notifications/cancelled":
			cancelled <- struct{}{}
			w.WriteHeader(202)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	if e := c.Initialize(ctx); e != nil {
		t.Fatal(e)
	}
	tools, e := c.Tools(ctx)
	if e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() { _, e := c.Call(ctx, tools[0], json.RawMessage(`{}`)); done <- e }()
	<-started
	cancel()
	select {
	case e := <-done:
		if e == nil {
			t.Fatal("canceled call succeeded")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancel blocked")
	}
	c.Close(ctx)
	c.session = ""
	select {
	case <-cancelled:
	default:
		t.Fatal("missing cancellation notification")
	}
	select {
	case <-deleted:
	default:
		t.Fatal("missing session DELETE")
	}
	if callCount.Load() != 1 {
		t.Fatal("retried side effect")
	}
}
