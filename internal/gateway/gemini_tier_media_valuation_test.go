package gateway

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// provisioned is Gemini's tier only: an OpenAI-dialect answer naming it
// is refused, not valued at the standard price as an estimate.
func TestProvisionedTierIsGeminiOnly(t *testing.T) {
	answer := `{"id":"c","object":"chat.completion","model":"upstream","service_tier":"provisioned","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":3,"total_tokens":15}}`
	u := &usageState{valuation: &valuationAttempt{rate: valuationRate(), profile: "chat"}}
	markValuationResponse(u, []byte(answer))
	if _, reason, _ := u.valuationInputs(); reason != "billing_tier_unresolved" {
		t.Fatalf("chat provisioned: %q", reason)
	}
	if _, _, ok := reportedServiceTier(map[string]any{"service_tier": "provisioned"}); ok {
		t.Fatal("provisioned read as an OpenAI tier")
	}
}

// The cost map's per-token media prices land on the frozen text rate; a
// zero price is no price.
func TestCatalogMediaTokenPrices(t *testing.T) {
	rate := &store.RateSnapshot{}
	catalogTokenPrices("cost_map", []byte(`{"input_cost_per_token":3e-07,"output_cost_per_token":2.5e-06,"input_cost_per_audio_token":1e-06,"output_cost_per_image_token":3e-05,"input_cost_per_video_token":0,"output_cost_per_audio_token":1e-05}`), rate)
	if rate.AudioInputPerMillion != "1" || rate.ImageOutputPerMillion != "30" || rate.AudioOutputPerMillion != "10" || rate.VideoInputPerMillion != "" || rate.ImageInputPerMillion != "" {
		t.Fatalf("%+v", rate)
	}
	other := &store.RateSnapshot{}
	catalogTokenPrices("openrouter", []byte(`{"input_cost_per_audio_token":1e-06}`), other)
	if other.AudioInputPerMillion != "" {
		t.Fatal("media price read from another catalog")
	}
}

// geminiTierRate is a Gemini text rate with the per-token media prices and
// the service tiers the community cost map publishes. USD per
// million tokens.
func geminiTierRate() *store.RateSnapshot {
	return &store.RateSnapshot{ModelID: "m", Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "0.3", OutputPerMillion: "2.5", CacheReadPerMillion: "0.03",
		AudioInputPerMillion: "1", ImageOutputPerMillion: "30",
		ServiceTiers: map[string]store.RateSnapshotServiceTier{
			"flex":     {InputPerMillion: "0.15", OutputPerMillion: "1.25", Source: "cost_map"},
			"priority": {InputPerMillion: "0.54", OutputPerMillion: "4.5", Source: "cost_map"},
			"batch":    {InputPerMillion: "0.15", OutputPerMillion: "1.25", Source: "cost_map"},
		}}
}

func geminiAnswer(parts, usage string) string {
	return `{"candidates":[{"content":{"parts":[` + parts + `],"role":"model"},"finishReason":"STOP","index":0}],"usageMetadata":` + usage + `,"modelVersion":"m"}`
}

const geminiTextPart = `{"text":"Hello"}`

// valueGeminiBoth values one final answer both ways: as a JSON answer and
// as a one-event stream, each preceded (in the stream) by a running count
// that must not be what is valued.
func valueGeminiBoth(t *testing.T, name, parts, usage string, rate func() *store.RateSnapshot, media geminiMedia) (json, stream store.UsageValuation) {
	t.Helper()
	state := &usageState{valuation: &valuationAttempt{rate: rate(), attempts: 1, profile: "generate_content", media: media}}
	answer := []byte(geminiAnswer(parts, usage))
	markValuationResponse(state, answer)
	state.valuation.outputText = valuationText(nil, answer)
	r, reason, tokens := state.valuationInputs()
	json = state.valuation.evaluate(store.UsageEvent{Status: 200, Tokens: tokens}, r, reason)

	v := &valuationAttempt{rate: rate(), profile: "generate_content", media: media}
	running := `{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11}`
	events := geminiUnresolvedChunk("Hel", "", running) + sseEvent("", geminiAnswer(parts, usage))
	result := copyStreamWithUsage(context.Background(), httptest.NewRecorder(), strings.NewReader(events), "generate_content", v)
	if result.Status != "reported" {
		t.Fatalf("%s: stream status %q", name, result.Status)
	}
	stream = v.evaluate(store.UsageEvent{Status: 200, Tokens: v.tokens}, v.rate, v.reason)
	return json, stream
}

