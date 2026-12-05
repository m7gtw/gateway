package gateway

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Media aliases are priced per image, character or second from
// the public cost map, with no key and no manual entry.
func mediaCatalog() catalogSnapshot {
	m := func(id, provider, mode, pricing string) catalogModel {
		return catalogModel{ID: id, Source: "cost_map", Provider: provider, Mode: mode, Pricing: json.RawMessage(pricing)}
	}
	return catalogSnapshot{Source: "cost_map", SourceURL: catalogURLs["cost_map"], FetchedAt: time.Now(), Models: []catalogModel{
		m("recraft/recraftv3", "recraft", "image_generation", `{"output_cost_per_image":0.04}`),
		m("stability/stable-image-core", "stability", "image_generation", `{"output_cost_per_image":0.03}`),
		m("elevenlabs/eleven_multilingual_v2", "elevenlabs", "audio_speech", `{"input_cost_per_character":8e-05}`),
		m("deepgram/nova-3", "deepgram", "audio_transcription", `{"input_cost_per_second":7.167e-05,"output_cost_per_second":0}`),
		m("recraft/recraftv2", "recraft", "image_generation", `{"input_cost_per_token":1e-06}`),
		m("deepgram/nova-2", "deepgram", "image_generation", `{"output_cost_per_image":1}`),
		m("recraft/recraft-edit", "recraft", "image_edit", `{"output_cost_per_image":0.05}`),
		m("runwayml/gen4.5", "runwayml", "video_generation", `{"output_cost_per_second":0.12}`),
		m("runwayml/gen4_turbo", "runwayml", "video_generation", `{"output_cost_per_video_per_second":0.05}`),
		m("runwayml/gen4_image", "runwayml", "image_generation", `{"output_cost_per_image":0.05}`),
	}}
}

func mediaPricingConfig() *config.Config {
	preset := func(id string) config.Provider {
		p, _ := config.LookupProviderPreset(id)
		return config.Provider{ID: id, Preset: id, Protocol: p.Protocol, BaseURL: p.BaseURL}
	}
	alias := func(id, capability, provider, model string) config.Model {
		return config.Model{ID: id, Capabilities: []string{capability}, Targets: []config.Target{{Provider: provider, Model: model}}}
	}
	return &config.Config{Features: map[string]bool{"price_source_cost_map": true, "automatic_price_catalog": true, "external_model_catalog": true, "usage_valuation": true},
		Providers: []config.Provider{preset("recraft"), preset("stability"), preset("elevenlabs"), preset("deepgram"),
			{ID: "runway", Protocol: "runway", BaseURL: "https://api.dev.runwayml.com/v1", APIVersion: "2024-11-06"},
			{ID: "runway-proxy", Protocol: "runway", BaseURL: "https://runway.example.com/v1", APIVersion: "2024-11-06"}},
		Models: []config.Model{
			alias("img-recraft", "images", "recraft", "recraftv3"),
			alias("img-stability", "images", "stability", "core"),
			alias("tts", "audio_speech", "elevenlabs", "eleven_multilingual_v2"),
			alias("stt", "audio_transcriptions", "deepgram", "nova-3"),
			alias("img-tokens", "images", "recraft", "recraftv2"),
			alias("stt-wrong-mode", "audio_transcriptions", "deepgram", "nova-2"),
			alias("img-unlisted", "images", "recraft", "no-such-model"),
			alias("img-edit-mode", "images", "recraft", "recraft-edit"),
			alias("video", "video", "runway", "gen4.5"),
			alias("video-turbo", "video", "runway", "gen4_turbo"),
			alias("video-image-mode", "video", "runway", "gen4_image"),
			alias("video-proxy", "video", "runway-proxy", "gen4.5"),
			{ID: "mixed", Capabilities: []string{"images", "chat"}, Targets: []config.Target{{Provider: "recraft", Model: "recraftv3"}}},
		}}
}

func TestMediaPricesFromTheCatalog(t *testing.T) {
	items := resolvePrices(mediaPricingConfig(), map[string]pricingFeed{"cost_map": {snapshot: mediaCatalog()}}, time.Now())
	got := map[string]resolvedPrice{}
	for _, it := range items {
		got[it.Alias] = it
	}
	for alias, want := range map[string][2]string{
		"img-recraft":   {"per_image", "0.04"},
		"img-stability": {"per_image", "0.03"},
		"tts":           {"per_character", "0.00008"},
		"stt":           {"per_audio_second", "0.00007167"},
		"video":         {"per_video_second", "0.12"},
		"video-turbo":   {"per_video_second", "0.05"},
	} {
		p := got[alias]
		if p.Status != "available" || p.Unit != want[0] || p.UnitPrice != want[1] || p.Source != "cost_map" || p.InputPerMillion != "" || p.Confidence != "single_source" {
			t.Errorf("%s: %+v", alias, p)
		}
	}
	for alias, reason := range map[string]string{"img-tokens": "media_unit_unpublished", "stt-wrong-mode": "media_unit_unpublished", "img-unlisted": "model_not_published", "img-edit-mode": "media_unit_unpublished", "video-image-mode": "media_unit_unpublished"} {
		if p := got[alias]; p.Status != "unknown" || p.Reason != reason || p.Unit != "" {
			t.Errorf("%s: %+v", alias, p)
		}
	}
	// A Runway connection to another host is not the official price list.
	if p := got["video-proxy"]; p.Status == "available" || p.Unit != "" {
		t.Errorf("custom Runway host priced: %+v", p)
	}
	// An alias that serves media and text is not priced per unit.
	if p := got["mixed"]; p.Unit != "" || p.Status == "available" {
		t.Errorf("mixed alias priced per unit: %+v", p)
	}
	// Without the catalog flag nothing is priced, and nothing is made up.
	off := mediaPricingConfig()
	off.Features["price_source_cost_map"] = false
	for _, it := range resolvePrices(off, map[string]pricingFeed{"cost_map": {snapshot: mediaCatalog()}}, time.Now()) {
		if it.Status == "available" {
			t.Fatalf("priced without a source: %+v", it)
		}
	}
}

