package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Fifth adversarial round: the native settlement relaxations, the quota
// settings and image valuation. A skipped test reproduces the finding it
// names; unskip it when the defect is fixed.

// V-402: image input is valued from the prompt counter when the provider
// is known to bill images as input tokens at the text price. For the
// openai protocol only the first-party hosts qualify, but the anthropic
// and gemini protocols qualify on any base URL: a third-party Anthropic-
// or Gemini-compatible host (several providers expose an Anthropic-shaped
// API) is trusted to bill images the way Anthropic or Google do, and its
// image calls become known at the text rate without proof.
func TestValidatorImageValuationOnlyOnFirstPartyHosts(t *testing.T) {
	for _, p := range []config.Provider{
		{ID: "a", Protocol: "anthropic", BaseURL: "https://api.thirdparty.example/anthropic/v1"},
		{ID: "g", Protocol: "gemini", BaseURL: "https://gemini-proxy.example/v1beta"},
	} {
		if valuationImagesAsInput(&p, "some-model") {
			t.Errorf("%s at %s trusted to bill images as text input", p.Protocol, p.BaseURL)
		}
	}
}

// Held: the first-party hosts, the Bedrock families, and nothing else.
func TestValidatorImageValuationHosts(t *testing.T) {
	for name, tc := range map[string]struct {
		p     config.Provider
		model string
		want  bool
	}{
		"openai":               {config.Provider{Protocol: "openai", BaseURL: "https://api.openai.com/v1"}, "gpt-4o", true},
		"openai look-alike":    {config.Provider{Protocol: "openai", BaseURL: "https://api.openai.com.evil/v1"}, "gpt-4o", false},
		"openrouter":           {config.Provider{Protocol: "openai", BaseURL: "https://openrouter.ai/api/v1"}, "openai/gpt-4o", false},
		"azure":                {config.Provider{Protocol: "openai", BaseURL: "https://x.openai.azure.com/openai/v1"}, "gpt-4o", false},
		"gemini openai compat": {config.Provider{Protocol: "openai", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai"}, "gemini-2.5-flash", true},
		"bedrock claude":       {config.Provider{Protocol: "bedrock"}, "us.anthropic.claude-sonnet-4-5-v1:0", true},
		"bedrock nova":         {config.Provider{Protocol: "bedrock"}, "amazon.nova-lite-v1:0", true},
		"bedrock llama":        {config.Provider{Protocol: "bedrock"}, "meta.llama4-maverick-17b-instruct-v1:0", false},
		"cohere":               {config.Provider{Protocol: "cohere", BaseURL: "https://api.cohere.com/v2"}, "command-a-vision", false},
	} {
		if got := valuationImagesAsInput(&tc.p, tc.model); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// Every documented Gemini tier is measured with its name, which then
// selects the price; a name that is not one stays held.
func TestValidatorGeminiServiceTiers(t *testing.T) {
	for tier, want := range map[string]string{`"standard"`: "", `"flex"`: "flex", `"priority"`: "priority", `"STANDARD"`: "", `null`: "", `"unspecified"`: "held", `""`: "held", `1`: "held"} {
		usage := decodeNumbers(t, `{"u":{"promptTokenCount":10,"candidatesTokenCount":5,"totalTokenCount":15,"serviceTier":`+tier+`}}`)["u"]
		tokens, ok := quotaGeminiUsage(usage, false)
		if want == "held" && ok || want != "held" && (!ok || tokens.ServiceTier != want) {
			t.Errorf("serviceTier %s: %+v %v", tier, tokens, ok)
		}
	}
}

// Held: a dated snapshot is valued at its own price, never matched by a
// longer or differently shaped name.
func TestValidatorSnapshotMatching(t *testing.T) {
	priced := map[string]*store.RateSnapshot{
		"gpt-4o-2024-08-06":      {ModelID: "gpt-4o-2024-08-06", InputPerMillion: "2.5", OutputPerMillion: "10"},
		"gpt-4o-mini-2024-07-18": {ModelID: "gpt-4o-mini-2024-07-18", InputPerMillion: "0.15", OutputPerMillion: "0.6"},
	}
	attempt := func() *valuationAttempt {
		return &valuationAttempt{rate: &store.RateSnapshot{ModelID: "gpt-4o", InputPerMillion: "2.5", OutputPerMillion: "10"}, snapshot: func(model string) (*store.RateSnapshot, string) {
			return priced[model], ""
		}}
	}
	for model, ok := range map[string]bool{
		"gpt-4o":                  true,
		"gpt-4o-2024-08-06":       true,
		"gpt-4o-mini-2024-07-18":  false,
		"gpt-4o-2024-08-06-mini":  false,
		"gpt-4o-20240806":         false,
		"gpt-4o-2099-01-01":       false,
		"gpt-4o-2024-08-06\n":     false,
		"gpt-4o:2024-08-06":       false,
		"GPT-4O-2024-08-06":       false,
		"gpt-4o-2024-08-06 extra": false,
	} {
		v := attempt()
		if got := v.acceptModel(model); got != ok {
			t.Errorf("%q: %v", model, got)
		} else if ok && model != "gpt-4o" && v.rate.ModelID != model {
			t.Errorf("%q valued at %s", model, v.rate.ModelID)
		}
	}
	// A stream that names one snapshot and then another is not valued.
	v := attempt()
	if !v.acceptModel("gpt-4o-2024-08-06") || v.acceptModel("gpt-4o-mini-2024-07-18") || v.acceptModel("gpt-4o") {
		t.Error("a snapshot switch mid-stream was accepted")
	}
}

// Held: the echoed Responses fields accepted as billing nothing cannot hide
// a hosted tool, a priced retention or a tier that is not a name. A named
// tier is part of the measurement priced at evaluation.
func TestValidatorResponsesEchoesCannotHideBilling(t *testing.T) {
	answer := func(extra string) []byte {
		return []byte(`{"id":"resp_1","object":"response","status":"completed","model":"gpt-x","error":null,"output":[{"type":"message","id":"m","role":"assistant","content":[{"type":"output_text","text":"Hi","annotations":[]}]}],"reasoning":{"effort":null,"summary":null},"tools":[],"service_tier":"default","usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":0},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":15}` + extra + `}`)
	}
	value := func(payload []byte) string {
		state := &usageState{valuation: &valuationAttempt{rate: &store.RateSnapshot{ModelID: "gpt-x", Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "2"}, attempts: 1, profile: "responses"}}
		markValuationResponse(state, payload)
		return state.valuation.reason
	}
	if r := value(answer("")); r != "" {
		t.Fatalf("baseline: %q", r)
	}
	// The 24-hour retention an organization gets by default, the
	// cache key and this turn's reasoning at the standard mode are echoes.
	if r := value([]byte(strings.Replace(string(answer(`,"prompt_cache_retention":"24h","prompt_cache_key":"k"`)), `"reasoning":{"effort":null,"summary":null}`, `"reasoning":{"effort":"low","summary":"detailed","context":"current_turn","mode":"standard"}`, 1))); r != "" {
		t.Fatalf("default echoes: %q", r)
	}
	for name, raw := range map[string][]byte{
		"tool usage":            answer(`,"tool_usage":{"web_search":{"num_requests":1}}`),
		"hosted tool echo":      []byte(strings.Replace(string(answer("")), `"tools":[]`, `"tools":[{"type":"web_search"}]`, 1)),
		"unknown retention":     answer(`,"prompt_cache_retention":"7d"`),
		"billed cache writes":   []byte(strings.Replace(string(answer(`,"prompt_cache_retention":"24h"`)), `"input_tokens_details":{"cached_tokens":0}`, `"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":4,"cache_write_tokens_details":{"ttl_30m_tokens":4,"ttl_12h_tokens":0}}`, 1)),
		"reasoning mode":        []byte(strings.Replace(string(answer("")), `"reasoning":{"effort":null,"summary":null}`, `"reasoning":{"effort":null,"summary":null,"mode":"pro"}`, 1)),
		"tier not a name":       []byte(strings.Replace(string(answer("")), `"service_tier":"default"`, `"service_tier":7`, 1)),
		"empty tier":            []byte(strings.Replace(string(answer("")), `"service_tier":"default"`, `"service_tier":""`, 1)),
		"reasoning context":     []byte(strings.Replace(string(answer("")), `"reasoning":{"effort":null,"summary":null}`, `"reasoning":{"effort":null,"summary":null,"context":"persist"}`, 1)),
		"code interpreter echo": []byte(strings.Replace(string(answer("")), `"tools":[]`, `"tools":[{"type":"code_interpreter","container":{"type":"auto"}}]`, 1)),
	} {
		if r := value(raw); r == "" {
			t.Errorf("%s valued", name)
		}
	}
}

// V-403: the valuation walker relies on the echoed tools and tool_usage
// to see a hosted tool; the output items themselves are not checked. An
// answer whose output carries a hosted call (web_search_call) with an empty
// tools echo and no tool_usage is valued at the text rate, where the budget
// path (quotaResponsesObject) refuses the same answer by its output types.
// The two paths should agree: a hosted call item leaves the profile.
func TestValidatorResponsesHostedCallOutputIsNotValued(t *testing.T) {
	payload := `{"id":"resp_1","object":"response","status":"completed","model":"gpt-x","error":null,"output":[{"type":"web_search_call","id":"ws","status":"completed","action":{"type":"search","query":"q"}},{"type":"message","id":"m","role":"assistant","content":[{"type":"output_text","text":"Hi","annotations":[]}]}],"tools":[],"service_tier":"default","usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":0},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":15}}`
	if _, _, ok := quotaResponsesObject(decodeNumbers(t, payload)); ok {
		t.Fatal("budget path accepted the hosted call")
	}
	state := &usageState{valuation: &valuationAttempt{rate: &store.RateSnapshot{ModelID: "gpt-x", Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "2"}, attempts: 1, profile: "responses"}}
	markValuationResponse(state, []byte(payload))
	if state.valuation.reason == "" {
		t.Fatal("a hosted web_search_call output was valued at the text rate")
	}
}

// Held: image valuation leaves the event unknown where an image's tokens
// are not proven input: an IMAGE count with no image in the request, image
// output, mixed media, an uninspectable reference.
func TestValidatorImageValuationRefusals(t *testing.T) {
	png := encodedImage(t, "png", 64, 64)
	img := `{"type":"image_url","image_url":{"url":"data:image/png;base64,` + png + `","detail":"high"}}`
	for name, tc := range map[string]struct {
		body   string
		images bool
		ok     bool
	}{
		"image, first-party":    {`{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"x"},` + img + `]}]}`, true, true},
		"image, unknown host":   {`{"model":"m","messages":[{"role":"user","content":[` + img + `]}]}`, false, false},
		"image and audio":       {`{"model":"m","messages":[{"role":"user","content":[` + img + `,{"type":"input_audio","input_audio":{"data":"AA","format":"wav"}}]}]}`, true, false},
		"gs reference":          {`{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"gs://b/a.png"}}]}]}`, true, false},
		"pdf bytes as png":      {`{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,JVBERi0xLjQKJcfsj6IKNSAw"}}]}]}`, true, false},
		"file part":             {`{"model":"m","messages":[{"role":"user","content":[{"type":"file","file":{"file_id":"f"}}]}]}`, true, false},
		"image with extra keys": {`{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + png + `","detail":"high","x":1}}]}]}`, true, false},
	} {
		if got := valuationRequestProfile("chat", []byte(tc.body), tc.images) == ""; got != tc.ok {
			t.Errorf("%s: valued=%v", name, got)
		}
	}
	// Gemini: an IMAGE prompt count without images in the request, and
	// image output, are media tokens, priced only at an image price,
	// never at the text rate.
	usage := decodeNumbers(t, `{"u":{"promptTokenCount":300,"candidatesTokenCount":5,"totalTokenCount":305,"promptTokensDetails":[{"modality":"TEXT","tokenCount":42},{"modality":"IMAGE","tokenCount":258}]}}`)["u"]
	if tokens, ok := valuationTokens("generate_content", usage, false); !ok || tokens.Media.InputImage != 258 {
		t.Errorf("IMAGE prompt tokens without images in the request: %+v %v", tokens, ok)
	}
	if tokens, ok := valuationTokens("generate_content", usage, true); !ok || tokens.Media.Any() {
		t.Errorf("IMAGE prompt tokens of an image request: %+v %v", tokens, ok)
	}
	output := decodeNumbers(t, `{"u":{"promptTokenCount":10,"candidatesTokenCount":1290,"totalTokenCount":1300,"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":1290}]}}`)["u"]
	tokens, ok := valuationTokens("generate_content", output, true)
	if !ok || tokens.Media.OutputImage != 1290 {
		t.Errorf("image output: %+v %v", tokens, ok)
	}
	if v := store.EvaluateUsage(store.UsageEvent{Status: 200, Tokens: &tokens}, valuationRate(), ""); v.State != "estimated" || v.Reason != "nearest_field_estimate" {
		t.Errorf("missing image output rate lacked an estimate: %+v", v)
	} else {
		exactAmount(t, v.AmountUSD, "0.0032375")
	}
	// A catalog that prices image input apart keeps the image call unknown.
	if !valuationImagePriced(json.RawMessage(`{"input_cost_per_token":1e-06,"input_cost_per_image":0.001}`)) {
		t.Error("per-image catalog price not detected")
	}
}

// Held: the shape the settings bound is counted on every ingress.
func TestValidatorQuotaShape(t *testing.T) {
	for name, tc := range map[string]struct {
		capability, body    string
		items, tools, parts int
	}{
		"chat":      {"chat", `{"messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]},{"role":"user","content":"c"}],"tools":[{},{},{}]}`, 2, 3, 2},
		"messages":  {"messages", `{"system":[{},{},{},{}],"messages":[{"role":"user","content":[{"type":"tool_result","content":[{},{},{},{},{}]}]}],"tools":[{}]}`, 1, 1, 5},
		"gemini":    {"generate_content", `{"contents":[{"parts":[{},{}]}],"tools":[{"functionDeclarations":[{},{}]},{"functionDeclarations":[{}]}],"systemInstruction":{"parts":[{},{},{}]}}`, 1, 3, 3},
		"responses": {"responses", `{"input":[{"content":[{},{},{}]},{"type":"function_call"}],"tools":[{},{}]}`, 2, 2, 3},
	} {
		items, tools, parts := quotaShape(tc.capability, decodeNumbers(t, tc.body))
		if items != tc.items || tools != tc.tools || parts != tc.parts {
			t.Errorf("%s: %d %d %d", name, items, tools, parts)
		}
	}
}
