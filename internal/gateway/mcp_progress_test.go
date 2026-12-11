package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// progressIngressFixture points the ingress fixture's server at an upstream
// that streams two progress notifications before each tools/call result.
func progressIngressFixture(t *testing.T) (*Server, *string) {
	t.Helper()
	s := ingressFixture(t)
	seen := new(string)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(204)
			return
		}
		var q struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Meta map[string]any `json:"_meta"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		var result any
		switch q.Method {
		case "notifications/initialized":
			w.WriteHeader(202)
			return
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "private-mcp-session")
			result = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "lookup", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}}}}}
		case "tools/call":
			token, _ := q.Params.Meta["progressToken"].(string)
			*seen = token
			w.Header().Set("Content-Type", "text/event-stream")
			if token != "" {
				for i := 1; i <= 2; i++ {
					fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"progressToken\":%q,\"progress\":%d,\"total\":2,\"message\":\"part %d\"}}\n\n", token, i, i)
				}
			}
			fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"synthetic-private-tool-result\"}]}}\n\n", q.ID)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
	}))
	t.Cleanup(upstream.Close)
	c := s.config.Load()
	c.MCP[0].URL = upstream.URL
	c.MCPExecution.AllowedOrigins = []string{upstream.URL}
	c.MCPExecution.Servers[0].EndpointURL = upstream.URL
	return s, seen
}

type sseMessage struct {
	Method string          `json:"method"`
	ID     json.RawMessage `json:"id"`
	Params struct {
		Token    json.RawMessage `json:"progressToken"`
		Progress float64         `json:"progress"`
		Total    float64         `json:"total"`
		Message  string          `json:"message"`
	} `json:"params"`
	Result json.RawMessage `json:"result"`
}

func readSSEMessages(t *testing.T, body string) []sseMessage {
	t.Helper()
	var out []sseMessage
	for _, line := range strings.Split(body, "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var m sseMessage
		if err := json.Unmarshal([]byte(data), &m); err != nil {
			t.Fatal(data)
		}
		out = append(out, m)
	}
	return out
}

func TestMCPProgressRelayPostgres(t *testing.T) {
	s, seen := progressIngressFixture(t)
	ctx := context.Background()
	call := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"lookup","arguments":{"city":"Lisbon"},"_meta":{"progressToken":"caller-7"}}}`

	// Flag off: the token is not forwarded and the answer is plain JSON.
	session := initSession(t, s, testToken)
	w := rpcCall(s, ctx, "POST", ingressPath, testToken, session, call)
	if reply := decodeRPC(t, w); reply.Error != nil || *seen != "" || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatal(w.Header(), w.Body.String(), *seen)
	}

	s.config.Load().Features["mcp_progress_relay"] = true
	w = rpcCall(s, ctx, "POST", ingressPath, testToken, session, call)
	if w.Code != 200 || w.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatal(w.Code, w.Header(), w.Body.String())
	}
	if !strings.HasPrefix(*seen, "m7gtw-progress-") {
		t.Fatalf("upstream got the caller's token or none: %q", *seen)
	}
	msgs := readSSEMessages(t, w.Body.String())
	if len(msgs) != 3 {
		t.Fatal(w.Body.String())
	}
	for i, m := range msgs[:2] {
		if m.Method != "notifications/progress" || string(m.Params.Token) != `"caller-7"` || m.Params.Progress != float64(i+1) || m.Params.Total != 2 || m.Params.Message != fmt.Sprintf("part %d", i+1) {
			t.Fatalf("progress %d: %+v", i, m)
		}
	}
	if string(msgs[2].ID) != "2" || !strings.Contains(string(msgs[2].Result), "synthetic-private-tool-result") {
		t.Fatalf("result: %+v", msgs[2])
	}

	// Under an enforcing output guardrail a progress message cannot be held
	// for it: the progress flows without its message; the result is checked.
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{{ID: "out", Name: "Out", Mode: "mask", Patterns: []config.GuardrailPattern{{Name: "secretword", Regex: "private"}}, Stages: []string{"output"}, Models: []string{"mcp:internal"}}}
	w = rpcCall(s, ctx, "POST", ingressPath, testToken, session, call)
	guarded := readSSEMessages(t, w.Body.String())
	if len(guarded) != 3 || guarded[0].Params.Progress != 1 || guarded[0].Params.Message != "" || guarded[1].Params.Message != "" || !strings.Contains(string(guarded[2].Result), "synthetic-[REDACTED:secretword]-tool-result") {
		t.Fatal(w.Body.String())
	}
	c.Features["guardrails"], c.Guardrails = false, nil

	// An integer token is echoed as an integer.
	w = rpcCall(s, ctx, "POST", ingressPath, testToken, session, strings.Replace(call, `"caller-7"`, `42`, 1))
	if msgs := readSSEMessages(t, w.Body.String()); len(msgs) != 3 || string(msgs[0].Params.Token) != "42" {
		t.Fatal(w.Body.String())
	}

	// No token, or a client that does not accept a stream: plain JSON.
	plain := strings.Replace(call, `,"_meta":{"progressToken":"caller-7"}`, "", 1)
	w = rpcCall(s, ctx, "POST", ingressPath, testToken, session, plain)
	if reply := decodeRPC(t, w); reply.Error != nil || *seen != "" {
		t.Fatal(w.Body.String(), *seen)
	}
	r := httptest.NewRequest("POST", ingressPath, strings.NewReader(call))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json")
	r.Header.Set("Mcp-Session-Id", session)
	r.Header.Set("MCP-Protocol-Version", "2025-11-25")
	json1 := httptest.NewRecorder()
	s.Handler().ServeHTTP(json1, r)
	if reply := decodeRPC(t, json1); reply.Error != nil || *seen != "" {
		t.Fatal(json1.Body.String(), *seen)
	}

	// A token that is neither a string nor an integer is ignored.
	w = rpcCall(s, ctx, "POST", ingressPath, testToken, session, strings.Replace(call, `"caller-7"`, `{"x":1}`, 1))
	if reply := decodeRPC(t, w); reply.Error != nil || *seen != "" {
		t.Fatal(w.Body.String())
	}
}
