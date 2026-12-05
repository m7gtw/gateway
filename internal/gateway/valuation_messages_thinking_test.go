package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Measured on the real API on 2026-11-27: a current Claude model
// thinks by default, Claude Code names the thinking setting on every
// call, and the answer reports output_tokens_details.thinking_tokens
// inside output_tokens. Each of the three left a Messages call unvalued.

func TestMessagesThinkingRequestIsValued(t *testing.T) {
	// The request Claude Code sends, by shape.
	const agent = `{"model":"m","max_tokens":64,"stream":true,"thinking":{"type":"adaptive","display":"updates"},"output_config":{"effort":"high"},
		"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]},
		"system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral"}}],
		"tools":[{"name":"Write","description":"d","input_schema":{"type":"object"}},{"name":"Later","description":"d","input_schema":{"type":"object"},"defer_loading":true}],
		"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]},
			{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"sig"},{"type":"tool_use","id":"t1","name":"Write","input":{},"caller":{"type":"direct"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"},{"type":"text","text":"go","cache_control":{"type":"ephemeral"}}]}]}`
	for name, tc := range map[string]struct{ capability, body, want string }{
		"claude code":           {"messages", agent, ""},
		"enabled with a budget": {"messages", `{"model":"m","max_tokens":4096,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"hi"}]}`, ""},
		"disabled":              {"messages", `{"model":"m","max_tokens":16,"thinking":{"type":"disabled"},"messages":[{"role":"user","content":"hi"}]}`, ""},
		// What the walker does not know stays refused.
		"another mode":         {"messages", `{"model":"m","max_tokens":16,"thinking":{"type":"hosted"},"messages":[{"role":"user","content":"hi"}]}`, "non_text_or_stateful_profile"},
		"another field":        {"messages", `{"model":"m","max_tokens":16,"thinking":{"type":"adaptive","priority":"fast"},"messages":[{"role":"user","content":"hi"}]}`, "non_text_or_stateful_profile"},
		"a setting in a block": {"messages", `{"model":"m","max_tokens":16,"messages":[{"role":"user","content":[{"type":"text","text":"hi","thinking":{"type":"adaptive"}}]}]}`, "non_text_or_stateful_profile"},
		"text outside a block": {"messages", `{"model":"m","max_tokens":16,"messages":[{"role":"user","content":[{"type":"text","text":"hi","thinking":"x"}]}]}`, "non_text_or_stateful_profile"},
		"a server tool":        {"messages", `{"model":"m","max_tokens":16,"thinking":{"type":"adaptive"},"tools":[{"type":"web_search_20260209","name":"web_search"}],"messages":[{"role":"user","content":"hi"}]}`, "non_text_or_stateful_profile"},
		// Only the Messages API: another dialect's field of the same name
		// has no proven price.
		"chat": {"chat", `{"model":"m","thinking":{"type":"adaptive"},"messages":[{"role":"user","content":"hi"}]}`, "non_text_or_stateful_profile"},
	} {
		if got := valuationRequestProfile(tc.capability, []byte(tc.body), false); got != tc.want {
			t.Errorf("%s: reason %q, want %q", name, got, tc.want)
		}
	}
	// The copy leaves the request it was given untouched.
	var body any
	decoder := json.NewDecoder(bytes.NewReader([]byte(agent)))
	decoder.UseNumber()
	if err := decoder.Decode(&body); err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(body)
	valuationMessagesThinking(body, true)
	if after, _ := json.Marshal(body); !bytes.Equal(before, after) {
		t.Error("the request was changed in place")
	}
}