func TestGeminiTiersAndMediaAreValued(t *testing.T) {
	usage := func(extra string) string {
		return `{"promptTokenCount":1000,"candidatesTokenCount":100,"totalTokenCount":1100` + extra + `}`
	}
	for _, tc := range []struct {
		name, parts, usage string
		rate               func() *store.RateSnapshot
		media              geminiMedia
		state, reason      string
		amount, tier       string
	}{
		// Standard: 1000 * 0.3 + 100 * 2.5 per million.
		{name: "standard", usage: usage(""), state: "known", reason: "text_token_estimate", amount: "0.00055"},
		{name: "serviceTier standard", usage: usage(`,"serviceTier":"standard"`), state: "known", reason: "text_token_estimate", amount: "0.00055"},
		{name: "ON_DEMAND", usage: usage(`,"trafficType":"ON_DEMAND"`), state: "known", reason: "text_token_estimate", amount: "0.00055"},
		// Flex and batch: 1000 * 0.15 + 100 * 1.25.
		{name: "serviceTier flex", usage: usage(`,"serviceTier":"flex"`), state: "known", reason: "text_token_estimate", amount: "0.000275", tier: "flex"},
		{name: "serviceTier FLEX", usage: usage(`,"serviceTier":"FLEX"`), state: "known", reason: "text_token_estimate", amount: "0.000275", tier: "flex"},
		{name: "ON_DEMAND_FLEX", usage: usage(`,"trafficType":"ON_DEMAND_FLEX"`), state: "known", reason: "text_token_estimate", amount: "0.000275", tier: "flex"},
		{name: "FLEX", usage: usage(`,"trafficType":"FLEX"`), state: "known", reason: "text_token_estimate", amount: "0.000275", tier: "flex"},
		{name: "ON_DEMAND with flex", usage: usage(`,"trafficType":"ON_DEMAND","serviceTier":"flex"`), state: "known", reason: "text_token_estimate", amount: "0.000275", tier: "flex"},
		{name: "BATCH", usage: usage(`,"trafficType":"BATCH"`), state: "known", reason: "text_token_estimate", amount: "0.000275", tier: "batch"},
		// Priority: 1000 * 0.54 + 100 * 4.5.
		{name: "ON_DEMAND_PRIORITY", usage: usage(`,"trafficType":"ON_DEMAND_PRIORITY"`), state: "known", reason: "text_token_estimate", amount: "0.00099", tier: "priority"},
		{name: "serviceTier priority", usage: usage(`,"serviceTier":"priority"`), state: "known", reason: "text_token_estimate", amount: "0.00099", tier: "priority"},
		// A tier the rate does not approve stays unknown.
		{name: "flex unapproved", usage: usage(`,"serviceTier":"flex"`), rate: func() *store.RateSnapshot { r := geminiTierRate(); r.ServiceTiers = nil; return r }, state: "unknown", reason: "service_tier_unpriced"},
		// Provisioned throughput: the standard price as an estimate, or
		// the operator's provisioned price.
		{name: "provisioned estimated", usage: usage(`,"trafficType":"PROVISIONED_THROUGHPUT"`), state: "known", reason: "provisioned_estimated", amount: "0.00055"},
		{name: "provisioned labelled standard", usage: usage(`,"trafficType":"PROVISIONED_THROUGHPUT","serviceTier":"standard"`), state: "known", reason: "provisioned_estimated", amount: "0.00055"},
		{name: "provisioned approved zero", usage: usage(`,"trafficType":"PROVISIONED_THROUGHPUT"`), rate: func() *store.RateSnapshot {
			r := geminiTierRate()
			r.ServiceTiers["provisioned"] = store.RateSnapshotServiceTier{InputPerMillion: "0", OutputPerMillion: "0", Source: "approved_rate"}
			return r
		}, state: "known", reason: "text_token_estimate", amount: "0", tier: "provisioned"},
		// Media: 400 text * 0.3 + 600 audio * 1 + 100 * 2.5.
		{name: "audio input", usage: usage(`,"promptTokensDetails":[{"modality":"TEXT","tokenCount":400},{"modality":"AUDIO","tokenCount":600}]`), state: "known", reason: "media_token_estimate", amount: "0.00097"},
		// The text share derived from the other modalities.
		{name: "audio input, text derived", usage: usage(`,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":600}]`), state: "known", reason: "media_token_estimate", amount: "0.00097"},
		{name: "duplicate with the same count", usage: usage(`,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":600},{"modality":"AUDIO","tokenCount":600}]`), state: "unknown", reason: "specialized_usage_unresolved"},
		{name: "listed cache without text beside audio", usage: `{"promptTokenCount":1000,"candidatesTokenCount":100,"totalTokenCount":1100,"cachedContentTokenCount":300,"promptTokensDetails":[{"modality":"TEXT","tokenCount":400},{"modality":"AUDIO","tokenCount":600}],"cacheTokensDetails":[]}`, state: "unknown", reason: "specialized_usage_unresolved"},
		// 300 cached text at 0.03 + 100 text at 0.3 + 600 audio at 1 + 100 * 2.5.
		{name: "cached text beside audio", usage: `{"promptTokenCount":1000,"candidatesTokenCount":100,"totalTokenCount":1100,"cachedContentTokenCount":300,"promptTokensDetails":[{"modality":"TEXT","tokenCount":400},{"modality":"AUDIO","tokenCount":600}],"cacheTokensDetails":[{"modality":"TEXT","tokenCount":300}]}`, state: "known", reason: "media_token_estimate", amount: "0.000889"},
		// Image output: 1000 * 0.3 + 10 text * 2.5 + 90 image * 30.
		{name: "image output", parts: geminiTextPart + `,{"inlineData":{"mimeType":"image/png","data":"AA=="}}`, usage: usage(`,"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":90}]`), state: "known", reason: "media_token_estimate", amount: "0.003025"},
		{name: "image output unpriced", parts: geminiTextPart + `,{"inlineData":{"mimeType":"image/png","data":"AA=="}}`, usage: usage(`,"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":90}]`), rate: func() *store.RateSnapshot { r := geminiTierRate(); r.ImageOutputPerMillion = ""; return r }, state: "unknown", reason: "media_token_unpriced"},
		{name: "image returned, usage reads as text", parts: geminiTextPart + `,{"inlineData":{"mimeType":"image/png","data":"AA=="}}`, usage: usage(""), state: "unknown", reason: "media_usage_unreported"},
		{name: "audio sent, usage reads as text", usage: usage(""), media: geminiMedia{audioIn: true}, state: "unknown", reason: "media_usage_unreported"},
		{name: "video input unpriced", usage: usage(`,"promptTokensDetails":[{"modality":"VIDEO","tokenCount":600}]`), state: "unknown", reason: "media_token_unpriced"},
		{name: "image input unpriced", usage: usage(`,"promptTokensDetails":[{"modality":"IMAGE","tokenCount":600}]`), state: "unknown", reason: "media_token_unpriced"},
		// Media has no tier price: a flex answer with audio stays unknown.
		{name: "flex with audio", usage: usage(`,"serviceTier":"flex","promptTokensDetails":[{"modality":"AUDIO","tokenCount":600}]`), state: "unknown", reason: "media_token_unpriced"},
		// Impossible numbers stay unknown.
		{name: "details exceed count", usage: usage(`,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":1001}]`), state: "unknown", reason: "specialized_usage_unresolved"},
		{name: "contradictory duplicate", usage: usage(`,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":600},{"modality":"AUDIO","tokenCount":500}]`), state: "unknown", reason: "specialized_usage_unresolved"},
		{name: "text entry does not add up", usage: usage(`,"promptTokensDetails":[{"modality":"TEXT","tokenCount":400},{"modality":"AUDIO","tokenCount":500}]`), state: "unknown", reason: "specialized_usage_unresolved"},
		{name: "document", usage: usage(`,"promptTokensDetails":[{"modality":"DOCUMENT","tokenCount":600}]`), state: "unknown", reason: "specialized_usage_unresolved"},
		{name: "cached audio", usage: `{"promptTokenCount":1000,"candidatesTokenCount":100,"totalTokenCount":1100,"cachedContentTokenCount":600,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":600}],"cacheTokensDetails":[{"modality":"AUDIO","tokenCount":600}]}`, state: "unknown", reason: "specialized_usage_unresolved"},
		{name: "unlisted cache beside audio", usage: `{"promptTokenCount":1000,"candidatesTokenCount":100,"totalTokenCount":1100,"cachedContentTokenCount":600,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":600}]}`, state: "unknown", reason: "specialized_usage_unresolved"},
		{name: "tier conflict", usage: usage(`,"serviceTier":"flex","trafficType":"ON_DEMAND_PRIORITY"`), state: "unknown", reason: "specialized_usage_unresolved"},
		{name: "unknown traffic", usage: usage(`,"trafficType":"TRAFFIC_TYPE_UNSPECIFIED"`), state: "unknown", reason: "specialized_usage_unresolved"},
		{name: "unknown tier", usage: usage(`,"serviceTier":"scale"`), state: "unknown", reason: "specialized_usage_unresolved"},
	} {
		rate := tc.rate
		if rate == nil {
			rate = geminiTierRate
		}
		parts := tc.parts
		if parts == "" {
			parts = geminiTextPart
		}
		json, stream := valueGeminiBoth(t, tc.name, parts, tc.usage, rate, tc.media)
		for path, v := range map[string]store.UsageValuation{"json": json, "stream": stream} {
			if tc.state == "unknown" || tc.reason == "provisioned_estimated" {
				if v.State != "estimated" || v.AmountUSD == nil || len(v.Basis) == 0 || !strings.Contains(v.Basis[0], tc.reason) {
					t.Errorf("%s (%s): missing valuation estimate and basis for %s: %+v", tc.name, path, tc.reason, v)
				}
				continue
			}
			if v.State != tc.state || v.Reason != tc.reason {
				t.Errorf("%s (%s): %s/%s, want %s/%s", tc.name, path, v.State, v.Reason, tc.state, tc.reason)
				continue
			}
			if tc.amount != "" {
				exactAmount(t, v.AmountUSD, tc.amount)
			}
			if v.State == "known" && v.Rate.ServiceTier != tc.tier {
				t.Errorf("%s (%s): priced tier %q, want %q", tc.name, path, v.Rate.ServiceTier, tc.tier)
			}
		}
	}
}