func TestMediaUnitsAreCounted(t *testing.T) {
	str := func(p *string) string {
		if p == nil {
			return "<nil>"
		}
		return *p
	}
	for body, want := range map[string]string{
		`{"created":1,"data":[{"url":"https://a"},{"b64_json":"AAA"},{"revised_prompt":"x"}]}`: "2",
		`{"data":[]}`: "<nil>",
		`not json`:    "<nil>",
	} {
		if got := str(mediaUnitsOf("images", []byte(body))); got != want {
			t.Errorf("images %s: %s", body, got)
		}
	}
	for body, want := range map[string]string{
		`{"text":"x","usage":{"type":"duration","seconds":2.5}}`:  "2.5",
		`{"task":"transcribe","duration":12.75,"text":"x"}`:       "12.75",
		`{"text":"x","usage":{"type":"tokens","input_tokens":9}}`: "<nil>",
		`{"text":"x","usage":{"type":"tokens","seconds":5}}`:      "<nil>",
		`{"text":"x"}`:               "<nil>",
		`{"text":"x","duration":-1}`: "<nil>",
		`{"text":"x","usage":{"type":"duration","seconds":3},"duration":9}`: "3",
	} {
		if got := str(mediaUnitsOf("audio_transcriptions", []byte(body))); got != want {
			t.Errorf("transcription %s: %s", body, got)
		}
	}
	if got := str(mediaUnitsOf("embeddings", []byte(`{"data":[{"url":"x"}]}`))); got != "<nil>" {
		t.Fatal("embeddings counted as media", got)
	}
	fields := map[string]json.RawMessage{"input": json.RawMessage(`"Olá, mundo"`)}
	if got := str(speechCharacters(fields)); got != "10" {
		t.Fatal("characters", got)
	}
	if got := str(speechCharacters(map[string]json.RawMessage{})); got != "<nil>" {
		t.Fatal("empty speech counted", got)
	}
}

func TestMediaValuationCapture(t *testing.T) {
	s, _ := adminFixture(t)
	c := mediaPricingConfig()
	s.catalogMu.Lock()
	s.catalogCache["cost_map"] = mediaCatalog()
	s.catalogMu.Unlock()
	u := &usageState{model: "img-recraft"}
	ctx := context.WithValue(context.WithValue(context.Background(), usageContextKey{}, u), configContextKey{}, c)
	s.captureValuation(ctx, "recraft", "recraftv3", "images", []byte(`{"prompt":"x","n":2}`))
	if u.valuation == nil || u.valuation.reason != "" || u.valuation.rate == nil || u.valuation.rate.Unit != "per_image" || u.valuation.rate.UnitPrice != "0.04" || u.valuation.rate.InputPerMillion != "" {
		t.Fatalf("capture %+v %+v", u.valuation, u.valuation.rate)
	}
	// The answer is images, not text: its profile is not read as tokens.
	markValuationResponse(u, []byte(`{"data":[{"url":"https://a","image":"x"}]}`))
	if u.valuation.reason != "" {
		t.Fatal("media answer profiled as text", u.valuation.reason)
	}
	// Speech answers are audio; their price still comes through.
	speech := &usageState{model: "tts"}
	ctx = context.WithValue(context.WithValue(context.Background(), usageContextKey{}, speech), configContextKey{}, c)
	s.captureValuation(ctx, "elevenlabs", "eleven_multilingual_v2", "audio_speech", []byte(`{"input":"hi"}`))
	markValuationResponse(speech, []byte("ID3binary-audio"))
	if speech.valuation.rate == nil || speech.valuation.rate.Unit != "per_character" || speech.valuation.reason != "" {
		t.Fatalf("speech capture %+v", speech.valuation)
	}
	if valuationRequestProfile("audio_transcriptions", []byte("--multipart--"), false) != "" || valuationRequestProfile("moderations", []byte(`{}`), false) != "unsupported_operation" {
		t.Fatal("media profiles")
	}
}
