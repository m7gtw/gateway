package gateway

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/usagerepo"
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

func oneResolvedPrice(t *testing.T, c *config.Config, feeds map[string]pricingFeed, now time.Time) resolvedPrice {
	t.Helper()
	items := resolvePrices(c, feeds, now)
	if len(items) != 1 {
		t.Fatalf("expected one configured target price, got %+v", items)
	}
	return items[0]
}

func TestPriceVotesCorroborateOrUseHigher(t *testing.T) {
	now := time.Now()
	feeds := map[string]pricingFeed{"modelsdev": {snapshot: modelsDevFixture(t, "0.59")}, "cost_map": {snapshot: costMapFixture(t, "5.9e-07")}}
	got := oneResolvedPrice(t, groqConfig("llama-3.3-70b-versatile"), feeds, now)
	if got.Status != "available" || got.Confidence != "corroborated" || got.InputPerMillion != "0.59" || len(got.Votes) != 2 || got.ContextLength == nil {
		t.Fatalf("corroborated: %+v", got)
	}
	feeds["modelsdev"] = pricingFeed{snapshot: modelsDevFixture(t, "1.18")}
	got = oneResolvedPrice(t, groqConfig("llama-3.3-70b-versatile"), feeds, now)
	if got.Status != "available" || got.Reason != "" || got.Confidence != "higher_of_disagreeing" || !got.SourcesDisagree ||
		got.InputPerMillion != "1.18" || got.OutputPerMillion != "0.79" || len(got.Votes) != 2 || got.Source != "modelsdev" {
		t.Fatalf("disagreement: %+v", got)
	}
	// Within 1% the quotes corroborate each other and the higher rate applies.
	feeds["modelsdev"] = pricingFeed{snapshot: modelsDevFixture(t, "0.594")}
	if got = oneResolvedPrice(t, groqConfig("llama-3.3-70b-versatile"), feeds, now); got.Confidence != "corroborated" || got.SourcesDisagree || got.InputPerMillion != "0.594" {
		t.Fatalf("rounding treated as disagreement: %+v", got)
	}
	// One source alone is usable but labeled.
	delete(feeds, "cost_map")
	if got = oneResolvedPrice(t, groqConfig("llama-3.3-70b-versatile"), feeds, now); got.Confidence != "single_source" {
		t.Fatalf("single: %+v", got)
	}
	// A lone zero is "unknown", not free.
	if got = oneResolvedPrice(t, groqConfig("free-looking"), feeds, now); got.Status != "unknown" || got.Reason != "zero_rate_needs_corroboration" {
		t.Fatalf("zero: %+v", got)
	}
	// Image output is never priced as text.
	if got = oneResolvedPrice(t, groqConfig("image-only"), feeds, now); got.Status != "unknown" || got.Reason != "text_token_rates_unpublished" {
		t.Fatalf("image: %+v", got)
	}
}

func TestPartialCatalogRateCanPriceAdmissionAndEstimateTheMissingDirection(t *testing.T) {
	const modelID = "llama-3.3-70b-versatile"
	c := groqConfig(modelID)
	c.Features["external_model_catalog"], c.Features["automatic_price_catalog"] = true, true
	catalog := costMapFixture(t, "0.000003")
	if len(catalog.Models) != 1 {
		t.Fatalf("expected one catalog model, got %d", len(catalog.Models))
	}
	catalog.Models[0].Pricing = json.RawMessage(`{"input_cost_per_token":0.000003}`)
	feeds := map[string]pricingFeed{"cost_map": {snapshot: catalog}}
	alias, target := c.Models[0].ID, c.Models[0].Targets[0]
	if !targetPriceable(c, alias, target, "chat", feeds) {
		t.Fatal("a published input rate can estimate a missing output rate")
	}
	rate, reason, _ := resolveValuationRate(c, alias, target.Provider, target.Model, "chat", feeds)
	evidence := estimateEvidenceFromFeeds(c, target.Provider, target.Model, "chat", feeds)
	value := usagerepo.EvaluateUsageWithEvidence(usagerepo.UsageEvent{Status: 200, Tokens: &config.QuotaTokens{Input: 1, Output: 2}},
		rate, reason, evidence)
	if value.State != "estimated" || value.AmountUSD == nil || *value.AmountUSD != "0.000009000000000000000000" ||
		!strings.Contains(strings.Join(value.Basis, " "), "output from input") {
		t.Fatalf("partially published rate: %+v", value)
	}
}

