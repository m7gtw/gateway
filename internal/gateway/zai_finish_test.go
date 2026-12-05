package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// zaiLab serves a Z.ai-shaped upstream that ends every answer with the
// finish reason the test sets, buffered or streamed.
func zaiLab(t *testing.T, reason string, preset string) *Server {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"glm\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"cut\"},\"finish_reason\":null}]}\n\n")
			fmt.Fprintf(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"glm\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":%q}]}\n\n", reason)
			fmt.Fprint(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"glm\",\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":1,\"total_tokens\":4}}\n\ndata: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "c", "object": "chat.completion", "created": 1, "model": "glm", "choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": "cut"}, "finish_reason": reason}}, "usage": map[string]int{"prompt_tokens": 3, "completion_tokens": 1, "total_tokens": 4}})
	}))
	t.Cleanup(upstream.Close)
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Providers[0].Preset = preset
	c.Features["openai_responses"] = true
	c.Models[0].Capabilities = []string{"chat", "responses"}
	// Translated through Chat Completions, as Z.ai has no Responses API.
	c.Models[0].Targets[0].API = "chat_completions"
	return s
}

func zaiPost(s *Server, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// TestZAIFinishReasonsMapToCanonical: the zai preset turns
// model_context_window_exceeded into length and sensitive into
// content_filter, in a buffered answer and in a stream, and the Responses
// ingress then reports the cut answer as incomplete. Another preset keeps
// the provider's value, and so do values the mapping does not know.
func TestZAIFinishReasonsMapToCanonical(t *testing.T) {
	for reason, want := range map[string]string{"model_context_window_exceeded": "length", "sensitive": "content_filter", "stop": "stop"} {
		s := zaiLab(t, reason, "zai")
		w := zaiPost(s, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
		var answer struct {
			Choices []struct {
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &answer) != nil || len(answer.Choices) != 1 || answer.Choices[0].FinishReason != want {
			t.Fatalf("buffered %s: %d %s", reason, w.Code, w.Body.String())
		}
		w = zaiPost(s, "/v1/chat/completions", `{"model":"public","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"finish_reason":"`+want+`"`) || (reason != want && strings.Contains(w.Body.String(), reason)) || !strings.Contains(w.Body.String(), "data: [DONE]") {
			t.Fatalf("stream %s: %d %s", reason, w.Code, w.Body.String())
		}
	}
	for reason, incomplete := range map[string]string{"model_context_window_exceeded": "max_output_tokens", "sensitive": "content_filter"} {
		s := zaiLab(t, reason, "zai")
		w := zaiPost(s, "/v1/responses", `{"model":"public","input":"hi"}`)
		var resp struct {
			Status            string            `json:"status"`
			IncompleteDetails map[string]string `json:"incomplete_details"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.Status != "incomplete" || resp.IncompleteDetails["reason"] != incomplete {
			t.Fatalf("responses %s: %d %s", reason, w.Code, w.Body.String())
		}
		w = zaiPost(s, "/v1/responses", `{"model":"public","input":"hi","stream":true}`)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "response.incomplete") || strings.Contains(w.Body.String(), "response.completed") {
			t.Fatalf("responses stream %s: %d %s", reason, w.Code, w.Body.String())
		}
	}
	s := zaiLab(t, "sensitive", "")
	w := zaiPost(s, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if !strings.Contains(w.Body.String(), `"finish_reason":"sensitive"`) {
		t.Fatal("a connection without the zai preset keeps the provider's value", w.Body.String())
	}
}

func TestZAIFinishLineKeepsOtherLines(t *testing.T) {
	for _, line := range []string{"event: x\n", ": keepalive\n", "data: [DONE]\n", "data: {\"choices\":[{\"finish_reason\":\"stop\"}]}\r\n", "data: not json sensitive\n"} {
		if got := string(zaiFinishLine([]byte(line))); got != line {
			t.Fatalf("%q became %q", line, got)
		}
	}
	if got := string(zaiFinishLine([]byte("data:{\"choices\":[{\"finish_reason\":\"sensitive\"}]}\r\n"))); got != "data: {\"choices\":[{\"finish_reason\":\"content_filter\"}]}\r\n" {
		t.Fatalf("%q", got)
	}
}
