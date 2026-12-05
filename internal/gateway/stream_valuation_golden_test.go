package gateway

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The golden file records what the stream usage observer concludes from a
// corpus of event streams in every dialect: the measurement, the valuation
// reason and tokens, and the cache counters it saw. It was written before
// the per-event decode was narrowed and must not change with it.
//
// Changed only the lines of events whose usage the parsers refuse
// (chat "usage invalid" and "usage not object"; Gemini "flex tier",
// "provisioned traffic", "image modality", "usage total mismatch", "usage
// duplicate last bad" and "usage null"; Messages "delta without usage" and
// "output decreases"): the walk used to clear specialized_usage_unresolved,
// leaving an empty reason, and in "usage null" the later chunk's count was
// then valued. They now record specialized_usage_unresolved and no tokens;
// in "usage null" the refusal comes on the first chunk, so the later
// chunks' cache counters are no longer collected (cacheRead=false).
//
// Prices documented Gemini usage instead of refusing it, and
// changed only these lines: "flex tier" and "provisioned traffic" now
// record their tokens with ServiceTier flex and provisioned (the tier also
// shows in the result's tier column), "image modality" records the prompt
// as media (InputImage, unpriced unless the rate publishes an image input
// price), and "inline data part" sets the returned image aside and stays
// unknown as media_usage_unreported, because its usage counts no IMAGE
// output; with [rate+cache] the earlier cache_usage_unreported now wins.
// The cases after "model key" were added with it.
var updateStreamValuationGolden = flag.Bool("update-stream-valuation-golden", false, "rewrite testdata/stream_valuation_golden.txt")

const streamValuationGolden = "testdata/stream_valuation_golden.txt"

type streamValuationCase struct {
	name, profile, stream string
}

func goldenEvent(data string) string { return "data: " + data + "\n\n" }

func goldenNamed(kind, data string) string { return "event: " + kind + "\n" + goldenEvent(data) }

// goldenChat builds a chat stream: one chunk per delta, a finishing chunk,
// a usage-only chunk (when usage is not empty) and [DONE].
func goldenChat(head string, deltas []string, finish, usage string) string {
	var b strings.Builder
	for _, delta := range deltas {
		b.WriteString(goldenEvent(`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,` + head + `"choices":[{"index":0,"delta":` + delta + `,"finish_reason":null}]}`))
	}
	b.WriteString(goldenEvent(`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,` + head + `"choices":[{"index":0,"delta":{},"finish_reason":"` + finish + `"}]}`))
	if usage != "" {
		b.WriteString(goldenEvent(`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,` + head + `"choices":[],"usage":` + usage + `}`))
	}
	b.WriteString(goldenEvent("[DONE]"))
	return b.String()
}

func goldenContent(n int) []string {
	deltas := make([]string, n)
	for i := range deltas {
		deltas[i] = `{"content":"ok "}`
	}
	return deltas
}

const (
	goldenUsage       = `{"prompt_tokens":8,"completion_tokens":16,"total_tokens":24}`
	goldenUsageCached = `{"prompt_tokens":40,"completion_tokens":12,"total_tokens":52,"prompt_tokens_details":{"cached_tokens":32}}`
	goldenUsageOpenAI = `{"prompt_tokens":40,"completion_tokens":12,"total_tokens":52,"prompt_tokens_details":{"cached_tokens":0,"audio_tokens":0},"completion_tokens_details":{"reasoning_tokens":0,"audio_tokens":0,"accepted_prediction_tokens":0,"rejected_prediction_tokens":0}}`
)

