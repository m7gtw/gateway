package gateway

import (
	"fmt"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/store"
)

// benchmarkStreams are 18-event answers in each dialect, the size of the
// realistic stream the performance harness measures.
func benchmarkStreams() map[string]struct{ profile, stream string } {
	chat := goldenChat(`"model":"m",`, goldenContent(16), "stop", goldenUsage)
	var responses strings.Builder
	response := func(status, tier, usage string) string {
		return `{"id":"resp_1","object":"response","created_at":1,"status":"` + status + `","model":"m","output":[],"tools":[],"reasoning":{"effort":null,"summary":null},"tool_choice":"auto","parallel_tool_calls":true,"service_tier":"` + tier + `","usage":` + usage + `}`
	}
	responses.WriteString(goldenNamed("response.created", `{"type":"response.created","sequence_number":0,"response":`+response("in_progress", "auto", "null")+`}`))
	responses.WriteString(goldenNamed("response.in_progress", `{"type":"response.in_progress","sequence_number":1,"response":`+response("in_progress", "auto", "null")+`}`))
	responses.WriteString(goldenNamed("response.output_item.added", `{"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"msg_1","type":"message","status":"in_progress","content":[],"role":"assistant"}}`))
	responses.WriteString(goldenNamed("response.content_part.added", `{"type":"response.content_part.added","sequence_number":3,"item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","annotations":[],"logprobs":[],"text":""}}`))
	for i := 0; i < 10; i++ {
		responses.WriteString(goldenNamed("response.output_text.delta", fmt.Sprintf(`{"type":"response.output_text.delta","sequence_number":%d,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"ok ","logprobs":[],"obfuscation":"abc"}`, 4+i)))
	}
	responses.WriteString(goldenNamed("response.output_text.done", `{"type":"response.output_text.done","sequence_number":14,"item_id":"msg_1","output_index":0,"content_index":0,"text":"ok ok","logprobs":[]}`))
	responses.WriteString(goldenNamed("response.content_part.done", `{"type":"response.content_part.done","sequence_number":15,"item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","annotations":[],"logprobs":[],"text":"ok ok"}}`))
	responses.WriteString(goldenNamed("response.output_item.done", `{"type":"response.output_item.done","sequence_number":16,"output_index":0,"item":{"id":"msg_1","type":"message","status":"completed","content":[{"type":"output_text","annotations":[],"logprobs":[],"text":"ok ok"}],"role":"assistant"}}`))
	responses.WriteString(goldenNamed("response.completed", `{"type":"response.completed","sequence_number":17,"response":`+response("completed", "default", `{"input_tokens":40,"input_tokens_details":{"cached_tokens":0},"output_tokens":12,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":52}`)+`}`))

	var messages strings.Builder
	messages.WriteString(goldenNamed("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":40,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1}}}`))
	messages.WriteString(goldenNamed("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`))
	messages.WriteString(goldenNamed("ping", `{"type": "ping"}`))
	for i := 0; i < 12; i++ {
		messages.WriteString(goldenNamed("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok "}}`))
	}
	messages.WriteString(goldenNamed("content_block_stop", `{"type":"content_block_stop","index":0}`))
	messages.WriteString(goldenNamed("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":12}}`))
	messages.WriteString(goldenNamed("message_stop", `{"type":"message_stop"}`))

	// The same answer thought out: twelve thinking deltas with the running
	// estimate Claude streams beside them, then the signature.
	thinking := strings.Replace(messages.String(), `"content_block":{"type":"text","text":""}`, `"content_block":{"type":"thinking","thinking":"","signature":""}`, 1)
	thinking = strings.Replace(thinking, `"delta":{"type":"text_delta","text":"ok "}`, `"delta":{"type":"thinking_delta","thinking":"ok ","estimated_tokens":50}`, 11)
	thinking = strings.Replace(thinking, `"delta":{"type":"text_delta","text":"ok "}`, `"delta":{"type":"signature_delta","signature":"c2ln"}`, 1)

	var gemini strings.Builder
	for i := 1; i <= 18; i++ {
		finish := ""
		if i == 18 {
			finish = `,"finishReason":"STOP"`
		}
		gemini.WriteString(goldenEvent(fmt.Sprintf(`{"candidates":[{"content":{"parts":[{"text":"ok "}],"role":"model"},"index":0%s}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":%d,"totalTokenCount":%d,"promptTokensDetails":[{"modality":"TEXT","tokenCount":10}]},"modelVersion":"m","responseId":"r1"}`, finish, i, 10+i)))
	}
	return map[string]struct{ profile, stream string }{
		"chat":              {"chat", chat},
		"responses":         {"responses", responses.String()},
		"messages":          {"messages", messages.String()},
		"messages_thinking": {"messages", thinking},
		"generate_content":  {"generate_content", gemini.String()},
	}
}

func TestBenchmarkStreamsAreValued(t *testing.T) {
	for name, s := range benchmarkStreams() {
		if events := strings.Count(s.stream, "\n\n") - strings.Count(s.stream, "[DONE]"); events != 18 {
			t.Fatalf("%s: %d events", name, events)
		}
		v := &valuationAttempt{rate: &store.RateSnapshot{ModelID: "m", Unit: "per_million_text_tokens"}}
		o := newStreamUsageObserver(s.profile)
		o.valuation = v
		o.write([]byte(s.stream))
		if result := o.finish(""); result.Status != "reported" || v.reason != "" || v.tokens == nil {
			t.Fatalf("%s: %+v reason %q tokens %+v", name, result, v.reason, v.tokens)
		}
	}
}

// BenchmarkStreamUsageObserver measures the observer alone over one
// 18-event answer, valued (as with usage_valuation on) and not.
func BenchmarkStreamUsageObserver(b *testing.B) {
	streams := benchmarkStreams()
	for _, name := range []string{"chat", "responses", "messages", "messages_thinking", "generate_content"} {
		s := streams[name]
		data := []byte(s.stream)
		for _, valued := range []bool{true, false} {
			label := name + "/unvalued"
			if valued {
				label = name + "/valued"
			}
			b.Run(label, func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(len(data)))
				for b.Loop() {
					o := newStreamUsageObserver(s.profile)
					if valued {
						o.valuation = &valuationAttempt{rate: &store.RateSnapshot{ModelID: "m", Unit: "per_million_text_tokens"}}
					}
					o.write(data)
					if o.finish("").Status != "reported" {
						b.Fatal("not reported")
					}
				}
			})
		}
	}
}
