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

// fakeAnthropic answers /v1/messages like the real API: a tool_use when
// tools are declared and no result came back yet, text otherwise; with
// stream it emits the Messages SSE events. midStreamError cuts the stream
// with an error event, as an overloaded API does after the first byte.
func fakeAnthropic(t *testing.T, status int, midStreamError bool) (*httptest.Server, func() []map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "upstream-secret" || r.Header.Get("Authorization") != "" || r.Header.Get("anthropic-version") != "2023-06-01" || r.URL.Path != "/v1/messages" {
			w.WriteHeader(401)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(raw, &body)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		if status != 200 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
			return
		}
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			events := []string{
				`event: message_start` + "\n" + `data: {"type":"message_start","message":{"id":"msg_s1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":12,"cache_read_input_tokens":3,"output_tokens":1}}}`,
				`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
				`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"pensando"}}`,
				`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"SIG"}}`,
				`event: ping` + "\n" + `data: {"type":"ping"}`,
				`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
				`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Re"}}`,
				`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"cife"}}`,
				`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_1","name":"weather","input":{}}}`,
				`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"city\":"}}`,
				`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"Recife\"}"}}`,
			}
			if midStreamError {
				// Anything after the error must not reach the client, even
				// from an upstream that keeps talking.
				events = append(events, `event: error`+"\n"+`data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
					`event: content_block_delta`+"\n"+`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"LEAK"}}`,
					`event: message_stop`+"\n"+`data: {"type":"message_stop"}`)
			} else {
				events = append(events,
					`event: message_delta`+"\n"+`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`,
					`event: message_stop`+"\n"+`data: {"type":"message_stop"}`)
			}
			for _, e := range events {
				io.WriteString(w, e+"\n\n")
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(raw), `"tool_result"`) {
			io.WriteString(w, `{"id":"msg_2","type":"message","role":"assistant","content":[{"type":"text","text":"Ensolarado, 29C."}],"stop_reason":"end_turn","usage":{"input_tokens":30,"output_tokens":6}}`)
			return
		}
		if body["tools"] != nil {
			io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"Vou ver."},{"type":"tool_use","id":"toolu_9","name":"weather","input":{ "city" : "Recife" }}],"stop_reason":"tool_use","usage":{"input_tokens":20,"output_tokens":8}}`)
			return
		}
		io.WriteString(w, `{"id":"msg_0","type":"message","role":"assistant","content":[{"type":"thinking","thinking":"hmm","signature":"S"},{"type":"text","text":"Paris"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"cache_creation_input_tokens":4,"cache_read_input_tokens":6,"output_tokens":2}}`)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return append([]map[string]any(nil), bodies...)
	}
}

func anthropicChatServer(t *testing.T, base string) *Server {
	t.Helper()
	s := fixture(t, base+"/v1")
	c := s.config.Load()
	c.Providers[0].Protocol = "anthropic"
	c.Models[0].Targets[0].Model = "claude-haiku-4-5"
	addTestTextPrices(c, c.Providers[0].ID, c.Models[0].Targets[0].Model)
	c.Models[0].Capabilities = []string{"chat"}
	return s
}

