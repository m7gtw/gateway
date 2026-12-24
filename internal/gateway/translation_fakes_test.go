package gateway

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// dialectUpstream is one fake provider that speaks all six upstream
// dialects, by path, like the real APIs. Every answer is
// the same conversation: "Hello" with 10 prompt tokens (4 of them cached
// where the dialect reports it) and 5 completion tokens, or a weather tool
// call when the request declares tools; the answers that name a model name
// model-1, as a budget measurement requires. A prompt containing BREAK makes the
// stream fail after its first text, in the dialect's own way; FAIL makes
// the call answer 429 in the dialect's error shape.
type dialectUpstream struct {
	srv   *httptest.Server
	mu    sync.Mutex
	calls []dialectCall
}

type dialectCall struct {
	Path   string
	Header http.Header
	Body   map[string]any
	Raw    string
}

func (u *dialectUpstream) last(t *testing.T) dialectCall {
	t.Helper()
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.calls) == 0 {
		t.Fatal("the upstream was not called")
	}
	return u.calls[len(u.calls)-1]
}

func (u *dialectUpstream) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.calls)
}

func newDialectUpstream(t *testing.T) *dialectUpstream {
	t.Helper()
	u := &dialectUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(u.serve))
	t.Cleanup(u.srv.Close)
	return u
}