// The event's tier column names the tier a Gemini answer reports, for the
// request log, valued or not.
func TestGeminiReportedTierReachesTheEvent(t *testing.T) {
	for usage, want := range map[string]string{
		`{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2,"serviceTier":"flex"}`:                     "flex",
		`{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2,"trafficType":"PROVISIONED_THROUGHPUT"}`:   "provisioned",
		`{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2,"trafficType":"ON_DEMAND"}`:                "",
		`{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2,"trafficType":"TRAFFIC_TYPE_UNSPECIFIED"}`: "",
	} {
		u := &usageState{}
		(&usageCapture{body: []byte(geminiAnswer(geminiTextPart, usage))}).parseGemini(u)
		if u.serviceTier != want {
			t.Errorf("%s: event tier %q, want %q", usage, u.serviceTier, want)
		}
	}
	// A stream reports the tier of its valued usage.
	v := &valuationAttempt{rate: geminiTierRate(), profile: "generate_content"}
	result := copyStreamWithUsage(context.Background(), httptest.NewRecorder(), strings.NewReader(sseEvent("", geminiAnswer(geminiTextPart, `{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2,"trafficType":"ON_DEMAND_PRIORITY"}`))), "generate_content", v)
	if result.ServiceTier != "priority" {
		t.Errorf("stream tier %q", result.ServiceTier)
	}
}

