package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// strayEvent is one data event, named when the dialect names its events.
func strayEvent(name, data string) string {
	if name == "" {
		return "data: " + data + "\n\n"
	}
	return "event: " + name + "\ndata: " + data + "\n\n"
}

// A stream that carries a local guardrail's finding in a value the guard
// does not know (citations or search results beside the choices, a field
// beside the delta, the cited text of a Messages citation, an annotation
// added to a Responses part, a hosted tool's result) ends with the
// guardrail error and never sends the value: before or after the visible
// text that a mask rewrites, with that text's value split across deltas.
// The same stream with a harmless value in the field is masked and
// complete, and the field goes out as the provider sent it.
func TestStreamGuardEndsAStreamThatCarriesAFindingInAnUnknownField(t *testing.T) {
	const secret = "john.doe@example.org"
	pieces := []string{"Write to jo", "hn.doe@exa", "mple.org", " today. "}
	chatRole := strayEvent("", `{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`)
	chatText := ""
	for _, p := range pieces {
		chatText += chatChunk(p)
	}
	chatEnd := strayEvent("", `{"id":"c1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`) + strayEvent("", `{"id":"c1","choices":[],"usage":{"prompt_tokens":4,"completion_tokens":9,"total_tokens":13}}`) + strayEvent("", "[DONE]")

	msgHead := strayEvent("message_start", `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","content":[],"usage":{"input_tokens":4,"output_tokens":1}}}`)
	msgText := strayEvent("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":"","citations":[]}}`)
	for _, p := range pieces {
		msgText += strayEvent("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"`+p+`"}}`)
	}
	msgEnd := strayEvent("content_block_stop", `{"type":"content_block_stop","index":1}`) + strayEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":9}}`) + strayEvent("message_stop", `{"type":"message_stop"}`)

	respHead := strayEvent("response.created", `{"type":"response.created","response":{"id":"resp_1","object":"response","status":"in_progress","output":[],"usage":null}}`)
	respText := ""
	for _, p := range pieces {
		respText += strayEvent("response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"`+p+`"}`)
	}
	respEnd := func(field string) string {
		part := `{"type":"output_text","text":"` + strings.Join(pieces, "") + `","annotations":[` + field + `]}`
		item := `{"id":"msg_1","type":"message","status":"completed","role":"assistant","content":[` + part + `]}`
		return strayEvent("response.output_text.done", `{"type":"response.output_text.done","item_id":"msg_1","output_index":0,"content_index":0,"text":"`+strings.Join(pieces, "")+`"}`) +
			strayEvent("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":`+item+`}`) +
			strayEvent("response.completed", `{"type":"response.completed","response":{"id":"resp_1","object":"response","status":"completed","store":false,"output":[`+item+`],"usage":{"input_tokens":4,"output_tokens":9,"total_tokens":13}}}`)
	}
	annotation := func(text string) string {
		return `{"type":"url_citation","title":"` + text + `","url":"https://example.org","start_index":0,"end_index":5}`
	}

	// build returns the stream with the field's text put in.
	cases := map[string]struct {
		dialect string
		build   func(field string) string
	}{
		"chat citations after the text": {"chat", func(f string) string {
			return chatRole + chatText + strayEvent("", `{"id":"c1","object":"chat.completion.chunk","choices":[],"citations":["`+f+`"]}`) + chatEnd
		}},
		"chat citations before the text": {"chat", func(f string) string {
			return chatRole + strayEvent("", `{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":""},"finish_reason":null}],"search_results":[{"title":"t","snippet":"`+f+`"}]}`) + chatText + chatEnd
		}},
		"chat field beside the delta": {"chat", func(f string) string {
			return chatRole + chatText + strayEvent("", `{"id":"c1","choices":[{"index":0,"delta":{},"finish_reason":null,"grounding":{"snippet":"`+f+`"}}]}`) + chatEnd
		}},
		"chat annotations in the delta": {"chat", func(f string) string {
			return chatRole + chatText + strayEvent("", `{"id":"c1","choices":[{"index":0,"delta":{"annotations":[{"type":"url_citation","url_citation":{"title":"`+f+`"}}]},"finish_reason":null}]}`) + chatEnd
		}},
		"messages cited text": {"messages", func(f string) string {
			return msgHead + msgText + strayEvent("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"citations_delta","citation":{"type":"char_location","cited_text":"`+f+`","document_index":0}}}`) + msgEnd
		}},
		"messages tool result before the text": {"messages", func(f string) string {
			return msgHead + strayEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[{"type":"web_search_result","title":"`+f+`","url":"https://example.org"}]}}`) +
				strayEvent("content_block_stop", `{"type":"content_block_stop","index":0}`) + msgText + msgEnd
		}},
		"responses annotation added": {"responses", func(f string) string {
			return respHead + respText + strayEvent("response.output_text.annotation.added", `{"type":"response.output_text.annotation.added","item_id":"msg_1","output_index":0,"content_index":0,"annotation_index":0,"annotation":`+annotation(f)+`}`) + respEnd("")
		}},
		"responses annotations of the finished part": {"responses", func(f string) string {
			return respHead + respText + respEnd(annotation(f))
		}},
		"responses hosted tool result before the text": {"responses", func(f string) string {
			return respHead + strayEvent("response.output_item.done", `{"type":"response.output_item.done","output_index":1,"item":{"id":"mcp_1","type":"mcp_call","name":"lookup","arguments":"{}","output":"`+f+`"}}`) + respText + respEnd("")
		}},
	}
	for name, tc := range cases {
		for _, step := range []int{1, 7, 4096} {
			guard := func() *streamGuard {
				// A native Responses stream masks in place only with its flag.
				s := fixture(t, "http://127.0.0.1:1/v1")
				c := s.config.Load()
				c.Features["guardrails"], c.Features["guardrail_streaming"], c.Features["stream_usage"], c.Features["guardrail_stream_responses_mask"] = true, true, true, true
				c.GuardrailStreaming = config.GuardrailStreaming{WindowBytes: 64}
				c.Guardrails = []config.Guardrail{emailMask}
				if err := c.Validate(); err != nil {
					t.Fatal(err)
				}
				return s.newStreamGuard(httptest.NewRequest("POST", "/v1/chat/completions", nil), "public", tc.dialect)
			}
			g := guard()
			out := string(run(t, g, []byte(tc.build("see "+secret)), step))
			if strings.Contains(out, "john.doe") || strings.Contains(out, "hn.doe") || g.blocked != "pii-out" || !strings.Contains(out, "blocked by guardrail pii-out") {
				t.Errorf("%s, step %d: finding in the field: blocked %q, out %q", name, step, g.blocked, out[max(0, len(out)-300):])
			}
			if strings.Contains(out, "[DONE]") || strings.Contains(out, "message_stop") || strings.Contains(out, "response.completed") {
				t.Errorf("%s, step %d: the stream ended as if complete", name, step)
			}
			g = guard()
			out = string(run(t, g, []byte(tc.build("public source")), step))
			if strings.Contains(out, "john.doe") || strings.Contains(out, "hn.doe") || g.blocked != "" || !strings.Contains(out, "public source") || !strings.Contains(streamedText(out), "Write to [REDACTED:email] today. ") {
				t.Errorf("%s, step %d: clean field: blocked %q, text %q", name, step, g.blocked, streamedText(out))
			}
		}
	}
}

// The documented limit stays for reasoning, and for tool calls while
// guardrail_tool_calls is off: a local finding only there, with nothing in
// the visible text, neither ends a stream nor is a stray value that
// withholds a JSON answer (tool calls are read on their own with the flag
// on: guardrail_tool_calls_test.go).
func TestLocalFindingOnlyInToolArgumentsOrReasoningStillPasses(t *testing.T) {
	stream := strayEvent("", `{"id":"c1","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"mail john.doe@example.org"},"finish_reason":null}]}`) +
		strayEvent("", `{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"send","arguments":"{\"to\":\"john.doe@example.org\"}"}}]},"finish_reason":null}]}`) +
		strayEvent("", `{"id":"c1","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`) + strayEvent("", "[DONE]")
	g := guardFor(t, "chat", []config.Guardrail{emailMask}, config.GuardrailStreaming{WindowBytes: 64})
	g.toolCalls = false
	if out := string(run(t, g, []byte(stream), 9)); out != stream || g.blocked != "" {
		t.Fatalf("stream: blocked %q, %q", g.blocked, out)
	}
	for capability, body := range map[string]string{
		"chat":      `{"choices":[{"index":0,"message":{"role":"assistant","content":null,"reasoning_content":"mail john.doe@example.org","tool_calls":[{"id":"call_1","type":"function","function":{"name":"send","arguments":"{\"to\":\"john.doe@example.org\"}"}}]},"finish_reason":"tool_calls"}]}`,
		"messages":  `{"content":[{"type":"thinking","thinking":"mail john.doe@example.org","signature":"s"},{"type":"tool_use","id":"t","name":"send","input":{"to":"john.doe@example.org"}}]}`,
		"responses": `{"output":[{"type":"reasoning","summary":[{"type":"summary_text","text":"mail john.doe@example.org"}]},{"type":"function_call","name":"send","arguments":"{\"to\":\"john.doe@example.org\"}"}]}`,
	} {
		if id, n, ok := strayFindings([]config.Guardrail{emailMask}, capability, []byte(body)); !ok || id != "" || n != 0 {
			t.Errorf("%s: %q %d %v", capability, id, n, ok)
		}
	}
}

// A chat alias served by Gemini: the translation carries only the text into
// the stream, so a value Gemini repeats in its grounding metadata never
// reaches the client, and the text's own value, split across chunks, is
// masked.
func TestStreamGuardOnGeminiDropsGroundingAndMasksSplitValue(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		grounding := `"groundingMetadata":{"groundingChunks":[{"web":{"uri":"https://example.org","title":"see john.doe@example.org"}}],"webSearchQueries":["john.doe@example.org"]},"citationMetadata":{"citations":[{"uri":"mailto:john.doe@example.org"}]}`
		for _, chunk := range []string{
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"Write to jo"}]},` + grounding + `}]}`,
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"hn.doe@exa"}]}}]}`,
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"mple.org today. "}]},` + grounding + `}]}`,
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"Bye."}]},"finishReason":"STOP",` + grounding + `}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":9}}`,
		} {
			_, _ = io.WriteString(w, "data: "+chunk+"\r\n\r\n")
		}
	}))
	defer upstream.Close()
	s := geminiChatServer(t, upstream.URL)
	c := s.config.Load()
	c.Features["guardrails"], c.Features["guardrail_streaming"], c.Features["stream_usage"] = true, true, true
	c.GuardrailStreaming = config.GuardrailStreaming{WindowBytes: 64}
	c.Guardrails = []config.Guardrail{emailMask}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got := chatJSON(s, `{"model":"public","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	out := got.Body.String()
	if got.Code != 200 || strings.Contains(out, "john.doe") || strings.Contains(out, "hn.doe") || strings.Contains(out, "grounding") {
		t.Fatalf("%d %s", got.Code, out)
	}
	if text := streamedText(out); text != "Write to [REDACTED:email] today. Bye." || !strings.Contains(out, "[DONE]") {
		t.Fatalf("text %q in %s", text, out)
	}
}