func sse(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range events {
		io.WriteString(w, e+"\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
}

func (u *dialectUpstream) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	u.mu.Lock()
	u.calls = append(u.calls, dialectCall{Path: r.URL.RequestURI(), Header: r.Header.Clone(), Body: body, Raw: string(raw)})
	u.mu.Unlock()
	text := string(raw)
	tool := strings.Contains(text, "weather") && !strings.Contains(text, "Sunny")
	fail := strings.Contains(text, "FAIL")
	brk := strings.Contains(text, "BREAK")
	if strings.Contains(text, "CUT") {
		// The provider sends its first bytes, then the connection drops
		// without an error event or the end of the chunked body.
		cutConnection(w, r.URL.Path)
		return
	}
	path := r.URL.Path
	switch {
	case path == "/v1/chat/completions":
		if fail {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"message":"slow down","type":"rate_limit_error","code":"rate_limit_exceeded"}}`)
			return
		}
		if body["stream"] == true {
			events := []string{`data: {"id":"c1","object":"chat.completion.chunk","model":"model-1","choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}`}
			if tool {
				events = append(events, `data: {"id":"c1","object":"chat.completion.chunk","model":"model-1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"weather","arguments":""}}]}}]}`,
					`data: {"id":"c1","object":"chat.completion.chunk","model":"model-1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\":"}}]}}]}`,
					`data: {"id":"c1","object":"chat.completion.chunk","model":"model-1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"Recife\"}"}}]}}]}`,
					`data: {"id":"c1","object":"chat.completion.chunk","model":"model-1","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`)
			} else {
				events = append(events, `data: {"id":"c1","object":"chat.completion.chunk","model":"model-1","choices":[{"index":0,"delta":{"content":"Hel"}}]}`)
				if brk {
					sse(w, append(events, `data: {"error":{"message":"upstream exploded","type":"server_error"}}`)...)
					return
				}
				events = append(events, `data: {"id":"c1","object":"chat.completion.chunk","model":"model-1","choices":[{"index":0,"delta":{"content":"lo"}}]}`,
					`data: {"id":"c1","object":"chat.completion.chunk","model":"model-1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)
			}
			events = append(events, `data: {"id":"c1","object":"chat.completion.chunk","model":"model-1","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_tokens_details":{"cached_tokens":4}}}`, `data: [DONE]`)
			sse(w, events...)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		message := `{"role":"assistant","content":"Hello"}`
		finish := "stop"
		if tool {
			message, finish = `{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"weather","arguments":"{\"city\":\"Recife\"}"}}]}`, "tool_calls"
		}
		io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"model-1","choices":[{"index":0,"message":`+message+`,"finish_reason":"`+finish+`"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_tokens_details":{"cached_tokens":4}}}`)
	case path == "/v1/responses":
		if fail {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"message":"slow down","type":"rate_limit_error","param":null,"code":"rate_limit_exceeded"}}`)
			return
		}
		usage := `{"input_tokens":10,"input_tokens_details":{"cached_tokens":4},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":15}`
		output := `[{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Hello","annotations":[]}]}]`
		if tool {
			output = `[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"weather","arguments":"{\"city\":\"Recife\"}","status":"completed"}]`
		}
		if body["stream"] == true {
			events := []string{`event: response.created` + "\n" + `data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_1","object":"response","model":"model-1","status":"in_progress","output":[]}}`}
			if tool {
				events = append(events, `event: response.output_item.added`+"\n"+`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"weather","arguments":"","status":"in_progress"}}`,
					`event: response.function_call_arguments.delta`+"\n"+`data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"{\"city\":"}`,
					`event: response.function_call_arguments.delta`+"\n"+`data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"\"Recife\"}"}`,
					`event: response.output_item.done`+"\n"+`data: {"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"weather","arguments":"{\"city\":\"Recife\"}","status":"completed"}}`)
			} else {
				events = append(events, `event: response.output_item.added`+"\n"+`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"msg_1","role":"assistant","content":[]}}`,
					`event: response.output_text.delta`+"\n"+`data: {"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"Hel"}`)
				if brk {
					sse(w, append(events, `event: error`+"\n"+`data: {"type":"error","code":"server_error","message":"upstream exploded"}`)...)
					return
				}
				events = append(events, `event: response.output_text.delta`+"\n"+`data: {"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"lo"}`)
			}
			events = append(events, `event: response.completed`+"\n"+`data: {"type":"response.completed","response":{"id":"resp_1","object":"response","model":"model-1","status":"completed","output":`+output+`,"usage":`+usage+`}}`)
			sse(w, events...)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"resp_1","object":"response","model":"model-1","status":"completed","output":`+output+`,"usage":`+usage+`}`)
	case path == "/v1/messages":
		if fail {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(429)
			io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
			return
		}
		if body["stream"] == true {
			events := []string{`event: message_start` + "\n" + `data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"model-1","content":[],"usage":{"input_tokens":6,"cache_read_input_tokens":4,"output_tokens":1}}}`}
			stop := "end_turn"
			if tool {
				stop = "tool_use"
				events = append(events, `event: content_block_start`+"\n"+`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"weather","input":{}}}`,
					`event: content_block_delta`+"\n"+`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"city\":"}}`,
					`event: content_block_delta`+"\n"+`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"Recife\"}"}}`,
					`event: content_block_stop`+"\n"+`data: {"type":"content_block_stop","index":0}`)
			} else {
				events = append(events, `event: content_block_start`+"\n"+`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
					`event: content_block_delta`+"\n"+`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}`)
				if brk {
					sse(w, append(events, `event: error`+"\n"+`data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)...)
					return
				}
				events = append(events, `event: content_block_delta`+"\n"+`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}}`,
					`event: content_block_stop`+"\n"+`data: {"type":"content_block_stop","index":0}`)
			}
			events = append(events, `event: message_delta`+"\n"+`data: {"type":"message_delta","delta":{"stop_reason":"`+stop+`"},"usage":{"output_tokens":5}}`, `event: message_stop`+"\n"+`data: {"type":"message_stop"}`)
			sse(w, events...)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		content, stop := `[{"type":"text","text":"Hello"}]`, "end_turn"
		if tool {
			content, stop = `[{"type":"tool_use","id":"toolu_1","name":"weather","input":{"city":"Recife"}}]`, "tool_use"
		}
		io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"model-1","content":`+content+`,"stop_reason":"`+stop+`","usage":{"input_tokens":6,"cache_read_input_tokens":4,"output_tokens":5}}`)
	case strings.HasPrefix(path, "/v1beta/models/"):
		if fail {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"code":429,"message":"slow down","status":"RESOURCE_EXHAUSTED"}}`)
			return
		}
		usage := `{"promptTokenCount":10,"cachedContentTokenCount":4,"candidatesTokenCount":5,"totalTokenCount":15}`
		if strings.HasSuffix(path, ":streamGenerateContent") {
			if tool {
				sse(w, `data: {"modelVersion":"model-1","candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"weather","args":{"city":"Recife"}}}]},"finishReason":"STOP"}],"usageMetadata":`+usage+`}`)
				return
			}
			if brk {
				sse(w, `data: {"modelVersion":"model-1","candidates":[{"content":{"role":"model","parts":[{"text":"Hel"}]}}]}`, `data: {"error":{"code":500,"message":"upstream exploded","status":"INTERNAL"}}`)
				return
			}
			sse(w, `data: {"modelVersion":"model-1","candidates":[{"content":{"role":"model","parts":[{"text":"Hel"}]}}]}`,
				`data: {"modelVersion":"model-1","candidates":[{"content":{"role":"model","parts":[{"text":"lo"}]},"finishReason":"STOP"}],"usageMetadata":`+usage+`}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		parts := `[{"text":"Hello"}]`
		if tool {
			parts = `[{"functionCall":{"name":"weather","args":{"city":"Recife"}}}]`
		}
		io.WriteString(w, `{"modelVersion":"model-1","candidates":[{"content":{"role":"model","parts":`+parts+`},"finishReason":"STOP"}],"usageMetadata":`+usage+`}`)
	case path == "/v2/chat":
		if fail {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(429)
			io.WriteString(w, `{"message":"slow down"}`)
			return
		}
		usage := `{"billed_units":{"input_tokens":10,"output_tokens":5},"tokens":{"input_tokens":10,"output_tokens":5}}`
		if body["stream"] == true {
			events := []string{`event: message-start` + "\n" + `data: {"id":"co1","type":"message-start","delta":{"message":{"role":"assistant","content":[],"tool_calls":[]}}}`}
			finish := "COMPLETE"
			if tool {
				finish = "TOOL_CALL"
				events = append(events, `event: tool-call-start`+"\n"+`data: {"type":"tool-call-start","index":0,"delta":{"message":{"tool_calls":{"id":"co_call_1","type":"function","function":{"name":"weather","arguments":""}}}}}`,
					`event: tool-call-delta`+"\n"+`data: {"type":"tool-call-delta","index":0,"delta":{"message":{"tool_calls":{"function":{"arguments":"{\"city\":"}}}}}`,
					`event: tool-call-delta`+"\n"+`data: {"type":"tool-call-delta","index":0,"delta":{"message":{"tool_calls":{"function":{"arguments":"\"Recife\"}"}}}}}`)
			} else {
				events = append(events, `event: content-delta`+"\n"+`data: {"type":"content-delta","index":0,"delta":{"message":{"content":{"text":"Hel"}}}}`)
				if brk {
					sse(w, append(events, `event: message-end`+"\n"+`data: {"type":"message-end","delta":{"finish_reason":"ERROR"}}`)...)
					return
				}
				events = append(events, `event: content-delta`+"\n"+`data: {"type":"content-delta","index":0,"delta":{"message":{"content":{"text":"lo"}}}}`)
			}
			events = append(events, `event: message-end`+"\n"+`data: {"type":"message-end","delta":{"finish_reason":"`+finish+`","usage":`+usage+`}}`, `data: [DONE]`)
			sse(w, events...)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		message, finish := `{"role":"assistant","content":[{"type":"text","text":"Hello"}]}`, "COMPLETE"
		if tool {
			message, finish = `{"role":"assistant","tool_calls":[{"id":"co_call_1","type":"function","function":{"name":"weather","arguments":"{\"city\":\"Recife\"}"}}]}`, "TOOL_CALL"
		}
		io.WriteString(w, `{"id":"co1","finish_reason":"`+finish+`","message":`+message+`,"usage":`+usage+`}`)
	case strings.HasPrefix(path, "/model/"):
		if r.Header.Get("Authorization") != "Bearer upstream-secret" {
			w.WriteHeader(403)
			io.WriteString(w, `{"message":"bad credential"}`)
			return
		}
		if fail {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(429)
			io.WriteString(w, `{"message":"Too many requests, please wait before trying again."}`)
			return
		}
		usage := `{"inputTokens":6,"cacheReadInputTokens":4,"outputTokens":5}`
		if strings.HasSuffix(path, "/converse-stream") {
			w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
			w.Write(eventFrame("messageStart", `{"role":"assistant"}`))
			stop := "end_turn"
			if tool {
				stop = "tool_use"
				w.Write(eventFrame("contentBlockStart", `{"contentBlockIndex":0,"start":{"toolUse":{"toolUseId":"tooluse_1","name":"weather"}}}`))
				w.Write(eventFrame("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"toolUse":{"input":"{\"city\":"}}}`))
				w.Write(eventFrame("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"toolUse":{"input":"\"Recife\"}"}}}`))
			} else {
				w.Write(eventFrame("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"Hel"}}`))
				if brk {
					w.Write(exceptionFrame("throttlingException", `{"message":"upstream exploded"}`))
					return
				}
				w.Write(eventFrame("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"lo"}}`))
			}
			w.Write(eventFrame("messageStop", `{"stopReason":"`+stop+`"}`))
			w.Write(eventFrame("metadata", `{"usage":`+usage+`}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		content, stop := `[{"text":"Hello"}]`, "end_turn"
		if tool {
			content, stop = `[{"toolUse":{"toolUseId":"tooluse_1","name":"weather","input":{"city":"Recife"}}}]`, "tool_use"
		}
		io.WriteString(w, `{"output":{"message":{"role":"assistant","content":`+content+`}},"stopReason":"`+stop+`","usage":`+usage+`}`)
	default:
		w.WriteHeader(404)
	}
}

// cutConnection writes the start of a streamed answer in the dialect of the
// path and aborts the connection.
func cutConnection(w http.ResponseWriter, path string) {
	switch {
	case strings.HasPrefix(path, "/model/"):
		w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		w.Write(eventFrame("messageStart", `{"role":"assistant"}`))
		w.Write(eventFrame("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"Hel"}}`))
	case path == "/v1/chat/completions":
		sse(w, `data: {"id":"c1","object":"chat.completion.chunk","model":"model-1","choices":[{"index":0,"delta":{"role":"assistant","content":"Hel"}}]}`)
	case path == "/v1/responses":
		sse(w, `event: response.created`+"\n"+`data: {"type":"response.created","response":{"id":"r","object":"response","status":"in_progress"}}`,
			`event: response.output_text.delta`+"\n"+`data: {"type":"response.output_text.delta","item_id":"m","output_index":0,"content_index":0,"delta":"Hel"}`)
	case path == "/v1/messages":
		sse(w, `event: message_start`+"\n"+`data: {"type":"message_start","message":{"id":"m","type":"message","role":"assistant","content":[],"usage":{"input_tokens":6,"output_tokens":1}}}`,
			`event: content_block_start`+"\n"+`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`event: content_block_delta`+"\n"+`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}`)
	case path == "/v2/chat":
		sse(w, `event: message-start`+"\n"+`data: {"id":"co1","type":"message-start","delta":{"message":{"role":"assistant","content":[],"tool_calls":[]}}}`,
			`event: content-delta`+"\n"+`data: {"type":"content-delta","index":0,"delta":{"message":{"content":{"text":"Hel"}}}}`)
	default:
		sse(w, `data: {"modelVersion":"model-1","candidates":[{"content":{"role":"model","parts":[{"text":"Hel"}]}}]}`)
	}
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	panic(http.ErrAbortHandler)
}

// upstreamDialects are the six provider dialects of the matrix.
var upstreamDialects = []string{"openai", "openai-responses", "anthropic", "gemini", "cohere", "bedrock"}

// ingressDialects are the four client routes of the matrix.
var ingressDialects = []string{"chat", "responses", "messages", "generate_content"}

// translationServer builds a gateway with one alias "m" serving the
// ingress capability through one target of the upstream dialect, on the
// fake. Bedrock goes to the fake through a custom endpoint, which is item 1
// of the same round.
func translationServer(t *testing.T, u *dialectUpstream, ingress, upstream string) *Server {
	t.Helper()
	t.Setenv("TEST_PROVIDER_KEY", "upstream-secret")
	hash := sha256Hex(testToken)
	p := config.Provider{ID: "up", APIKeyEnv: "TEST_PROVIDER_KEY"}
	target := config.Target{Provider: "up", Model: "model-1"}
	switch upstream {
	case "openai":
		p.Protocol, p.BaseURL = "openai", u.srv.URL+"/v1"
		target.API = config.TargetAPIChatCompletions
	case "openai-responses":
		p.Protocol, p.BaseURL = "openai", u.srv.URL+"/v1"
		target.API = config.TargetAPIResponses
	case "anthropic":
		p.Protocol, p.BaseURL = "anthropic", u.srv.URL+"/v1"
	case "gemini":
		p.Protocol, p.BaseURL = "gemini", u.srv.URL
	case "cohere":
		p.Protocol, p.BaseURL = "cohere", u.srv.URL+"/v2"
	case "bedrock":
		p.Protocol, p.BaseURL, p.CustomEndpoint, p.AllowInsecureHTTP = "bedrock", u.srv.URL, true, true
	}
	// The fixtures' admission bound: quotaServer runs this gateway on
	// PostgreSQL.
	c := &config.Config{Version: 1, Storage: config.Storage{Database: config.DatabaseConfig{AdmissionTimeout: gatewaytest.AdmissionTimeout, AdminTimeout: gatewaytest.AdmissionTimeout, BackgroundTimeout: gatewaytest.AdmissionTimeout}}, Features: map[string]bool{"manual_price_catalog": true}, Keys: gatewaytest.BootstrapKeys(config.Key{ID: "test", Principal: "app", Kind: "service_account", SHA256: hash, AllowedModels: []string{"m"}, Scopes: []string{"route:*"}}),
		Providers: []config.Provider{p}, Models: []config.Model{{ID: "m", Capabilities: []string{ingress}, Targets: []config.Target{target}}},
		PriceBook: []config.ManualPrice{gatewaytest.ManualTextPrice(p.ID, target.Model)}}
	for _, capability := range ingressDialects {
		c.Features[config.InferenceCapabilityFlags[capability]] = true
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("%s>%s config: %v", ingress, upstream, err)
	}
	return New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
}
