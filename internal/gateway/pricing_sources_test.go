package gateway

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

var allPriceSources = &config.Config{Features: map[string]bool{"automatic_price_catalog": true, "price_source_cost_map": true, "price_source_modelsdev": true}}

func modelsDevFixture(t *testing.T, groqInput string) catalogSnapshot {
	t.Helper()
	providers := map[string]any{}
	for i := 0; i < 25; i++ {
		providers["filler"+string(rune('a'+i))] = map[string]any{"models": map[string]any{}}
	}
	models := map[string]any{}
	for i := 0; i < 110; i++ {
		models["m"+strings.Repeat("x", i)] = map[string]any{"cost": map[string]any{"input": 1, "output": 1}, "modalities": map[string]any{"output": []string{"text"}}}
	}
	models["llama-3.3-70b-versatile"] = map[string]any{"name": "Llama", "cost": json.RawMessage(`{"input":` + groqInput + `,"output":0.79}`), "limit": map[string]int{"context": 131072, "output": 32768}, "modalities": map[string]any{"input": []string{"text"}, "output": []string{"text"}}, "tool_call": true}
	models["free-looking"] = map[string]any{"cost": map[string]any{"input": 0, "output": 0}, "modalities": map[string]any{"output": []string{"text"}}}
	models["image-only"] = map[string]any{"cost": map[string]any{"input": 1, "output": 40}, "modalities": map[string]any{"output": []string{"image"}}}
	providers["groq"] = map[string]any{"models": models}
	raw, _ := json.Marshal(providers)
	parsed, err := parseModelsDevCatalog(raw)
	if err != nil {
		t.Fatal(err)
	}
	return catalogSnapshot{Source: "modelsdev", SourceURL: catalogURLs["modelsdev"], FetchedAt: time.Now(), Models: parsed}
}

func costMapFixture(t *testing.T, input string) catalogSnapshot {
	t.Helper()
	raw := []byte(`{"groq/llama-3.3-70b-versatile":{"litellm_provider":"groq","mode":"chat","input_cost_per_token":` + input + `,"output_cost_per_token":7.9e-07,"max_input_tokens":128000}}`)
	parsed, err := parseCostMapCatalog(raw)
	if err != nil {
		t.Fatal(err)
	}
	return catalogSnapshot{Source: "cost_map", FetchedAt: time.Now(), Models: parsed}
}

func groqConfig(model string) *config.Config {
	return &config.Config{Features: map[string]bool{"price_source_cost_map": true, "price_source_modelsdev": true}, Providers: []config.Provider{{ID: "groq", Preset: "groq", Protocol: "openai", BaseURL: "https://api.groq.com/openai/v1"}}, Models: []config.Model{{ID: "a", Targets: []config.Target{{Provider: "groq", Model: model}}}}}
}

func TestPriceVotesCorroborateOrConflict(t *testing.T) {
	now := time.Now()
	feeds := map[string]pricingFeed{"modelsdev": {snapshot: modelsDevFixture(t, "0.59")}, "cost_map": {snapshot: costMapFixture(t, "5.9e-07")}}
	got := resolvePrices(groqConfig("llama-3.3-70b-versatile"), feeds, now)[0]
	if got.Status != "available" || got.Confidence != "corroborated" || got.InputPerMillion != "0.59" || len(got.Votes) != 2 || got.ContextLength == nil {
		t.Fatalf("corroborated: %+v", got)
	}
	// Two sources 2x apart (the DeepSeek case seen live): never valued.
	feeds["modelsdev"] = pricingFeed{snapshot: modelsDevFixture(t, "1.18")}
	got = resolvePrices(groqConfig("llama-3.3-70b-versatile"), feeds, now)[0]
	if got.Status != "conflict" || got.InputPerMillion != "" || len(got.Votes) != 2 {
		t.Fatalf("conflict: %+v", got)
	}
	// Within 1% still agrees.
	feeds["modelsdev"] = pricingFeed{snapshot: modelsDevFixture(t, "0.594")}
	if got = resolvePrices(groqConfig("llama-3.3-70b-versatile"), feeds, now)[0]; got.Status != "available" {
		t.Fatalf("rounding treated as conflict: %+v", got)
	}
	// One source alone is usable but labeled.
	delete(feeds, "cost_map")
	if got = resolvePrices(groqConfig("llama-3.3-70b-versatile"), feeds, now)[0]; got.Confidence != "single_source" {
		t.Fatalf("single: %+v", got)
	}
	// A lone zero is "unknown", not free.
	if got = resolvePrices(groqConfig("free-looking"), feeds, now)[0]; got.Status != "unknown" || got.Reason != "zero_rate_needs_corroboration" {
		t.Fatalf("zero: %+v", got)
	}
	// Image output is never priced as text.
	if got = resolvePrices(groqConfig("image-only"), feeds, now)[0]; got.Status != "unknown" || got.Reason != "text_token_rates_unpublished" {
		t.Fatalf("image: %+v", got)
	}
}