func TestAnthropicUsageThinkingTokensAreOutput(t *testing.T) {
	usage := func(raw string) any {
		var v any
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	// The real JSON usage of a thinking answer.
	var meter anthropicUsageMeter
	if !meter.apply(usage(`{"input_tokens":38,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0},"output_tokens":90,"output_tokens_details":{"thinking_tokens":87},"service_tier":"standard","inference_geo":"global","speed":"standard"}`), true) {
		t.Fatal("a thinking answer's usage was refused")
	}
	if tokens, ok := meter.tokens(); !ok || tokens.Input != 38 || tokens.Output != 90 {
		t.Errorf("tokens %+v %v", tokens, ok)
	}
	for name, raw := range map[string]string{
		"thinking above the output": `{"input_tokens":1,"output_tokens":5,"output_tokens_details":{"thinking_tokens":6}}`,
		"another detail":            `{"input_tokens":1,"output_tokens":5,"output_tokens_details":{"thinking_tokens":2,"audio_tokens":1}}`,
		"not a count":               `{"input_tokens":1,"output_tokens":5,"output_tokens_details":{"thinking_tokens":"2"}}`,
		"not an object":             `{"input_tokens":1,"output_tokens":5,"output_tokens_details":3}`,
	} {
		if (&anthropicUsageMeter{}).apply(usage(raw), true) {
			t.Errorf("%s: accepted", name)
		}
	}
	if !(&anthropicUsageMeter{}).apply(usage(`{"input_tokens":1,"output_tokens":5,"output_tokens_details":null}`), true) || !(&anthropicUsageMeter{}).apply(usage(`{"input_tokens":1,"output_tokens":5,"output_tokens_details":{"thinking_tokens":null,"audio_tokens":0}}`), true) {
		t.Error("empty details refused")
	}
}

// The real stream of a thinking answer, by shape: a thinking block with
// its deltas, then text, the thinking tokens named in the last usage.
func TestMessagesThinkingStreamIsValued(t *testing.T) {
	stream := sseEvent("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"container":null,"diagnostics":null,"stop_details":null,"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":38,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0},"output_tokens":8,"service_tier":"standard","inference_geo":"global","speed":"standard"}}}`) +
		sseEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`) +
		sseEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"17 * 23 is 391"}}`) +
		sseEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"c2ln"}}`) +
		sseEvent("content_block_stop", `{"type":"content_block_stop","index":0}`) +
		sseEvent("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`) +
		sseEvent("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"182"}}`) +
		sseEvent("content_block_stop", `{"type":"content_block_stop","index":1}`) +
		sseEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null,"stop_details":null,"container":null},"usage":{"input_tokens":38,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":146,"output_tokens_details":{"thinking_tokens":143}}}`) +
		sseEvent("message_stop", `{"type":"message_stop"}`)
	v := &valuationAttempt{rate: &store.RateSnapshot{ModelID: "m", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "2"}}
	copyStreamWithUsage(context.Background(), httptest.NewRecorder(), strings.NewReader(stream), "messages", v)
	if v.reason != "" || v.tokens == nil || v.tokens.Input != 38 || v.tokens.Output != 146 {
		t.Fatalf("reason %q tokens %+v", v.reason, v.tokens)
	}
	// A chat stream carrying a field of that name is still refused.
	chat := &valuationAttempt{rate: &store.RateSnapshot{ModelID: "m", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "2"}}
	copyStreamWithUsage(context.Background(), httptest.NewRecorder(), strings.NewReader("data: {\"id\":\"c\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"x\"}}]}\n\ndata: [DONE]\n\n"), "chat", chat)
	if chat.reason == "" {
		t.Error("a chat stream's thinking field was valued")
	}
}