func TestDecideVotes(t *testing.T) {
	vote := func(source, input, output string) priceVote {
		return priceVote{Source: source, InputPerMillion: input, OutputPerMillion: output}
	}
	for _, test := range []struct {
		name                              string
		votes                             []priceVote
		source, input, output, confidence string
	}{
		{"higher in both", []priceVote{vote("a", "0.4", "0.8"), vote("b", "0.2", "0.4")}, "a", "0.4", "0.8", "higher_of_disagreeing"},
		{"crossed", []priceVote{vote("b", "8", "3"), vote("a", "4", "9")}, "a", "8", "9", "higher_of_disagreeing"},
		{"crossed equal sums", []priceVote{vote("b", "8", "3"), vote("a", "4", "7")}, "a", "8", "7", "higher_of_disagreeing"},
		{"zero versus nonzero", []priceVote{vote("a", "0", "0"), vote("b", "0", "1")}, "b", "0", "1", "higher_of_disagreeing"},
		{"lone zero", []priceVote{vote("a", "0", "0")}, "", "", "", ""},
		{"corroborated zero", []priceVote{vote("a", "0", "0"), vote("b", "0", "0")}, "a", "0", "0", "corroborated"},
		{"third vote supplies provenance", []priceVote{vote("a", "8", "1"), vote("b", "1", "9"), vote("c", "7", "8")}, "c", "8", "9", "higher_of_disagreeing"},
		{"three-way disagreement outside first vote", []priceVote{vote("a", "100", "2"), vote("b", "99", "2"), vote("c", "101", "2")}, "c", "101", "2", "higher_of_disagreeing"},
		{"partial higher input", []priceVote{vote("a", "3", ""), vote("b", "1", "2")}, "a", "3", "2", "higher_of_disagreeing"},
		{"unconfirmed zero directions", []priceVote{vote("a", "0", ""), vote("b", "", "0")}, "", "", "", ""},
		{"partial direct wins a field", []priceVote{vote("a", "3", "2"), {Source: "direct", InputPerMillion: "1", Direct: true}}, "direct", "1", "2", "provider_published"},
		{"direct wins", []priceVote{vote("a", "8", "1"), vote("b", "1", "9"), {Source: "direct", InputPerMillion: "0", OutputPerMillion: "0", Direct: true}}, "direct", "0", "0", "provider_published"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := decideVotes(test.votes)
			if got.vote.Source != test.source || got.input != test.input || got.output != test.output || got.confidence != test.confidence {
				t.Fatalf("decision = %+v, expected %s %s/%s (%s)", got, test.source, test.input, test.output, test.confidence)
			}
		})
	}
}