func TestPricingPresetMustKeepItsOfficialHost(t *testing.T) {
	for base, want := range map[string]int{
		"https://contoso.openai.azure.com/openai/v1":              2,
		"https://contoso.openai.azure.com.evil.example/openai/v1": 0,
		"https://evil.example/contoso.openai.azure.com/openai/v1": 0,
		"https://a.b.openai.azure.com/openai/v1":                  0,
	} {
		refs := pricingSources(allPriceSources, config.Provider{Preset: "azure_openai", Protocol: "openai", BaseURL: base})
		if len(refs) != want {
			t.Errorf("%s: %d refs", base, len(refs))
		}
	}
	if refs := pricingSources(allPriceSources, config.Provider{Preset: "groq", Protocol: "openai", BaseURL: "https://api.groq.com/openai/v1"}); len(refs) != 2 {
		t.Fatal("groq preset", refs)
	}
	// A provider declared without a preset is recognized by its exact URL.
	if refs := pricingSources(allPriceSources, config.Provider{Protocol: "openai", BaseURL: "https://api.mistral.ai/v1"}); len(refs) != 2 {
		t.Fatal("mistral by url", refs)
	}
	// OCI: the cost map's oci prices, read with the oci/ prefix.
	oci := config.Provider{Protocol: "oci", BaseURL: "https://inference.generativeai.sa-saopaulo-1.oci.oraclecloud.com"}
	if refs := pricingSources(allPriceSources, oci); len(refs) != 1 || refs[0] != (priceRef{Source: "cost_map", Provider: "oci"}) {
		t.Fatalf("oci refs %+v", refs)
	}
	if ids := catalogKeyCandidates(priceRef{Source: "cost_map", Provider: "oci"}, "meta.llama-3.3-70b-instruct"); ids[len(ids)-1] != "oci/meta.llama-3.3-70b-instruct" {
		t.Fatalf("oci ids %v", ids)
	}
	if refs := pricingSources(&config.Config{Features: map[string]bool{}}, oci); len(refs) != 0 {
		t.Fatalf("oci without the cost map flag %+v", refs)
	}
	if refs := pricingSources(allPriceSources, config.Provider{Preset: "ollama", Protocol: "openai", BaseURL: "http://localhost:11434/v1"}); len(refs) != 0 {
		t.Fatal("self-hosted priced", refs)
	}
}

