package config

import (
	"strings"
	"testing"
	"time"
)

func maritacaTestConfig(capabilities ...string) *Config {
	return &Config{Providers: []Provider{{ID: "maritaca", Preset: "maritaca", Protocol: "openai", BaseURL: "https://chat.maritaca.ai/api"}},
		Models: []Model{{ID: "a", Capabilities: capabilities, Targets: []Target{{Provider: "maritaca", Model: "sabia-4"}}}}}
}

// Aliases that need an API Maritaca AI does not have are refused when the
// configuration loads, with the reason; chat, Responses, the translated
// dialects and provider batches are accepted.
func TestMaritacaCapabilities(t *testing.T) {
	for capability, want := range map[string]string{"embeddings": "no embeddings", "images": "built-in image_generation tool", "image_edits": "no image endpoint", "audio_speech": "documents only", "rerank": "documents only", "moderations": "documents only"} {
		err := validateMaritacaTargets(maritacaTestConfig(capability))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", capability, err)
		}
	}
	for _, capability := range []string{"chat", "responses", "messages", "generate_content"} {
		if err := validateMaritacaTargets(maritacaTestConfig(capability)); err != nil {
			t.Errorf("%s: %v", capability, err)
		}
	}
	// A connection to the official host without the preset is Maritaca AI too.
	c := maritacaTestConfig("embeddings")
	c.Providers[0].Preset = ""
	if validateMaritacaTargets(c) == nil {
		t.Error("host without preset accepted embeddings")
	}
	// The Batch API is OpenAI's: a provider batch alias is accepted.
	c = maritacaTestConfig()
	c.Models[0].Batch = BatchModeProvider
	if err := validateModelBatch(c.Models[0], map[string]Provider{"maritaca": c.Providers[0]}); err != nil {
		t.Fatal(err)
	}
}

func TestMaritacaModelList(t *testing.T) {
	seen := map[string]bool{}
	for _, m := range MaritacaModels {
		for _, id := range append([]string{m.ID}, m.Aliases...) {
			if seen[id] {
				t.Fatalf("%s listed twice", id)
			}
			seen[id] = true
		}
		p := m.Prices
		for _, v := range []string{p.Input, p.Output, p.CachedInput, p.NightInput, p.NightOutput, p.FlexInput, p.FlexOutput, p.BatchInput, p.BatchOutput} {
			if !priceDecimal.MatchString(v) {
				t.Fatalf("%s: price %q", m.ID, v)
			}
		}
		if m.ContextWindow <= 0 || m.MaxOutputTokens <= 0 || m.Domestic != strings.HasSuffix(m.ID, "-br-sp") {
			t.Fatalf("%+v", m)
		}
	}
	for _, id := range []string{"S5", "s5", "S5-nano", "S5-br-sp", "sabia-4", "sabia-4-2026-01-06", "sabia-4-br-sp", "sabia-4-thinking", "sabia-4-thinking-br-sp", "sabiazinho-4", "sabiazinho-4-br-sp", "sabia-4-small", "sabiazim-4"} {
		if !seen[id] {
			t.Errorf("%s missing", id)
		}
	}
	if !SameMaritacaModel("sabia-4-small", "sabiazinho-4") || SameMaritacaModel("sabia-4", "sabia-4-br-sp") {
		t.Fatal("same model")
	}
	utc := func(h, m int) time.Time { return time.Date(2026, 11, 30, h, m, 0, 0, time.UTC) }
	// 22:00 BRT is 01:00 UTC; 06:00 BRT is 09:00 UTC.
	if MaritacaNightHours(utc(0, 59)) || !MaritacaNightHours(utc(1, 0)) || !MaritacaNightHours(utc(8, 59)) || MaritacaNightHours(utc(9, 0)) {
		t.Fatal("night window")
	}
}

func TestFXPriceRates(t *testing.T) {
	c := &Config{}
	if rate, ok := c.FX.FXPriceRate("BRL"); !ok || rate != "5.4984" {
		t.Fatalf("default %q", rate)
	}
	if _, ok := c.FX.FXPriceRate("EUR"); ok {
		t.Fatal("EUR has no default")
	}
	for rates, ok := range map[string]bool{"BRL=5.1": true, "EUR=0.9": true, "BRL=0": false, "BRL=0.000": false, "BRL=-1": false, "USD=1": false, "XXX=1": false, "BRL=1.1234567": false} {
		k, v, _ := strings.Cut(rates, "=")
		c := &Config{FX: FXConfig{PriceRates: map[string]string{k: v}}}
		if err := c.ValidateFX(); (err == nil) != ok {
			t.Errorf("%s: %v", rates, err)
		}
	}
	c = &Config{FX: FXConfig{PriceRates: map[string]string{"BRL": "5.25"}}}
	if rate, _ := c.FX.FXPriceRate("BRL"); rate != "5.25" {
		t.Fatal(rate)
	}
}
