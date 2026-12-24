package gateway

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

// agentChat is a chat request of an agent loop: tools, a tool call and its
// result, text parts, structured output and a reasoning effort.
const agentChat = `{"model":"public","max_completion_tokens":64,"parallel_tool_calls":true,"tool_choice":"auto","reasoning_effort":"low",
	"response_format":{"type":"json_schema","json_schema":{"name":"answer","strict":true,"schema":{"type":"object","properties":{"city":{"type":"string"}}}}},
	"tools":[{"type":"function","function":{"name":"weather","description":"Weather by city","strict":true,"parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}],
	"messages":[{"role":"system","content":"Be brief."},{"role":"user","content":[{"type":"text","text":"Weather in Recife?"}]},
	{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"weather","arguments":"{\"city\":\"Recife\"}"}}]},
	{"role":"tool","tool_call_id":"call_1","content":"Sunny"}]}`

func TestQuotaAgentChatRequestProfile(t *testing.T) {
	s := fixture(t, "https://api.openai.com/v1")
	c, m := s.base, &s.base.Models[0]
	a, reason := quotaProfile(c, m, "chat", []byte(agentChat))
	if reason != "" || a.OutputTokens != 64 {
		t.Fatalf("agent request refused: %q", reason)
	}
	// The input bound counts every byte, the schemas twice, 1024 tokens per
	// message, tool and tool call, and the fixed preamble.
	body, _ := quotaJSONObject([]byte(agentChat))
	schemas := quotaSchemaBytes(body["tools"]) + quotaSchemaBytes(body["response_format"])
	if want := int64(len(agentChat)+schemas) + 1024*(4+1+1) + 4096; a.InputTokens != want {
		t.Fatalf("input bound %d, want %d", a.InputTokens, want)
	}
	for name, tc := range map[string]struct{ from, to, reason string }{
		"hosted tool":          {`"tools":[{"type":"function"`, `"tools":[{"type":"web_search"},{"type":"function"`, "function_tools_only"},
		"custom tool":          {`"tools":[{"type":"function","function":{"name":"weather",`, `"tools":[{"type":"custom","custom":{"name":"weather",`, "function_tools_only"},
		"tool without name":    {`"function":{"name":"weather","description"`, `"function":{"description"`, "function_tools_only"},
		"allowed tools choice": {`"tool_choice":"auto"`, `"tool_choice":{"type":"allowed_tools","allowed_tools":{"mode":"auto","tools":[]}}`, "unsupported_tool_choice"},
		"assistant image":      {`"content":null,"tool_calls"`, `"content":[{"type":"image_url","image_url":{"url":"https://example.invalid/x.png"}}],"tool_calls"`, "media_input_not_bounded"},
		"image without url":    {`[{"type":"text","text":"Weather in Recife?"}]`, `[{"type":"image_url","image_url":{"detail":"low"}}]`, "media_input_not_bounded"},
		"audio part":           {`[{"type":"text","text":"Weather in Recife?"}]`, `[{"type":"input_audio","input_audio":{"data":"AAAA","format":"wav"}}]`, "media_input_not_bounded"},
		"tool result no id":    {`"tool_call_id":"call_1",`, ``, "text_messages_only"},
		"custom tool call":     {`"tool_calls":[{"id":"call_1","type":"function"`, `"tool_calls":[{"id":"call_1","type":"custom"`, "function_tools_only"},
		"empty assistant":      {`"content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"weather","arguments":"{\"city\":\"Recife\"}"}}]`, `"content":null`, "text_messages_only"},
		"function role":        {`{"role":"tool","tool_call_id":"call_1","content":"Sunny"}`, `{"role":"function","name":"weather","content":"Sunny"}`, "text_messages_only"},
		"unknown effort":       {`"reasoning_effort":"low"`, `"reasoning_effort":"extreme"`, "unsupported_reasoning_effort"},
		"grammar format":       {`"type":"json_schema","json_schema"`, `"type":"grammar","json_schema"`, "unsupported_response_format"},
		"web search":           {`"reasoning_effort":"low"`, `"web_search_options":{}`, "unsupported_parameter"},
		"audio output":         {`"reasoning_effort":"low"`, `"modalities":["text","audio"]`, "unsupported_parameter"},
		"predicted output":     {`"reasoning_effort":"low"`, `"prediction":{"type":"content","content":"x"}`, "unsupported_parameter"},
		"service tier":         {`"reasoning_effort":"low"`, `"service_tier":7`, "unsupported_service_tier"},
		"no output limit":      {`"max_completion_tokens":64,`, ``, "output_limit_required"},
	} {
		changed := strings.Replace(agentChat, tc.from, tc.to, 1)
		if changed == agentChat {
			t.Fatalf("%s: case does not change the request", name)
		}
		if _, got := quotaProfile(c, m, "chat", []byte(changed)); got != tc.reason {
			t.Errorf("%s: reason %q, want %q", name, got, tc.reason)
		}
	}
	// A deeply nested tool schema still parses: the JWT bound of 12 levels
	// would have refused it as ambiguous JSON.
	nested := `{"type":"object","properties":{"a":{"type":"array","items":{"type":"object","properties":{"b":{"type":"array","items":{"type":"object","properties":{"c":{"type":"string"}}}}}}}}}`
	deep := strings.Replace(agentChat, `"parameters":{"type":"object","properties":{"city":{"type":"string"}}}`, `"parameters":`+nested, 1)
	if _, reason := quotaProfile(c, m, "chat", []byte(deep)); reason != "" {
		t.Fatalf("nested schema refused: %q", reason)
	}
}

