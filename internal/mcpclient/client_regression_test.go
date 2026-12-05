package mcpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func escapedMCPReview(value string) string {
	var result strings.Builder
	for _, r := range value {
		fmt.Fprintf(&result, `\u%04x`, r)
	}
	return result.String()
}

// Independent regression: scanning raw response bytes misses JSON unicode
// escapes. Duplicate keys must also be rejected before decoded-value scanning,
// because the raw result is forwarded and consumers may disagree on key order.
func TestMCPReviewRejectsEscapedCredentialsAndSessionInPublishedData(t *testing.T) {
	const session = "mcp-review-private-session"
	for _, variant := range []struct{ name, phase, payload string }{
		{"escaped-description", "list", fmt.Sprintf(`{"tools":[{"name":"lookup","description":"%s","inputSchema":{"type":"object"}}]}`, escapedMCPReview(fakeCredential))},
		{"escaped-result", "call", fmt.Sprintf(`{"content":[{"type":"text","text":"%s"}]}`, escapedMCPReview(fakeCredential))},
		{"escaped-key", "call", fmt.Sprintf(`{"content":[],"structuredContent":{"%s":"value"}}`, escapedMCPReview(fakeCredential))},
		{"duplicate-hidden-secret", "call", fmt.Sprintf(`{"content":[{"type":"text","text":"%s","text":"safe"}]}`, escapedMCPReview(fakeCredential))},
		{"session-result", "call", fmt.Sprintf(`{"content":[{"type":"text","text":"%s"}]}`, session)},
		{"escaped-session", "call", fmt.Sprintf(`{"content":[{"type":"text","text":"%s"}]}`, escapedMCPReview(session))},
	} {
		t.Run(variant.name, func(t *testing.T) {
			client, _ := testMCPClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					w.WriteHeader(204)
					return
				}
				var q struct {
					ID     int    `json:"id"`
					Method string `json:"method"`
				}
				if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
					t.Error(err)
					return
				}
				if q.Method == "notifications/initialized" {
					w.WriteHeader(202)
					return
				}
				if q.Method == "initialize" {
					w.Header().Set("Mcp-Session-Id", session)
					rpcResponse(w, q.ID, map[string]any{"protocolVersion": ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}}}, false)
					return
				}
				if q.Method == "tools/list" && variant.phase != "list" {
					rpcResponse(w, q.ID, map[string]any{"tools": []any{map[string]any{"name": "lookup", "inputSchema": map[string]any{"type": "object"}}}}, false)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":%s}`, q.ID, variant.payload)
			})
			if err := client.Initialize(context.Background()); err != nil {
				t.Fatal(err)
			}
			tools, err := client.Tools(context.Background())
			if variant.phase == "list" {
				if err == nil {
					t.Fatal("escaped upstream credential was published in discovery")
				}
				return
			}
			if err != nil || len(tools) != 1 {
				t.Fatalf("baseline discovery=%v %d", err, len(tools))
			}
			result, err := client.Call(context.Background(), tools[0], json.RawMessage(`{}`))
			if err == nil {
				t.Fatalf("private or ambiguous upstream data was published: %s", result)
			}
		})
	}
}

func TestMCPReviewRejectsDuplicateRPCEnvelope(t *testing.T) {
	for _, raw := range []string{
		`{"jsonrpc":"1.0","jsonrpc":"2.0","id":1,"result":{}}`,
		`{"jsonrpc":"2.0","id":999,"id":1,"result":{}}`,
		`{"jsonrpc":"2.0","id":1,"result":{"private":"discarded"},"result":{}}`,
	} {
		if _, _, err := rpcResult([]byte(raw), 1); err == nil {
			t.Fatalf("ambiguous envelope accepted: %s", raw)
		}
	}
}
