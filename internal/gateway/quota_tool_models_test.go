package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The reservation, measurement and valuation of provider tools that
// name a model.

func advisorBody(tool string) map[string]any {
	body, err := quotaJSONObject([]byte(`{"model":"exec","max_tokens":64,"messages":[{"role":"user","content":"Say hi"}],"tools":[` + tool + `]}`))
	if err != nil {
		panic(err)
	}
	return body
}

func TestToolModelQuotaProfiles(t *testing.T) {
	c := &config.Config{}
	for name, tc := range map[string]struct {
		tool, reason string
	}{
		"advisor bounded":          {`{"type":"advisor_20260301","name":"advisor","model":"adv","max_uses":2,"max_tokens":2048}`, ""},
		"advisor with caching":     {`{"type":"advisor_20260301","name":"advisor","model":"adv","max_uses":1,"caching":{"type":"ephemeral","ttl":"1h"}}`, ""},
		"advisor unbounded":        {`{"type":"advisor_20260301","name":"advisor","model":"adv"}`, "tool_model_calls_required"},
		"advisor too many uses":    {`{"type":"advisor_20260301","name":"advisor","model":"adv","max_uses":11}`, "tool_model_calls_required"},
		"advisor below minimum":    {`{"type":"advisor_20260301","name":"advisor","model":"adv","max_uses":1,"max_tokens":512}`, "unsupported_parameter"},
		"advisor unknown option":   {`{"type":"advisor_20260301","name":"advisor","model":"adv","max_uses":1,"extra":1}`, "client_tools_only"},
		"other tool with a model":  {`{"type":"web_search_20260209","name":"web_search","model":"adv"}`, "client_tools_only"},
		"advisor beside client fn": {`{"type":"advisor_20260301","name":"advisor","model":"adv","max_uses":1},{"name":"f","input_schema":{"type":"object"}}`, ""},
	} {
		_, e, reason := quotaMessagesRequest(c, advisorBody(tc.tool))
		if reason != tc.reason {
			t.Errorf("%s: reason %q, want %q", name, reason, tc.reason)
		}
		if tc.reason == "" && (len(e.toolModels) != 1 || e.toolModels[0].name != "adv" || e.toolModels[0].kind != "advisor") {
			t.Errorf("%s: tool models %+v", name, e.toolModels)
		}
	}
	responses := func(extra string) map[string]any {
		body, _ := quotaJSONObject([]byte(`{"model":"resp","input":"draw","max_output_tokens":64,"tools":[{"type":"image_generation","model":"img","size":"1024x1024","quality":"low"}]` + extra + `}`))
		return body
	}
	for name, tc := range map[string]struct {
		extra, reason string
		calls         int64
	}{
		"bounded":        {`,"max_tool_calls":2,"tool_choice":{"type":"image_generation"}`, "", 2},
		"unbounded":      {``, "tool_model_calls_required", 0},
		"too many calls": {`,"max_tool_calls":11`, "tool_model_calls_required", 0},
	} {
		_, e, reason := quotaResponsesRequest(c, responses(tc.extra))
		if reason != tc.reason || tc.reason == "" && (len(e.toolModels) != 1 || e.toolModels[0].calls != tc.calls) {
			t.Errorf("responses %s: reason %q, tools %+v", name, reason, e.toolModels)
		}
	}
}