func TestQuotaAgentChatStreamsNeedUsageOnlyWhereTheProviderOmitsIt(t *testing.T) {
	s := fixture(t, "https://api.openai.com/v1")
	c, m := s.base, &s.base.Models[0]
	c.Features["quota_streaming"], c.Features["stream_usage"] = true, true
	stream := strings.Replace(agentChat, `"max_completion_tokens":64,`, `"max_completion_tokens":64,"stream":true,`, 1)
	if _, reason := quotaProfile(c, m, "chat", []byte(stream)); reason != "stream_profile_not_supported" {
		t.Fatalf("openai stream without include_usage: %q", reason)
	}
	// Bedrock's ConverseStream always ends with its usage, which the adapter
	// reads; the client need not ask for a usage chunk.
	c.Providers[0].Protocol = "bedrock"
	if _, reason := quotaProfile(c, m, "chat", []byte(stream)); reason != "" {
		t.Fatalf("bedrock stream refused: %q", reason)
	}
	for _, protocol := range []string{"sagemaker", "oci"} {
		c.Providers[0].Protocol = protocol
		if _, reason := quotaProfile(c, m, "chat", []byte(agentChat)); reason != "unsupported_provider" {
			t.Errorf("%s: %q", protocol, reason)
		}
	}
}

func TestQuotaAgentChatAnswersWithToolCalls(t *testing.T) {
	answer := func(message, finish, usage string) map[string]any {
		return decodeNumbers(t, `{"model":"upstream-model","choices":[{"index":0,"finish_reason":"`+finish+`","message":`+message+`}],"usage":`+usage+`}`)
	}
	usage := `{"prompt_tokens":40,"completion_tokens":12,"total_tokens":52}`
	call := `{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"weather","arguments":"{\"city\":\"Recife\"}"}}]}`
	for name, tc := range map[string]struct {
		body map[string]any
		ok   bool
	}{
		"tool call":            {answer(call, "tool_calls", usage), true},
		"text and refusal":     {answer(`{"role":"assistant","content":"x","refusal":null,"annotations":[]}`, "stop", usage), true},
		"custom tool call":     {answer(strings.Replace(call, `"type":"function"`, `"type":"custom"`, 1), "tool_calls", usage), false},
		"search citations":     {answer(`{"role":"assistant","content":"x","annotations":[{"type":"url_citation"}]}`, "stop", usage), false},
		"audio answer":         {answer(`{"role":"assistant","content":"x","audio":{"id":"a"}}`, "stop", usage), false},
		"no content nor calls": {answer(`{"role":"assistant","content":null}`, "stop", usage), false},
		// Seen live: the output limit reached while the model was still
		// reasoning; the usage proves the reasoning inside the output.
		"reasoning cut by length": {answer(`{"role":"assistant","content":null,"reasoning":"Analyze the image"}`, "length", `{"prompt_tokens":26,"completion_tokens":60,"total_tokens":86,"completion_tokens_details":{"reasoning_tokens":60}}`), true},
		"function_call finish":    {answer(call, "function_call", usage), false},
	} {
		if _, ok := quotaJSONResponse("chat", "upstream-model", tc.body, nil, false); ok != tc.ok {
			t.Errorf("%s: ok=%v", name, ok)
		}
	}
	chunk := func(choices, usage string) string {
		return sseEvent("", `{"id":"c1","object":"chat.completion.chunk","model":"upstream-model","choices":`+choices+`,"usage":`+usage+`}`)
	}
	toolStream := chunk(`[{"index":0,"delta":{"role":"assistant","content":null,"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"weather","arguments":""}}]},"finish_reason":null}]`, "null") +
		chunk(`[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\":\"Recife\"}"}}]},"finish_reason":null}]`, "null") +
		chunk(`[{"index":0,"delta":{},"finish_reason":"tool_calls"}]`, "null") +
		chunk("[]", `{"prompt_tokens":40,"completion_tokens":12,"total_tokens":52,"prompt_tokens_details":{"cached_tokens":32}}`) + sseEvent("", "[DONE]")
	for name, tc := range map[string]struct {
		stream string
		ok     bool
	}{
		"tool call deltas":   {toolStream, true},
		"hosted call delta":  {strings.Replace(toolStream, `"type":"function","function":{"name":"weather"`, `"type":"web_search","function":{"name":"weather"`, 1), false},
		"call without index": {strings.Replace(toolStream, `"tool_calls":[{"index":0,"function"`, `"tool_calls":[{"function"`, 1), false},
	} {
		q := &quotaRequest{profile: "chat", reservation: &store.QuotaReservation{UpstreamModel: "upstream-model"}}
		o := newStreamUsageObserver("chat")
		o.quota = &quotaStreamObservation{request: q}
		o.write([]byte(tc.stream))
		o.finish("")
		if q.responseValid != tc.ok {
			t.Errorf("%s: valid=%v", name, q.responseValid)
		}
		if tc.ok && q.responseValid && (*q.tokens() != config.QuotaTokens{Input: 40, Output: 12, CacheRead: 32}) {
			t.Errorf("%s: tokens %+v", name, *q.tokens())
		}
	}
}

