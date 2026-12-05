package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The translation golden file records, for a corpus of provider streams in
// every upstream dialect the chat adapters translate (Anthropic Messages,
// Gemini, OpenAI Responses), what a translated stream produces end to end:
// the canonical Chat chunks the adapter writes and the error it returns,
// the measurement its provider meter proves, what the stream usage
// observer concludes from the translated stream (counters, termination and
// GenAI telemetry), and, for every ingress encoder (Messages, Responses,
// GenerateContent), the bytes a client receives. It also records the GenAI
// telemetry the observer reads from every native stream of the valuation
// corpus. It was written before the per-event decoding of the translated
// path was narrowed and must not change with it.
var updateStreamTranslationGolden = flag.Bool("update-stream-translation-golden", false, "rewrite testdata/stream_translation_golden.txt")

const streamTranslationGolden = "testdata/stream_translation_golden.txt"

// goldenVolatile matches what a translator or an encoder makes up per
// answer: random identifiers and the creation time.
var goldenVolatile = regexp.MustCompile(`[0-9a-f]{24,32}|"created(_at)?":[0-9]+`)

func normalizeTranslated(b []byte) string {
	return goldenVolatile.ReplaceAllStringFunc(string(b), func(s string) string {
		if strings.HasPrefix(s, `"created`) {
			name, _, _ := strings.Cut(s, ":")
			return name + ":0"
		}
		return "X"
	})
}

func goldenHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

type goldenUpstream struct {
	name, dialect, stream string
}