func goldenChatCases() []streamValuationCase {
	m := `"model":"m",`
	mock := goldenChat(m, goldenContent(16), "stop", goldenUsage)
	openai := goldenEvent(`{"id":"chatcmpl-2","object":"chat.completion.chunk","created":1,"model":"m","service_tier":"default","system_fingerprint":"fp_1","choices":[{"index":0,"delta":{"role":"assistant","content":"","refusal":null},"logprobs":null,"finish_reason":null}],"usage":null,"obfuscation":"a1"}`) +
		goldenEvent(`{"id":"chatcmpl-2","object":"chat.completion.chunk","created":1,"model":"m","service_tier":"default","system_fingerprint":"fp_1","choices":[{"index":0,"delta":{"content":"Hel"},"logprobs":null,"finish_reason":null}],"usage":null,"obfuscation":"b2"}`) +
		goldenEvent(`{"id":"chatcmpl-2","object":"chat.completion.chunk","created":1,"model":"m","service_tier":"default","system_fingerprint":"fp_1","choices":[{"index":0,"delta":{"content":"lo \"q\" \\ \u00e9"},"logprobs":null,"finish_reason":null}],"usage":null,"obfuscation":"c3"}`) +
		goldenEvent(`{"id":"chatcmpl-2","object":"chat.completion.chunk","created":1,"model":"m","service_tier":"default","system_fingerprint":"fp_1","choices":[{"index":0,"delta":{},"logprobs":null,"finish_reason":"stop"}],"usage":null,"obfuscation":"d4"}`) +
		goldenEvent(`{"id":"chatcmpl-2","object":"chat.completion.chunk","created":1,"model":"m","service_tier":"default","system_fingerprint":"fp_1","choices":[],"usage":`+goldenUsageOpenAI+`,"obfuscation":"e5"}`) +
		goldenEvent("[DONE]")
	tiered := func(tier string) string {
		return goldenChat(m+`"service_tier":`+tier+`,`, goldenContent(3), "stop", goldenUsage)
	}
	repeated := goldenEvent(`{"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"content":"x"},"finish_reason":null}]}`) +
		goldenEvent(`{"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":`+goldenUsage+`}`) +
		goldenEvent(`{"id":"c","object":"chat.completion.chunk","model":"m","choices":[],"usage":`+goldenUsage+`}`) + goldenEvent("[DONE]")
	toolCalls := goldenChat(m, []string{
		`{"role":"assistant","content":null,"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"weather","arguments":""}}]}`,
		`{"tool_calls":[{"index":0,"function":{"arguments":"{}"}}]}`,
	}, "tool_calls", goldenUsage)
	deep := strings.Repeat("[", 40) + strings.Repeat("]", 40)
	twoChoices := goldenEvent(`{"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"content":"a"},"finish_reason":null},{"index":1,"delta":{"content":"b"},"finish_reason":null}]}`) +
		goldenEvent(`{"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"},{"index":1,"delta":{},"finish_reason":"length"}]}`) +
		goldenEvent(`{"id":"c","object":"chat.completion.chunk","model":"m","choices":[],"usage":`+goldenUsage+`}`) + goldenEvent("[DONE]")
	framed := "\xef\xbb\xbf: keep-alive\r\n" + "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\r\ndata: \"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"},\"finish_reason\":null}]}\r\n\r\n" +
		"data:{\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\r\r" +
		"event: message\ndata: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[],\"usage\":" + goldenUsage + "}\n\n" + "data: [DONE]\n\n"
	return []streamValuationCase{
		{"mock 16 tokens", "chat", mock},
		{"openai shape", "chat", openai},
		{"tier default", "chat", tiered(`"default"`)},
		{"tier priority", "chat", tiered(`"priority"`)},
		{"tier flex", "chat", tiered(`"flex"`)},
		{"tier null", "chat", tiered(`null`)},
		{"tier object", "chat", tiered(`{"x":1}`)},
		{"tier empty", "chat", tiered(`""`)},
		{"tier escaped", "chat", tiered(`"pr\u0069ority"`)},
		{"tier clash", "chat", strings.Replace(tiered(`"priority"`), `"service_tier":"priority"`, `"service_tier":"default"`, 1)},
		{"cache read", "chat", goldenChat(m, goldenContent(2), "stop", goldenUsageCached)},
		{"openai cache zero", "chat", goldenChat(m, goldenContent(2), "stop", goldenUsageOpenAI)},
		{"audio usage", "chat", goldenChat(m, goldenContent(2), "stop", `{"prompt_tokens":40,"completion_tokens":12,"total_tokens":52,"prompt_tokens_details":{"audio_tokens":3}}`)},
		{"reasoning usage", "chat", goldenChat(m, goldenContent(2), "stop", `{"prompt_tokens":40,"completion_tokens":12,"total_tokens":52,"completion_tokens_details":{"reasoning_tokens":5}}`)},
		{"usage repeated", "chat", repeated},
		{"usage repeated differently", "chat", strings.Replace(repeated, `"completion_tokens":16,"total_tokens":24}}`, `"completion_tokens":17,"total_tokens":25}}`, 1)},
		{"usage on running chunk", "chat", goldenEvent(`{"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"content":"x"},"finish_reason":null}],"usage":`+goldenUsage+`}`) + goldenEvent("[DONE]")},
		{"usage null everywhere", "chat", goldenChat(m+`"usage":null,`, goldenContent(3), "stop", "")},
		{"usage missing", "chat", goldenChat(m, goldenContent(3), "stop", "")},
		{"usage invalid", "chat", goldenChat(m, goldenContent(1), "stop", `{"prompt_tokens":-1,"completion_tokens":2}`)},
		{"usage not object", "chat", goldenChat(m, goldenContent(1), "stop", `[1]`)},
		{"malformed event", "chat", goldenEvent(`{"id":"c","model":"m","choices":[{"index":0,"delta":{"content":"x"}`) + mock},
		{"trailing data", "chat", goldenEvent(`{"id":"c","object":"chat.completion.chunk","model":"m","choices":[]} {"x":1}`) + mock},
		{"array event", "chat", goldenEvent(`[{"model":"other"}]`) + mock},
		{"string event", "chat", goldenEvent(`"text"`) + mock},
		{"model mismatch", "chat", goldenChat(`"model":"other",`, goldenContent(2), "stop", goldenUsage)},
		{"model mismatch late", "chat", goldenReplaceLast(mock, `"model":"m"`, `"model":"other"`)},
		{"model empty", "chat", goldenChat(`"model":"",`, goldenContent(2), "stop", goldenUsage)},
		{"model not string", "chat", goldenChat(`"model":{"name":"other"},`, goldenContent(2), "stop", goldenUsage)},
		{"model snapshot", "chat", goldenChat(`"model":"m-2024-07-18",`, goldenContent(2), "stop", goldenUsage)},
		{"model escaped key", "chat", goldenChat(`"mod\u0065l":"other",`, goldenContent(2), "stop", goldenUsage)},
		{"model escaped value", "chat", goldenChat(`"model":"\u006d",`, goldenContent(2), "stop", goldenUsage)},
		{"model duplicate last good", "chat", goldenChat(`"model":"other","model":"m",`, goldenContent(2), "stop", goldenUsage)},
		{"model duplicate last bad", "chat", goldenChat(`"model":"m","model":"other",`, goldenContent(2), "stop", goldenUsage)},
		{"model upper case key", "chat", goldenChat(`"Model":"other",`, goldenContent(2), "stop", goldenUsage)},
		{"model version", "chat", goldenChat(m+`"modelVersion":"other",`, goldenContent(2), "stop", goldenUsage)},
		{"keys inside strings", "chat", goldenChat(m, []string{`{"content":"\"usage\":{\"prompt_tokens\":1},\"model\":\"x\",\"type\":\"image\",\"service_tier\":\"flex\""}`}, "stop", goldenUsage)},
		{"escaped type image", "chat", goldenChat(m, []string{`{"content":[{"t\u0079pe":"image"}]}`}, "stop", goldenUsage)},
		{"type escaped value", "chat", goldenChat(m, []string{`{"content":[{"type":"im\u0061ge"}]}`}, "stop", goldenUsage)},
		{"type text part", "chat", goldenChat(m, []string{`{"content":[{"type":"text","text":"hi"}]}`}, "stop", goldenUsage)},
		{"type hosted call", "chat", goldenChat(m, []string{`{"content":[{"type":"web_search_call","id":"w"}]}`}, "stop", goldenUsage)},
		{"type duplicate last text", "chat", goldenChat(m, []string{`{"content":[{"type":"image","type":"text"}]}`}, "stop", goldenUsage)},
		{"type not string", "chat", goldenChat(m, []string{`{"content":[{"type":{"kind":"image"}}]}`}, "stop", goldenUsage)},
		{"role function", "chat", goldenChat(m, []string{`{"role":"function","content":"x"}`}, "stop", goldenUsage)},
		{"role escaped function", "chat", goldenChat(m, []string{`{"role":"f\u0075nction","content":"x"}`}, "stop", goldenUsage)},
		{"reasoning content", "chat", goldenChat(m, []string{`{"reasoning_content":"think"}`, `{"reasoning":"more"}`, `{"content":"ok"}`}, "stop", goldenUsage)},
		{"reasoning object", "chat", goldenChat(m, []string{`{"reasoning":{"text":"think"}}`}, "stop", goldenUsage)},
		{"tool calls", "chat", toolCalls},
		{"audio delta", "chat", goldenChat(m, []string{`{"content":null,"audio":{"id":"a"}}`}, "stop", goldenUsage)},
		{"audio null", "chat", goldenChat(m, []string{`{"content":"x","audio":null}`}, "stop", goldenUsage)},
		{"cache key in delta", "chat", goldenChat(m, []string{`{"content":"x","cache_hint":1}`}, "stop", goldenUsage)},
		{"cache key zero", "chat", goldenChat(m, []string{`{"content":"x","cache_hint":0}`}, "stop", goldenUsage)},
		{"stream key", "chat", goldenChat(m+`"stream":"yes",`, goldenContent(1), "stop", goldenUsage)},
		{"stream bool", "chat", goldenChat(m+`"stream":true,`, goldenContent(1), "stop", goldenUsage)},
		{"object response echo", "chat", goldenChat(m+`"object":"response","tools":[],`, goldenContent(1), "stop", goldenUsage)},
		{"message key", "chat", goldenChat(m+`"message":{"model":"other"},`, goldenContent(1), "stop", goldenUsage)},
		{"response key", "chat", goldenChat(m+`"response":{"model":"other"},`, goldenContent(1), "stop", goldenUsage)},
		{"usage metadata in chat", "chat", goldenChat(m+`"usageMetadata":{"promptTokenCount":3},`, goldenContent(1), "stop", goldenUsage)},
		{"logprobs object", "chat", goldenEvent(`{"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"content":"x"},"logprobs":{"content":[{"token":"x","logprob":-0.1,"bytes":[120],"top_logprobs":[]}],"refusal":null},"finish_reason":null}]}`) +
			goldenEvent(`{"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`) + goldenEvent(`{"id":"c","object":"chat.completion.chunk","model":"m","choices":[],"usage":`+goldenUsage+`}`) + goldenEvent("[DONE]")},
		{"deep nesting", "chat", goldenChat(m, []string{`{"content":"x","logprobs":` + deep + `}`}, "stop", goldenUsage)},
		{"invalid number", "chat", goldenChat(m, []string{`{"content":"x","index":01}`}, "stop", goldenUsage)},
		{"invalid utf8 key", "chat", goldenChat(m, []string{"{\"content\":\"x\",\"typ\xff\":\"image\"}"}, "stop", goldenUsage)},
		{"invalid utf8 value", "chat", goldenChat(m, []string{"{\"content\":[{\"type\":\"image\xff\"}]}"}, "stop", goldenUsage)},
		{"two choices", "chat", twoChoices},
		{"framing crlf comments bom", "chat", framed},
		{"cut stream", "chat", mock[:len(mock)/2]},
		{"cut mid line", "chat", mock[:len(mock)-len("data: [DONE]\n\n")-7]},
		{"no done", "chat", strings.TrimSuffix(mock, goldenEvent("[DONE]"))},
		{"event after done", "chat", mock + goldenEvent(`{"id":"c","object":"chat.completion.chunk","model":"m","choices":[]}`)},
		{"done twice", "chat", mock + goldenEvent("[DONE]")},
		{"provider error", "chat", goldenEvent(`{"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"content":"x"},"finish_reason":null}]}`) + goldenEvent(`{"error":{"message":"overloaded","type":"server_error"}}`)},
		{"error null", "chat", goldenChat(m+`"error":null,`, goldenContent(1), "stop", goldenUsage)},
		{"empty data event", "chat", "data:\n\n" + mock},
		{"oversized event", "chat", goldenChat(m, []string{`{"content":"` + strings.Repeat("a", streamUsageMaxEventBytes) + `"}`}, "stop", goldenUsage)},
	}
}