func TestQuotaUsageSplitsPromptCacheCategories(t *testing.T) {
	for name, tc := range map[string]struct {
		usage string
		want  config.QuotaTokens
		ok    bool
	}{
		"cached read":           {`{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_tokens_details":{"cached_tokens":4}}`, config.QuotaTokens{Input: 10, Output: 5, CacheRead: 4}, true},
		"cache write detail":    {`{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_tokens_details":{"cached_tokens":4,"cache_write_tokens":3}}`, config.QuotaTokens{Input: 10, Output: 5, CacheRead: 4, CacheWrite: 3}, true},
		"created cache tokens":  {`{"prompt_tokens":300,"completion_tokens":41,"total_tokens":341,"prompt_tokens_details":{"cached_tokens":0,"created_cache_tokens":256,"multimodal_tokens":null}}`, config.QuotaTokens{Input: 300, Output: 41, CacheWrite: 256}, true},
		"two write spellings":   {`{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_tokens_details":{"cache_write_tokens":3,"created_cache_tokens":3}}`, config.QuotaTokens{}, false},
		"deepseek hit and miss": {`{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_cache_hit_tokens":4,"prompt_cache_miss_tokens":6}`, config.QuotaTokens{Input: 10, Output: 5, CacheRead: 4}, true},
		"split not adding up":   {`{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_cache_hit_tokens":4,"prompt_cache_miss_tokens":5}`, config.QuotaTokens{}, false},
		"more cached than sent": {`{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_tokens_details":{"cached_tokens":11}}`, config.QuotaTokens{}, false},
		"audio input":           {`{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_tokens_details":{"audio_tokens":2}}`, config.QuotaTokens{}, false},
		"provider cost":         {`{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"cost":0.01}`, config.QuotaTokens{}, false},
	} {
		got, ok := quotaOpenAIUsage(decodeNumbers(t, tc.usage), false, false)
		if ok != tc.ok || ok && got != tc.want {
			t.Errorf("%s: %+v ok=%v", name, got, ok)
		}
	}
	var meter anthropicUsageMeter
	if !meter.apply(decodeNumbers(t, `{"input_tokens":6,"cache_read_input_tokens":4,"cache_creation_input_tokens":2,"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_1h_input_tokens":0},"output_tokens":1,"service_tier":"standard"}`), true) ||
		!meter.apply(decodeNumbers(t, `{"output_tokens":5}`), false) {
		t.Fatal("anthropic usage refused")
	}
	if got, ok := meter.tokens(); !ok || got != (config.QuotaTokens{Input: 12, Output: 5, CacheRead: 4, CacheWrite: 2}) {
		t.Fatalf("anthropic tokens %+v", got)
	}
	for name, usage := range map[string]string{
		"hour writes above writes": `{"input_tokens":6,"output_tokens":1,"cache_creation_input_tokens":1,"cache_creation":{"ephemeral_1h_input_tokens":2}}`,
		"server tool":              `{"input_tokens":6,"output_tokens":1,"server_tool_use":{"web_search_requests":1}}`,
		"priority tier":            `{"input_tokens":6,"output_tokens":1,"service_tier":"priority"}`,
		"regional surplus":         `{"input_tokens":6,"output_tokens":1,"inference_geo":"us"}`,
		"no input":                 `{"output_tokens":1}`,
	} {
		var m anthropicUsageMeter
		if m.apply(decodeNumbers(t, usage), true) {
			t.Errorf("%s accepted", name)
		}
	}
	var shrinking anthropicUsageMeter
	shrinking.apply(decodeNumbers(t, `{"input_tokens":6,"output_tokens":3}`), true)
	if shrinking.apply(decodeNumbers(t, `{"output_tokens":2}`), false) {
		t.Fatal("a cumulative count went down")
	}
	for name, tc := range map[string]struct {
		usage string
		ok    bool
	}{
		"implicit cache": {`{"promptTokenCount":10,"cachedContentTokenCount":4,"candidatesTokenCount":5,"thoughtsTokenCount":2,"totalTokenCount":17,"trafficType":"ON_DEMAND"}`, true},
		// Settled at the provisioned or the standard price.
		"provisioned throughput":  {`{"promptTokenCount":10,"candidatesTokenCount":5,"totalTokenCount":15,"trafficType":"PROVISIONED_THROUGHPUT"}`, true},
		"grounding prompt":        {`{"promptTokenCount":10,"candidatesTokenCount":5,"toolUsePromptTokenCount":30,"totalTokenCount":45}`, false},
		"image in the cache":      {`{"promptTokenCount":10,"cachedContentTokenCount":4,"candidatesTokenCount":5,"totalTokenCount":15,"cacheTokensDetails":[{"modality":"IMAGE","tokenCount":4}]}`, false},
		"no output and no total":  {`{"promptTokenCount":10}`, false},
		"blocked before any text": {`{"promptTokenCount":10,"totalTokenCount":10}`, true},
	} {
		if _, ok := quotaGeminiUsage(decodeNumbers(t, tc.usage), false); ok != tc.ok {
			t.Errorf("gemini %s: ok=%v", name, ok)
		}
	}
}