// The worst case of every part, as the package comment states it.
func TestToolModelPartsBound(t *testing.T) {
	c := &config.Config{
		Providers: []config.Provider{{ID: "a", Protocol: "anthropic"}, {ID: "o", Protocol: "openai"}},
		Models: []config.Model{
			{ID: "adv", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "a", Model: "claude-adv"}}},
			{ID: "img", Capabilities: []string{"images"}, Targets: []config.Target{{Provider: "o", Model: "gpt-image-x"}}},
		},
		Quotas: config.QuotaConfig{Rates: []config.QuotaRate{{ProviderID: "a", Model: "claude-adv", MaxOutputTokens: 8000}}},
	}
	a := store.QuotaAdmission{ProviderID: "a", UpstreamModel: "claude-exec", Connection: "conn", InputTokens: 5000, OutputTokens: 64}
	parts, reason := quotaToolModelParts(c, &c.Providers[0], a, 0, []quotaToolModel{{kind: "advisor", name: "adv", calls: 2, maxTokens: 2048}})
	prompt := int64(5000 + toolModelPromptAllowance + 3*64 + 2*2048)
	if reason != "" || len(parts) != 2 {
		t.Fatalf("parts %+v %q", parts, reason)
	}
	if e := parts[0]; e.Kind != "executor" || e.UpstreamModel != "claude-exec" || e.InputTokens != 3*prompt-5000 || e.OutputTokens != 2*64 {
		t.Errorf("executor %+v", e)
	}
	if p := parts[1]; p.Kind != "advisor" || p.UpstreamModel != "claude-adv" || p.InputTokens != 2*prompt || p.OutputTokens != 2*2048 {
		t.Errorf("advisor %+v", p)
	}
	// Without max_tokens: the advisor model's own maximum.
	parts, _ = quotaToolModelParts(c, &c.Providers[0], a, 0, []quotaToolModel{{kind: "advisor", name: "adv", calls: 1}})
	if parts[1].OutputTokens != 8000 {
		t.Errorf("default output %+v", parts[1])
	}
	c.Quotas.Rates = nil
	if _, reason = quotaToolModelParts(c, &c.Providers[0], a, 0, []quotaToolModel{{kind: "advisor", name: "adv", calls: 1}}); reason != "advisor_max_tokens_required" {
		t.Errorf("no maximum: %q", reason)
	}
	if _, reason = quotaToolModelParts(c, &c.Providers[0], a, 0, []quotaToolModel{{kind: "advisor", name: "missing", calls: 1}}); reason != "tool_model_not_reservable" {
		t.Errorf("unknown model: %q", reason)
	}
	// The image tool: two calls, one request image, one partial image each.
	o := store.QuotaAdmission{ProviderID: "o", UpstreamModel: "gpt-x", Connection: "c2", InputTokens: 4000, OutputTokens: 100}
	parts, reason = quotaToolModelParts(c, &c.Providers[1], o, 1, []quotaToolModel{{kind: "image_generation", name: "img", calls: 2, partialImages: 1}})
	if reason != "" || len(parts) != 2 {
		t.Fatalf("image parts %+v %q", parts, reason)
	}
	if p := parts[1]; p.UpstreamModel != "gpt-image-x" || p.ImageOutputs != 2 || p.Images != 2+1 || p.OutputTokens != 200 || p.InputTokens != 2*(4000+toolModelPromptAllowance+300) {
		t.Errorf("image %+v", p)
	}
	if e := parts[0]; e.Images != 3 || e.OutputTokens != 200 {
		t.Errorf("image executor %+v", e)
	}
}

const advisorAnswer = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-exec","content":[{"type":"server_tool_use","id":"srvtoolu_1","name":"advisor","input":{}},{"type":"advisor_tool_result","tool_use_id":"srvtoolu_1","content":{"type":"advisor_redacted_result","encrypted_content":"Zm9v"}},{"type":"text","text":"Bonjour"}],"stop_reason":"end_turn","stop_sequence":null,"usage":` + advisorUsage + `}`

const advisorUsage = `{"input_tokens":2116,"output_tokens":33,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"service_tier":"standard","iterations":[{"type":"message","input_tokens":1020,"output_tokens":26,"cache_read_input_tokens":0,"cache_creation_input_tokens":0},{"type":"advisor_message","model":"claude-adv","input_tokens":2602,"output_tokens":429,"cache_read_input_tokens":100,"cache_creation_input_tokens":50,"cache_creation":{"ephemeral_5m_input_tokens":50,"ephemeral_1h_input_tokens":0},"output_tokens_details":{"thinking_tokens":300}},{"type":"message","input_tokens":1096,"output_tokens":7,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}]}`

var advisorPart = config.QuotaModelPart{Kind: "advisor", Model: "claude-adv", Tokens: config.QuotaTokens{Input: 2752, Output: 429, CacheRead: 100, CacheWrite: 50}}

func checkAdvisorTokens(t *testing.T, name string, tokens *config.QuotaTokens) {
	t.Helper()
	if tokens == nil || tokens.Input != 2116 || tokens.Output != 33 || len(tokens.ModelParts()) != 1 || tokens.ModelParts()[0] != advisorPart {
		t.Fatalf("%s: tokens %+v parts %+v", name, tokens, tokens.ModelParts())
	}
}