// The operator picks the catalogs: none, either one alone, or both voting.
func TestPriceSourceFlags(t *testing.T) {
	now := time.Now()
	feeds := map[string]pricingFeed{"modelsdev": {snapshot: modelsDevFixture(t, "1.18")}, "cost_map": {snapshot: costMapFixture(t, "5.9e-07")}}
	resolve := func(costMap, modelsdev, manual bool) resolvedPrice {
		c := groqConfig("llama-3.3-70b-versatile")
		c.Features = map[string]bool{"price_source_cost_map": costMap, "price_source_modelsdev": modelsdev, "manual_price_catalog": true}
		if manual {
			c.PriceBook = []config.ManualPrice{{ProviderID: "groq", ModelID: "llama-3.3-70b-versatile", InputPerMillion: "9", OutputPerMillion: "9", EffectiveFrom: now.Add(-time.Hour).Format(time.RFC3339)}}
		}
		return resolvePrices(c, feeds, now)[0]
	}
	if got := resolve(false, false, true); got.Source != "manual" || got.InputPerMillion != "9" || got.Override {
		t.Fatalf("no catalog: manual expected, %+v", got)
	}
	if got := resolve(true, false, false); got.Source != "cost_map" || got.InputPerMillion != "0.59" || len(got.Votes) != 1 {
		t.Fatalf("cost map only: %+v", got)
	}
	if got := resolve(false, true, false); got.Source != "modelsdev" || got.InputPerMillion != "1.18" || len(got.Votes) != 1 {
		t.Fatalf("models.dev only: %+v", got)
	}
	// A manual entry wins over the catalog price, which stays as a vote.
	if got := resolve(true, false, true); got.Source != "manual" || got.InputPerMillion != "9" || !got.Override || len(got.Votes) != 1 {
		t.Fatalf("manual over the cost map: %+v", got)
	}
	// Both on and disagreeing: conflict, and the manual entry prices it.
	// No catalog price was available, so nothing was overridden.
	if got := resolve(true, true, true); got.Source != "manual" || got.Confidence != "manual" || got.Override || !got.SourcesDisagree || len(got.Votes) != 2 {
		t.Fatalf("conflict resolved by manual: %+v", got)
	}
}

// TypeSafe publishes Jev prices only through OpenRouter's catalog, under
// the vendor prefix and the "~" alias form.
func TestTypeSafeIsPricedThroughOpenRouterCatalog(t *testing.T) {
	raw := []byte(`{"data":[
	{"id":"typesafe/jev-1.14","name":"TypeSafe: Jev 1.14","pricing":{"prompt":"0.000000042","completion":"0"},"architecture":{"output_modalities":["decisions"]}},
	{"id":"~typesafe/jev-latest","name":"TypeSafe: Jev Latest","pricing":{"prompt":"0.000000042","completion":"0"},"architecture":{"output_modalities":["decisions"]}},
	{"id":"typesafe/jev-router","name":"Router","pricing":{"prompt":"-1","completion":"-1"},"architecture":{"output_modalities":["decisions"]}},
	{"id":"acme/painter","name":"Painter","pricing":{"prompt":"0.000001","completion":"0.00004"},"architecture":{"output_modalities":["image"]}}]}`)
	parsed, err := parseCatalog("openrouter", raw)
	if err != nil {
		t.Fatal(err)
	}
	feeds := map[string]pricingFeed{"openrouter": {snapshot: catalogSnapshot{Source: "openrouter", FetchedAt: time.Now(), Models: parsed}}}
	price := func(p config.Provider, model string) resolvedPrice {
		c := &config.Config{Features: map[string]bool{"automatic_price_catalog": true}, Providers: []config.Provider{p}, Models: []config.Model{{ID: "a", Targets: []config.Target{{Provider: p.ID, Model: model}}}}}
		return resolvePrices(c, feeds, time.Now())[0]
	}
	typesafe := config.Provider{ID: "ts", Preset: "typesafe", Protocol: "systemone", BaseURL: "https://api.typesafe.ai/v1"}
	for _, model := range []string{"jev-latest", "jev-1.14"} {
		if got := price(typesafe, model); got.Status != "available" || got.InputPerMillion != "0.042" || got.OutputPerMillion != "0" {
			t.Errorf("%s: %+v", model, got)
		}
	}
	if got := price(typesafe, "jev-router"); got.Status == "available" {
		t.Errorf("a negative placeholder price was used: %+v", got)
	}
	// The vendor prefix only names TypeSafe's own models.
	for _, model := range []string{"painter", "acme/painter"} {
		if got := price(typesafe, model); got.Status == "available" || got.MetadataSource != "" {
			t.Errorf("another vendor's model priced for TypeSafe (%s): %+v", model, got)
		}
	}
	// OpenRouter's decisions connection reads its own catalog directly.
	router := config.Provider{ID: "or", Preset: "openrouter_decisions", Protocol: "systemone", BaseURL: "https://openrouter.ai/api/alpha"}
	if got := price(router, "typesafe/jev-1.14"); got.Status != "available" || got.InputPerMillion != "0.042" {
		t.Errorf("openrouter decisions: %+v", got)
	}
	// Image output stays unpriced as text.
	if got := price(router, "acme/painter"); got.Status == "available" {
		t.Errorf("image model priced as text: %+v", got)
	}
}