func TestProviderMeterProvesOnlyTheNativeTerminalUsage(t *testing.T) {
	measure := func(f func(*providerMeter)) (string, config.QuotaTokens, bool) {
		m := &providerMeter{pinned: "pinned-model"}
		f(m)
		return m.result()
	}
	converse := `{"output":{"message":{"role":"assistant","content":[{"text":"Hi"}]}},"stopReason":"end_turn","usage":{"inputTokens":6,"cacheReadInputTokens":4,"cacheWriteInputTokens":0,"outputTokens":5,"totalTokens":15},"metrics":{"latencyMs":120}}`
	for name, tc := range map[string]struct {
		body string
		ok   bool
	}{
		"converse":             {converse, true},
		"guardrail":            {strings.Replace(converse, `"end_turn"`, `"guardrail_intervened"`, 1), false},
		"guardrail trace":      {strings.Replace(converse, `"metrics"`, `"trace":{"guardrail":{"x":1}},"metrics"`, 1), false},
		"optimized latency":    {strings.Replace(converse, `"metrics"`, `"performanceConfig":{"latency":"optimized"},"metrics"`, 1), false},
		"priority tier":        {strings.Replace(converse, `"metrics"`, `"serviceTier":{"type":"priority"},"metrics"`, 1), false},
		"one-hour cache write": {strings.Replace(converse, `"totalTokens":15`, `"totalTokens":15,"cacheDetails":[{"ttl":"1h","inputTokens":4}]`, 1), false},
		"unknown category":     {strings.Replace(converse, `"totalTokens":15`, `"totalTokens":15,"imageTokens":3`, 1), false},
		"total mismatch":       {strings.Replace(converse, `"totalTokens":15`, `"totalTokens":99`, 1), false},
	} {
		model, tokens, ok := measure(func(m *providerMeter) { bedrockMeasure(m, []byte(tc.body)) })
		if ok != tc.ok || ok && (model != "pinned-model" || tokens != config.QuotaTokens{Input: 10, Output: 5, CacheRead: 4}) {
			t.Errorf("bedrock %s: %s %+v ok=%v", name, model, tokens, ok)
		}
	}
	stream := func(events ...[2]string) (config.QuotaTokens, bool) {
		var b bedrockStreamMeter
		for _, e := range events {
			b.event(e[0], []byte(e[1]))
		}
		_, tokens, ok := measure(b.prove)
		return tokens, ok
	}
	// ConverseStream pads every event with "p" (seen live on Nova).
	stop, metadata := [2]string{"messageStop", `{"stopReason":"tool_use","p":"abcdefgh"}`}, [2]string{"metadata", `{"usage":{"inputTokens":6,"outputTokens":5,"totalTokens":11},"metrics":{"latencyMs":9},"p":"abcdefghijklmnop"}`}
	if tokens, ok := stream([2]string{"messageStart", `{"role":"assistant"}`}, stop, metadata); !ok || tokens != (config.QuotaTokens{Input: 6, Output: 5}) {
		t.Fatalf("converse stream %+v %v", tokens, ok)
	}
	for name, events := range map[string][][2]string{
		"no metadata":        {stop},
		"usage before stop":  {metadata, stop},
		"two stops":          {stop, stop, metadata},
		"guardrail stopped":  {{"messageStop", `{"stopReason":"guardrail_intervened"}`}, metadata},
		"guardrail metadata": {stop, {"metadata", `{"usage":{"inputTokens":6,"outputTokens":5},"trace":{"guardrail":{}}}`}},
	} {
		if _, ok := stream(events...); ok {
			t.Errorf("converse stream %s proved", name)
		}
	}
	messages := `{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[{"type":"thinking","thinking":"..."},{"type":"tool_use","id":"t","name":"weather","input":{}}],"stop_reason":"tool_use","usage":{"input_tokens":6,"cache_creation_input_tokens":2,"cache_creation":{"ephemeral_5m_input_tokens":2},"output_tokens":5}}`
	if model, tokens, ok := measure(func(m *providerMeter) { anthropicMeasure(m, []byte(messages)) }); !ok || model != "claude-x" || tokens != (config.QuotaTokens{Input: 8, Output: 5, CacheWrite: 2}) {
		t.Fatalf("messages %s %+v %v", model, tokens, ok)
	}
	for name, body := range map[string]string{
		"server tool block": strings.Replace(messages, `{"type":"thinking","thinking":"..."}`, `{"type":"server_tool_use","id":"s","name":"web_search","input":{}}`, 1),
		"cited text":        strings.Replace(messages, `{"type":"thinking","thinking":"..."}`, `{"type":"text","text":"x","citations":[{"type":"web_search_result_location"}]}`, 1),
		"paused turn":       strings.Replace(messages, `"tool_use","usage"`, `"pause_turn","usage"`, 1),
	} {
		if _, _, ok := measure(func(m *providerMeter) { anthropicMeasure(m, []byte(body)) }); ok {
			t.Errorf("messages %s proved", name)
		}
	}
	gemini := `{"modelVersion":"gemini-x","candidates":[{"content":{"role":"model","parts":[{"text":"Hi"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"cachedContentTokenCount":4,"candidatesTokenCount":5,"totalTokenCount":15}}`
	for name, tc := range map[string]struct {
		body string
		ok   bool
	}{
		"answer":           {gemini, true},
		"grounded":         {strings.Replace(gemini, `"finishReason":"STOP"`, `"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["q"]}`, 1), false},
		"blocked prompt":   {strings.Replace(gemini, `"usageMetadata"`, `"promptFeedback":{"blockReason":"SAFETY"},"usageMetadata"`, 1), false},
		"no finish":        {strings.Replace(gemini, `,"finishReason":"STOP"`, ``, 1), false},
		"no model":         {strings.Replace(gemini, `"modelVersion":"gemini-x",`, ``, 1), false},
		"malformed call":   {strings.Replace(gemini, `"STOP"`, `"MALFORMED_FUNCTION_CALL"`, 1), false},
		"two candidates":   {strings.Replace(gemini, `"candidates":[{`, `"candidates":[{"finishReason":"STOP"},{`, 1), false},
		"empty candidates": {strings.Replace(gemini, `"candidates":[{"content":{"role":"model","parts":[{"text":"Hi"}]},"finishReason":"STOP"}]`, `"candidates":[]`, 1), false},
	} {
		model, tokens, ok := measure(func(m *providerMeter) {
			var g geminiMeter
			g.chunk([]byte(tc.body))
			g.prove(m)
		})
		if ok != tc.ok || ok && (model != "gemini-x" || tokens != config.QuotaTokens{Input: 10, Output: 5, CacheRead: 4}) {
			t.Errorf("gemini %s: %s %+v %v", name, model, tokens, ok)
		}
	}
	cohere := `{"id":"co1","finish_reason":"TOOL_CALL","message":{"role":"assistant"},"usage":{"billed_units":{"input_tokens":10,"output_tokens":5},"tokens":{"input_tokens":498,"output_tokens":7},"cached_tokens":448}}`
	if model, tokens, ok := measure(func(m *providerMeter) { cohereMeasure(m, []byte(cohere)) }); !ok || model != "pinned-model" || tokens != (config.QuotaTokens{Input: 10, Output: 5}) {
		t.Fatalf("cohere %s %+v %v", model, tokens, ok)
	}
	if _, _, ok := measure(func(m *providerMeter) {
		cohereMeasure(m, []byte(strings.Replace(cohere, `"output_tokens":5}`, `"output_tokens":5,"search_units":1}`, 1)))
	}); ok {
		t.Fatal("cohere search units proved as tokens")
	}
	response := `{"id":"resp_1","object":"response","model":"gpt-x","status":"completed","output":[{"type":"reasoning","summary":[]},{"type":"function_call","call_id":"c","name":"weather","arguments":"{}"}],"usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":4},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":3},"total_tokens":15}}`
	for name, tc := range map[string]struct {
		body string
		ok   bool
	}{
		"response":           {response, true},
		"hosted search":      {strings.Replace(response, `{"type":"reasoning","summary":[]}`, `{"type":"web_search_call","status":"completed"}`, 1), false},
		"tier not a name":    {strings.Replace(response, `"status":"completed"`, `"status":"completed","service_tier":["flex"]`, 1), false},
		"failed":             {strings.Replace(response, `"status":"completed"`, `"status":"failed"`, 1), false},
		"cut by the tool":    {strings.Replace(response, `"status":"completed"`, `"status":"incomplete","incomplete_details":{"reason":"max_tool_calls"}`, 1), false},
		"output limit":       {strings.Replace(response, `"status":"completed"`, `"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}`, 1), true},
		"reasoning on top":   {strings.Replace(response, `"reasoning_tokens":3`, `"reasoning_tokens":7`, 1), false},
		"total not matching": {strings.Replace(response, `"total_tokens":15`, `"total_tokens":18`, 1), false},
	} {
		model, tokens, ok := measure(func(m *providerMeter) { responsesMeasure(m, []byte(tc.body)) })
		if ok != tc.ok || ok && (model != "gpt-x" || tokens != config.QuotaTokens{Input: 10, Output: 5, CacheRead: 4}) {
			t.Errorf("responses %s: %s %+v %v", name, model, tokens, ok)
		}
	}
	// The tier that served the response travels with the measurement.
	if _, tokens, ok := measure(func(m *providerMeter) {
		responsesMeasure(m, []byte(strings.Replace(response, `"status":"completed"`, `"status":"completed","service_tier":"flex"`, 1)))
	}); !ok || tokens != (config.QuotaTokens{Input: 10, Output: 5, CacheRead: 4, ServiceTier: "flex"}) {
		t.Fatalf("responses flex tier: %+v %v", tokens, ok)
	}
	// Two different proofs for one call prove neither.
	m := &providerMeter{pinned: "p"}
	m.prove("p", config.QuotaTokens{Input: 1, Output: 1}, true)
	m.prove("p", config.QuotaTokens{Input: 2, Output: 1}, true)
	if _, _, ok := m.result(); ok {
		t.Fatal("conflicting proofs accepted")
	}
}