func TestAdvisorIterationsMeasured(t *testing.T) {
	body, _ := quotaJSONObject([]byte(advisorAnswer))
	tokens, ok := quotaJSONResponse("messages", "claude-exec", body, nil, false)
	if !ok {
		t.Fatal("advisor answer not measured")
	}
	checkAdvisorTokens(t, "json", &tokens)
	for name, answer := range map[string]string{
		"unknown iteration":     strings.Replace(advisorAnswer, `"type":"advisor_message"`, `"type":"compaction"`, 1),
		"iteration no model":    strings.Replace(advisorAnswer, `"model":"claude-adv",`, ``, 1),
		"unsplit cache writes":  strings.Replace(advisorAnswer, `"cache_creation":{"ephemeral_5m_input_tokens":50,"ephemeral_1h_input_tokens":0},`, ``, 1),
		"other server tool":     strings.Replace(advisorAnswer, `"name":"advisor"`, `"name":"web_search"`, 1),
		"advice with citations": strings.Replace(advisorAnswer, `"encrypted_content":"Zm9v"`, `"encrypted_content":"Zm9v","citations":[1]`, 1),
	} {
		body, _ := quotaJSONObject([]byte(answer))
		if _, ok := quotaJSONResponse("messages", "claude-exec", body, nil, false); ok {
			t.Errorf("%s: measured", name)
		}
	}
	// The valuation reads the same answer, the request with its advisor.
	if reason := valuationRequestProfile("messages", []byte(`{"model":"exec","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"advisor_20260301","name":"advisor","model":"adv","max_uses":1}]}`), false); reason != "" {
		t.Errorf("advisor request: %q", reason)
	}
	state := &usageState{valuation: &valuationAttempt{profile: "messages"}}
	markValuationResponse(state, []byte(advisorAnswer))
	if state.valuation.reason != "" {
		t.Fatalf("advisor answer valuation: %q", state.valuation.reason)
	}
	checkAdvisorTokens(t, "valuation", state.valuation.tokens)
}

