package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// An OpenAI-compatible chat upstream (OpenRouter) receives the
// assistant's reasoning_details as the client sent them, so signed thinking
// is replayed on the next tool-call turn instead of being re-derived.
func TestChatForwardsReasoningDetailsOnAssistantTurns(t *testing.T) {
	var got []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	details := `[{"type":"reasoning.text","text":"checked the weather tool","signature":"sig-abc","format":"anthropic-claude-v1"},{"type":"reasoning.encrypted","data":"opaque","format":"anthropic-claude-v1"}]`
	body := `{"model":"public","messages":[{"role":"user","content":"weather?"},` +
		`{"role":"assistant","content":"","reasoning_details":` + details + `,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"weather","arguments":"{}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":"sunny"}]}`
	if w := call(s, "POST", "/v1/chat/completions", testToken, body); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var sent struct {
		Messages []struct {
			ReasoningDetails json.RawMessage `json:"reasoning_details"`
		} `json:"messages"`
	}
	if json.Unmarshal(got, &sent) != nil || len(sent.Messages) != 3 || !strings.Contains(string(sent.Messages[1].ReasoningDetails), `"signature":"sig-abc"`) || !strings.Contains(string(sent.Messages[1].ReasoningDetails), `"reasoning.encrypted"`) {
		t.Fatalf("upstream body %s", got)
	}
}
