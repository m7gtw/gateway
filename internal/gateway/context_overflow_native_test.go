package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Native Messages (an Anthropic target): the oldest turns go, a tool_use
// keeps its tool_result (a user message of results is not a new turn), and
// the top-level system stays.
func TestContextOverflowNativeMessagesKeepsToolPairs(t *testing.T) {
	var mu sync.Mutex
	var sent map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		_ = json.Unmarshal(raw, &sent)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":1}}`)
	}))
	defer upstream.Close()
	s := fixture(t)
	c := s.config.Load()
	c.Features["context_window_check"], c.Features["context_overflow"], c.Features["anthropic_messages"] = true, true, true
	c.Providers = append(c.Providers, config.Provider{ID: "claude", Protocol: "anthropic", BaseURL: upstream.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"})
	c.Models[0].Capabilities = []string{"messages"}
	c.Models[0].Targets = []config.Target{{Provider: "claude", Model: "claude-test", MaxInputTokens: 200}}
	addTestTextPrices(c, "claude", "claude-test")
	c.Models[0].ContextOverflow = &config.ContextOverflowPolicy{Truncate: true}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	filler := strings.Repeat("apples and pears are fruit ", 12)
	messages := []any{}
	for i := range 4 {
		messages = append(messages,
			map[string]any{"role": "user", "content": filler + string(rune('a'+i))},
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "tu" + string(rune('a'+i)), "name": "lookup", "input": map[string]any{"q": "x"}}}},
			// Agent clients append text after the results: still the same turn.
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tu" + string(rune('a'+i)), "content": "found"}, map[string]any{"type": "text", "text": "keep going"}}},
			map[string]any{"role": "assistant", "content": "noted"})
	}
	messages = append(messages, map[string]any{"role": "user", "content": "and bananas?"})
	raw, _ := json.Marshal(map[string]any{"model": "public", "max_tokens": 16, "system": "You answer about fruit.", "messages": messages})
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(string(raw)))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get(contextOverflowHeader), "truncated;dropped=") {
		t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
	}
	mu.Lock()
	defer mu.Unlock()
	got := sent["messages"].([]any)
	if sent["system"] != "You answer about fruit." || len(got) >= len(messages) || got[len(got)-1].(map[string]any)["content"] != "and bananas?" {
		t.Fatalf("sent %v", sent)
	}
	// Every kept tool_use has its tool_result right after it.
	for i, m := range got {
		if blocks, ok := m.(map[string]any)["content"].([]any); ok && blocks[0].(map[string]any)["type"] == "tool_use" {
			next := got[i+1].(map[string]any)["content"].([]any)[0].(map[string]any)
			if next["type"] != "tool_result" || next["tool_use_id"] != blocks[0].(map[string]any)["id"] {
				t.Fatalf("tool pair broken at %d: %v", i, got)
			}
		}
		if i == 0 && m.(map[string]any)["role"] != "user" {
			t.Fatalf("first message %v", m)
		}
	}
}
