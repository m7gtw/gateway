package gateway

import (
	"bytes"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Adversarial validation of the agent budgets and the provider meters.
// A test that shows a defect is skipped with the
// finding it reproduces; unskip it when the defect is fixed.

func validatorQuotaConfig() *config.Config {
	return &config.Config{Features: map[string]bool{"quota_streaming": true, "stream_usage": true, "quota_native_protocols": true}}
}

// V-001: a Responses reasoning item handed back by ID only, under store:
// true, makes the provider load the stored reasoning, which it bills as
// input that the request bytes do not bound (stored state, like
// item_reference and previous_response_id, which the profile refuses).
func TestValidatorResponsesReasoningItemByIDIsStoredState(t *testing.T) {
	c := validatorQuotaConfig()
	for name, item := range map[string]string{
		"reasoning by id only":      `{"type":"reasoning","id":"rs_stored","summary":[]}`,
		"reasoning by id and store": `{"type":"reasoning","id":"rs_stored"}`,
	} {
		body := decodeNumbers(t, `{"model":"m","store":true,"max_output_tokens":64,"input":[{"role":"user","content":"Hi"},`+item+`,{"type":"function_call_output","call_id":"c","output":"x"}]}`)
		if _, _, reason := quotaResponsesRequest(c, body); reason == "" {
			t.Errorf("%s: admitted, but the provider rehydrates stored reasoning the bytes do not bound", name)
		}
	}
}

// Held: the other stateful Responses fields stay out of the profile.
func TestValidatorResponsesStatefulFieldsRefused(t *testing.T) {
	c := validatorQuotaConfig()
	base := `{"model":"m","max_output_tokens":64,"input":[{"role":"user","content":"Hi"}]`
	for name, extra := range map[string]string{
		"previous_response_id": `,"previous_response_id":"resp_1"`,
		"conversation":         `,"conversation":"conv_1"`,
		"background":           `,"background":true`,
		"prompt template":      `,"prompt":{"id":"pmpt_1"}`,
		"truncation auto":      `,"truncation":"auto"`,
		"hosted tool":          `,"tools":[{"type":"web_search"}]`,
		"file search include":  `,"include":["file_search_call.results"]`,
		"service tier":         `,"service_tier":7`,
	} {
		if _, _, reason := quotaResponsesRequest(c, decodeNumbers(t, base+extra+`}`)); reason == "" {
			t.Errorf("%s admitted", name)
		}
	}
	for name, item := range map[string]string{
		"item reference": `{"type":"item_reference","id":"msg_1"}`,
		"stored image":   `{"role":"user","content":[{"type":"input_image","file_id":"file_1"}]}`,
		"file":           `{"role":"user","content":[{"type":"input_file","file_id":"file_1"}]}`,
		"web search":     `{"type":"web_search_call","id":"ws_1","status":"completed"}`,
	} {
		body := decodeNumbers(t, `{"model":"m","max_output_tokens":64,"input":[`+item+`]}`)
		if _, _, reason := quotaResponsesRequest(c, body); reason == "" {
			t.Errorf("%s admitted", name)
		}
	}
	// Since f608fd6 an image by URL is counted for the rate's per-image
	// ceiling; the reservation refuses it without one.
	image := decodeNumbers(t, `{"model":"m","max_output_tokens":64,"input":[{"role":"user","content":[{"type":"input_image","image_url":"https://example.invalid/a.png"}]}]}`)
	if _, e, reason := quotaResponsesRequest(c, image); reason != "" || e.images != 1 {
		t.Errorf("image by URL: %q %d", reason, e.images)
	}
}

// V-002: a Gemini stream whose last usageMetadata comes before the
// finishing chunk proves a running count, not the final one. The OpenAI
// observer refuses usage on a chunk that does not finish for this reason.
func TestValidatorGeminiUsageBeforeFinishIsNotFinal(t *testing.T) {
	early := `{"modelVersion":"model-1","candidates":[{"content":{"role":"model","parts":[{"text":"Hel"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11}}`
	last := `{"modelVersion":"model-1","candidates":[{"content":{"role":"model","parts":[{"text":"lo and a long answer"}]},"finishReason":"STOP"}]}`
	// Translated (chat to Gemini): the adapter's meter.
	var g geminiMeter
	g.chunk([]byte(early))
	g.chunk([]byte(last))
	m := &providerMeter{pinned: "model-1"}
	g.prove(m)
	if _, tokens, ok := m.result(); ok {
		t.Errorf("translated meter proved a running count: %+v", tokens)
	}
	// Native generateContent stream.
	q := &quotaRequest{profile: "generate_content", reservation: &store.QuotaReservation{UpstreamModel: "model-1"}}
	o := newStreamUsageObserver("generate_content")
	o.quota = &quotaStreamObservation{request: q}
	o.write([]byte(sseEvent("", early) + sseEvent("", last)))
	o.finish("")
	if q.responseValid {
		t.Errorf("native observer proved a running count: %+v", *q.tokens())
	}
}

// V-003: a Responses stream names its model inside "response"; the
// valuation check reads only the top level and "message", so a swapped
// model is valued at the requested model's price.
func TestValidatorResponsesStreamValuationChecksTheModel(t *testing.T) {
	stream := sseEvent("response.created", `{"type":"response.created","response":{"id":"resp_1","object":"response","model":"other-model","status":"in_progress","output":[]}}`) +
		sseEvent("response.completed", `{"type":"response.completed","response":{"id":"resp_1","object":"response","model":"other-model","status":"completed","output":[{"type":"message","id":"m","role":"assistant","content":[{"type":"output_text","text":"Hi","annotations":[]}]}],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}`)
	v := &valuationAttempt{rate: &store.RateSnapshot{ModelID: "priced-model"}, attempts: 1}
	result := copyStreamWithUsage(t.Context(), httptest.NewRecorder(), strings.NewReader(stream), "responses", v)
	if result.Status != "reported" {
		t.Fatalf("stream not reported: %s", result.Status)
	}
	if v.reason != "response_model_mismatch" {
		t.Fatalf("swapped model valued: reason %q", v.reason)
	}
}

// Held: the same swap in Chat, Messages and Gemini streams is caught.
func TestValidatorStreamValuationModelSwapCaught(t *testing.T) {
	for profile, stream := range map[string]string{
		"chat": sseEvent("", `{"id":"c","object":"chat.completion.chunk","model":"other-model","choices":[{"index":0,"delta":{"content":"Hi"},"finish_reason":"stop"}]}`) +
			sseEvent("", `{"id":"c","object":"chat.completion.chunk","model":"other-model","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`) + sseEvent("", "[DONE]"),
		"messages":         sseEvent("message_start", `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"other-model","content":[],"usage":{"input_tokens":1,"output_tokens":1}}}`),
		"generate_content": sseEvent("", `{"modelVersion":"other-model","candidates":[{"content":{"role":"model","parts":[{"text":"Hi"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}}`),
	} {
		v := &valuationAttempt{rate: &store.RateSnapshot{ModelID: "priced-model"}, attempts: 1}
		copyStreamWithUsage(t.Context(), httptest.NewRecorder(), strings.NewReader(stream), profile, v)
		if v.reason != "response_model_mismatch" {
			t.Errorf("%s: reason %q", profile, v.reason)
		}
	}
}

// V-004: native stream events are parsed with the JWT bound (12 levels,
// 8192 members). A Responses stream echoes the request's tool schemas in
// response.created and response.completed, and a Gemini stream carries the
// function call arguments: a schema the request profile admits (64 levels)
// makes a valid answer unprovable, and the reservation is never settled.
func TestValidatorNativeStreamsWithNestedSchemasSettle(t *testing.T) {
	nested := `{"type":"object","properties":{"a":{"type":"object","properties":{"b":{"type":"array","items":{"type":"object","properties":{"c":{"type":"object","properties":{"d":{"type":"string"}}}}}}}}}}`
	tools := `[{"type":"function","name":"lookup","parameters":` + nested + `}]`
	usage := `{"input_tokens":10,"output_tokens":5,"total_tokens":15}`
	stream := sseEvent("response.created", `{"type":"response.created","response":{"id":"resp_1","object":"response","model":"model-1","status":"in_progress","output":[],"tools":`+tools+`}}`) +
		sseEvent("response.completed", `{"type":"response.completed","response":{"id":"resp_1","object":"response","model":"model-1","status":"completed","tools":`+tools+`,"output":[{"type":"function_call","id":"fc","call_id":"c","name":"lookup","arguments":"{}"}],"usage":`+usage+`}}`)
	q := &quotaRequest{profile: "responses", reservation: &store.QuotaReservation{UpstreamModel: "model-1"}}
	o := newStreamUsageObserver("responses")
	o.quota = &quotaStreamObservation{request: q}
	o.write([]byte(stream))
	o.finish("")
	if !q.responseValid {
		t.Errorf("responses stream with an echoed nested tool schema left unproven")
	}
	args := `{"a":{"b":[{"c":{"d":{"e":"x"}}}]}}`
	gemini := sseEvent("", `{"modelVersion":"model-1","candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"lookup","args":`+args+`}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5,"totalTokenCount":15}}`)
	g := &quotaRequest{profile: "generate_content", reservation: &store.QuotaReservation{UpstreamModel: "model-1"}}
	og := newStreamUsageObserver("generate_content")
	og.quota = &quotaStreamObservation{request: g}
	og.write([]byte(gemini))
	og.finish("")
	if !g.responseValid {
		t.Errorf("gemini stream with nested function call arguments left unproven")
	}
}

// Held: adapters cannot prove counters the provider never sent, nor usage
// fields the meter does not know.
func TestValidatorMetersRefuseMissingAndUnknownCounters(t *testing.T) {
	proved := func(f func(*providerMeter)) bool {
		m := &providerMeter{pinned: "model-1"}
		f(m)
		_, _, ok := m.result()
		return ok
	}
	converse := `{"output":{"message":{"role":"assistant","content":[{"text":"Hi"}]}},"stopReason":"end_turn","usage":{"inputTokens":6,"outputTokens":5,"totalTokens":11}}`
	for name, body := range map[string]string{
		"no usage":                strings.Replace(converse, `,"usage":{"inputTokens":6,"outputTokens":5,"totalTokens":11}`, ``, 1),
		"no output count":         strings.Replace(converse, `"outputTokens":5,`, ``, 1),
		"no input count":          strings.Replace(converse, `"inputTokens":6,`, ``, 1),
		"string count":            strings.Replace(converse, `"outputTokens":5`, `"outputTokens":"5"`, 1),
		"negative count":          strings.Replace(converse, `"outputTokens":5`, `"outputTokens":-5`, 1),
		"fractional count":        strings.Replace(converse, `"outputTokens":5`, `"outputTokens":5.5`, 1),
		"unknown usage":           strings.Replace(converse, `"totalTokens":11`, `"totalTokens":11,"serverToolUsage":{"webSearch":1}`, 1),
		"unknown top field":       strings.Replace(converse, `"stopReason"`, `"citations":[{"x":1}],"stopReason"`, 1),
		"unknown stop":            strings.Replace(converse, `"end_turn"`, `"malformed_tool_use"`, 1),
		"duplicate key":           strings.Replace(converse, `"outputTokens":5`, `"outputTokens":5,"outputTokens":1`, 1),
		"hour writes over writes": strings.Replace(converse, `"totalTokens":11`, `"totalTokens":11,"cacheWriteInputTokens":4,"cacheDetails":[{"ttl":"1h","inputTokens":5}]`, 1),
		"unknown time to live":    strings.Replace(converse, `"totalTokens":11`, `"totalTokens":11,"cacheWriteInputTokens":4,"cacheDetails":[{"ttl":"24h","inputTokens":4}]`, 1),
		"not a converse body":     `[]`,
	} {
		if proved(func(m *providerMeter) { bedrockMeasure(m, []byte(body)) }) {
			t.Errorf("bedrock %s proved", name)
		}
	}
	messages := `{"id":"m","type":"message","role":"assistant","model":"model-1","content":[{"type":"text","text":"Hi"}],"stop_reason":"end_turn","usage":{"input_tokens":6,"output_tokens":5}}`
	for name, body := range map[string]string{
		"no output":        strings.Replace(messages, `,"output_tokens":5`, ``, 1),
		"unknown usage":    strings.Replace(messages, `"output_tokens":5`, `"output_tokens":5,"web_fetch_requests":1`, 1),
		"pause turn":       strings.Replace(messages, `"end_turn"`, `"pause_turn"`, 1),
		"web search block": strings.Replace(messages, `{"type":"text","text":"Hi"}`, `{"type":"web_search_tool_result","tool_use_id":"s","content":[]}`, 1),
		"mcp block":        strings.Replace(messages, `{"type":"text","text":"Hi"}`, `{"type":"mcp_tool_use","id":"s","name":"x","server_name":"y","input":{}}`, 1),
		"container upload": strings.Replace(messages, `{"type":"text","text":"Hi"}`, `{"type":"container_upload","file_id":"f"}`, 1),
		"hour over writes": strings.Replace(messages, `"output_tokens":5`, `"output_tokens":5,"cache_creation_input_tokens":4,"cache_creation":{"ephemeral_1h_input_tokens":5}`, 1),
		"priority tier":    strings.Replace(messages, `"output_tokens":5`, `"output_tokens":5,"service_tier":"priority"`, 1),
		"no model":         strings.Replace(messages, `"model":"model-1",`, ``, 1),
	} {
		if proved(func(m *providerMeter) { anthropicMeasure(m, []byte(body)) }) {
			t.Errorf("anthropic %s proved", name)
		}
	}
	// A Message Batches result proves its usage at the batch tier,
	// which only a rate with a batch price then settles (quotaPriced).
	batch := &providerMeter{pinned: "model-1"}
	anthropicMeasure(batch, []byte(strings.Replace(messages, `"output_tokens":5`, `"output_tokens":5,"service_tier":"batch"`, 1)))
	if _, tokens, ok := batch.result(); !ok || tokens.ServiceTier != "batch" {
		t.Errorf("anthropic batch tier: %v %+v", ok, tokens)
	}
	if quotaPriced(&config.QuotaRate{InputUSDPerMillion: "1", OutputUSDPerMillion: "2"}, &config.QuotaTokens{Input: 6, Output: 5, ServiceTier: "batch"}) {
		t.Error("a batch tier priced by a rate without a batch price")
	}
	gemini := `{"modelVersion":"model-1","candidates":[{"content":{"role":"model","parts":[{"text":"Hi"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5,"totalTokenCount":15}}`
	for name, body := range map[string]string{
		"tool use prompt":   strings.Replace(gemini, `"totalTokenCount":15`, `"totalTokenCount":45,"toolUsePromptTokenCount":30`, 1),
		"thoughts unpaired": strings.Replace(gemini, `"totalTokenCount":15`, `"totalTokenCount":15,"thoughtsTokenCount":7`, 1),
		"unknown counter":   strings.Replace(gemini, `"totalTokenCount":15`, `"totalTokenCount":15,"audioTokenCount":1`, 1),
		"image output":      strings.Replace(gemini, `"totalTokenCount":15`, `"totalTokenCount":15,"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":5}]`, 1),
		"url context":       strings.Replace(gemini, `"finishReason":"STOP"`, `"finishReason":"STOP","urlContextMetadata":{"urlMetadata":[{"retrievedUrl":"u"}]}`, 1),
		"recitation cut":    strings.Replace(gemini, `"STOP"`, `"OTHER"`, 1),
	} {
		if proved(func(m *providerMeter) {
			var g geminiMeter
			g.chunk([]byte(body))
			g.prove(m)
		}) {
			t.Errorf("gemini %s proved", name)
		}
	}
	// Thoughts are output: 5 + 7 with a total that adds them.
	var g geminiMeter
	g.chunk([]byte(strings.Replace(gemini, `"totalTokenCount":15`, `"totalTokenCount":22,"thoughtsTokenCount":7`, 1)))
	m := &providerMeter{pinned: "model-1"}
	g.prove(m)
	if _, tokens, ok := m.result(); !ok || tokens.Output != 12 {
		t.Errorf("gemini thoughts not billed as output: %+v %v", tokens, ok)
	}
	cohere := `{"id":"co","finish_reason":"COMPLETE","message":{"role":"assistant","content":[{"type":"text","text":"Hi"}]},"usage":{"billed_units":{"input_tokens":10,"output_tokens":5},"tokens":{"input_tokens":400,"output_tokens":5}}}`
	for name, body := range map[string]string{
		"raw tokens only":     strings.Replace(cohere, `"billed_units":{"input_tokens":10,"output_tokens":5},`, ``, 1),
		"billed images":       strings.Replace(cohere, `"output_tokens":5},"tokens"`, `"output_tokens":5,"images":1},"tokens"`, 1),
		"unknown usage field": strings.Replace(cohere, `"tokens":{`, `"search":{"units":1},"tokens":{`, 1),
		"error finish":        strings.Replace(cohere, `"COMPLETE"`, `"ERROR"`, 1),
		"no input billed":     strings.Replace(cohere, `"input_tokens":10,`, ``, 1),
	} {
		if proved(func(m *providerMeter) { cohereMeasure(m, []byte(body)) }) {
			t.Errorf("cohere %s proved", name)
		}
	}
	// Cohere settles billed_units, never the raw counts that include its
	// own template.
	m = &providerMeter{pinned: "model-1"}
	cohereMeasure(m, []byte(cohere))
	if _, tokens, ok := m.result(); !ok || tokens != (config.QuotaTokens{Input: 10, Output: 5}) {
		t.Errorf("cohere measured %+v %v", tokens, ok)
	}
}

// Held: stream meters keep the reservation on two disagreeing usages, a
// model switch, events after the end and a stream without its end.
func TestValidatorStreamMetersRefuseInconsistentStreams(t *testing.T) {
	proved := func(f func(*providerMeter)) bool {
		m := &providerMeter{pinned: "model-1"}
		f(m)
		_, _, ok := m.result()
		return ok
	}
	start := `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"model-1","content":[],"usage":{"input_tokens":6,"output_tokens":1}}}`
	block := `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`
	delta := `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`
	stop := `{"type":"message_stop"}`
	anthropic := func(events ...string) bool {
		return proved(func(m *providerMeter) {
			var a anthropicStreamMeter
			for _, e := range events {
				a.event([]byte(e))
			}
			a.prove(m)
		})
	}
	if !anthropic(start, block, delta, stop) {
		t.Fatal("anthropic baseline not proved")
	}
	for name, events := range map[string][]string{
		"no stop":            {start, block, delta},
		"no delta":           {start, block, stop},
		"two deltas":         {start, block, delta, strings.Replace(delta, `5`, `9`, 1), stop},
		"two starts":         {start, start, block, delta, stop},
		"usage shrinks":      {strings.Replace(start, `"output_tokens":1`, `"output_tokens":7`, 1), block, delta, stop},
		"error event":        {start, block, `{"type":"error","error":{"type":"overloaded_error"}}`, delta, stop},
		"server tool block":  {start, `{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"s","name":"web_search","input":{}}}`, delta, stop},
		"delta before start": {delta, start, block, stop},
	} {
		if anthropic(events...) {
			t.Errorf("anthropic %s proved", name)
		}
	}
	gemini := func(chunks ...string) bool {
		return proved(func(m *providerMeter) {
			var g geminiMeter
			for _, c := range chunks {
				g.chunk([]byte(c))
			}
			g.prove(m)
		})
	}
	first := `{"modelVersion":"model-1","candidates":[{"content":{"role":"model","parts":[{"text":"Hel"}]}}]}`
	final := `{"modelVersion":"model-1","candidates":[{"content":{"role":"model","parts":[{"text":"lo"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5,"totalTokenCount":15}}`
	if !gemini(first, final) {
		t.Fatal("gemini baseline not proved")
	}
	for name, chunks := range map[string][]string{
		"model switch":        {strings.Replace(first, `model-1`, `model-2`, 1), final},
		"no finish":           {first},
		"candidate after end": {final, first},
		"usage goes down":     {final, `{"modelVersion":"model-1","usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12}}`},
		"error chunk":         {first, `{"modelVersion":"model-1","error":{"code":500}}`, final},
	} {
		if gemini(chunks...) {
			t.Errorf("gemini %s proved", name)
		}
	}
	responses := func(events ...string) bool {
		return proved(func(m *providerMeter) {
			var r responsesStreamMeter
			for _, e := range events {
				r.event([]byte(e))
			}
			r.prove(m)
		})
	}
	created := `{"type":"response.created","response":{"id":"r1","object":"response","model":"model-1","status":"in_progress","output":[]}}`
	done := `{"type":"response.completed","response":{"id":"r1","object":"response","model":"model-1","status":"completed","output":[],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}`
	if !responses(created, done) {
		t.Fatal("responses baseline not proved")
	}
	for name, events := range map[string][]string{
		"model switch":     {created, strings.Replace(done, `"model":"model-1"`, `"model":"model-2"`, 1)},
		"id switch":        {created, strings.Replace(done, `"id":"r1"`, `"id":"r2"`, 1)},
		"event after end":  {created, done, `{"type":"response.output_text.delta","delta":"x"}`},
		"two terminals":    {created, done, done},
		"failed":           {created, `{"type":"response.failed","response":{"id":"r1"}}`},
		"no terminal":      {created},
		"background queue": {created, strings.Replace(done, `"completed"`, `"queued"`, 1)},
	} {
		if responses(events...) {
			t.Errorf("responses %s proved", name)
		}
	}
	end := `{"type":"message-end","delta":{"finish_reason":"COMPLETE","usage":{"billed_units":{"input_tokens":10,"output_tokens":5}}}}`
	cohere := func(events ...string) bool {
		return proved(func(m *providerMeter) {
			var c cohereStreamMeter
			for _, e := range events {
				c.event([]byte(e))
			}
			c.prove(m)
		})
	}
	if !cohere(end) {
		t.Fatal("cohere baseline not proved")
	}
	if cohere(end, end) || cohere() || cohere(strings.Replace(end, `"COMPLETE"`, `"ERROR"`, 1)) {
		t.Error("cohere inconsistent stream proved")
	}
	bedrock := func(events ...[2]string) bool {
		return proved(func(m *providerMeter) {
			var b bedrockStreamMeter
			for _, e := range events {
				b.event(e[0], []byte(e[1]))
			}
			b.prove(m)
		})
	}
	bstop := [2]string{"messageStop", `{"stopReason":"end_turn","p":"abc"}`}
	meta := [2]string{"metadata", `{"usage":{"inputTokens":6,"outputTokens":5,"totalTokens":11},"metrics":{"latencyMs":1},"p":"abcdef"}`}
	if !bedrock(bstop, meta) {
		t.Fatal("bedrock baseline not proved")
	}
	for name, events := range map[string][][2]string{
		"two metadata":       {bstop, meta, meta},
		"padding not string": {bstop, {"metadata", `{"usage":{"inputTokens":6,"outputTokens":5},"p":7}`}},
		"latency optimized":  {bstop, {"metadata", `{"usage":{"inputTokens":6,"outputTokens":5},"performanceConfig":{"latency":"optimized"}}`}},
	} {
		if bedrock(events...) {
			t.Errorf("bedrock %s proved", name)
		}
	}
}

// Held: a Bedrock stream that sends an exception after its metadata is cut
// before [DONE], and its meter proves nothing.
func TestValidatorBedrockExceptionAfterMetadataKeepsReservation(t *testing.T) {
	var src bytes.Buffer
	src.Write(eventFrame("messageStart", `{"role":"assistant"}`))
	src.Write(eventFrame("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"Hi"}}`))
	src.Write(eventFrame("messageStop", `{"stopReason":"end_turn"}`))
	src.Write(eventFrame("metadata", `{"usage":{"inputTokens":6,"outputTokens":5,"totalTokens":11}}`))
	src.Write(exceptionFrame("internalServerException", `{"message":"late"}`))
	m := &providerMeter{pinned: "model-1"}
	err := translateEventStream(&src, io.Discard, "m", true, m)
	if _, _, ok := m.result(); ok {
		t.Fatalf("proved despite the exception (err %v)", err)
	}
}

// Held: the reservation prices every input token at the highest
// input-side price, so no split the answer reports costs more.
func TestValidatorReservationBoundsEveryCacheSplit(t *testing.T) {
	rate := config.QuotaRate{InputUSDPerMillion: "3", OutputUSDPerMillion: "15", CacheReadUSDPerMillion: "0.3", CacheWriteUSDPerMillion: "3.75"}
	reserved, err := config.QuotaReserveTierCost(rate, "", 1000, 100)
	if err != nil {
		t.Fatal(err)
	}
	for read := int64(0); read <= 1000; read += 125 {
		for write := int64(0); write+read <= 1000; write += 125 {
			cost, err := config.QuotaTokenCost(rate, config.QuotaTokens{Input: 1000, Output: 100, CacheRead: read, CacheWrite: write})
			if err != nil || cost > reserved {
				t.Fatalf("read %d write %d costs %d over the reserved %d (%v)", read, write, cost, reserved, err)
			}
		}
	}
	// A cache category without its own price is never charged as input.
	if _, err := config.QuotaTokenCost(config.QuotaRate{InputUSDPerMillion: "3", OutputUSDPerMillion: "15"}, config.QuotaTokens{Input: 10, Output: 1, CacheRead: 4}); err == nil {
		t.Fatal("an unpriced cache read was priced")
	}
	if quotaPriced(&config.QuotaRate{InputUSDPerMillion: "3", OutputUSDPerMillion: "15", CacheReadUSDPerMillion: "0.3"}, &config.QuotaTokens{Input: 10, Output: 1, CacheWrite: 4}) {
		t.Fatal("a cache write was priced by the read price")
	}
	// Physical units cannot carry a cache price.
	unit := config.QuotaRate{Unit: "image", Variant: "1024x1024_standard", UnitUSD: "0.04", CacheReadUSDPerMillion: "1"}
	if config.ValidateQuotaRateUnit(unit) == nil {
		t.Fatal("unit rate with a cache price accepted")
	}
}

// Held: the input bound counts the agent shapes that inflate a prompt.
func TestValidatorInputBoundCoversAgentShapes(t *testing.T) {
	s := fixture(t, "https://api.openai.com/v1")
	c, m := s.base, &s.base.Models[0]
	// 1,024 one-character messages: each gets its template allowance.
	var msgs []string
	for range 1024 {
		msgs = append(msgs, `{"role":"user","content":"a"}`)
	}
	body := `{"model":"public","max_tokens":1,"messages":[` + strings.Join(msgs, ",") + `]}`
	a, reason := quotaProfile(c, m, "chat", []byte(body))
	if reason != "" || a.InputTokens < 1024*1024 {
		t.Fatalf("many small messages: %q %d", reason, a.InputTokens)
	}
	// 1,025 messages are counted for the reservation, which holds them to
	// the effective max_items (1,024 by default; quota settings): the
	// refusal itself is TestQuotaSettingsBoundRequestsWithPostgres.
	if a, _ := quotaProfile(c, m, "chat", []byte(strings.Replace(body, `"messages":[`, `"messages":[{"role":"user","content":"a"},`, 1))); a.Items != 1025 {
		t.Fatalf("1025 messages counted as %d", a.Items)
	}
	// A response_format schema and tool schemas count twice.
	schema := `{"type":"object","properties":{"` + strings.Repeat("k", 5000) + `":{"type":"string"}}}`
	body = `{"model":"public","max_tokens":1,"messages":[{"role":"user","content":"a"}],"response_format":{"type":"json_schema","json_schema":{"name":"x","schema":` + schema + `}}}`
	a, reason = quotaProfile(c, m, "chat", []byte(body))
	if reason != "" || a.InputTokens < int64(2*len(schema)) {
		t.Fatalf("response_format schema: %q %d", reason, a.InputTokens)
	}
	// Unicode-heavy text: four bytes a character, never less than a token.
	text := strings.Repeat("😀", 2000)
	body = `{"model":"public","max_tokens":1,"messages":[{"role":"user","content":"` + text + `"}]}`
	a, _ = quotaProfile(c, m, "chat", []byte(body))
	if a.InputTokens < int64(len(text)) {
		t.Fatalf("unicode: %d < %d", a.InputTokens, len(text))
	}
	// JSON deeper than 64 levels is refused rather than estimated.
	deep := strings.Repeat(`{"a":`, 70) + `1` + strings.Repeat(`}`, 70)
	body = `{"model":"public","max_tokens":1,"messages":[{"role":"user","content":"a"}],"tools":[{"type":"function","function":{"name":"f","parameters":` + deep + `}}]}`
	if _, reason := quotaProfile(c, m, "chat", []byte(body)); reason == "" {
		t.Fatal("70-level schema admitted")
	}
	// Tool-call arguments in history: each call is a framed item.
	body = `{"model":"public","max_tokens":1,"messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"1","type":"function","function":{"name":"f","arguments":"{}"}},{"id":"2","type":"function","function":{"name":"f","arguments":"{}"}}]}]}`
	a, reason = quotaProfile(c, m, "chat", []byte(body))
	if reason != "" || a.InputTokens != int64(len(body))+1024*3+4096 {
		t.Fatalf("tool calls in history: %q %d", reason, a.InputTokens)
	}
	// Hosted tools and media through every native ingress.
	for name, tc := range map[string]struct{ capability, body string }{
		"messages web search":      {"messages", `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"a"}],"tools":[{"type":"web_search_20250305","name":"web_search"}]}`},
		"messages mcp servers":     {"messages", `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"a"}],"mcp_servers":[{"type":"url","url":"https://x","name":"x"}]}`},
		"messages assistant image": {"messages", `{"model":"m","max_tokens":8,"messages":[{"role":"assistant","content":[{"type":"image","source":{"type":"url","url":"https://x/a.png"}}]}]}`},
		"messages document":        {"messages", `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"text","data":"x"}}]}]}`},
		"messages image result":    {"messages", `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":[{"type":"image","source":{"type":"url","url":"https://x"}}]}]}]}`},
		"messages day cache":       {"messages", `{"model":"m","max_tokens":8,"system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral","ttl":"24h"}}],"messages":[{"role":"user","content":"a"}]}`},
		// The known thinking settings are inside max_tokens and admitted
		// (TestMessagesThinkingBudgetMatchesValuation); any other is not.
		"messages thinking":      {"messages", `{"model":"m","max_tokens":8,"thinking":{"type":"enabled","budget_tokens":1024,"interleaved":true},"messages":[{"role":"user","content":"a"}]}`},
		"messages thinking mode": {"messages", `{"model":"m","max_tokens":8,"thinking":{"type":"hosted"},"messages":[{"role":"user","content":"a"}]}`},
		"messages output config": {"messages", `{"model":"m","max_tokens":8,"output_config":{"effort":"low","task_budget":{"type":"tokens","total":20000}},"messages":[{"role":"user","content":"a"}]}`},
		"messages container":     {"messages", `{"model":"m","max_tokens":8,"container":"c","messages":[{"role":"user","content":"a"}]}`},
		"gemini search":          {"generate_content", `{"contents":[{"role":"user","parts":[{"text":"a"}]}],"tools":[{"googleSearch":{}}],"generationConfig":{"maxOutputTokens":8}}`},
		"gemini mixed tool":      {"generate_content", `{"contents":[{"role":"user","parts":[{"text":"a"}]}],"tools":[{"functionDeclarations":[{"name":"f"}],"codeExecution":{}}],"generationConfig":{"maxOutputTokens":8}}`},
		"gemini inline audio":    {"generate_content", `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"audio/wav","data":"AA=="}}]}],"generationConfig":{"maxOutputTokens":8}}`},
		"gemini file":            {"generate_content", `{"contents":[{"role":"user","parts":[{"fileData":{"fileUri":"gs://x"}}]}],"generationConfig":{"maxOutputTokens":8}}`},
		"gemini cached content":  {"generate_content", `{"cachedContent":"cachedContents/1","contents":[{"role":"user","parts":[{"text":"a"}]}],"generationConfig":{"maxOutputTokens":8}}`},
		// A thinking budget or level is inside maxOutputTokens
		// (measured on Vertex AI, 2026-11-27: with maxOutputTokens 64, a
		// 4,096-token thinking budget stopped at 58 thought and 2 answer
		// tokens, and thinkingLevel HIGH at 60). A setting the profile
		// does not know stays out.
		"gemini thinking":       {"generate_content", `{"contents":[{"role":"user","parts":[{"text":"a"}]}],"generationConfig":{"maxOutputTokens":8,"thinkingConfig":{"thinkingBudget":4096,"thinkingMode":"deep"}}}`},
		"gemini image modality": {"generate_content", `{"contents":[{"role":"user","parts":[{"text":"a"}]}],"generationConfig":{"maxOutputTokens":8,"responseModalities":["IMAGE"]}}`},
		"gemini function media": {"generate_content", `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"f","response":{},"parts":[{"inlineData":{"mimeType":"image/png","data":"AA=="}}]}}]}],"generationConfig":{"maxOutputTokens":8}}`},
	} {
		var reason string
		b := decodeNumbers(t, tc.body)
		if tc.capability == "messages" {
			_, _, reason = quotaMessagesRequest(validatorQuotaConfig(), b)
		} else {
			_, _, reason = quotaGeminiRequest(b)
		}
		if reason == "" {
			t.Errorf("%s admitted", name)
		}
	}
}

// V-006: the Responses API echoes the request's settings in every answer
// ("tools", "reasoning"), and the valuation walker refuses those keys in
// an answer. A plain function-tool turn on the Responses route therefore
// never values, although the documentation lists it as valued per token.
func TestValidatorResponsesFunctionToolAnswerIsValued(t *testing.T) {
	request := `{"model":"gpt-x","max_output_tokens":64,"input":"Weather?","tools":[{"type":"function","name":"weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}]}`
	if reason := valuationRequestProfile("responses", []byte(request), false); reason != "" {
		t.Fatalf("request: %q", reason)
	}
	answer := `{"id":"resp_1","object":"response","status":"completed","model":"gpt-x","error":null,"incomplete_details":null,"instructions":null,"max_output_tokens":64,
		"output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"weather","arguments":"{\"city\":\"Recife\"}","status":"completed"}],
		"parallel_tool_calls":true,"reasoning":{"effort":null,"summary":null},"service_tier":"default","store":true,"temperature":1.0,
		"text":{"format":{"type":"text"}},"tool_choice":"auto",
		"tools":[{"type":"function","name":"weather","description":null,"parameters":{"type":"object","properties":{"city":{"type":"string"}}},"strict":true}],
		"top_p":1.0,"truncation":"disabled","usage":{"input_tokens":40,"input_tokens_details":{"cached_tokens":0},"output_tokens":12,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":52},"user":null,"metadata":{}}`
	state := &usageState{valuation: &valuationAttempt{rate: &store.RateSnapshot{ModelID: "gpt-x", Unit: "per_million_text_tokens"}, attempts: 1}}
	markValuationResponse(state, []byte(answer))
	if state.valuation.reason != "" {
		t.Fatalf("function-tool Responses answer unvalued: %q", state.valuation.reason)
	}
}

// Held: a stateful or hosted request never values.
func TestValidatorValuationRefusesStatefulAndHostedRequests(t *testing.T) {
	for name, body := range map[string]string{
		"previous response": `{"model":"m","input":"x","previous_response_id":"resp_1"}`,
		"conversation":      `{"model":"m","input":"x","conversation":"conv_1"}`,
		"hosted tool":       `{"model":"m","input":"x","tools":[{"type":"web_search"}]}`,
		"mixed tools":       `{"model":"m","input":"x","tools":[{"type":"function","name":"f"},{"type":"file_search","vector_store_ids":["v"]}]}`,
		"messages server":   `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"x"}],"tools":[{"type":"web_search_20250305","name":"web_search"}]}`,
		"gemini grounding":  `{"contents":[{"parts":[{"text":"x"}]}],"tools":[{"functionDeclarations":[{"name":"f"}]},{"googleSearch":{}}]}`,
		"image input":       `{"model":"m","input":[{"role":"user","content":[{"type":"input_image","image_url":"https://x"}]}]}`,
	} {
		if reason := valuationRequestProfile("responses", []byte(body), false); reason == "" {
			t.Errorf("%s valued", name)
		}
	}
}

// Held: the cache price fields are validated like the other prices.
func TestValidatorCachePriceValidation(t *testing.T) {
	base := config.QuotaRate{ProviderID: "up", Model: "m", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "2", Revision: "r1"}
	for name, tc := range map[string]struct {
		read, write string
		ok          bool
	}{
		"both":          {"0.1", "1.25", true},
		"read only":     {"0.1", "", true},
		"zero":          {"0", "0", true},
		"negative":      {"-1", "", false},
		"exponent":      {"1e3", "", false},
		"over the max":  {"", "10000.000001", false},
		"not a number":  {"abc", "", false},
		"too precise":   {"0.0000001", "", false},
		"leading space": {" 1", "", false},
	} {
		r := base
		r.CacheReadUSDPerMillion, r.CacheWriteUSDPerMillion = tc.read, tc.write
		err := config.ValidateQuotaConfig(config.QuotaConfig{Rates: []config.QuotaRate{r}})
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func quotaProfile(c *config.Config, m *config.Model, capability string, payload []byte) (store.QuotaAdmission, string) {
	return quotaProfileWire(c, m, capability, payload, nil)
}