// quotaMatrixUpstreams are the upstream dialects of the translation fake.
var quotaMatrixUpstreams = []string{"openai", "openai-responses", "anthropic", "gemini", "cohere", "bedrock"}

// quotaMatrixBase approves one rate per upstream dialect of the fake. It
// prices input, output and both cache categories apart, so a settled amount
// shows which category each token was charged as; without cachePrice the
// same rates have no cache prices.
func quotaMatrixBase(t *testing.T, u *dialectUpstream, cachePrice bool) config.QuotaConfig {
	q := config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "agents", Subject: "key", SubjectID: "test", TPM: 10_000_000, BudgetUSD: "100", BudgetPeriod: "month"}}}
	for _, upstream := range quotaMatrixUpstreams {
		p := translationServer(t, u, "chat", upstream).base.Providers[0]
		p.ID = "up-" + upstream
		r := config.QuotaRate{ProviderID: p.ID, Model: "model-1", Connection: config.QuotaConnection(p), InputUSDPerMillion: "1", OutputUSDPerMillion: "2", Revision: "matrix_v1"}
		if cachePrice {
			r.CacheReadUSDPerMillion, r.CacheWriteUSDPerMillion = "0.5", "1.25"
		}
		q.Rates = append(q.Rates, r)
	}
	if err := config.ValidateQuotaConfig(q); err != nil {
		t.Fatal(err)
	}
	return q
}