// goldenTranslatorExtras are the cases the valuation corpus does not have:
// characters every encoder must escape, keys a typed and a generic decode
// read differently, tools, reasoning, refusals, provider errors and cuts.
func goldenTranslatorExtras() []goldenUpstream {
	start := goldenNamed("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":40,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1}}}`)
	textStart := goldenNamed("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
	textDelta := func(text string) string {
		return goldenNamed("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":`+text+`}}`)
	}
	blockStop := goldenNamed("content_block_stop", `{"type":"content_block_stop","index":0}`)
	end := func(reason string) string {
		return goldenNamed("message_delta", `{"type":"message_delta","delta":{"stop_reason":"`+reason+`","stop_sequence":null},"usage":{"output_tokens":12}}`) + goldenNamed("message_stop", `{"type":"message_stop"}`)
	}
	special := `"<b>&amp;</b> \"q\" \\ \n\t\r \u0001 \u001f \u007f \u2028 \u2029 é 😀 \ud83d\ude00 \ud800 /"`
	invalidUTF8 := "\"bad \xff\xfe bytes \xc3\""
	tools := goldenNamed("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_a","name":"weather","input":{}}}`) +
		goldenNamed("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"city\":"}}`) +
		goldenNamed("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":" \"Rio <&>\"}"}}`) +
		goldenNamed("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":""}}`) +
		goldenNamed("content_block_stop", `{"type":"content_block_stop","index":1}`) +
		goldenNamed("content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_b","name":"time","input":{}}}`) +
		goldenNamed("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{}"}}`) +
		goldenNamed("content_block_delta", `{"type":"content_block_delta","index":9,"delta":{"type":"input_json_delta","partial_json":"{orphan}"}}`) +
		goldenNamed("content_block_stop", `{"type":"content_block_stop","index":2}`)
	thinking := goldenNamed("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`) +
		goldenNamed("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"step <1>"}}`) +
		goldenNamed("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"abc"}}`) + blockStop
	anthropic := []goldenUpstream{
		{"special characters", "anthropic", start + textStart + textDelta(special) + textDelta(`""`) + blockStop + end("end_turn")},
		{"invalid utf8", "anthropic", start + textStart + textDelta(invalidUTF8) + blockStop + end("end_turn")},
		{"tools", "anthropic", start + tools + end("tool_use")},
		{"thinking then text", "anthropic", start + thinking + textStart + textDelta(`"answer"`) + blockStop + end("max_tokens")},
		{"escaped type key", "anthropic", start + textStart + goldenNamed("content_block_delta", `{"\u0074ype":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"x"}}`) + blockStop + end("end_turn")},
		{"case folded keys", "anthropic", start + textStart + goldenNamed("content_block_delta", `{"TYPE":"content_block_delta","Index":0,"DELTA":{"Type":"text_delta","TEXT":"y"}}`) + blockStop + end("end_turn")},
		{"duplicate key", "anthropic", start + textStart + goldenNamed("content_block_delta", `{"type":"content_block_delta","index":0,"index":0,"delta":{"type":"text_delta","text":"z"}}`) + blockStop + end("end_turn")},
		{"duplicate nested key", "anthropic", start + textStart + goldenNamed("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"a","text":"b"}}`) + blockStop + end("end_turn")},
		{"deep event", "anthropic", start + textStart + goldenNamed("content_block_delta", `{"type":"content_block_delta","index":0,"x":`+strings.Repeat(`{"a":`, 70)+`1`+strings.Repeat(`}`, 70)+`,"delta":{"type":"text_delta","text":"d"}}`) + blockStop + end("end_turn")},
		{"type not a string", "anthropic", start + textStart + goldenNamed("content_block_delta", `{"type":5,"index":0,"delta":{"type":"text_delta","text":"n"}}`) + textDelta(`"after"`) + blockStop + end("end_turn")},
		{"unknown event", "anthropic", start + textStart + goldenNamed("future_event", `{"type":"future_event","payload":{"a":[1,2,3]}}`) + textDelta(`"t"`) + blockStop + end("end_turn")},
		{"trailing data", "anthropic", start + textStart + "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"t\"}} {}\n\n" + blockStop + end("end_turn")},
		{"invalid json", "anthropic", start + textStart + goldenNamed("content_block_delta", `{"type":"content_block_delta",`) + textDelta(`"t"`) + blockStop + end("end_turn")},
		{"data without space", "anthropic", strings.ReplaceAll(start+textStart+textDelta(`"t"`)+blockStop+end("end_turn"), "data: ", "data:")},
		{"message start without id", "anthropic", strings.Replace(start, `"id":"msg_1",`, "", 1) + textStart + textDelta(`"t"`) + blockStop + end("stop_sequence")},
		{"error without body", "anthropic", start + textStart + textDelta(`"t"`) + goldenNamed("error", `{"type":"error"}`)},
		{"no start", "anthropic", textStart + textDelta(`"t"`) + blockStop + end("end_turn")},
		{"nested event type", "anthropic", start + textStart + goldenNamed("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"x","usage":{"output_tokens":99}}}`) + blockStop + end("end_turn")},
		{"null members", "anthropic", start + textStart + goldenNamed("content_block_delta", `{"type":"content_block_delta","index":null,"delta":null}`) + goldenNamed("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":null}}`) + blockStop + end("end_turn")},
		{"usage in content delta", "anthropic", start + textStart + goldenNamed("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"x"},"usage":{"output_tokens":3}}`) + blockStop + end("end_turn")},
		{"message delta increases input", "anthropic", start + textStart + textDelta(`"t"`) + blockStop + goldenNamed("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":41,"output_tokens":12}}`) + goldenNamed("message_stop", `{"type":"message_stop"}`)},
	}

	gchunk := func(parts, finish, usage string) string {
		f := ""
		if finish != "" {
			f = `,"finishReason":"` + finish + `"`
		}
		u := ""
		if usage != "" {
			u = `,"usageMetadata":` + usage
		}
		return goldenEvent(`{"candidates":[{"content":{"parts":[` + parts + `],"role":"model"},"index":0` + f + `}]` + u + `,"modelVersion":"m","responseId":"r1"}`)
	}
	run := func(n int) string {
		return fmt.Sprintf(`{"promptTokenCount":10,"candidatesTokenCount":%d,"totalTokenCount":%d}`, n, 10+n)
	}
	gemini := []goldenUpstream{
		{"special characters", "gemini", gchunk(`{"text":`+special+`}`, "", run(1)) + gchunk(`{"text":"end"}`, "STOP", run(2))},
		{"invalid utf8", "gemini", gchunk(`{"text":`+invalidUTF8+`}`, "STOP", run(1))},
		{"function calls", "gemini", gchunk(`{"functionCall":{"name":"weather","args":{"city":"Rio <&>","n":[1,2.5,{"a":null}]}}}`, "", run(1)) + gchunk(`{"functionCall":{"name":"time","args":{}},"thoughtSignature":"c2ln"}`, "STOP", run(2))},
		{"two parts", "gemini", gchunk(`{"text":"hmm","thought":true},{"text":"a"},{"text":""},{"text":"b"}`, "", run(1)) + gchunk(`{"text":"c"}`, "MAX_TOKENS", run(2))},
		{"safety finish", "gemini", gchunk(`{"text":"a"}`, "SAFETY", run(1))},
		{"usage only chunk", "gemini", gchunk(`{"text":"a"}`, "STOP", "") + goldenEvent(`{"usageMetadata":`+run(1)+`,"modelVersion":"m"}`)},
		{"error chunk", "gemini", gchunk(`{"text":"a"}`, "", run(1)) + goldenEvent(`{"error":{"code":503,"message":"overloaded","status":"UNAVAILABLE"}}`)},
		{"invalid json", "gemini", gchunk(`{"text":"a"}`, "", run(1)) + goldenEvent(`{"candidates":[`)},
		{"grounding", "gemini", goldenEvent(`{"candidates":[{"content":{"parts":[{"text":"a"}],"role":"model"},"index":0,"groundingMetadata":{"webSearchQueries":["q"]},"finishReason":"STOP"}],"usageMetadata":` + run(1) + `,"modelVersion":"m"}`)},
		{"escaped keys", "gemini", goldenEvent(`{"c\u0061ndidates":[{"content":{"parts":[{"t\u0065xt":"a"}],"role":"model"},"index":0}],"usageMetadata":`+run(1)+`,"modelVersion":"m"}`) + gchunk(`{"text":"b"}`, "STOP", run(2))},
		{"case folded keys", "gemini", goldenEvent(`{"Candidates":[{"Content":{"Parts":[{"Text":"a"}],"role":"model"},"index":0}],"usageMetadata":`+run(1)+`,"modelVersion":"m"}`) + gchunk(`{"text":"b"}`, "STOP", run(2))},
		{"duplicate key", "gemini", goldenEvent(`{"candidates":[{"content":{"parts":[{"text":"a"}],"role":"model"},"index":0}],"usageMetadata":`+run(1)+`,"modelVersion":"m","modelVersion":"m"}`) + gchunk(`{"text":"b"}`, "STOP", run(2))},
		{"null usage and candidates", "gemini", goldenEvent(`{"candidates":null,"usageMetadata":null,"modelVersion":"m"}`) + gchunk(`{"text":"b"}`, "STOP", run(2))},
		{"blocked prompt with text", "gemini", gchunk(`{"text":"a"}`, "", run(1)) + goldenEvent(`{"promptFeedback":{"blockReason":"SAFETY"},"modelVersion":"m"}`)},
		{"finish unspecified", "gemini", gchunk(`{"text":"a"}`, "FINISH_REASON_UNSPECIFIED", run(1)) + gchunk(`{"text":"b"}`, "STOP", run(2))},
		{"model missing", "gemini", goldenEvent(`{"candidates":[{"content":{"parts":[{"text":"a"}],"role":"model"},"index":0,"finishReason":"STOP"}],"usageMetadata":` + run(1) + `}`)},
		{"cached thoughts", "gemini", gchunk(`{"text":"a"}`, "", run(1)) + gchunk(`{"text":"b"}`, "STOP", `{"promptTokenCount":10,"cachedContentTokenCount":4,"candidatesTokenCount":2,"thoughtsTokenCount":3,"totalTokenCount":15}`)},
		{"deep event", "gemini", goldenEvent(`{"candidates":[{"content":{"parts":[{"text":"a"}],"role":"model"},"index":0,"x":`+strings.Repeat(`[`, 70)+strings.Repeat(`]`, 70)+`}],"usageMetadata":`+run(1)+`,"modelVersion":"m"}`) + gchunk(`{"text":"b"}`, "STOP", run(2))},
		{"empty candidates", "gemini", goldenEvent(`{"candidates":[],"usageMetadata":`+run(1)+`,"modelVersion":"m"}`) + gchunk(`{"text":"b"}`, "STOP", run(2))},
		{"candidate not object", "gemini", goldenEvent(`{"candidates":[5],"usageMetadata":`+run(1)+`,"modelVersion":"m"}`) + gchunk(`{"text":"b"}`, "STOP", run(2))},
		{"finish not a string", "gemini", goldenEvent(`{"candidates":[{"content":{"parts":[{"text":"a"}]},"index":0,"finishReason":7}],"usageMetadata":`+run(1)+`,"modelVersion":"m"}`) + gchunk(`{"text":"b"}`, "STOP", run(2))},
		{"error null", "gemini", goldenEvent(`{"candidates":[{"content":{"parts":[{"text":"a"}]},"index":0}],"error":null,"usageMetadata":`+run(1)+`,"modelVersion":"m"}`) + gchunk(`{"text":"b"}`, "STOP", run(2))},
		{"prompt feedback empty", "gemini", goldenEvent(`{"candidates":[{"content":{"parts":[{"text":"a"}]},"index":0}],"promptFeedback":{},"usageMetadata":`+run(1)+`,"modelVersion":"m"}`) + gchunk(`{"text":"b"}`, "STOP", run(2))},
		{"model not a string", "gemini", goldenEvent(`{"candidates":[{"content":{"parts":[{"text":"a"}]},"index":0}],"usageMetadata":`+run(1)+`,"modelVersion":5}`) + gchunk(`{"text":"b"}`, "STOP", run(2))},
	}

	rcreated := goldenNamed("response.created", `{"type":"response.created","sequence_number":0,"response":{"id":"resp_9","object":"response","created_at":1,"status":"in_progress","model":"m","output":[],"usage":null}}`)
	rdelta := func(kind, delta string) string {
		return goldenNamed(kind, `{"type":"`+kind+`","sequence_number":3,"item_id":"msg_1","output_index":0,"content_index":0,"delta":`+delta+`}`)
	}
	rdone := func(kind, status, extra string) string {
		return goldenNamed(kind, `{"type":"`+kind+`","sequence_number":9,"response":{"id":"resp_9","object":"response","created_at":1,"status":"`+status+`","model":"m","output":[],`+extra+`"usage":{"input_tokens":40,"input_tokens_details":{"cached_tokens":8},"output_tokens":12,"output_tokens_details":{"reasoning_tokens":4},"total_tokens":52}}}`)
	}
	fcall := func(id, call, name, args string) string {
		return goldenNamed("response.output_item.added", `{"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"`+id+`","type":"function_call","status":"in_progress","arguments":"","call_id":"`+call+`","name":"`+name+`"}}`) +
			goldenNamed("response.output_item.done", `{"type":"response.output_item.done","sequence_number":4,"output_index":0,"item":{"id":"`+id+`","type":"function_call","status":"completed","arguments":`+args+`,"call_id":"`+call+`","name":"`+name+`"}}`)
	}
	responses := []goldenUpstream{
		{"special characters", "responses", rcreated + rdelta("response.output_text.delta", special) + rdelta("response.output_text.delta", `""`) + rdone("response.completed", "completed", "")},
		{"invalid utf8", "responses", rcreated + rdelta("response.output_text.delta", invalidUTF8) + rdone("response.completed", "completed", "")},
		{"refusal", "responses", rcreated + rdelta("response.refusal.delta", `"no <way>"`) + rdone("response.completed", "completed", "")},
		{"reasoning text", "responses", rcreated + rdelta("response.reasoning_text.delta", `"think"`) + rdelta("response.reasoning_summary_text.delta", `"sum"`) + rdelta("response.output_text.delta", `"a"`) + rdone("response.completed", "completed", "")},
		{"function args at done", "responses", rcreated + fcall("fc_1", "call_1", "weather", `"{\"city\":\"Rio\"}"`) + fcall("fc_2", "call_2", "time", `""`) + rdone("response.completed", "completed", "")},
		{"function args streamed and done", "responses", rcreated + goldenNamed("response.output_item.added", `{"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"fc_1","type":"function_call","arguments":"","call_id":"call_1","name":"weather"}}`) +
			goldenNamed("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","sequence_number":3,"item_id":"fc_1","output_index":0,"delta":"{\"a\":"}`) +
			goldenNamed("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","sequence_number":3,"item_id":"fc_x","output_index":0,"delta":"orphan"}`) +
			goldenNamed("response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","sequence_number":3,"item_id":"fc_1","output_index":0,"delta":"1}"}`) +
			goldenNamed("response.output_item.done", `{"type":"response.output_item.done","sequence_number":4,"output_index":0,"item":{"id":"fc_1","type":"function_call","arguments":"{\"a\":1}","call_id":"call_1","name":"weather"}}`) + rdone("response.completed", "completed", "")},
		{"incomplete with reason", "responses", rcreated + rdelta("response.output_text.delta", `"a"`) + rdone("response.incomplete", "incomplete", `"incomplete_details":{"reason":"content_filter"},`)},
		{"failed with error", "responses", rcreated + rdelta("response.output_text.delta", `"a"`) + goldenNamed("response.failed", `{"type":"response.failed","response":{"id":"resp_9","status":"failed","model":"m","error":{"code":"server_error","message":"boom"}}}`)},
		{"error event", "responses", rcreated + goldenNamed("error", `{"type":"error","code":"rate_limit_exceeded","message":"slow down"}`)},
		{"created without id", "responses", goldenNamed("response.created", `{"type":"response.created","response":{"status":"in_progress","model":"m"}}`) + rdelta("response.output_text.delta", `"a"`) + rdone("response.completed", "completed", "")},
		{"delta first", "responses", rdelta("response.output_text.delta", `"a"`) + rcreated + rdone("response.completed", "completed", "")},
		{"unknown event", "responses", rcreated + goldenNamed("response.future", `{"type":"response.future","x":{"y":[1]}}`) + rdelta("response.output_text.delta", `"a"`) + rdone("response.completed", "completed", "")},
		{"escaped type key", "responses", rcreated + goldenNamed("response.output_text.delta", `{"\u0074ype":"response.output_text.delta","delta":"e"}`) + rdone("response.completed", "completed", "")},
		{"case folded keys", "responses", rcreated + goldenNamed("response.output_text.delta", `{"Type":"response.output_text.delta","DELTA":"f"}`) + rdone("response.completed", "completed", "")},
		{"duplicate key", "responses", rcreated + goldenNamed("response.output_text.delta", `{"type":"response.output_text.delta","delta":"g","delta":"h"}`) + rdone("response.completed", "completed", "")},
		{"completed without response", "responses", rcreated + rdelta("response.output_text.delta", `"a"`) + goldenNamed("response.completed", `{"type":"response.completed"}`)},
		{"type not a string", "responses", rcreated + goldenNamed("response.output_text.delta", `{"type":1,"delta":"g"}`) + rdelta("response.output_text.delta", `"a"`) + rdone("response.completed", "completed", "")},
		{"in progress model change", "responses", rcreated + goldenNamed("response.in_progress", `{"type":"response.in_progress","response":{"id":"resp_9","status":"in_progress","model":"other"}}`) + rdelta("response.output_text.delta", `"a"`) + rdone("response.completed", "completed", "")},
		{"deep event", "responses", rcreated + goldenNamed("response.output_text.delta", `{"type":"response.output_text.delta","x":`+strings.Repeat(`[`, 70)+strings.Repeat(`]`, 70)+`,"delta":"deep"}`) + rdone("response.completed", "completed", "")},
		{"invalid json", "responses", rcreated + goldenNamed("response.output_text.delta", `{"type":`) + rdelta("response.output_text.delta", `"a"`) + rdone("response.completed", "completed", "")},
	}
	return append(append(anthropic, gemini...), responses...)
}

func goldenUpstreams() []goldenUpstream {
	var cases []goldenUpstream
	for _, tc := range goldenStreamCorpus() {
		switch tc.profile {
		case "messages":
			cases = append(cases, goldenUpstream{tc.name, "anthropic", tc.stream})
		case "generate_content":
			cases = append(cases, goldenUpstream{tc.name, "gemini", tc.stream})
		case "responses":
			cases = append(cases, goldenUpstream{tc.name, "responses", tc.stream})
		}
	}
	for name, s := range benchmarkStreams() {
		switch s.profile {
		case "messages":
			cases = append(cases, goldenUpstream{"benchmark " + name, "anthropic", s.stream})
		case "generate_content":
			cases = append(cases, goldenUpstream{"benchmark " + name, "gemini", s.stream})
		case "responses":
			cases = append(cases, goldenUpstream{"benchmark " + name, "responses", s.stream})
		}
	}
	for _, tc := range goldenTranslatorExtras() {
		cases = append(cases, goldenUpstream{"extra " + tc.name, tc.dialect, tc.stream})
	}
	return cases
}

func goldenTranslate(dialect, stream string, includeUsage bool, meter *providerMeter) ([]byte, error) {
	var out bytes.Buffer
	var err error
	src := &goldenChunks{data: stream, size: 5}
	switch dialect {
	case "anthropic":
		err = translateAnthropicStream(src, &out, "alias <m>", includeUsage, meter)
	case "gemini":
		err = translateGeminiStream(src, &out, "alias <m>", includeUsage, meter)
	case "responses":
		err = translateResponsesStream(src, &out, "alias <m>", includeUsage, meter)
	}
	return out.Bytes(), err
}

func goldenMeter(m *providerMeter) string {
	model, tokens, ok := m.result()
	return fmt.Sprintf("ok=%t model=%q tokens=%s", ok, model, goldenTokens(tokens))
}

// goldenObserved is what the stream usage observer concludes from a
// stream, telemetry included.
func goldenObserved(profile string, stream []byte) string {
	o := newStreamUsageObserver(profile)
	o.write(stream)
	result := o.finish("")
	count := func(p *int64) string {
		if p == nil {
			return "-"
		}
		return fmt.Sprint(*p)
	}
	return fmt.Sprintf("status=%s term=%s in=%s out=%s cached=%s tier=%q reasoning=%s write=%s genai=%q/%q/%q",
		result.Status, result.Termination, count(result.InputTokens), count(result.OutputTokens), count(result.CachedInputTokens),
		result.ServiceTier, count(result.reasoning), count(result.cacheWrite), result.genai.model, result.genai.id, strings.Join(result.genai.reasons, ","))
}

type goldenCanonical struct {
	name, stream string
}

func goldenCanonicalExtras() []goldenCanonical {
	chunk := func(body string) string {
		return goldenEvent(`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"m",` + body + `}`)
	}
	usage := `{"prompt_tokens":40,"completion_tokens":12,"total_tokens":52,"prompt_tokens_details":{"cached_tokens":8,"cache_creation_tokens":4},"completion_tokens_details":{"reasoning_tokens":3}}`
	tool := chunk(`"choices":[{"index":0,"delta":{"role":"assistant","content":null,"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"weather","arguments":""}}]},"finish_reason":null}]`) +
		chunk(`"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\":"}}]},"finish_reason":null}]`) +
		chunk(`"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"Rio\"}"}}]},"finish_reason":null}]`) +
		chunk(`"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_2","type":"function","function":{"name":"time","arguments":"{}"}}]},"finish_reason":null}]`) +
		chunk(`"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]`) + chunk(`"choices":[],"usage":`+usage) + goldenEvent("[DONE]")
	reasoning := chunk(`"choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]`) +
		chunk(`"choices":[{"index":0,"delta":{"reasoning_content":"think <1>"},"finish_reason":null}]`) +
		chunk(`"choices":[{"index":0,"delta":{"reasoning":"more"},"finish_reason":null}]`) +
		chunk(`"choices":[{"index":0,"delta":{"content":"answer \u2028 <&>"},"finish_reason":null}]`) +
		chunk(`"choices":[{"index":0,"delta":{"refusal":"no"},"finish_reason":null}]`) +
		chunk(`"choices":[{"index":0,"delta":{},"finish_reason":"length"}]`) + chunk(`"choices":[],"usage":`+usage) + goldenEvent("[DONE]")
	text := func(content string) string {
		return chunk(`"choices":[{"index":0,"delta":{"content":` + content + `},"finish_reason":null}]`)
	}
	finish := chunk(`"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]`) + chunk(`"choices":[],"usage":`+usage) + goldenEvent("[DONE]")
	return []goldenCanonical{
		{"tools", tool},
		{"reasoning and refusal", reasoning},
		{"special characters", text(`"<b>&amp;</b> \"q\" \\ \n\t \u0001 \u2028 é 😀 \ud83d\ude00 \ud800"`) + finish},
		{"invalid utf8", text("\"bad \xff bytes\"") + finish},
		{"error chunk", text(`"a"`) + goldenEvent(`{"error":{"message":"overloaded","type":"server_error","code":"overloaded"}}`)},
		{"error null", goldenEvent(`{"id":"c","choices":[{"index":0,"delta":{"content":"a"},"finish_reason":null}],"error":null}`) + finish},
		{"cut", text(`"a"`) + text(`"b"`)},
		{"no usage", text(`"a"`) + chunk(`"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]`) + goldenEvent("[DONE]")},
		{"content filter", text(`"a"`) + chunk(`"choices":[{"index":0,"delta":{},"finish_reason":"content_filter"}]`) + goldenEvent("[DONE]")},
		{"case folded keys", goldenEvent(`{"ID":"c","Choices":[{"Index":0,"Delta":{"Content":"a","REASONING_CONTENT":"r"},"Finish_Reason":null}]}`) + finish},
		{"escaped keys", goldenEvent(`{"id":"c","ch\u006fices":[{"index":0,"delta":{"c\u006fntent":"a"},"finish_reason":null}]}`) + finish},
		{"duplicate keys", goldenEvent(`{"id":"c","choices":[{"index":0,"delta":{"content":"a","content":"b"},"finish_reason":null}],"choices":[{"index":0,"delta":{"refusal":"r"}}]}`) + finish},
		{"null content", text(`null`) + finish},
		{"empty content", text(`""`) + finish},
		{"type mismatch", goldenEvent(`{"id":"c","choices":[{"index":"0","delta":{"content":"a"}}]}`) + text(`"b"`) + finish},
		{"content not a string", text(`5`) + text(`"b"`) + finish},
		{"two choices", goldenEvent(`{"id":"c","choices":[{"index":0,"delta":{"content":"a"},"finish_reason":null},{"index":1,"delta":{"content":"b"},"finish_reason":null}]}`) + finish},
		{"unknown fields", goldenEvent(`{"id":"c","object":"chat.completion.chunk","system_fingerprint":"fp","service_tier":"default","obfuscation":"x","choices":[{"index":0,"delta":{"content":"a","extra":{"deep":[1,2]}},"logprobs":null,"finish_reason":null}],"usage":null}`) + finish},
		{"data without space and crlf", strings.ReplaceAll(strings.ReplaceAll(text(`"a"`)+finish, "data: ", "data:"), "\n", "\r\n")},
		{"comment and event lines", ": keep-alive\n\nevent: message\n" + text(`"a"`) + "id: 7\n" + finish},
		{"invalid json chunk", goldenEvent(`{"id":"c","choices":[`) + text(`"b"`) + finish},
		{"choices null", goldenEvent(`{"id":"c","choices":null}`) + text(`"b"`) + finish},
		{"finish without content", chunk(`"choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":"stop"}]`) + goldenEvent("[DONE]")},
		{"usage only", chunk(`"choices":[],"usage":`+usage) + goldenEvent("[DONE]")},
		{"trailing after done", text(`"a"`) + finish + text(`"late"`)},
	}
}

// goldenEncode runs a canonical stream through one ingress encoder, the
// way serveTranslatedIngress does, in reads of the given size.
func goldenEncode(ingress, stream string, size int) string {
	var codec ingressCodec
	switch ingress {
	case "messages":
		codec = &messagesCodec{model: "client <m>"}
	case "responses":
		codec = newResponsesCodec("client <m>", map[string]json.RawMessage{"model": json.RawMessage(`"client <m>"`), "input": json.RawMessage(`"hi"`), "instructions": json.RawMessage(`"be brief"`), "temperature": json.RawMessage(`0.5`)})
	case "generate_content":
		codec = &geminiCodec{model: "client <m>", thoughts: true}
	case "generate_content_no_thoughts":
		codec = &geminiCodec{model: "client <m>"}
	}
	recorder := httptest.NewRecorder()
	tw := newTranslationWriter(recorder, codec)
	tw.streaming = true
	tw.Header().Set("Content-Type", "text/event-stream")
	tw.WriteHeader(200)
	data := []byte(stream)
	writeErr := ""
	for offset := 0; offset < len(data); offset += size {
		end := min(offset+size, len(data))
		if _, err := tw.Write(data[offset:end]); err != nil {
			writeErr = err.Error()
			break
		}
		tw.Flush()
	}
	tw.finish()
	return fmt.Sprintf("status=%d type=%q write_err=%q body=%s", recorder.Code, recorder.Header().Get("Content-Type"), writeErr, normalizeTranslated(recorder.Body.Bytes()))
}

func TestStreamTranslationGolden(t *testing.T) {
	var lines []string
	outputs := map[string]string{}
	keep := func(s string) string {
		h := goldenHash(s)
		outputs[h] = s
		return h
	}
	seen := map[string]bool{}
	canonical := map[string]string{}
	for _, tc := range goldenUpstreams() {
		key := tc.dialect + "/" + tc.name
		if seen[key] {
			t.Fatalf("duplicate case %s", key)
		}
		seen[key] = true
		for _, includeUsage := range []bool{false, true} {
			meter := &providerMeter{pinned: "m"}
			out, err := goldenTranslate(tc.dialect, tc.stream, includeUsage, meter)
			images := &providerMeter{pinned: "m", images: true}
			again, againErr := goldenTranslate(tc.dialect, tc.stream, includeUsage, images)
			if normalizeTranslated(again) != normalizeTranslated(out) || fmt.Sprint(againErr) != fmt.Sprint(err) {
				t.Errorf("%s: the meter changed the translated stream", key)
			}
			// The adapter without a meter writes the same stream.
			bare, bareErr := goldenTranslate(tc.dialect, tc.stream, includeUsage, nil)
			if normalizeTranslated(bare) != normalizeTranslated(out) || fmt.Sprint(bareErr) != fmt.Sprint(err) {
				t.Errorf("%s: a nil meter changed the translated stream", key)
			}
			normalized := normalizeTranslated(out)
			lines = append(lines, fmt.Sprintf("decode %s usage=%t err=%q out=%s meter={%s} images={%s} observed={%s}",
				key, includeUsage, fmt.Sprint(err), keep(normalized), goldenMeter(meter), goldenMeter(images), normalizeTranslated([]byte(goldenObserved("chat", out)))))
			if includeUsage {
				canonical["translated "+key] = string(out)
			}
		}
	}
	for _, tc := range goldenChatCases() {
		canonical["chat "+tc.name] = tc.stream
	}
	for _, tc := range goldenCanonicalExtras() {
		canonical["canonical "+tc.name] = tc.stream
	}
	names := make([]string, 0, len(canonical))
	for name := range canonical {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		stream := canonical[name]
		for _, ingress := range []string{"messages", "responses", "generate_content", "generate_content_no_thoughts"} {
			whole := goldenEncode(ingress, stream, len(stream)+1)
			for _, size := range []int{1, 7, 64} {
				if got := goldenEncode(ingress, stream, size); got != whole {
					t.Errorf("encode %s %s in %d-byte writes:\n got %s\nwant %s", ingress, name, size, got, whole)
				}
			}
			lines = append(lines, fmt.Sprintf("encode %s %s out=%s", ingress, name, keep(whole)))
		}
	}
	// The GenAI telemetry the observer reads from native streams.
	telemetry := map[string]string{}
	for _, tc := range goldenStreamCorpus() {
		telemetry[tc.profile+"/"+tc.name] = goldenObserved(tc.profile, []byte(tc.stream))
	}
	for _, tc := range goldenTelemetryCases() {
		key := tc.profile + "/" + tc.name
		if _, dup := telemetry[key]; dup {
			t.Fatalf("duplicate telemetry case %s", key)
		}
		telemetry[key] = goldenObserved(tc.profile, []byte(tc.stream))
	}
	for key, line := range telemetry {
		lines = append(lines, "observe "+key+" "+line)
	}
	sort.Strings(lines)
	hashes := make([]string, 0, len(outputs))
	for h := range outputs {
		hashes = append(hashes, h)
	}
	sort.Strings(hashes)
	for _, h := range hashes {
		lines = append(lines, fmt.Sprintf("output %s %q", h, outputs[h]))
	}
	got := strings.Join(lines, "\n") + "\n"
	if *updateStreamTranslationGolden {
		if err := os.WriteFile(streamTranslationGolden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(streamTranslationGolden)
	if err != nil {
		t.Fatalf("%v (run with -update-stream-translation-golden on the reference build)", err)
	}
	if got != string(want) {
		wantLines := strings.Split(string(want), "\n")
		gotLines := strings.Split(got, "\n")
		reported := 0
		for i := 0; i < max(len(wantLines), len(gotLines)) && reported < 20; i++ {
			var w, g string
			if i < len(wantLines) {
				w = wantLines[i]
			}
			if i < len(gotLines) {
				g = gotLines[i]
			}
			if w != g {
				t.Errorf("line %d:\n got %s\nwant %s", i+1, g, w)
				reported++
			}
		}
	}
}

// goldenTelemetryCases are streams whose events a telemetry decode could
// read differently from the full one: escaped, case-folded and repeated
// keys, values of the wrong type, and identity that changes.
func goldenTelemetryCases() []streamValuationCase {
	chat := func(body string) string {
		return goldenEvent(`{"id":"c1","object":"chat.completion.chunk","model":"m",` + body + `}`)
	}
	done := goldenEvent("[DONE]")
	content := chat(`"choices":[{"index":0,"delta":{"content":"x"},"finish_reason":null}]`)
	gem := func(body string) string { return goldenEvent(`{` + body + `,"modelVersion":"g","responseId":"r1"}`) }
	return []streamValuationCase{
		{"finish case folded", "chat", content + chat(`"choices":[{"index":0,"delta":{},"FINISH_REASON":"stop"}]`) + done},
		{"finish escaped key", "chat", content + chat(`"choices":[{"index":0,"delta":{},"finish\u005freason":"stop"}]`) + done},
		{"finish long s key", "chat", content + chat(`"choices":[{"index":0,"delta":{},"finiſh_reason":"stop"}]`) + done},
		{"finish kelvin index", "chat", content + chat(`"choices":[{"\u212andex":0,"delta":{},"finish_reason":"stop"}]`) + done},
		{"finish repeated", "chat", content + chat(`"choices":[{"index":0,"delta":{},"finish_reason":"stop","finish_reason":null}]`) + done},
		{"finish repeated last", "chat", content + chat(`"choices":[{"index":0,"delta":{},"finish_reason":"length","finish_reason":"stop"}]`) + done},
		{"finish number", "chat", content + chat(`"choices":[{"index":0,"delta":{},"finish_reason":1}]`) + done},
		{"finish object", "chat", content + chat(`"choices":[{"index":0,"delta":{},"finish_reason":{"a":1}}]`) + done},
		{"finish escaped value", "chat", content + chat(`"choices":[{"index":0,"delta":{},"finish_reason":"st\u006fp"}]`) + done},
		{"finish unsafe", "chat", content + chat(`"choices":[{"index":0,"delta":{},"finish_reason":"<x>"}]`) + done},
		{"index string", "chat", content + chat(`"choices":[{"index":"0","delta":{},"finish_reason":"stop"}]`) + done},
		{"index float", "chat", content + chat(`"choices":[{"index":0.5,"delta":{},"finish_reason":"stop"}]`) + done},
		{"index exponent", "chat", content + chat(`"choices":[{"index":1e2,"delta":{},"finish_reason":"stop"}]`) + done},
		{"index huge", "chat", content + chat(`"choices":[{"index":99999999999999999999,"delta":{},"finish_reason":"stop"}]`) + done},
		{"index negative", "chat", content + chat(`"choices":[{"index":-1,"delta":{},"finish_reason":"stop"}]`) + done},
		{"index null", "chat", content + chat(`"choices":[{"index":null,"delta":{},"finish_reason":"stop"}]`) + done},
		{"index case folded", "chat", content + chat(`"choices":[{"INDEX":"x","delta":{},"finish_reason":"stop"}]`) + done},
		{"choice null", "chat", content + chat(`"choices":[null,{"index":1,"delta":{},"finish_reason":"stop"}]`) + done},
		{"choice not object", "chat", content + chat(`"choices":[5,{"index":1,"delta":{},"finish_reason":"stop"}]`) + done},
		{"choices object", "chat", content + chat(`"choices":{"index":0,"finish_reason":"stop"}`) + done},
		{"choices null", "chat", chat(`"choices":null`) + chat(`"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]`) + done},
		{"many reasons", "chat", content + chat(`"choices":[`+strings.Repeat(`{"index":0,"finish_reason":"stop"},`, 20)+`{"index":0,"finish_reason":"length"}]`) + done},
		{"reason in delta", "chat", chat(`"choices":[{"index":0,"delta":{"finish_reason":"stop"},"finish_reason":null}]`) + chat(`"choices":[{"index":0,"delta":{},"finish_reason":"length"}]`) + done},
		{"identity changes", "chat", goldenEvent(`{"id":"a","model":"m1","choices":[]}`) + goldenEvent(`{"id":"b","model":"m2","choices":[]}`) + goldenEvent(`{"id":"","model":null,"choices":[]}`) + goldenEvent(`{"id":"has space","model":"m\u0033","choices":[{"index":0,"finish_reason":"stop"}]}`) + done},
		{"identity not strings", "chat", goldenEvent(`{"id":7,"model":["m"],"choices":[{"index":0,"finish_reason":"stop"}]}`) + done},
		{"identity escaped", "chat", goldenEvent(`{"id":"c\u0031","model":"\u006d","choices":[{"index":0,"finish_reason":"stop"}]}`) + done},
		{"identity case folded", "chat", goldenEvent(`{"ID":"c1","Model":"m","choices":[{"index":0,"finish_reason":"stop"}]}`) + done},
		{"identity repeated", "chat", goldenEvent(`{"id":"c1","id":"c2","model":"m","model":"n","choices":[{"index":0,"finish_reason":"stop"}]}`) + done},
		{"deep choice", "chat", chat(`"choices":[{"index":0,"delta":{"content":"x","x":`+strings.Repeat(`[`, 200)+strings.Repeat(`]`, 200)+`},"finish_reason":"stop"}]`) + done},
		{"candidates finish", "generate_content", gem(`"candidates":[{"content":{"parts":[{"text":"a"}]},"index":0}]`) + gem(`"candidates":[{"content":{"parts":[{"text":"b"}]},"index":0,"finishReason":"STOP"}]`)},
		{"candidates case folded", "generate_content", gem(`"candidates":[{"FINISHREASON":"STOP"}]`)},
		{"candidates escaped key", "generate_content", gem(`"candidates":[{"finish\u0052eason":"STOP"}]`)},
		{"candidates long s", "generate_content", gem(`"candidates":[{"finiſhReason":"STOP"}]`)},
		{"candidates repeated", "generate_content", gem(`"candidates":[{"finishReason":"STOP","finishReason":null}]`)},
		{"candidates number", "generate_content", gem(`"candidates":[{"finishReason":1}]`)},
		{"candidates index string", "generate_content", gem(`"candidates":[{"index":"x","finishReason":"STOP"}]`)},
		{"candidates not array", "generate_content", gem(`"candidates":{"finishReason":"STOP"}`)},
		{"candidates null element", "generate_content", gem(`"candidates":[null,{"finishReason":"MAX_TOKENS"}]`)},
		{"identity changes", "generate_content", goldenEvent(`{"candidates":[],"modelVersion":"g1","responseId":"r1"}`) + goldenEvent(`{"candidates":[{"finishReason":"STOP"}],"modelVersion":"g2","responseId":"r2"}`) + goldenEvent(`{"modelVersion":5,"responseId":null}`)},
		{"identity escaped", "generate_content", goldenEvent(`{"candidates":[{"finishReason":"STOP"}],"modelVersion":"g\u0031","responseId":"r\u0031"}`)},
		{"identity case folded", "generate_content", goldenEvent(`{"candidates":[{"finishReason":"STOP"}],"ModelVersion":"g1","ResponseId":"r1"}`)},
	}
}

// goldenChunksReader keeps the import of io used when the corpus helpers
// change; goldenChunks is the valuation golden's chunked reader.
var _ io.Reader = (*goldenChunks)(nil)

// FuzzUpstreamStreamTranslation feeds arbitrary bytes, read in arbitrary
// pieces, to every SSE translator of the chat adapters (Anthropic Messages,
// Gemini, OpenAI Responses and Cohere into Chat Completions). Whatever the
// upstream sends, a translator returns instead of panicking, and what it has
// written is whole Chat events: each block one `data: ` line holding a JSON
// object or `[DONE]`.
func FuzzUpstreamStreamTranslation(f *testing.F) {
	for _, tc := range goldenUpstreams() {
		f.Add(tc.dialect, tc.stream, uint8(5), true)
	}
	f.Add("cohere", goldenNamed("message-start", `{"type":"message-start","id":"c1"}`)+goldenNamed("content-delta", `{"type":"content-delta","index":0,"delta":{"message":{"content":{"text":"ok"}}}}`)+goldenNamed("message-end", `{"type":"message-end","delta":{"finish_reason":"COMPLETE","usage":{"tokens":{"input_tokens":3,"output_tokens":1}}}}`), uint8(7), true)
	f.Add("anthropic", "data: {\"type\":\"message_start\"\r\n\r\ndata: [DONE]\n\n", uint8(1), false)
	f.Fuzz(func(t *testing.T, dialect, stream string, size uint8, includeUsage bool) {
		translate := map[string]func(io.Reader, io.Writer, string, bool, *providerMeter) error{
			"anthropic": translateAnthropicStream,
			"gemini":    translateGeminiStream,
			"responses": translateResponsesStream,
			"cohere":    translateCohereStream,
		}[dialect]
		if translate == nil {
			return
		}
		var out bytes.Buffer
		_ = translate(&goldenChunks{data: stream, size: int(size%64) + 1}, &out, "m", includeUsage, &providerMeter{pinned: "m"})
		checkChatEvents(t, dialect, out.String())
	})
}

// checkChatEvents fails unless out is whole Chat Completions events: each
// block one `data: ` line holding a JSON object or `[DONE]`.
func checkChatEvents(t *testing.T, translator, out string) {
	t.Helper()
	for _, block := range strings.Split(out, "\n\n") {
		if block == "" {
			continue
		}
		payload, ok := strings.CutPrefix(block, "data: ")
		if !ok || strings.Contains(payload, "\n") {
			t.Fatalf("%s wrote a block that is not one data line: %q", translator, block)
		}
		if payload != "[DONE]" && (!json.Valid([]byte(payload)) || payload[0] != '{') {
			t.Fatalf("%s wrote an event that is not a JSON object: %q", translator, payload)
		}
	}
	if out != "" && !strings.HasSuffix(out, "\n\n") {
		t.Fatalf("%s left an event unterminated: %q", translator, out)
	}
}
