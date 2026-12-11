package mcpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// progressUpstream answers tools/call with an SSE stream of progress
// notifications, then the result. It records the token the call carried.
func progressUpstream(t *testing.T, events func(token string) []string, seen *string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			w.Header().Set("Mcp-Session-Id", "progress-session")
			result = map[string]any{"protocolVersion": ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "slow", "inputSchema": map[string]any{"type": "object"}}}}
		case "tools/call":
			token, _ := q.Params.Meta["progressToken"].(string)
			*seen = token
			w.Header().Set("Content-Type", "text/event-stream")
			for _, e := range events(token) {
				fmt.Fprintf(w, "event: message\ndata: %s\n\n", e)
			}
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"done\"}]}}\n\n", q.ID)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
	}))
}

func TestCallRelaysProgressForItsOwnToken(t *testing.T) {
	var seen string
	note := func(token, rest string) string {
		return `{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"` + token + `"` + rest + `}}`
	}
	up := progressUpstream(t, func(token string) []string {
		return []string{
			note(token, `,"progress":1,"total":4,"message":"step\u0007 one"`),
			note("someone-else", `,"progress":2`),                          // another token
			note(token, `,"progress":1`),                                   // not increasing
			note(token, `,"progress":"2"`),                                 // not a number
			note(token, `,"progress":2,"message":"secret-mcp-credential"`), // leaks the credential
			`{"jsonrpc":"2.0","method":"notifications/message","params":{"level":"info"}}`,
			note(token, `,"progress":3,"total":4`),
		}
	}, &seen)
	defer up.Close()
	c := New(up.URL, "secret-mcp-credential", up.Client(), http.Header{})
	ctx := context.Background()
	if err := c.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	tools, err := c.Tools(ctx)
	if err != nil || len(tools) != 1 {
		t.Fatal(tools, err)
	}
	var got []Progress
	result, err := c.Call(WithProgress(ctx, func(p Progress) { got = append(got, p) }), tools[0], json.RawMessage(`{}`))
	if err != nil || !strings.Contains(string(result), "done") {
		t.Fatal(string(result), err)
	}
	if !strings.HasPrefix(seen, "m7gtw-progress-") {
		t.Fatalf("upstream token %q is not the gateway's own", seen)
	}
	if len(got) != 2 || got[0].Progress != 1 || got[0].Total == nil || *got[0].Total != 4 || got[0].Message != "step  one" || got[1].Progress != 3 {
		t.Fatalf("relayed %+v", got)
	}
	// Without a listener the call asks for no progress at all.
	seen = "unset"
	if _, err := c.Call(ctx, tools[0], json.RawMessage(`{}`)); err != nil || seen != "" {
		t.Fatalf("token %q without a listener, err %v", seen, err)
	}
}

// WithoutProgressMessages keeps the listener and the progress and drops the
// message; without a listener it asks for none.
func TestWithoutProgressMessagesKeepsTheProgress(t *testing.T) {
	var seen string
	up := progressUpstream(t, func(token string) []string {
		return []string{`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"` + token + `","progress":1,"total":2,"message":"found ana@example.com"}}`}
	}, &seen)
	defer up.Close()
	c := New(up.URL, "secret-mcp-credential", up.Client(), http.Header{})
	ctx := context.Background()
	if err := c.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	tools, err := c.Tools(ctx)
	if err != nil || len(tools) != 1 {
		t.Fatal(tools, err)
	}
	var got []Progress
	if _, err := c.Call(WithoutProgressMessages(WithProgress(ctx, func(p Progress) { got = append(got, p) })), tools[0], json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Progress != 1 || got[0].Total == nil || *got[0].Total != 2 || got[0].Message != "" {
		t.Fatalf("relayed %+v", got)
	}
	if WithoutProgressMessages(ctx) != ctx {
		t.Fatal("a context without a listener gained one")
	}
}

func TestProgressRelayIsBounded(t *testing.T) {
	var seen string
	up := progressUpstream(t, func(token string) []string {
		out := make([]string, 0, 300)
		for i := 1; i <= 300; i++ {
			out = append(out, fmt.Sprintf(`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":%q,"progress":%d,"message":%q}}`, token, i, strings.Repeat("x", 2000)))
		}
		return out
	}, &seen)
	defer up.Close()
	c := New(up.URL, "", up.Client(), http.Header{})
	ctx := context.Background()
	if err := c.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	tools, _ := c.Tools(ctx)
	n := 0
	if _, err := c.Call(WithProgress(ctx, func(p Progress) {
		n++
		if len([]rune(p.Message)) > maxProgressMessage {
			t.Fatal("message not bounded")
		}
	}), tools[0], json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if n != maxProgressEvents {
		t.Fatalf("relayed %d, want %d", n, maxProgressEvents)
	}
}