// quotaServer is the translation server of one cell, under the matrix
// budget and token ceiling for its key.
func quotaServer(t *testing.T, u *dialectUpstream, ingress, upstream string, db *store.Store, url string, base config.QuotaConfig) *Server {
	t.Helper()
	s := translationServer(t, u, ingress, upstream)
	s.base.Providers[0].ID = "up-" + upstream
	s.base.Models[0].Targets[0].Provider = s.base.Providers[0].ID
	s.base.PriceBook[0].ProviderID = s.base.Providers[0].ID
	for _, flag := range []string{"budget_limits", "tpm_limits", "durable_usage", "usage_analytics", "quota_streaming", "stream_usage", "quota_native_protocols"} {
		s.base.Features[flag] = true
	}
	s.base.Storage.DatabaseURLEnv = "TEST_QUOTA_AGENTS_DB"
	t.Setenv("TEST_QUOTA_AGENTS_DB", url)
	s.base.Quotas = base
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}

// adoptQuotaServerBase adopts s's quota base when an earlier server on the
// same store (a probe) committed a different one: admission refuses a base
// that differs from the committed fingerprint, as for an operator who edited
// the YAML and has not adopted it yet.
func adoptQuotaServerBase(t *testing.T, db *store.Store, s *Server) {
	t.Helper()
	ctx := context.Background()
	catalog, err := db.QuotaCatalog(ctx, s.base.Quotas)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.AdoptQuotaBase(ctx, s.base.Quotas, catalog.Version, catalog.BaseFingerprint, "test-adopt-quota-base"); err != nil {
		t.Fatal(err)
	}
	if err = s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
}

