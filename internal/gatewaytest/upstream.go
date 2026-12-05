package gatewaytest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// FakeModelAndJudge is a provider that answers chat calls. Judge calls (with response_format)
// score 1 when the answer contains "Paris", else 0; the first judge reply
// is invalid JSON once, to exercise the retry. Task calls echo the user text
// prefixed by the target model, so two models give different answers.
func FakeModelAndJudge(t *testing.T, calls *atomic.Int32) *httptest.Server {
	var badOnce atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Model          string           `json:"model"`
			Messages       []map[string]any `json:"messages"`
			ResponseFormat json.RawMessage  `json:"response_format"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		calls.Add(1)
		if len(in.ResponseFormat) > 0 {
			JudgeSeen.Store(in.Messages)
		}
		last := TextOf(in.Messages[len(in.Messages)-1]["content"])
		content := ""
		if len(in.ResponseFormat) > 0 {
			if badOnce.CompareAndSwap(false, true) {
				content = "I think it is fine"
			} else if strings.Contains(last, "Paris") {
				content = `{"explanation":"mentions Paris","score":1}`
			} else {
				content = `{"explanation":"wrong city","score":0}`
			}
		} else if in.Model == "good-model" {
			content = "The answer is Paris. " + last
		} else {
			content = "The answer is Lyon. " + last
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"id": "x", "object": "chat.completion", "choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": content}}}, "usage": map[string]int{"prompt_tokens": 5, "completion_tokens": 3}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// JudgeSeen holds the messages of the last judge call the fake model saw.
var JudgeSeen atomic.Value

// TextOf is the text of a message content: a string, or its text parts.
func TextOf(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	var b strings.Builder
	parts, _ := content.([]any)
	for _, p := range parts {
		if m, ok := p.(map[string]any); ok && m["type"] == "text" {
			b.WriteString(m["text"].(string))
		}
	}
	return b.String()
}