func TestDisagreeingValuationRates(t *testing.T) {
	const modelID = "llama-3.3-70b-versatile"
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name                    string
		input, output           string
		modeOutput              string
		wantSource, wantIn      string
		wantOut, wantCache      string
		wantLongIn, wantLongOut string
		wantTierIn, wantTierOut string
	}{
		{"crossed, cost map metadata and partial alternate tier", "8", "3", "null", "cost_map", "8", "9", "2", "19", "20", "21", "16"},
		{"crossed, models.dev metadata", "8", "7", "10", "modelsdev", "8", "9", "2", "19", "20", "21", "16"},
		{"cost map higher at base, alternate higher in tiers", "3", "3", "10", "cost_map", "4", "9", "2", "19", "20", "21", "16"},
	} {
		t.Run(test.name, func(t *testing.T) {
			costMap := costMapFixture(t, "0.000004")
			if len(costMap.Models) != 1 {
				t.Fatalf("Cost Map fixture: got %d models", len(costMap.Models))
			}
			costMap.SourceURL, costMap.FetchedAt = "https://example.com/cost-map", now
			costMap.Models[0].Pricing = json.RawMessage(`{
				"input_cost_per_token": 0.000004,
				"output_cost_per_token": 0.000009,
				"cache_read_input_token_cost": 0.000001,
				"input_cost_per_token_above_200k_tokens": 0.000011,
				"output_cost_per_token_above_200k_tokens": 0.000020,
				"input_cost_per_token_priority": 0.000006,
				"output_cost_per_token_priority": 0.000016,
				"input_cost_per_token_flex": 0.000003,
				"output_cost_per_token_flex": 0.000008
			}`)
			models := modelsDevFixture(t, test.input)
			for i, model := range models.Models {
				if model.ID == "groq/"+modelID {
					models.Models[i].Pricing = json.RawMessage(`{"input":` + test.input + `,"output":` + test.output + `,
						"cache_read":2,"cache_write":5,
						"tiers":[{"tier":{"type":"context","size":200000},"input":19,"output":14,"cache_write":9}]}`)
					models.Models[i].priceModes = json.RawMessage(`{"modes":{"fast":{
						"provider":{"body":{"service_tier":"priority"}},
						"cost":{"input":21,"output":` + test.modeOutput + `,"cache_read":7}
					}}}`)
				}
			}
			models.FetchedAt = now.Add(-time.Minute)
			feeds := map[string]pricingFeed{"cost_map": {snapshot: costMap}, "modelsdev": {snapshot: models}}
			c := groqConfig(modelID)
			items := resolvePrices(c, feeds, now)
			if len(items) != 1 {
				t.Fatalf("expected one configured target price, got %+v", items)
			}
			item := items[0]
			chosen := feeds[test.wantSource].snapshot
			if item.Source != test.wantSource || item.SourceURL != chosen.SourceURL || item.FetchedAt == nil || !item.FetchedAt.Equal(chosen.FetchedAt) {
				t.Fatalf("unexpected price provenance: %+v", item)
			}
			rate, reason, _ := resolveValuationRateAt(c, "a", "groq", modelID, "chat", feeds, now)
			if reason != "" || rate == nil || rate.Confidence != "higher_of_disagreeing" ||
				rate.InputPerMillion != test.wantIn || rate.OutputPerMillion != test.wantOut || rate.CacheReadPerMillion != test.wantCache {
				t.Fatalf("base valuation: %+v, reason %q", rate, reason)
			}
			long := rate.LongContext
			if long == nil || long.ThresholdTokens != 200000 || long.InputPerMillion != test.wantLongIn || long.OutputPerMillion != test.wantLongOut {
				t.Fatalf("long-context prices: %+v", long)
			}
			tier, reason := rate.ForServiceTier("priority")
			if reason != "" || tier == nil || tier.Confidence != "higher_of_disagreeing" ||
				tier.Source != test.wantSource || tier.InputPerMillion != test.wantTierIn || tier.OutputPerMillion != test.wantTierOut {
				t.Fatalf("priority valuation: %+v, reason %q", tier, reason)
			}
			flex, reason := rate.ForServiceTier("flex")
			if reason != "" || flex == nil || flex.Source != "cost_map" || flex.InputPerMillion != "3" || flex.OutputPerMillion != "8" {
				t.Fatalf("published flex tier: %+v, reason %q", flex, reason)
			}
			if rate.CacheWritePerMillion != "5" || long.CacheWritePerMillion != "9" || tier.CacheReadPerMillion != "7" {
				t.Fatalf("highest published cache rates: %+v, long %+v, tier %+v", rate, long, tier)
			}
			v := &valuationAttempt{rate: rate, tokens: &config.QuotaTokens{ServiceTier: "priority"}}
			var state usageState
			if _, reason, _ := state.inputsFor(v); reason != "cache_usage_unreported" {
				t.Fatalf("mode-only cache price used without a counter: %q", reason)
			}
			v.cacheReadReported = true
			if _, reason, _ := state.inputsFor(v); reason != "" {
				t.Fatalf("proved cache counter rejected: %q", reason)
			}
		})
	}
}