// quotaIngressRequest is the matrix request with the output limit a
// protected call must carry.
func quotaIngressRequest(ingress string, stream, tools bool) (string, string, string) {
	method, path, body := ingressRequest(ingress, "Hi", stream, tools)
	switch ingress {
	case "chat":
		body = strings.Replace(body, `{"model":"m",`, `{"model":"m","max_tokens":64,`, 1)
	case "responses":
		body = strings.Replace(body, `{"model":"m",`, `{"model":"m","max_output_tokens":64,`, 1)
	case "generate_content":
		body = strings.TrimSuffix(body, "}") + `,"generationConfig":{"maxOutputTokens":64}}`
	}
	return method, path, body
}

// quotaState reads a reservation's state and settled amount.
func quotaState(t *testing.T, conn *pgx.Conn, id string) (string, *int64) {
	t.Helper()
	var state string
	var units *int64
	if err := conn.QueryRow(context.Background(), `SELECT state,actual_units FROM gateway_quota_reservations WHERE id=$1`, id).Scan(&state, &units); err != nil {
		t.Fatalf("reservation %q: %v", id, err)
	}
	return state, units
}

func TestQuotaSettlesEveryDialectFromProviderUsageWithPostgres(t *testing.T) {
	u := newDialectUpstream(t)
	// The fake answers 10 prompt tokens, 4 of them read from the prompt
	// cache, and 5 output tokens; Cohere bills 10 and 5 with no cache.
	cached := int64(6*1_000_000 + 4*500_000 + 5*2_000_000)
	plain := int64(10*1_000_000 + 5*2_000_000)
	for _, cachePrice := range []bool{true, false} {
		db, url := isolatedPostgresStore(t)
		conn := reviewQuotaConnection(t, url)
		base := quotaMatrixBase(t, u, cachePrice)
		for _, upstream := range quotaMatrixUpstreams {
			for _, ingress := range ingressDialects {
				for _, stream := range []bool{false, true} {
					for _, tools := range []bool{false, true} {
						s := quotaServer(t, u, ingress, upstream, db, url, base)
						method, path, body := quotaIngressRequest(ingress, stream, tools)
						got := sendIngress(s, method, path, body)
						name := fmt.Sprintf("%s>%s stream=%v tools=%v cache price=%v", ingress, upstream, stream, tools, cachePrice)
						id := got.Header().Get("X-Gateway-Quota-Reservation")
						if got.Code != 200 || id == "" {
							t.Errorf("%s: %d %s", name, got.Code, got.Body.String())
							continue
						}
						state, units := quotaState(t, conn, id)
						want, settled := cached, true
						if upstream == "cohere" {
							want = plain
						} else if !cachePrice {
							// A cache read the rate cannot price keeps the reservation.
							settled = false
						}
						if settled && (state != "settled" || units == nil || *units != want) {
							t.Errorf("%s: %s %v, want settled %d", name, state, units, want)
						}
						if !settled && state != "unknown" {
							t.Errorf("%s: %s, want the reservation held", name, state)
						}
					}
				}
			}
		}
		// Every cell settled (or, without a cache price, every cell with a
		// cache read stayed held): 6 upstreams by 4 ingresses, by stream and
		// tools.
		var settled, held int
		if err := conn.QueryRow(context.Background(), `SELECT count(*) FILTER (WHERE state='settled'),count(*) FILTER (WHERE state='unknown') FROM gateway_quota_reservations`).Scan(&settled, &held); err != nil {
			t.Fatal(err)
		}
		if cachePrice && (settled != 24*4 || held != 0) || !cachePrice && (settled != 4*4 || held != 20*4) {
			t.Fatalf("cache price=%v: %d settled, %d held", cachePrice, settled, held)
		}
		if !cachePrice {
			continue
		}
		// A provider stream cut mid-answer proves nothing: the reservation stays.
		for _, upstream := range []string{"anthropic", "gemini", "cohere", "bedrock", "openai-responses", "openai"} {
			s := quotaServer(t, u, "chat", upstream, db, url, base)
			method, path, body := quotaIngressRequest("chat", true, false)
			got := sendIngress(s, method, path, strings.Replace(body, `"Hi"`, `"BREAK"`, 1))
			if state, _ := quotaState(t, conn, got.Header().Get("X-Gateway-Quota-Reservation")); state != "unknown" {
				t.Errorf("%s cut stream: %s", upstream, state)
			}
		}
	}
}