// A budget measurement keeps refusing media, whose split its stored proof
// cannot hold, but now settles a tier the rate approves.
func TestGeminiBudgetMeasurementTiersAndMedia(t *testing.T) {
	parse := func(usage string) (config.QuotaTokens, bool) {
		return quotaGeminiUsage(decodeNumbers(t, usage), false)
	}
	if tokens, ok := parse(`{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"trafficType":"ON_DEMAND_FLEX"}`); !ok || tokens.ServiceTier != "flex" || tokens.Input != 10 || tokens.Output != 2 {
		t.Fatalf("flex: %+v %t", tokens, ok)
	}
	if _, ok := parse(`{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":4}]}`); ok {
		t.Fatal("a budget measurement priced audio as text")
	}
	if _, ok := parse(`{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":2}]}`); ok {
		t.Fatal("a budget measurement priced an image as text")
	}
	rate := config.QuotaRate{InputUSDPerMillion: "1", OutputUSDPerMillion: "2", ServiceTiers: map[string]config.QuotaTierRate{"flex": {InputUSDPerMillion: "0.5", OutputUSDPerMillion: "1"}}}
	// 10 * 0.5 + 2 * 1 = 7 USD per million, in micro-cents units.
	flex, _ := parse(`{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"serviceTier":"flex"}`)
	standard, _ := parse(`{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12}`)
	flexCost, err := config.QuotaTokenCost(rate, flex)
	if err != nil {
		t.Fatal(err)
	}
	standardCost, err := config.QuotaTokenCost(rate, standard)
	if err != nil || flexCost*2 != standardCost {
		t.Fatalf("flex %d, standard %d (%v)", flexCost, standardCost, err)
	}
	priority, _ := parse(`{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"trafficType":"ON_DEMAND_PRIORITY"}`)
	if _, err := config.QuotaTokenCost(rate, priority); err == nil {
		t.Fatal("an unapproved tier settled")
	}
	provisioned, _ := parse(`{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12,"trafficType":"PROVISIONED_THROUGHPUT"}`)
	if cost, err := config.QuotaTokenCost(rate, provisioned); err != nil || cost != standardCost {
		t.Fatalf("provisioned settles at the standard price: %d %v", cost, err)
	}
}

