package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

// A call with image input is valued from the provider's prompt counter at
// the input price where the provider bills image tokens as input tokens
// (OpenAI, Anthropic, Gemini, Bedrock Claude and Nova); it stays unknown on
// a provider that documents no such rule, when the catalog prices image
// input apart, or when the image cannot be inspected.
func TestValuationOfImageInput(t *testing.T) {
	s, _ := adminFixture(t)
	c := s.config.Load()
	for _, flag := range []string{"usage_valuation", "automatic_price_catalog", "external_model_catalog", "price_source_cost_map"} {
		c.Features[flag] = true
	}
	c.Features["price_source_modelsdev"] = false
	m := func(id, pricing string) catalogModel {
		return catalogModel{ID: id, Source: "cost_map", Provider: "openai", Mode: "chat", Pricing: json.RawMessage(pricing)}
	}
	s.catalogCache["cost_map"] = catalogSnapshot{Source: "cost_map", SourceURL: catalogURLs["cost_map"], FetchedAt: time.Now(), Models: []catalogModel{
		m("vision-model", `{"input_cost_per_token":1.5e-07,"output_cost_per_token":6e-07}`),
		m("per-image-model", `{"input_cost_per_token":1.5e-07,"output_cost_per_token":6e-07,"input_cost_per_image":0.001}`),
	}}
	s.catalogClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("valuation made a network call")
		return nil, errors.New("network")
	})
	png := encodedImage(t, "png", 512, 512)
	request := func(url string) []byte {
		return []byte(`{"model":"public","max_tokens":8,"messages":[{"role":"user","content":[{"type":"text","text":"x"},{"type":"image_url","image_url":{"url":"` + url + `"}}]}]}`)
	}
	answer := func(model string) []byte {
		return []byte(`{"model":"` + model + `","choices":[{"index":0,"message":{"role":"assistant","content":"Gray."},"finish_reason":"stop"}],"usage":{"prompt_tokens":8513,"completion_tokens":2,"total_tokens":8515,"prompt_tokens_details":{"cached_tokens":0}}}`)
	}
	value := func(base, model string, payload []byte) *valuationAttempt {
		c.Providers[0].BaseURL = base
		u := &usageState{model: "public"}
		ctx := context.WithValue(context.WithValue(context.Background(), usageContextKey{}, u), configContextKey{}, c)
		s.captureValuation(ctx, "a", model, "chat", payload)
		markValuationResponse(u, answer(model))
		return u.valuation
	}
	v := value("https://api.openai.com/v1", "vision-model", request("data:image/png;base64,"+png))
	if v.reason != "" || v.tokens == nil || v.tokens.Input != 8513 || v.tokens.Output != 2 || v.rate == nil || v.rate.InputPerMillion != "0.15" {
		t.Fatalf("image call on OpenAI: %q %+v %+v", v.reason, v.tokens, v.rate)
	}
	if v := value("https://api.openai.com/v1", "vision-model", request("https://example.invalid/a.png")); v.reason != "" {
		t.Fatalf("image URL on OpenAI: %q", v.reason)
	}
	for name, tc := range map[string]struct {
		base, model string
		payload     []byte
		reason      string
	}{
		"third-party host":      {"https://llm.example.invalid/v1", "vision-model", request("data:image/png;base64," + png), "non_text_or_stateful_profile"},
		"image priced apart":    {"https://api.openai.com/v1", "per-image-model", request("data:image/png;base64," + png), "image_price_unresolved"},
		"pdf declared as image": {"https://api.openai.com/v1", "vision-model", request("data:image/png;base64,JVBERi0xLjQKJcfsj6IKNSAw"), "non_text_or_stateful_profile"},
		"audio beside an image": {"https://api.openai.com/v1", "vision-model", []byte(`{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + png + `"}},{"type":"input_audio","input_audio":{"data":"AA==","format":"wav"}}]}]}`), "non_text_or_stateful_profile"},
	} {
		c.Providers[0].BaseURL = tc.base
		u := &usageState{model: "public"}
		ctx := context.WithValue(context.WithValue(context.Background(), usageContextKey{}, u), configContextKey{}, c)
		s.captureValuation(ctx, "a", tc.model, "chat", tc.payload)
		if u.valuation.reason != tc.reason {
			t.Errorf("%s: %q, want %q", name, u.valuation.reason, tc.reason)
		}
	}
	// Gemini reports the image tokens as an IMAGE modality of the prompt.
	state := &usageState{valuation: &valuationAttempt{rate: valuationRate(), profile: "generate_content", images: true}}
	markValuationResponse(state, []byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"Grey"}]},"finishReason":"STOP","index":0}],"modelVersion":"upstream","usageMetadata":{"promptTokenCount":1096,"candidatesTokenCount":1,"totalTokenCount":1097,"promptTokensDetails":[{"modality":"IMAGE","tokenCount":1089},{"modality":"TEXT","tokenCount":7}],"serviceTier":"standard"}}`))
	if state.valuation.reason != "" || state.valuation.tokens == nil || state.valuation.tokens.Input != 1096 {
		t.Fatalf("Gemini image answer: %q %+v", state.valuation.reason, state.valuation.tokens)
	}
	// An IMAGE modality remains a media category. Missing its input price
	// requires an explicit estimate.
	state = &usageState{valuation: &valuationAttempt{rate: valuationRate(), profile: "generate_content"}}
	markValuationResponse(state, []byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"Grey"}]},"finishReason":"STOP","index":0}],"modelVersion":"upstream","usageMetadata":{"promptTokenCount":1096,"candidatesTokenCount":1,"totalTokenCount":1097,"promptTokensDetails":[{"modality":"IMAGE","tokenCount":1089},{"modality":"TEXT","tokenCount":7}]}}`))
	rate, reason, tokens := state.valuationInputs()
	if v := store.EvaluateUsage(store.UsageEvent{Status: 200, Tokens: tokens}, rate, reason); v.State != "estimated" || v.Reason != "nearest_field_estimate" {
		t.Fatalf("unrequested IMAGE modality lacks estimate provenance: %+v", v)
	} else {
		exactAmount(t, v.AmountUSD, "0.0013725")
	}
}