func TestAnthropicChatTranslatesRequestAndUsage(t *testing.T) {
	upstream, bodies := fakeAnthropic(t, 200, false)
	s := anthropicChatServer(t, upstream.URL)
	got := chatJSON(s, `{"model":"public","user":"u-1","stop":"FIM","messages":[{"role":"system","content":"Seja breve."},{"role":"user","content":[{"type":"text","text":"Capital?"},{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}]}]}`)
	var out struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				Reasoning string `json:"reasoning_content"`
			} `json:"message"`
			Finish string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			Prompt     int `json:"prompt_tokens"`
			Completion int `json:"completion_tokens"`
			Total      int `json:"total_tokens"`
			Details    struct {
				Cached int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	json.Unmarshal(got.Body.Bytes(), &out)
	if got.Code != 200 || out.Choices[0].Message.Content != "Paris" || out.Choices[0].Message.Reasoning != "hmm" || out.Choices[0].Finish != "stop" || out.Model != "public" {
		t.Fatalf("response %d %s", got.Code, got.Body.String())
	}
	// Cache reads and writes are prompt tokens: 10 + 4 + 6.
	if out.Usage.Prompt != 20 || out.Usage.Completion != 2 || out.Usage.Total != 22 || out.Usage.Details.Cached != 6 {
		t.Fatalf("usage %+v", out.Usage)
	}
	req := bodies()[0]
	raw, _ := json.Marshal(req)
	for _, want := range []string{`"system":[{"text":"Seja breve.","type":"text"}]`, `"max_tokens":4096`, `"model":"claude-haiku-4-5"`, `"stop_sequences":["FIM"]`, `"metadata":{"user_id":"u-1"}`, `"media_type":"image/png"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("request lacks %s: %s", want, raw)
		}
	}
	if _, ok := req["stream"]; ok {
		t.Fatal("non-stream request asked for a stream")
	}
}

func TestAnthropicChatToolRoundTrip(t *testing.T) {
	upstream, bodies := fakeAnthropic(t, 200, false)
	s := anthropicChatServer(t, upstream.URL)
	tools := `[{"type":"function","function":{"name":"weather","description":"Tempo","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]`
	first := chatJSON(s, `{"model":"public","tools":`+tools+`,"tool_choice":"required","parallel_tool_calls":false,"messages":[{"role":"user","content":"Tempo em Recife?"}]}`)
	var out struct {
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct{ Name, Arguments string }
				} `json:"tool_calls"`
			} `json:"message"`
			Finish string `json:"finish_reason"`
		} `json:"choices"`
	}
	json.Unmarshal(first.Body.Bytes(), &out)
	if first.Code != 200 || out.Choices[0].Finish != "tool_calls" || out.Choices[0].Message.ToolCalls[0].ID != "toolu_9" || out.Choices[0].Message.ToolCalls[0].Function.Arguments != `{"city":"Recife"}` || out.Choices[0].Message.Content != "Vou ver." {
		t.Fatalf("first %d %s", first.Code, first.Body.String())
	}
	raw, _ := json.Marshal(bodies()[0])
	if !strings.Contains(string(raw), `"input_schema":{"properties":{"city":{"type":"string"}},"type":"object"}`) || !strings.Contains(string(raw), `"tool_choice":{"disable_parallel_tool_use":true,"type":"any"}`) {
		t.Fatalf("tools request %s", raw)
	}
	second := chatJSON(s, `{"model":"public","tools":`+tools+`,"messages":[{"role":"user","content":"Tempo em Recife?"},{"role":"assistant","content":"Vou ver.","tool_calls":[{"id":"toolu_9","type":"function","function":{"name":"weather","arguments":"{\"city\":\"Recife\"}"}}]},{"role":"tool","tool_call_id":"toolu_9","content":"29C"},{"role":"user","content":"E agora?"}]}`)
	if second.Code != 200 || !strings.Contains(second.Body.String(), "Ensolarado, 29C.") {
		t.Fatalf("second %d %s", second.Code, second.Body.String())
	}
	// The assistant turn keeps text then tool_use; the tool result and the
	// next user text share one user turn, as Messages requires.
	var req struct {
		Messages []struct {
			Role    string           `json:"role"`
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	raw, _ = json.Marshal(bodies()[1])
	json.Unmarshal(raw, &req)
	if len(req.Messages) != 3 || req.Messages[1].Role != "assistant" || req.Messages[1].Content[1]["type"] != "tool_use" || req.Messages[1].Content[1]["id"] != "toolu_9" ||
		req.Messages[2].Role != "user" || req.Messages[2].Content[0]["type"] != "tool_result" || req.Messages[2].Content[0]["tool_use_id"] != "toolu_9" || req.Messages[2].Content[1]["text"] != "E agora?" {
		t.Fatalf("second request %s", raw)
	}
}

func TestAnthropicChatStream(t *testing.T) {
	upstream, bodies := fakeAnthropic(t, 200, false)
	s := anthropicChatServer(t, upstream.URL)
	got := chatJSON(s, `{"model":"public","stream":true,"stream_options":{"include_usage":true},"reasoning_effort":"low","messages":[{"role":"user","content":"Tempo?"}]}`)
	out := got.Body.String()
	for _, want := range []string{`"id":"msg_s1"`, `"role":"assistant"`, `"reasoning_content":"pensando"`, `"content":"Re"`, `"content":"cife"`,
		`"tool_calls":[{"function":{"arguments":"","name":"weather"},"id":"toolu_1","index":0,"type":"function"}]`,
		`"tool_calls":[{"function":{"arguments":"{\"city\":"},"index":0}]`, `"finish_reason":"tool_calls"`,
		`"prompt_tokens":15`, `"completion_tokens":9`} {
		if !strings.Contains(out, want) {
			t.Fatalf("stream lacks %s: %s", want, out)
		}
	}
	if got.Code != 200 || !strings.HasSuffix(strings.TrimSpace(out), "data: [DONE]") || strings.Contains(out, "signature") || strings.Contains(out, "ping") {
		t.Fatalf("stream %d %s", got.Code, out)
	}
	raw, _ := json.Marshal(bodies()[0])
	if !strings.Contains(string(raw), `"stream":true`) || !strings.Contains(string(raw), `"thinking":{"budget_tokens":1024,"type":"enabled"}`) || !strings.Contains(string(raw), `"max_tokens":5120`) {
		t.Fatalf("stream request %s", raw)
	}
}

func TestAnthropicChatStreamErrorIsNeverComplete(t *testing.T) {
	upstream, _ := fakeAnthropic(t, 200, true)
	s := anthropicChatServer(t, upstream.URL)
	got := chatJSON(s, `{"model":"public","stream":true,"messages":[{"role":"user","content":"x"}]}`)
	if out := got.Body.String(); strings.Contains(out, "[DONE]") || strings.Contains(out, "finish_reason\":\"") || strings.Contains(out, "LEAK") {
		t.Fatalf("errored stream looked complete: %s", out)
	}
}

func TestAnthropicChatPassesProviderErrors(t *testing.T) {
	upstream, bodies := fakeAnthropic(t, 429, false)
	s := anthropicChatServer(t, upstream.URL)
	got := chatJSON(s, `{"model":"public","messages":[{"role":"user","content":"x"}]}`)
	if got.Code != 429 || !strings.Contains(got.Body.String(), "rate_limit_error") || len(bodies()) != 1 {
		t.Fatalf("error %d %s", got.Code, got.Body.String())
	}
}

func TestAnthropicChatRefusesBeforeCalling(t *testing.T) {
	upstream, bodies := fakeAnthropic(t, 200, false)
	s := anthropicChatServer(t, upstream.URL)
	toolTurn := `{"role":"assistant","content":null,"tool_calls":[{"id":"toolu_1","type":"function","function":{"name":"w","arguments":"{}"}}]},{"role":"tool","tool_call_id":"toolu_1","content":"ok"}`
	for _, body := range []string{
		`{"model":"public","n":2,"messages":[{"role":"user","content":"x"}]}`,
		`{"model":"public","logprobs":true,"messages":[{"role":"user","content":"x"}]}`,
		`{"model":"public","seed":1,"messages":[{"role":"user","content":"x"}]}`,
		`{"model":"public","response_format":{"type":"json_object"},"messages":[{"role":"user","content":"x"}]}`,
		`{"model":"public","reasoning_effort":"max","messages":[{"role":"user","content":"x"}]}`,
		`{"model":"public","reasoning_effort":"high","max_tokens":4000,"messages":[{"role":"user","content":"x"}]}`,
		`{"model":"public","reasoning_effort":"low","temperature":0.2,"messages":[{"role":"user","content":"x"}]}`,
		`{"model":"public","tool_choice":"required","messages":[{"role":"user","content":"x"}]}`,
		`{"model":"public","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"t","type":"function","function":{"name":"w","arguments":"[1]"}}]}]}`,
		`{"model":"public","messages":[{"role":"tool","content":"x"}]}`,
		`{"model":"public","messages":[{"role":"system","content":"only system"}]}`,
		`{"model":"public","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]}]}`,
		`{"model":"public","max_tokens":0,"messages":[{"role":"user","content":"x"}]}`,
	} {
		if got := chatJSON(s, body); got.Code != 422 {
			t.Fatalf("%s: %d %s", body, got.Code, got.Body.String())
		}
	}
	if len(bodies()) != 0 {
		t.Fatalf("refused requests reached Anthropic %d times", len(bodies()))
	}
	// Reasoning on a tool continuation is sent: Messages accepts it without
	// the signed thinking blocks Chat Completions cannot carry (measured).
	got := chatJSON(s, `{"model":"public","reasoning_effort":"low","messages":[{"role":"user","content":"x"},`+toolTurn+`]}`)
	if got.Code != 200 || len(bodies()) != 1 || bodies()[0]["thinking"] == nil {
		t.Fatalf("tool continuation with reasoning: %d %s", got.Code, got.Body.String())
	}
}

// The Playground sends "store": false on every request. The native protocols
// honor it without sending the field; "store": true is still refused before
// any paid call.
func TestNativeProtocolsAcceptStoreFalseAndRefuseStoreTrue(t *testing.T) {
	translators := map[string]func(map[string]json.RawMessage, string, bool) ([]byte, string, error){
		"anthropic": anthropicChatRequest,
		"gemini":    geminiChatRequest,
		"bedrock":   bedrockRequest,
	}
	for name, translate := range translators {
		body := func(store string) map[string]json.RawMessage {
			return map[string]json.RawMessage{
				"model":    json.RawMessage(`"m"`),
				"messages": json.RawMessage(`[{"role":"user","content":"hi"}]`),
				"store":    json.RawMessage(store),
			}
		}
		out, _, err := translate(body("false"), "m", false)
		if err != nil {
			t.Fatalf("%s: store false refused: %v", name, err)
		}
		if strings.Contains(string(out), "store") {
			t.Fatalf("%s: store forwarded upstream: %s", name, out)
		}
		for _, store := range []string{"true", `"false"`, "null"} {
			if _, _, err := translate(body(store), "m", false); err == nil || !strings.Contains(err.Error(), "store") {
				t.Fatalf("%s: store %s accepted: %v", name, store, err)
			}
		}
	}
}

// anthropicChatRequest converts a Chat Completions body to a Messages body;
// the path is /messages under the provider base.
func anthropicChatRequest(body map[string]json.RawMessage, model string, stream bool) ([]byte, string, error) {
	return anthropicChatRequestWith(body, model, stream, nil)
}

// anthropicChatRequestWith is anthropicChatRequest with the target's
// automatic cache placement; nil places none. The client's own
// cache_control marks are carried either way.
func anthropicChatRequestWith(body map[string]json.RawMessage, model string, stream bool, cache *promptCacheAttempt) ([]byte, string, error) {
	return anthropicChatRequestImages(body, model, stream, cache, imageOptions{}, false)
}
