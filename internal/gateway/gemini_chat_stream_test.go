package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// A Gemini stream that fails mid-way must reach the client as a cut stream
// (no finish chunk, no [DONE]) and never populate the semantic cache.
func TestGeminiChatStreamErrorIsNotCompletedNorCached(t *testing.T) {
	var streams atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/embeddings" {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			data := []map[string]any{}
			for i, text := range body["input"].([]any) {
				data = append(data, map[string]any{"index": i, "embedding": keywordVector(text.(string))})
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "usage": map[string]int{"prompt_tokens": 1, "total_tokens": 1}})
			return
		}
		streams.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: "+`{"candidates":[{"content":{"role":"model","parts":[{"text":"partial"}]}}]}`+"\r\n\r\n")
		io.WriteString(w, "data: "+`{"error":{"code":503,"message":"The model is overloaded.","status":"UNAVAILABLE"}}`+"\r\n\r\n")
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL, upstream.URL+"/v1")
	c := s.config.Load()
	c.Providers[0].Protocol = "gemini"
	c.Models[0].Targets = c.Models[0].Targets[:1]
	c.Models[0].Targets[0].Model = "gemini-3.5-flash-lite"
	addTestTextPrices(c, "a", "gemini-3.5-flash-lite")
	c.Features["semantic_cache"] = true
	c.Models = append(c.Models, config.Model{ID: "embed", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "b", Model: "embedder"}}})
	addTestTextPrices(c, "b", "embedder")
	c.Models[0].SemanticCache = &config.SemanticCachePolicy{Enabled: true, TTL: "1h", EmbeddingModel: "embed", Threshold: 0.9}
	c.Keys[0].AllowedModels = []string{"public", "embed"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	body := `{"model":"public","stream":true,"messages":[{"role":"user","content":"write a python function"}]}`
	for i := range 2 {
		got := chatJSON(s, body)
		out := got.Body.String()
		if got.Header().Get("X-Gateway-Cache") == "hit" {
			t.Fatalf("request %d: failed stream served from the semantic cache", i)
		}
		if strings.Contains(out, "[DONE]") || strings.Contains(out, `"finish_reason":"stop"`) {
			t.Fatalf("request %d: provider error presented as a completed answer: %s", i, out)
		}
		if !strings.Contains(out, `"content":"partial"`) {
			t.Fatalf("request %d: bytes before the error were not forwarded: %s", i, out)
		}
	}
	if streams.Load() != 2 {
		t.Fatalf("provider calls=%d", streams.Load())
	}
}

func TestGeminiStreamTranslatorTermination(t *testing.T) {
	text := `{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]}}]}`
	for name, tc := range map[string]struct {
		events []string
		done   bool
		finish string
	}{
		"finished":            {[]string{text, `{"candidates":[{"content":{"parts":[]},"finishReason":"STOP"}]}`}, true, `"finish_reason":"stop"`},
		"max tokens":          {[]string{`{"candidates":[{"content":{"parts":[{"text":"x"}]},"finishReason":"MAX_TOKENS"}]}`}, true, `"finish_reason":"length"`},
		"prompt blocked":      {[]string{`{"promptFeedback":{"blockReason":"SAFETY"}}`}, true, `"finish_reason":"content_filter"`},
		"error event":         {[]string{text, `{"error":{"code":500,"message":"internal","status":"INTERNAL"}}`}, false, ""},
		"error after finish":  {[]string{`{"candidates":[{"content":{"parts":[]},"finishReason":"STOP"}]}`, `{"error":{"code":500}}`}, false, ""},
		"ends without finish": {[]string{text}, false, ""},
		"empty stream":        {nil, false, ""},
		"malformed event":     {[]string{text, `{"candidates":[`}, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var src strings.Builder
			for _, e := range tc.events {
				src.WriteString("data: " + e + "\r\n\r\n")
			}
			var dst strings.Builder
			err := translateGeminiStream(strings.NewReader(src.String()), &dst, "public", true, nil)
			out := dst.String()
			if tc.done {
				if err != nil || !strings.HasSuffix(out, "data: [DONE]\n\n") || !strings.Contains(out, tc.finish) {
					t.Fatalf("err=%v out=%s", err, out)
				}
				return
			}
			if !errors.Is(err, errGeminiStream) || strings.Contains(out, "[DONE]") || strings.Contains(out, `"finish_reason":"`) {
				t.Fatalf("incomplete stream presented complete: err=%v out=%s", err, out)
			}
		})
	}
}

// A 200 JSON body carrying an error object is not an answer.
func TestGeminiChatJSONErrorBodyIsRejected(t *testing.T) {
	resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":500,"message":"internal"}}`))}
	if _, err := geminiChatResponse(resp, "public", false, false, nil); err == nil {
		t.Fatal("error body translated into a completion")
	}
}