// The JSON answer of a thinking call (a Message Batches line is one).
func TestMessagesThinkingAnswerIsValued(t *testing.T) {
	answer := func(block string) []byte {
		return []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[` + block + `,{"type":"text","text":"182"}],"container":null,"diagnostics":null,"stop_details":null,"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":38,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0},"output_tokens":90,"output_tokens_details":{"thinking_tokens":87},"service_tier":"standard","inference_geo":"global","speed":"standard"}}`)
	}
	value := func(profile string, payload []byte) *valuationAttempt {
		state := &usageState{valuation: &valuationAttempt{profile: profile, rate: &store.RateSnapshot{ModelID: "m", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "2"}}}
		markValuationResponse(state, payload)
		return state.valuation
	}
	if v := value("messages", answer(`{"type":"thinking","thinking":"17 * 23 is 391","signature":"c2ln"}`)); v.reason != "" || v.tokens == nil || v.tokens.Output != 90 {
		t.Errorf("thinking answer: reason %q tokens %+v", v.reason, v.tokens)
	}
	if v := value("messages", answer(`{"type":"server_tool_use","id":"s1","name":"web_search","input":{}}`)); v.reason == "" {
		t.Error("a server tool answer was valued")
	}
}

// The budget measures what the valuation values: the same request is
// admitted, and the same answer, JSON or streamed, gives the same tokens.
func TestMessagesThinkingBudgetMatchesValuation(t *testing.T) {
	cfg := validatorQuotaConfig()
	for name, tc := range map[string]struct {
		body string
		ok   bool
	}{
		"adaptive":            {`{"model":"m","max_tokens":64,"thinking":{"type":"adaptive","display":"summarized"},"messages":[{"role":"user","content":"hi"}]}`, true},
		"enabled":             {`{"model":"m","max_tokens":4096,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"hi"}]}`, true},
		"blocks sent back":    {`{"model":"m","max_tokens":64,"thinking":{"type":"adaptive"},"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"c2ln"},{"type":"redacted_thinking","data":"b3BhcXVl"},{"type":"text","text":"ok"}]},{"role":"user","content":"go"}]}`, true},
		"another mode":        {`{"model":"m","max_tokens":64,"thinking":{"type":"hosted"},"messages":[{"role":"user","content":"hi"}]}`, false},
		"another field":       {`{"model":"m","max_tokens":64,"thinking":{"type":"adaptive","priority":"fast"},"messages":[{"role":"user","content":"hi"}]}`, false},
		"not an object":       {`{"model":"m","max_tokens":64,"thinking":true,"messages":[{"role":"user","content":"hi"}]}`, false},
		"a user's thinking":   {`{"model":"m","max_tokens":64,"messages":[{"role":"user","content":[{"type":"thinking","thinking":"x","signature":"s"}]}]}`, false},
		"a block with more":   {`{"model":"m","max_tokens":64,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"thinking","thinking":"x","signature":"s","source":{"type":"url"}}]},{"role":"user","content":"go"}]}`, false},
		"thinking not a text": {`{"model":"m","max_tokens":64,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"thinking","thinking":{"type":"adaptive"},"signature":"s"}]},{"role":"user","content":"go"}]}`, false},
	} {
		_, _, reason := quotaMessagesRequest(cfg, decodeNumbers(t, tc.body))
		if (reason == "") != tc.ok {
			t.Errorf("%s: budget reason %q", name, reason)
		}
		// Whatever the budget admits, the valuation values.
		if got := valuationRequestProfile("messages", []byte(tc.body), false); tc.ok && got != "" {
			t.Errorf("%s: admitted by the budget, valuation reason %q", name, got)
		}
	}

	const usage = `{"input_tokens":38,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0},"output_tokens":90,"output_tokens_details":{"thinking_tokens":87},"service_tier":"standard","inference_geo":"global","speed":"standard"}`
	answer := func(blocks string) string {
		return `{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[` + blocks + `],"container":null,"diagnostics":null,"stop_details":null,"stop_reason":"end_turn","stop_sequence":null,"usage":` + usage + `}`
	}
	thought := answer(`{"type":"thinking","thinking":"17 * 23 is 391","signature":"c2ln"},{"type":"redacted_thinking","data":"b3BhcXVl"},{"type":"text","text":"182"}`)
	budget, ok := quotaJSONResponse("messages", "m", decodeNumbers(t, thought), nil, false)
	state := &usageState{valuation: &valuationAttempt{profile: "messages", rate: &store.RateSnapshot{ModelID: "m", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "2"}}}
	markValuationResponse(state, []byte(thought))
	if v := state.valuation; !ok || v.reason != "" || v.tokens == nil || budget != *v.tokens || budget.Input != 38 || budget.Output != 90 {
		t.Errorf("JSON: budget %+v %v, valuation %q %+v", budget, ok, v.reason, v.tokens)
	}
	for name, blocks := range map[string]string{
		"a server tool":         `{"type":"server_tool_use","id":"s1","name":"web_search","input":{}}`,
		"thinking with more":    `{"type":"thinking","thinking":"x","signature":"s","citations":[]}`,
		"thinking unsigned":     `{"type":"thinking","thinking":"x"}`,
		"redacted without data": `{"type":"redacted_thinking"}`,
	} {
		if _, ok := quotaJSONResponse("messages", "m", decodeNumbers(t, answer(blocks)), nil, false); ok {
			t.Errorf("%s: measured by the budget", name)
		}
	}

	event := func(name, data string) string { return sseEvent(name, data) }
	start := event("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"container":null,"diagnostics":null,"stop_details":null,"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":38,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0},"output_tokens":8,"service_tier":"standard","inference_geo":"global","speed":"standard"}}}`)
	open := event("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`)
	think := event("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"17 * 23 is 391"}}`)
	sign := event("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"c2ln"}}`)
	closeBlock := event("content_block_stop", `{"type":"content_block_stop","index":0}`)
	text := event("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`) +
		event("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"182"}}`) +
		event("content_block_stop", `{"type":"content_block_stop","index":1}`)
	end := func(usage string) string {
		return event("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null,"stop_details":null,"container":null},"usage":`+usage+`}`) + event("message_stop", `{"type":"message_stop"}`)
	}
	const last = `{"input_tokens":38,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":146,"output_tokens_details":{"thinking_tokens":143}}`
	observe := func(stream string) (*quotaRequest, *valuationAttempt) {
		q := &quotaRequest{profile: "messages", reservation: &store.QuotaReservation{UpstreamModel: "m"}}
		o := newStreamUsageObserver("messages")
		o.quota = &quotaStreamObservation{request: q}
		o.valuation = &valuationAttempt{rate: &store.RateSnapshot{ModelID: "m", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "2"}}
		o.write([]byte(stream))
		o.finish("")
		return q, o.valuation
	}
	q, v := observe(start + open + think + sign + closeBlock + text + end(last))
	if !q.responseValid || q.reportedInput == nil || *q.reportedInput != 38 || *q.reportedOutput != 146 || v.reason != "" || v.tokens == nil || v.tokens.Input != 38 || v.tokens.Output != 146 {
		t.Fatalf("stream: budget %+v, valuation %q %+v", q, v.reason, v.tokens)
	}
	for name, stream := range map[string]string{
		"a text delta in a thinking block": start + open + event("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"x"}}`) + closeBlock + text + end(last),
		"a thinking delta in a text block": start + event("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`) + think + closeBlock + end(last),
		"a delta with more":                start + open + event("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"x","citations":[]}}`) + closeBlock + text + end(last),
		"thinking above the output":        start + open + think + sign + closeBlock + text + end(`{"output_tokens":146,"output_tokens_details":{"thinking_tokens":147}}`),
	} {
		if q, _ := observe(stream); q.responseValid {
			t.Errorf("%s: measured by the budget", name)
		}
	}
}

// The chat adapter (a Chat Completions reasoning_effort translated to
// Claude) reads the same usage: its answers were unmeasured for the same
// detail, and the tokens are the output once, never output plus thinking.
func TestChatToClaudeThinkingUsageIsMeasured(t *testing.T) {
	measure := func(run func(m *providerMeter)) (config.QuotaTokens, bool) {
		m := &providerMeter{pinned: "claude-x"}
		run(m)
		_, tokens, ok := m.result()
		return tokens, ok
	}
	answer := func(usage string) []byte {
		return []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[{"type":"thinking","thinking":"...","signature":"c2ln"},{"type":"text","text":"182"}],"stop_reason":"end_turn","usage":` + usage + `}`)
	}
	if tokens, ok := measure(func(m *providerMeter) {
		anthropicMeasure(m, answer(`{"input_tokens":38,"output_tokens":90,"output_tokens_details":{"thinking_tokens":87}}`))
	}); !ok || tokens != (config.QuotaTokens{Input: 38, Output: 90}) {
		t.Errorf("JSON %+v %v", tokens, ok)
	}
	if _, ok := measure(func(m *providerMeter) {
		anthropicMeasure(m, answer(`{"input_tokens":38,"output_tokens":90,"output_tokens_details":{"thinking_tokens":91}}`))
	}); ok {
		t.Error("thinking above the output was measured")
	}
	stream := func(last string) (config.QuotaTokens, bool) {
		return measure(func(m *providerMeter) {
			var a anthropicStreamMeter
			for _, e := range []string{
				`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[],"usage":{"input_tokens":38,"output_tokens":8}}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"..."}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":` + last + `}`,
				`{"type":"message_stop"}`,
			} {
				a.event([]byte(e))
			}
			a.prove(m)
		})
	}
	if tokens, ok := stream(`{"output_tokens":146,"output_tokens_details":{"thinking_tokens":143}}`); !ok || tokens != (config.QuotaTokens{Input: 38, Output: 146}) {
		t.Errorf("stream %+v %v", tokens, ok)
	}
	if _, ok := stream(`{"output_tokens":146,"output_tokens_details":{"thinking_tokens":"many"}}`); ok {
		t.Error("an unreadable detail was measured")
	}
}

// The thinking count of a stream only grows, like every other counter.
func TestAnthropicUsageThinkingTokensOnlyGrow(t *testing.T) {
	var meter anthropicUsageMeter
	if !meter.apply(decodeNumbers(t, `{"input_tokens":1,"output_tokens":9,"output_tokens_details":{"thinking_tokens":5}}`), true) {
		t.Fatal("start refused")
	}
	if meter.apply(decodeNumbers(t, `{"output_tokens":20,"output_tokens_details":{"thinking_tokens":4}}`), false) {
		t.Error("a thinking count that shrank was accepted")
	}
}

// The request event names how much of a Messages answer was thinking, as
// it does for a Responses answer's reasoning.
func TestMessagesThinkingTokensAreTheReasoningCount(t *testing.T) {
	reasoning, _ := detailTokens(json.RawMessage(`{"input_tokens":38,"output_tokens":146,"output_tokens_details":{"thinking_tokens":143}}`))
	if reasoning == nil || *reasoning != 143 {
		t.Errorf("JSON usage: %v", reasoning)
	}
	if reasoning, _ := detailTokens(json.RawMessage(`{"output_tokens_details":{"reasoning_tokens":0,"thinking_tokens":61}}`)); reasoning == nil || *reasoning != 61 {
		t.Errorf("a zero beside a count: %v", reasoning)
	}
	if reasoning, _ := detailTokens(json.RawMessage(`{"output_tokens_details":{"thinking_tokens":0}}`)); reasoning == nil || *reasoning != 0 {
		t.Errorf("zero thinking: %v", reasoning)
	}
	if reasoning, _ := detailTokens(json.RawMessage(`{"input_tokens":38,"output_tokens":146}`)); reasoning != nil {
		t.Errorf("no detail: %d", *reasoning)
	}
	_, streams := claudeCodeShape(t)
	o := newStreamUsageObserver("messages")
	o.write([]byte(streams[1]))
	if result := o.finish(""); result.reasoning == nil || *result.reasoning != 61 {
		t.Errorf("stream: %v", result.reasoning)
	}
}