func TestDisagreeingRatesKeepOverridesAndManualSnapshot(t *testing.T) {
	const modelID = "llama-3.3-70b-versatile"
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	effective := now.Add(-time.Hour)
	costMap := costMapFixture(t, "5.9e-07")
	costMap.Models[0].Pricing = json.RawMessage(`{
		"input_cost_per_token": 0.00000059,
		"output_cost_per_token": 0.00000079,
		"input_cost_per_token_above_200k_tokens": 0.000001
	}`)
	feeds := map[string]pricingFeed{
		"modelsdev": {snapshot: modelsDevFixture(t, "1.18")},
		"cost_map":  {snapshot: costMap},
	}
	c := groqConfig(modelID)
	c.Features["catalog_review"] = true
	if got := oneResolvedPrice(t, c, feeds, now); got.Status != "available" || got.InputPerMillion != "1.18" || got.Confidence != higherOfDisagreeing || !got.SourcesDisagree {
		t.Fatalf("published disagreement did not use highest rate: %+v", got)
	}
	c.CatalogArchive = []config.CatalogApproval{{Kind: "price", ProviderID: "groq", ModelID: modelID, InputPerMillion: "0.3", OutputPerMillion: "0.4", EffectiveFrom: effective}}
	if got := oneResolvedPrice(t, c, feeds, now); got.Status != "available" || got.Source != "catalog_review" || got.Confidence != "approved" ||
		got.InputPerMillion != "0.3" || got.OutputPerMillion != "0.4" || !got.SourcesDisagree {
		t.Fatalf("approved rate lost to catalogs: %+v", got)
	}
	rate, reason, _ := resolveValuationRateAt(c, "a", "groq", modelID, "chat", feeds, now)
	if rate == nil || rate.Source != "catalog_review" || rate.LongContext != nil || reason != "" {
		t.Fatalf("approved rate inherited unapproved tiers: %+v, %q", rate, reason)
	}

	c.Features["catalog_review"] = false
	c.Features["manual_price_catalog"] = true
	c.PriceBook = []config.ManualPrice{{ProviderID: "groq", ModelID: modelID, InputPerMillion: "0.2", OutputPerMillion: "0.3", EffectiveFrom: effective.Format(time.RFC3339)}}
	snapshot := func(feeds map[string]pricingFeed) []byte {
		t.Helper()
		rate, reason, _ := resolveValuationRateAt(c, "a", "groq", modelID, "chat", feeds, now)
		if rate == nil || reason != "" || rate.Source != "manual" || rate.Confidence != "" {
			t.Fatalf("manual rate lost to catalogs: %+v, %q", rate, reason)
		}
		data, err := json.Marshal(rate)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	// The prior conflict supplied no usable automatic rate. The bytes hashed
	// for the manual snapshot were those of a standalone manual entry.
	if got, old := snapshot(feeds), snapshot(nil); !bytes.Equal(got, old) {
		t.Fatalf("manual snapshot identity changed: %s vs %s", got, old)
	}
}

func TestDisagreeingRatesWithMultipleContextThresholds(t *testing.T) {
	const modelID = "llama-3.3-70b-versatile"
	now := time.Now()
	models := modelsDevFixture(t, "2")
	for i, model := range models.Models {
		if model.ID == "groq/"+modelID {
			models.Models[i].Pricing = json.RawMessage(`{"input":2,"output":3,"tiers":[
				{"tier":{"type":"context","size":200000},"input":5,"output":8},
				{"tier":{"type":"context","size":100000},"input":4,"output":7}
			]}`)
		}
	}
	feeds := map[string]pricingFeed{"modelsdev": {snapshot: models}, "cost_map": {snapshot: costMapFixture(t, "5.9e-07")}}
	rate, reason, _ := resolveValuationRateAt(groqConfig(modelID), "a", "groq", modelID, "chat", feeds, now)
	if rate == nil || reason != "" {
		t.Fatalf("missing base rate: %+v, %q", rate, reason)
	}
	if prices, reason := rate.TokenPricesForInput(100000); reason != "" || prices.Input != "2" || prices.Output != "3" {
		t.Fatalf("base prices: %+v, %q", prices, reason)
	}
	if _, reason := rate.TokenPricesForInput(100001); reason != "service_tier_long_context_unpriced" {
		t.Fatalf("unrepresented context price was applied: %q", reason)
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
		return oneResolvedPrice(t, c, feeds, now)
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
	if got := resolve(true, true, true); got.Source != "manual" || got.Confidence != "manual" || !got.Override || !got.SourcesDisagree ||
		len(got.Votes) != 2 || got.InputPerMillion != "9" || got.OutputPerMillion != "9" {
		t.Fatalf("manual over disagreeing catalogs: %+v", got)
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
		return oneResolvedPrice(t, c, feeds, time.Now())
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
		return oneResolvedPrice(t, c, feeds, time.Now())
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