func goldenResponsesCases() []streamValuationCase {
	response := func(status, extra, usage string) string {
		return `{"id":"resp_1","object":"response","created_at":1,"status":"` + status + `","model":"m","output":[],"tools":[],"reasoning":{"effort":null,"summary":null},"tool_choice":"auto","parallel_tool_calls":true,` + extra + `"usage":` + usage + `}`
	}
	usage := `{"input_tokens":40,"input_tokens_details":{"cached_tokens":32},"output_tokens":12,"output_tokens_details":{"reasoning_tokens":4},"total_tokens":52}`
	body := func(items string) string {
		return goldenNamed("response.created", `{"type":"response.created","sequence_number":0,"response":`+response("in_progress", `"service_tier":"auto",`, "null")+`}`) +
			goldenNamed("response.in_progress", `{"type":"response.in_progress","sequence_number":1,"response":`+response("in_progress", `"service_tier":"auto",`, "null")+`}`) + items
	}
	text := goldenNamed("response.output_item.added", `{"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"msg_1","type":"message","status":"in_progress","content":[],"role":"assistant"}}`) +
		goldenNamed("response.content_part.added", `{"type":"response.content_part.added","sequence_number":3,"item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","annotations":[],"logprobs":[],"text":""}}`) +
		goldenNamed("response.output_text.delta", `{"type":"response.output_text.delta","sequence_number":4,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"Hel","logprobs":[],"obfuscation":"x"}`) +
		goldenNamed("response.output_text.delta", `{"type":"response.output_text.delta","sequence_number":5,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"lo","logprobs":[],"obfuscation":"y"}`) +
		goldenNamed("response.output_text.done", `{"type":"response.output_text.done","sequence_number":6,"item_id":"msg_1","output_index":0,"content_index":0,"text":"Hello","logprobs":[]}`) +
		goldenNamed("response.content_part.done", `{"type":"response.content_part.done","sequence_number":7,"item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","annotations":[],"logprobs":[],"text":"Hello"}}`) +
		goldenNamed("response.output_item.done", `{"type":"response.output_item.done","sequence_number":8,"output_index":0,"item":{"id":"msg_1","type":"message","status":"completed","content":[{"type":"output_text","annotations":[],"logprobs":[],"text":"Hello"}],"role":"assistant"}}`)
	completed := func(kind, status, extra, usage string) string {
		return goldenNamed(kind, `{"type":"`+kind+`","sequence_number":9,"response":`+response(status, extra, usage)+`}`)
	}
	reasoning := goldenNamed("response.output_item.added", `{"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[]}}`) +
		goldenNamed("response.reasoning_summary_text.delta", `{"type":"response.reasoning_summary_text.delta","sequence_number":3,"item_id":"rs_1","output_index":0,"summary_index":0,"delta":"think"}`)
	function := goldenNamed("response.output_item.added", `{"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"fc_1","type":"function_call","status":"in_progress","arguments":"","call_id":"call_1","name":"weather"}}`) +
		goldenNamed("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","sequence_number":3,"item_id":"fc_1","output_index":0,"delta":"{}"}`)
	hosted := goldenNamed("response.output_item.added", `{"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"ws_1","type":"web_search_call","status":"in_progress"}}`)
	return []streamValuationCase{
		{"text default tier", "responses", body(text) + completed("response.completed", "completed", `"service_tier":"default",`, usage)},
		{"text priority tier", "responses", body(text) + completed("response.completed", "completed", `"service_tier":"priority",`, usage)},
		{"text tier object", "responses", body(text) + completed("response.completed", "completed", `"service_tier":{"x":1},`, usage)},
		{"text no tier", "responses", body(text) + completed("response.completed", "completed", "", usage)},
		{"incomplete", "responses", body(text) + completed("response.incomplete", "incomplete", `"incomplete_details":{"reason":"max_output_tokens"},`, usage)},
		{"failed", "responses", body(text) + completed("response.failed", "failed", "", usage)},
		{"status mismatch", "responses", body(text) + completed("response.completed", "failed", "", usage)},
		{"usage null", "responses", body(text) + completed("response.completed", "completed", "", "null")},
		{"usage plain", "responses", body(text) + completed("response.completed", "completed", "", `{"input_tokens":10,"output_tokens":2,"total_tokens":12}`)},
		{"completed twice", "responses", body(text) + completed("response.completed", "completed", "", usage) + completed("response.completed", "completed", "", usage)},
		{"event after completed", "responses", body(text) + completed("response.completed", "completed", "", usage) + text},
		{"no terminal", "responses", body(text)},
		{"reasoning summary", "responses", body(reasoning) + completed("response.completed", "completed", "", usage)},
		{"function call", "responses", body(function) + completed("response.completed", "completed", "", usage)},
		{"hosted call", "responses", body(hosted) + completed("response.completed", "completed", "", usage)},
		{"model mismatch", "responses", strings.Replace(body(text)+completed("response.completed", "completed", "", usage), `"model":"m"`, `"model":"other"`, -1)},
		{"event name mismatch", "responses", body(strings.Replace(text, "event: response.output_text.done", "event: response.output_text.delta", 1)) + completed("response.completed", "completed", "", usage)},
		{"error event", "responses", body(text) + goldenNamed("error", `{"type":"error","code":"server_error","message":"x"}`)},
	}
}

func goldenMessagesCases() []streamValuationCase {
	start := func(usage string) string {
		return goldenNamed("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"stop_reason":null,"stop_sequence":null,"usage":`+usage+`}}`)
	}
	startUsage := `{"input_tokens":40,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1,"service_tier":"standard"}`
	cacheUsage := `{"input_tokens":40,"cache_creation_input_tokens":20,"cache_read_input_tokens":10,"cache_creation":{"ephemeral_5m_input_tokens":20,"ephemeral_1h_input_tokens":0},"output_tokens":1}`
	hourUsage := `{"input_tokens":40,"cache_creation_input_tokens":20,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":20},"output_tokens":1}`
	text := goldenNamed("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`) +
		goldenNamed("ping", `{"type": "ping"}`) +
		goldenNamed("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}`) +
		goldenNamed("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}}`) +
		goldenNamed("content_block_stop", `{"type":"content_block_stop","index":0}`)
	delta := func(usage string) string {
		return goldenNamed("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":`+usage+`}`)
	}
	stop := goldenNamed("message_stop", `{"type":"message_stop"}`)
	thinking := goldenNamed("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`) +
		goldenNamed("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hmm"}}`) +
		goldenNamed("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"abc"}}`)
	realThinking := goldenNamed("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`) +
		goldenNamed("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hmm"}}`) +
		goldenNamed("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"abc"}}`) +
		goldenNamed("content_block_stop", `{"type":"content_block_stop","index":0}`) +
		goldenNamed("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`) +
		goldenNamed("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"182"}}`) +
		goldenNamed("content_block_stop", `{"type":"content_block_stop","index":1}`)
	tool := goldenNamed("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"weather","input":{}}}`) +
		goldenNamed("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"city\": \"Rio\"}"}}`) +
		goldenNamed("content_block_stop", `{"type":"content_block_stop","index":1}`)
	server := goldenNamed("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{}}}`)
	return []streamValuationCase{
		{"text", "messages", start(startUsage) + text + delta(`{"output_tokens":12}`) + stop},
		{"cache five minutes", "messages", start(cacheUsage) + text + delta(`{"output_tokens":12}`) + stop},
		{"cache one hour", "messages", start(hourUsage) + text + delta(`{"output_tokens":12}`) + stop},
		{"cache totals in delta", "messages", start(cacheUsage) + text + delta(`{"input_tokens":40,"cache_creation_input_tokens":20,"cache_read_input_tokens":10,"output_tokens":12}`) + stop},
		{"thinking", "messages", start(startUsage) + thinking + delta(`{"output_tokens":12}`) + stop},
		// The shape a current Claude model streams (measured live):
		// the block opens with an empty signature, a text block follows and
		// the last usage names the thinking tokens inside the output.
		{"thinking, real shape", "messages", start(startUsage) + realThinking + delta(`{"input_tokens":40,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":146,"output_tokens_details":{"thinking_tokens":143}}`) + stop},
		{"thinking above the output", "messages", start(startUsage) + realThinking + delta(`{"output_tokens":12,"output_tokens_details":{"thinking_tokens":13}}`) + stop},
		{"thinking, redacted", "messages", start(startUsage) + goldenNamed("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":"b3BhcXVl"}}`) + goldenNamed("content_block_stop", `{"type":"content_block_stop","index":0}`) + delta(`{"output_tokens":12}`) + stop},
		{"thinking as an object in a block", "messages", start(startUsage) + goldenNamed("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":{"type":"adaptive"}}}`) + delta(`{"output_tokens":12}`) + stop},
		{"tool use", "messages", start(startUsage) + tool + delta(`{"output_tokens":12}`) + stop},
		{"server tool", "messages", start(startUsage) + server + delta(`{"output_tokens":12}`) + stop},
		{"delta before start", "messages", text + delta(`{"output_tokens":12}`) + stop},
		{"no stop", "messages", start(startUsage) + text + delta(`{"output_tokens":12}`)},
		{"output decreases", "messages", start(startUsage) + text + delta(`{"output_tokens":12}`) + delta(`{"output_tokens":3}`) + stop},
		{"delta without usage", "messages", start(startUsage) + text + goldenNamed("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`) + stop},
		{"model mismatch", "messages", strings.Replace(start(startUsage), `"model":"m"`, `"model":"other"`, 1) + text + delta(`{"output_tokens":12}`) + stop},
		{"event name mismatch", "messages", start(startUsage) + strings.Replace(text, "event: ping", "event: content_block_delta", 1) + delta(`{"output_tokens":12}`) + stop},
		{"error event", "messages", start(startUsage) + text + goldenNamed("error", `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)},
		{"tier priority", "messages", start(strings.Replace(startUsage, `"standard"`, `"priority"`, 1)) + text + delta(`{"output_tokens":12}`) + stop},
		{"model in delta", "messages", start(startUsage) + goldenNamed("content_block_delta", `{"type":"content_block_delta","index":0,"model":"other","delta":{"type":"text_delta","text":"x"}}`) + delta(`{"output_tokens":12}`) + stop},
	}
}

func goldenGeminiCases() []streamValuationCase {
	chunk := func(text, finish, usage string) string {
		f := ""
		if finish != "" {
			f = `,"finishReason":"` + finish + `"`
		}
		u := ""
		if usage != "" {
			u = `,"usageMetadata":` + usage
		}
		return goldenEvent(`{"candidates":[{"content":{"parts":[{"text":"` + text + `"}],"role":"model"},"index":0` + f + `}]` + u + `,"modelVersion":"m","responseId":"r1"}`)
	}
	running := func(n int) string {
		return fmt.Sprintf(`{"promptTokenCount":10,"candidatesTokenCount":%d,"totalTokenCount":%d,"promptTokensDetails":[{"modality":"TEXT","tokenCount":10}]}`, n, 10+n)
	}
	stream := chunk("Hel", "", running(1)) + chunk("lo", "", running(2)) + chunk(" there", "STOP", running(3))
	return []streamValuationCase{
		{"running usage", "generate_content", stream},
		{"usage before finish only", "generate_content", chunk("Hel", "", running(1)) + chunk("lo", "STOP", "")},
		{"usage only at end", "generate_content", chunk("Hel", "", "") + chunk("lo", "", "") + chunk("!", "STOP", running(3))},
		{"cached content", "generate_content", chunk("Hel", "", running(1)) + chunk("lo", "STOP", `{"promptTokenCount":10,"cachedContentTokenCount":6,"candidatesTokenCount":2,"totalTokenCount":12}`)},
		{"thoughts", "generate_content", chunk("Hel", "STOP", `{"promptTokenCount":10,"candidatesTokenCount":2,"thoughtsTokenCount":5,"totalTokenCount":17}`)},
		{"thought part", "generate_content", goldenEvent(`{"candidates":[{"content":{"parts":[{"text":"hmm","thought":true}],"role":"model"},"index":0}],"usageMetadata":`+running(1)+`,"modelVersion":"m"}`) + chunk("lo", "STOP", running(2))},
		{"thought signature", "generate_content", goldenEvent(`{"candidates":[{"content":{"parts":[{"text":"hi","thoughtSignature":"c2ln"}],"role":"model"},"index":0}],"usageMetadata":`+running(1)+`,"modelVersion":"m"}`) + chunk("lo", "STOP", running(2))},
		{"model mismatch", "generate_content", strings.Replace(stream, `"modelVersion":"m"`, `"modelVersion":"other"`, -1)},
		{"model mismatch last chunk", "generate_content", chunk("Hel", "", running(1)) + strings.Replace(chunk("lo", "STOP", running(2)), `"modelVersion":"m"`, `"modelVersion":"other"`, 1)},
		{"blocked prompt", "generate_content", goldenEvent(`{"promptFeedback":{"blockReason":"SAFETY"},"usageMetadata":{"promptTokenCount":10,"totalTokenCount":10},"modelVersion":"m"}`)},
		{"two candidates", "generate_content", goldenEvent(`{"candidates":[{"content":{"parts":[{"text":"a"}],"role":"model"},"index":0},{"content":{"parts":[{"text":"b"}],"role":"model"},"index":1}],"usageMetadata":`+running(2)+`,"modelVersion":"m"}`) + goldenEvent(`{"candidates":[{"content":{"parts":[{"text":""}],"role":"model"},"index":0,"finishReason":"STOP"},{"content":{"parts":[{"text":""}],"role":"model"},"index":1,"finishReason":"STOP"}],"usageMetadata":`+running(2)+`,"modelVersion":"m"}`)},
		{"usage null", "generate_content", chunk("Hel", "", "null") + chunk("lo", "STOP", running(2))},
		{"provisioned traffic", "generate_content", chunk("Hel", "STOP", `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"trafficType":"PROVISIONED_THROUGHPUT"}`)},
		{"flex tier", "generate_content", chunk("Hel", "STOP", `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"serviceTier":"flex"}`)},
		{"usage duplicate last good", "generate_content", goldenEvent(`{"candidates":[{"content":{"parts":[{"text":"x"}],"role":"model"},"index":0,"finishReason":"STOP"}],"usageMetadata":{"trafficType":"PROVISIONED_THROUGHPUT"},"usageMetadata":` + running(1) + `,"modelVersion":"m"}`)},
		{"usage duplicate last bad", "generate_content", goldenEvent(`{"candidates":[{"content":{"parts":[{"text":"x"}],"role":"model"},"index":0,"finishReason":"STOP"}],"usageMetadata":` + running(1) + `,"usageMetadata":{"trafficType":"PROVISIONED_THROUGHPUT"},"modelVersion":"m"}`)},
		{"usage escaped key", "generate_content", goldenEvent(`{"candidates":[{"content":{"parts":[{"text":"x"}],"role":"model"},"index":0,"finishReason":"STOP"}],"usage\u004detadata":` + running(1) + `,"modelVersion":"m"}`)},
		{"usage total mismatch", "generate_content", chunk("Hel", "STOP", `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":99}`)},
		{"usage decreasing", "generate_content", chunk("Hel", "", running(3)) + chunk("lo", "STOP", running(2))},
		{"image modality", "generate_content", chunk("Hel", "STOP", `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"promptTokensDetails":[{"modality":"IMAGE","tokenCount":10}]}`)},
		{"inline data part", "generate_content", goldenEvent(`{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"AA=="}}],"role":"model"},"index":0,"finishReason":"STOP"}],"usageMetadata":` + running(1) + `,"modelVersion":"m"}`)},
		{"no finish", "generate_content", chunk("Hel", "", running(1)) + chunk("lo", "", running(2))},
		{"candidate index out of range", "generate_content", goldenEvent(`{"candidates":[{"content":{"parts":[{"text":"x"}]},"index":99,"finishReason":"STOP"}],"usageMetadata":` + running(1) + `,"modelVersion":"m"}`)},
		{"usage metadata with usage", "generate_content", goldenEvent(`{"candidates":[{"content":{"parts":[{"text":"x"}],"role":"model"},"index":0,"finishReason":"STOP"}],"usage":{"prompt_tokens":1},"usageMetadata":` + running(1) + `,"modelVersion":"m"}`)},
		{"model key", "generate_content", strings.Replace(stream, `"modelVersion":"m"`, `"model":"other"`, 1)},
		// Image output in a stream.
		{"image output", "generate_content", goldenEvent(`{"candidates":[{"content":{"parts":[{"text":"a cat"},{"inlineData":{"mimeType":"image/png","data":"AA=="}}],"role":"model"},"index":0,"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1300,"totalTokenCount":1310,"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":1290}]},"modelVersion":"m"}`)},
		{"audio prompt", "generate_content", chunk("Hel", "STOP", `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"promptTokensDetails":[{"modality":"TEXT","tokenCount":4},{"modality":"AUDIO","tokenCount":6}]}`)},
		{"priority traffic", "generate_content", chunk("Hel", "STOP", `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"trafficType":"ON_DEMAND_PRIORITY"}`)},
		{"flex traffic", "generate_content", chunk("Hel", "STOP", `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"trafficType":"ON_DEMAND_FLEX"}`)},
		{"batch traffic", "generate_content", chunk("Hel", "STOP", `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"trafficType":"BATCH"}`)},
		{"on demand flex tier", "generate_content", chunk("Hel", "STOP", `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"trafficType":"ON_DEMAND","serviceTier":"flex"}`)},
		{"tier conflict", "generate_content", chunk("Hel", "STOP", `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"trafficType":"ON_DEMAND_PRIORITY","serviceTier":"flex"}`)},
		{"unknown traffic", "generate_content", chunk("Hel", "STOP", `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"trafficType":"TRAFFIC_TYPE_UNSPECIFIED"}`)},
		{"derived text share", "generate_content", chunk("Hel", "STOP", `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":6}]}`)},
		{"details exceed count", "generate_content", chunk("Hel", "STOP", `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":12}]}`)},
		{"contradictory duplicate", "generate_content", chunk("Hel", "STOP", `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"promptTokensDetails":[{"modality":"TEXT","tokenCount":5},{"modality":"TEXT","tokenCount":6}]}`)},
		// Service tier changes inside a stream.
		{"tier change between chunks", "generate_content", chunk("Hel", "", `{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11,"serviceTier":"flex"}`) + chunk("lo", "STOP", `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"serviceTier":"priority"}`)},
		{"same tier on every chunk", "generate_content", chunk("Hel", "", `{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11,"serviceTier":"flex"}`) + chunk("lo", "STOP", `{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"serviceTier":"flex"}`)},
		{"large inline image", "generate_content", goldenEvent(`{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"` + strings.Repeat("A", 300<<10) + `"}}],"role":"model"},"index":0,"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1290,"totalTokenCount":1300,"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":1290}]},"modelVersion":"m"}`)},
	}
}

// goldenValuation is one valuation setting the stream is observed under.
type goldenValuation struct {
	name string
	make func() *valuationAttempt
}

func goldenValuations() []goldenValuation {
	rate := func(read, write bool) func() *valuationAttempt {
		return func() *valuationAttempt {
			v := &valuationAttempt{rate: &store.RateSnapshot{ModelID: "m", Unit: "per_million_text_tokens", CacheReadCounterRequired: read, CacheWriteCounterRequired: write}}
			v.snapshot = func(model string) (*store.RateSnapshot, string) {
				return &store.RateSnapshot{ModelID: model, Unit: "per_million_text_tokens", CacheReadCounterRequired: read, CacheWriteCounterRequired: write}, ""
			}
			return v
		}
	}
	return []goldenValuation{
		{"rate", rate(false, false)},
		{"rate+cache", rate(true, true)},
		{"no-rate", func() *valuationAttempt { return &valuationAttempt{} }},
		{"images", func() *valuationAttempt {
			v := rate(false, false)()
			v.images = true
			return v
		}},
		{"media", func() *valuationAttempt {
			return &valuationAttempt{rate: &store.RateSnapshot{ModelID: "m", Unit: "per_image"}}
		}},
		{"none", func() *valuationAttempt { return nil }},
	}
}

// goldenChunks feeds a stream to the observer in pieces of a fixed size,
// so an event split across reads is observed like a whole one.
type goldenChunks struct {
	data string
	size int
}

func (c *goldenChunks) Read(p []byte) (int, error) {
	if c.data == "" {
		return 0, io.EOF
	}
	n := min(len(p), c.size, len(c.data))
	copy(p, c.data[:n])
	c.data = c.data[n:]
	return n, nil
}

func observeGoldenStream(profile, stream string, valuation *valuationAttempt, size int) string {
	o := newStreamUsageObserver(profile)
	o.valuation = valuation
	reader := &goldenChunks{data: stream, size: size}
	buffer := make([]byte, 4096)
	for {
		n, err := reader.Read(buffer)
		if n > 0 {
			o.write(buffer[:n])
		}
		if err != nil {
			break
		}
	}
	result := o.finish("")
	count := func(p *int64) string {
		if p == nil {
			return "-"
		}
		return fmt.Sprint(*p)
	}
	line := fmt.Sprintf("status=%s term=%s in=%s out=%s cached=%s tier=%q reasoning=%s write=%s cacheRead=%t cacheWrite=%t",
		result.Status, result.Termination, count(result.InputTokens), count(result.OutputTokens), count(result.CachedInputTokens),
		result.ServiceTier, count(result.reasoning), count(result.cacheWrite), o.cacheRead, o.cacheWrite)
	if valuation != nil {
		tokens := "-"
		if valuation.tokens != nil {
			tokens = goldenTokens(*valuation.tokens)
		}
		model := "-"
		if valuation.rate != nil {
			model = valuation.rate.ModelID
		}
		line += fmt.Sprintf(" | reason=%q tokens=%s rate=%s", valuation.reason, tokens, model)
	}
	return line
}

// goldenTokens prints a measurement in the format the golden file was
// recorded in, before QuotaTokens had media categories; the
// media split is appended only when there is one.
func goldenTokens(t config.QuotaTokens) string {
	line := fmt.Sprintf("{Input:%d Output:%d CacheRead:%d CacheWrite:%d CacheWrite1h:%d ServiceTier:%s}", t.Input, t.Output, t.CacheRead, t.CacheWrite, t.CacheWrite1h, t.ServiceTier)
	if t.Media.Any() {
		line += fmt.Sprintf("+media%+v", t.Media)
	}
	return line
}

func goldenStreamCorpus() []streamValuationCase {
	var cases []streamValuationCase
	for _, group := range [][]streamValuationCase{goldenChatCases(), goldenResponsesCases(), goldenMessagesCases(), goldenGeminiCases()} {
		cases = append(cases, group...)
	}
	return cases
}

func TestStreamValuationGolden(t *testing.T) {
	var lines []string
	seen := map[string]bool{}
	for _, tc := range goldenStreamCorpus() {
		key := tc.profile + "/" + tc.name
		if seen[key] {
			t.Fatalf("duplicate case %s", key)
		}
		seen[key] = true
		for _, valuation := range goldenValuations() {
			whole := observeGoldenStream(tc.profile, tc.stream, valuation.make(), len(tc.stream)+1)
			// Every split of the bytes, and a repeat, must conclude the same.
			for _, size := range []int{1, 2, 3, 7, 64, 4096} {
				if got := observeGoldenStream(tc.profile, tc.stream, valuation.make(), size); got != whole {
					t.Errorf("%s [%s] in %d-byte reads:\n got %s\nwant %s", key, valuation.name, size, got, whole)
				}
			}
			lines = append(lines, key+" ["+valuation.name+"] "+whole)
		}
	}
	sort.Strings(lines)
	got := strings.Join(lines, "\n") + "\n"
	if *updateStreamValuationGolden {
		if err := os.MkdirAll(filepath.Dir(streamValuationGolden), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(streamValuationGolden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(streamValuationGolden)
	if err != nil {
		t.Fatalf("%v (run with -update-stream-valuation-golden on the reference build)", err)
	}
	if got != string(want) {
		wantLines := strings.Split(string(want), "\n")
		gotLines := strings.Split(got, "\n")
		for i := 0; i < max(len(wantLines), len(gotLines)); i++ {
			var w, g string
			if i < len(wantLines) {
				w = wantLines[i]
			}
			if i < len(gotLines) {
				g = gotLines[i]
			}
			if w != g {
				t.Errorf("line %d:\n got %s\nwant %s", i+1, g, w)
			}
		}
	}
}

func goldenReplaceLast(s, old, new string) string {
	i := strings.LastIndex(s, old)
	return s[:i] + new + s[i+len(old):]
}