// The media a generateContent request sends or asks for leaves the text
// profile only into the media categories a rate prices.
func TestGeminiMediaRequestProfile(t *testing.T) {
	audio := `{"contents":[{"role":"user","parts":[{"text":"transcribe"},{"inlineData":{"mimeType":"audio/wav","data":"AAAA"}}]}]}`
	if reason := valuationRequestProfile("generate_content", []byte(audio), false); reason != "non_text_or_stateful_profile" {
		t.Fatalf("text profile: %q", reason)
	}
	reason, media := valuationGeminiMediaProfile([]byte(audio), false)
	if reason != "" || !media.audioIn || media.imageIn || media.videoIn || media.imageOut {
		t.Fatalf("audio request: %q %+v", reason, media)
	}

	image := `{"contents":[{"role":"user","parts":[{"text":"draw a cat"}]}],"generationConfig":{"responseModalities":["TEXT","IMAGE"]}}`
	if reason := valuationRequestProfile("generate_content", []byte(image), false); reason != "non_text_modality" {
		t.Fatalf("text profile: %q", reason)
	}
	if reason, media := valuationGeminiMediaProfile([]byte(image), false); reason != "" || !media.imageOut || media.audioOut {
		t.Fatalf("image request: %q %+v", reason, media)
	}
	// Anything else the text profile refuses is still refused.
	for _, body := range []string{
		// A file part with a declared type is valued by modality only
		// with gemini_file_inputs (file_inputs_test.go); one without
		// a type, or of a type the provider does not document, never is.
		`{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"audio/wav","fileUri":"gs://b/o"}}]}]}`,
		`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"application/pdf","data":"AAAA"}}]}]}`,
		`{"contents":[{"role":"user","parts":[{"fileData":{"fileUri":"gs://b/o"}}]}]}`,
		`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"application/x-unknown","data":"AAAA"}}]}]}`,
		`{"contents":[{"role":"user","parts":[{"text":"x"}]}],"generationConfig":{"responseModalities":["VIDEO"]}}`,
		`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"audio/wav","data":"AAAA"}}]}],"tools":[{"googleSearch":{}}]}`,
	} {
		if reason, media := valuationGeminiMediaProfile([]byte(body), false); reason == "" {
			t.Errorf("%s: accepted as %+v", body, media)
		}
	}
	// The tier a request names is the one an answer must report.
	for body, want := range map[string]string{`{"serviceTier":"flex"}`: "flex", `{"serviceTier":"standard"}`: "", `{"serviceTier":"PRIORITY"}`: "priority", `{"serviceTier":"turbo"}`: "unmapped", `{}`: ""} {
		if got := valuationRequestedTier("generate_content", []byte(body)); got != want {
			t.Errorf("%s: requested %q, want %q", body, got, want)
		}
	}
	state := &usageState{valuation: &valuationAttempt{rate: geminiTierRate(), attempts: 1, profile: "generate_content", requestedTier: "flex"}}
	markValuationResponse(state, []byte(geminiAnswer(geminiTextPart, `{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}`)))
	if _, reason, _ := state.valuationInputs(); reason != "service_tier_unreported" {
		t.Fatalf("flex asked and not reported: %q", reason)
	}
}