// vLLM Semantic Router documents its decision API as free and no catalog
// lists it: its own page prices it at zero, and only on its official host
// .
func TestFreeProviderIsPricedFromItsOwnPage(t *testing.T) {
	price := func(p config.Provider, feeds map[string]pricingFeed) resolvedPrice {
		c := &config.Config{Features: map[string]bool{"automatic_price_catalog": true}, Providers: []config.Provider{p}, Models: []config.Model{{ID: "d3", Targets: []config.Target{{Provider: p.ID, Model: "vllm-sr/d3-flash"}}}}}
		return resolvePrices(c, feeds, time.Now())[0]
	}
	sr := config.Provider{ID: "sr", Preset: "vllm_sr", Protocol: "systemone", BaseURL: "https://decision.vllm-sr.ai/v1"}
	got := price(sr, nil)
	if got.Status != "available" || got.InputPerMillion != "0" || got.OutputPerMillion != "0" || got.Source != "provider_docs" || got.SourceURL != "https://decision.vllm-sr.ai/" || got.Confidence != "provider_published" || got.Reason != "" {
		t.Fatalf("free provider: %+v", got)
	}
	// A base_url elsewhere is a custom endpoint, not the free service.
	custom := sr
	custom.BaseURL = "https://decisions.example.com/v1"
	if got := price(custom, nil); got.Status == "available" {
		t.Fatalf("custom host priced as free: %+v", got)
	}
	// The other System One presets publish no such page.
	jev := config.Provider{ID: "ts", Preset: "typesafe", Protocol: "systemone", BaseURL: "https://api.typesafe.ai/v1"}
	if got := price(jev, nil); got.Status == "available" {
		t.Fatalf("typesafe priced without a catalog: %+v", got)
	}
	// The preset carries the source page, System One and model discovery.
	if preset, _ := config.LookupProviderPreset("vllm_sr"); preset.FreeSource == "" || preset.Protocol != "systemone" || !preset.Models {
		t.Fatalf("preset %+v", preset)
	}
}

func TestPricingRecognizesATemplateConnectionWithoutItsPreset(t *testing.T) {
	// Bedrock in a region, written in the YAML without preset: it fills the
	// template, so it is priced like the named preset.
	bedrock := config.Provider{Protocol: "bedrock", BaseURL: "https://bedrock-runtime.us-east-1.amazonaws.com"}
	if refs := pricingSources(allPriceSources, bedrock); len(refs) != 2 || refs[0] != (priceRef{Source: "cost_map", Provider: "bedrock_converse"}) {
		t.Fatalf("bedrock without preset: %+v", refs)
	}
	for _, base := range []string{
		"https://bedrock-runtime.us-east-1.amazonaws.com.evil.example",
		"https://evil.example/bedrock-runtime.us-east-1.amazonaws.com",
		"https://bedrock-runtime.a.b.amazonaws.com",
	} {
		if refs := pricingSources(allPriceSources, config.Provider{Protocol: "bedrock", BaseURL: base}); len(refs) != 0 {
			t.Errorf("%s: %+v", base, refs)
		}
	}
	// Same host, other path: Foundry's v1 API, not the Mistral OCR template.
	foundry := config.Provider{Protocol: "openai", BaseURL: "https://contoso.services.ai.azure.com/openai/v1"}
	if preset, ok := connectionPreset(foundry); !ok || presetPriceKeys[preset.ID] != presetPriceKeys["azure_ai_foundry"] {
		t.Fatalf("foundry matched %q", preset.ID)
	}
	// The first matching template wins, which is safe only while presets
	// with the same template and protocol share their catalog keys.
	seen := map[string]string{}
	for _, preset := range config.ProviderPresets() {
		if !preset.Template {
			continue
		}
		key := preset.Protocol + " " + preset.BaseURL
		if other, ok := seen[key]; ok && presetPriceKeys[other] != presetPriceKeys[preset.ID] {
			t.Errorf("presets %s and %s share %s but not their price keys", other, preset.ID, key)
		}
		seen[key] = preset.ID
	}
}