func advisorStream() string {
	ev := func(kind, data string) string { return sseEvent(kind, data) }
	return ev("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-exec","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1020,"output_tokens":1,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}}`) +
		ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"srvtoolu_1","name":"advisor","input":{}}}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":""}}`) +
		ev("content_block_stop", `{"type":"content_block_stop","index":0}`) +
		ev("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"advisor_tool_result","tool_use_id":"srvtoolu_1","content":{"type":"advisor_redacted_result","encrypted_content":"Zm9v"}}}`) +
		ev("content_block_stop", `{"type":"content_block_stop","index":1}`) +
		ev("content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}`) +
		ev("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"Bonjour"}}`) +
		ev("content_block_stop", `{"type":"content_block_stop","index":2}`) +
		ev("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":`+advisorUsage+`}`) +
		ev("message_stop", `{"type":"message_stop"}`)
}

func TestAdvisorStreamMeasured(t *testing.T) {
	q := &quotaRequest{profile: "messages", reservation: &store.QuotaReservation{UpstreamModel: "claude-exec"}}
	o := newStreamUsageObserver("messages")
	o.quota = &quotaStreamObservation{request: q}
	o.valuation = &valuationAttempt{profile: "messages"}
	o.write([]byte(advisorStream()))
	o.finish("")
	if !q.responseValid {
		t.Fatal("advisor stream not measured")
	}
	checkAdvisorTokens(t, "stream quota", q.tokens())
	if o.valuation.reason != "" {
		t.Fatalf("advisor stream valuation: %q", o.valuation.reason)
	}
	checkAdvisorTokens(t, "stream valuation", o.valuation.tokens)
}

const imageResponse = `{"id":"resp_1","object":"response","status":"completed","model":"gpt-x","error":null,"service_tier":"default","tools":[{"type":"image_generation","model":"gpt-image-x","size":"1024x1024","quality":"low","output_format":"jpeg"}],"tool_usage":{"image_gen":{"input_tokens":40,"input_tokens_details":{"image_tokens":0,"text_tokens":40},"output_tokens":272,"output_tokens_details":{"image_tokens":272,"text_tokens":0},"total_tokens":312},"web_search":{"num_requests":0}},"output":[{"id":"ig_1","type":"image_generation_call","status":"completed","result":"Zm9v","revised_prompt":"a cat","size":"1024x1024","quality":"low","output_format":"jpeg","background":"opaque"},{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Here it is","annotations":[]}]}],"usage":{"input_tokens":300,"input_tokens_details":{"cached_tokens":0},"output_tokens":80,"output_tokens_details":{"reasoning_tokens":64},"total_tokens":380}}`

var imagePart = config.QuotaModelPart{Kind: "image_generation", Model: "gpt-image-x", Tokens: config.QuotaTokens{Input: 40, Output: 272, Media: config.QuotaMediaTokens{OutputImage: 272}}}

func TestImageToolMeasured(t *testing.T) {
	body, _ := quotaJSONObject([]byte(imageResponse))
	model, tokens, ok := quotaResponsesObject(body)
	if !ok || model != "gpt-x" || tokens.Input != 300 || tokens.Output != 80 || len(tokens.ModelParts()) != 1 || tokens.ModelParts()[0] != imagePart {
		t.Fatalf("image response: %v %q %+v %+v", ok, model, tokens, tokens.ModelParts())
	}
	for name, answer := range map[string]string{
		"split not adding up":  strings.Replace(imageResponse, `"image_tokens":272,"text_tokens":0`, `"image_tokens":200,"text_tokens":0`, 1),
		"no model echoed":      strings.Replace(imageResponse, `"model":"gpt-image-x",`, ``, 1),
		"web search used":      strings.Replace(imageResponse, `"num_requests":0`, `"num_requests":1`, 1),
		"unknown image detail": strings.Replace(imageResponse, `"total_tokens":312`, `"total_tokens":312,"extra":5`, 1),
	} {
		body, _ := quotaJSONObject([]byte(answer))
		if _, _, ok := quotaResponsesObject(body); ok {
			t.Errorf("%s: measured", name)
		}
	}
	if reason := valuationRequestProfile("responses", []byte(`{"model":"resp","input":"draw","max_output_tokens":64,"max_tool_calls":1,"tools":[{"type":"image_generation","model":"img","size":"1024x1024","quality":"low"}],"tool_choice":{"type":"image_generation"}}`), false); reason != "" {
		t.Errorf("image request: %q", reason)
	}
	state := &usageState{valuation: &valuationAttempt{profile: "responses"}}
	markValuationResponse(state, []byte(imageResponse))
	if state.valuation.reason != "" || state.valuation.tokens == nil || len(state.valuation.tokens.ModelParts()) != 1 || state.valuation.tokens.ModelParts()[0] != imagePart {
		t.Fatalf("image valuation: %q %+v", state.valuation.reason, state.valuation.tokens)
	}
}

// Each part at its own published rate; a part without one leaves the
// request unknown, never zero, and keeps its usage in the record.
func TestToolModelPartsValued(t *testing.T) {
	tokens := config.QuotaTokens{Input: 2116, Output: 33, Parts: &config.QuotaModelParts{List: []config.QuotaModelPart{advisorPart}}}
	in, out := int64(2116), int64(33)
	e := store.UsageEvent{Status: 200, InputTokens: &in, OutputTokens: &out, Tokens: &tokens}
	rate := &store.RateSnapshot{ProviderID: "a", ModelID: "claude-exec", Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "5", MarginFixedUSD: "0.01"}
	advisor := store.RateSnapshot{ProviderID: "a", ModelID: "claude-adv", Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "4", OutputPerMillion: "20", CacheReadPerMillion: "0.4", CacheWritePerMillion: "5", MarginFixedUSD: "0.01"}
	v := store.EvaluateUsage(e, rate, "")
	if v.State != "unknown" || v.Reason != "tool_model_rate_unavailable" || v.AmountUSD != nil || len(v.ModelParts) != 1 || v.ModelParts[0].AmountUSD != nil || v.ModelParts[0].InputTokens != 2752 {
		t.Fatalf("no part rate: %+v", v)
	}
	priced := *rate
	priced.PartRates = []store.PartRateSnapshot{{Kind: "advisor", Rate: advisor}}
	v = store.EvaluateUsage(e, &priced, "")
	if v.State != "known" || v.AmountUSD == nil || len(v.ModelParts) != 1 || v.ModelParts[0].State != "known" {
		t.Fatalf("priced: %+v", v)
	}
	// Executor: 2116*1 + 33*5 = 2281 micro-USD, plus the fixed 0.01 once.
	// Advisor: 2602*4 + 100*0.4 + 50*5 + 429*20 = 19278 micro-USD.
	want := "0.031559"
	if got := strings.TrimRight(*v.AmountUSD, "0"); got != want {
		t.Errorf("amount %s, want %s", *v.AmountUSD, want)
	}
	if got := strings.TrimRight(*v.ModelParts[0].AmountUSD, "0"); got != "0.019278" {
		t.Errorf("advisor amount %s", *v.ModelParts[0].AmountUSD)
	}
	raw, _ := json.Marshal(v)
	if !strings.Contains(string(raw), `"model_parts":[{"kind":"advisor","model":"claude-adv"`) {
		t.Errorf("record: %s", raw)
	}
}
