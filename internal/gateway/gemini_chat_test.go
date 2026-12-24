package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeGemini answers generateContent like the real API: a function call
// carrying a thought signature, then text once the function response is
// back; with alt=sse it streams thought and text parts.
func fakeGemini(t *testing.T) (*httptest.Server, *[]map[string]any, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var bodies []map[string]any
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != "upstream-secret" {
			w.WriteHeader(401)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(raw, &body)
		mu.Lock()
		bodies = append(bodies, body)
		paths = append(paths, r.URL.RequestURI())
		mu.Unlock()
		if strings.Contains(r.URL.Path, ":streamGenerateContent") {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, chunk := range []string{
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"thinking...","thought":true}]}}]}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"Pa"}]}}]}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"ris"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"thoughtsTokenCount":7}}`,
			} {
				io.WriteString(w, "data: "+chunk+"\r\n\r\n")
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(raw), "functionResponse") {
			io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"Sunny, 29C."}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":4}}`)
			return
		}
		io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"weather","args":{
			"city": "Recife"
		}},"thoughtSignature":"SIG-abc/+=="}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":3}}`)
	}))
	t.Cleanup(srv.Close)
	return srv, &bodies, &paths
}

func geminiChatServer(t *testing.T, base string) *Server {
	t.Helper()
	s := fixture(t, base)
	c := s.config.Load()
	c.Providers[0].Protocol = "gemini"
	c.Models[0].Targets[0].Model = "gemini-3.5-flash-lite"
	c.PriceBook[0].ModelID = c.Models[0].Targets[0].Model
	return s
}

func chatJSON(s *Server, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestGeminiChatToolRoundTripKeepsThoughtSignature(t *testing.T) {
	upstream, bodies, paths := fakeGemini(t)
	s := geminiChatServer(t, upstream.URL)
	tools := `[{"type":"function","function":{"name":"weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]`
	got := chatJSON(s, `{"model":"public","tools":`+tools+`,"messages":[{"role":"system","content":"Be brief."},{"role":"user","content":"Weather in Recife?"}]}`)
	var first struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			Finish string `json:"finish_reason"`
		} `json:"choices"`
	}
	json.Unmarshal(got.Body.Bytes(), &first)
	if got.Code != 200 || len(first.Choices) != 1 || first.Choices[0].Finish != "tool_calls" || len(first.Choices[0].Message.ToolCalls) != 1 {
		t.Fatalf("first turn %d %s", got.Code, got.Body.String())
	}
	call := first.Choices[0].Message.ToolCalls[0]
	if call.Function.Arguments != `{"city":"Recife"}` {
		t.Fatalf("arguments not compact JSON: %q", call.Function.Arguments)
	}
	// The request went to the native API under /v1beta, with system text
	// as systemInstruction and the function declared by JSON schema.
	if len(*paths) != 1 || len(*bodies) != 1 || !strings.HasPrefix((*paths)[0], "/v1beta/models/gemini-3.5-flash-lite:generateContent") {
		t.Fatalf("calls at %v: %v", *paths, *bodies)
	}
	if req, _ := json.Marshal((*bodies)[0]); !strings.Contains(string(req), `"systemInstruction":{"parts":[{"text":"Be brief."}]}`) || !strings.Contains(string(req), `"parametersJsonSchema"`) {
		t.Fatalf("request %s", req)
	}
	callJSON, _ := json.Marshal(map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{"id": call.ID, "type": "function", "function": map[string]string{"name": "weather", "arguments": call.Function.Arguments}}}})
	second := chatJSON(s, `{"model":"public","tools":`+tools+`,"messages":[{"role":"user","content":"Weather in Recife?"},`+string(callJSON)+`,{"role":"tool","tool_call_id":"`+call.ID+`","content":"{\"temp\":\"29C\"}"}]}`)
	if second.Code != 200 || len(*bodies) != 2 || !strings.Contains(second.Body.String(), "Sunny, 29C.") {
		t.Fatalf("second turn %d %s", second.Code, second.Body.String())
	}
	// Gemini 3 rejects a replayed call without its signature: it must come
	// back exactly as issued, and the tool answer as a functionResponse.
	req, _ := json.Marshal((*bodies)[1])
	if !strings.Contains(string(req), `"thoughtSignature":"SIG-abc/+=="`) || !strings.Contains(string(req), `"functionResponse":{"name":"weather","response":{"temp":"29C"}}`) {
		t.Fatalf("second request %s", req)
	}
}

func TestGeminiChatStreamReasoningAndUsage(t *testing.T) {
	upstream, _, paths := fakeGemini(t)
	s := geminiChatServer(t, upstream.URL)
	got := chatJSON(s, `{"model":"public","stream":true,"stream_options":{"include_usage":true},"reasoning_effort":"high","messages":[{"role":"user","content":"Capital of France?"}]}`)
	out := got.Body.String()
	if got.Code != 200 || !strings.Contains(out, `"reasoning_content":"thinking..."`) || !strings.Contains(out, `"content":"Pa"`) || !strings.Contains(out, `"finish_reason":"stop"`) || !strings.HasSuffix(strings.TrimSpace(out), "data: [DONE]") {
		t.Fatalf("stream %d %s", got.Code, out)
	}
	// Thinking tokens are completion tokens, as for OpenAI reasoning models.
	if !strings.Contains(out, `"completion_tokens":9`) || !strings.Contains(out, `"reasoning_tokens":7`) {
		t.Fatalf("usage %s", out)
	}
	if !strings.Contains((*paths)[0], ":streamGenerateContent?alt=sse") {
		t.Fatalf("path %s", (*paths)[0])
	}
}

func TestGeminiChatRefusesBeforeCalling(t *testing.T) {
	upstream, bodies, _ := fakeGemini(t)
	s := geminiChatServer(t, upstream.URL)
	for _, body := range []string{
		`{"model":"public","n":2,"messages":[{"role":"user","content":"x"}]}`,
		`{"model":"public","logprobs":true,"messages":[{"role":"user","content":"x"}]}`,
		`{"model":"public","reasoning_effort":"max","messages":[{"role":"user","content":"x"}]}`,
		`{"model":"public","messages":[{"role":"tool","tool_call_id":"unknown","content":"x"}]}`,
		`{"model":"public","response_format":{"type":"json_schema","json_schema":{"name":"x"}},"messages":[{"role":"user","content":"x"}]}`,
	} {
		if got := chatJSON(s, body); got.Code != 422 {
			t.Fatalf("%s: %d %s", body, got.Code, got.Body.String())
		}
	}
	if len(*bodies) != 0 {
		t.Fatalf("refused requests reached Gemini %d times", len(*bodies))
	}
}

func TestGeminiThinkingByGeneration(t *testing.T) {
	if got, _ := geminiThinking("medium", "gemini-2.5-flash"); got["thinkingBudget"] != 2048 {
		t.Fatalf("2.5 budget %v", got)
	}
	if got, _ := geminiThinking("high", "gemini-3.5-flash-lite"); got["thinkingLevel"] != "high" {
		t.Fatalf("3.x level %v", got)
	}
}

// geminiChatRequest converts a Chat Completions body to generateContent and
// returns the body and the path under the provider base.
func geminiChatRequest(body map[string]json.RawMessage, model string, stream bool) ([]byte, string, error) {
	return geminiChatRequestImages(body, model, stream, imageOptions{})
}
