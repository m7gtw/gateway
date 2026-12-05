package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// The summarizer reads the conversation as the main alias's input
// guardrails left it: a masked email never reaches its provider.
func TestContextOverflowSummaryAfterInputGuardrails(t *testing.T) {
	lab := newOverflowLab(t, &config.ContextOverflowPolicy{SummarizeModel: "summ", SummaryMaxTokens: 64}, 250)
	c := lab.s.config.Load()
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{{ID: "pii-in", Name: "PII in", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"input"}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	conversation := fruitConversation(6)
	conversation[1].(map[string]any)["content"] = "my mail is john.doe@example.org " + conversation[1].(map[string]any)["content"].(string)
	w := lab.chat(t, "/v1/chat/completions", map[string]any{"model": "public", "messages": conversation})
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get(contextOverflowHeader), "summarized") {
		t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
	}
	lab.mu.Lock()
	defer lab.mu.Unlock()
	for _, sent := range lab.sent {
		if b, _ := json.Marshal(sent); strings.Contains(string(b), "john.doe") {
			t.Fatalf("unmasked text reached a provider: %s", b)
		}
	}
}
