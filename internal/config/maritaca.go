package config

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Maritaca AI. The provider publishes its models and its prices on
// its own documentation, and no public catalog lists them, so the gateway
// carries the published list: models, context windows and BRL prices.
// Read on 2026-11-29 from MaritacaModelsURL and MaritacaPricesURL.
const (
	MaritacaModelsURL = "https://docs.maritaca.ai/pt/modelos"
	MaritacaPricesURL = "https://docs.maritaca.ai/pt/precos"
	// MaritacaPricesRead is the day the list below was read; it is the
	// effective date the gateway reports for these prices.
	MaritacaPricesRead = "2026-11-29T03:00:00Z"
	// MaritacaCurrency is the currency Maritaca AI publishes and bills in.
	MaritacaCurrency = "BRL"
)

// MaritacaPrices are one model's published prices in BRL per million
// tokens. Night prices apply from 22:00 to 06:00 Brasília time; Flex and
// Batch are their own tiers. The discounts never combine: cached input
// keeps its own price in every tier and window, and night, Flex and Batch
// price only the uncached input and the output.
type MaritacaPrices struct {
	Input, Output, CachedInput string
	NightInput, NightOutput    string
	FlexInput, FlexOutput      string
	BatchInput, BatchOutput    string
}

// MaritacaModel is one model of the published list. Unknown capabilities
// are left out, never assumed: Capabilities lists only what the provider's
// pages show for that model.
type MaritacaModel struct {
	ID string
	// Aliases are the other IDs the models page gives the same model
	// (case variants, dated snapshots, older names), priced the same.
	Aliases         []string
	ContextWindow   int
	MaxOutputTokens int
	// Domestic marks the -br-sp variants, served entirely in Brazil.
	Domestic bool
	// Capabilities, from the pages that document them: function_calling,
	// structured_outputs, reasoning, and the built-in tools web_search,
	// code_execution, data_ocean and image_generation.
	Capabilities []string
	Prices       MaritacaPrices
}

// MaritacaModels is the published list. S5 Nano has no -br-sp variant on
// either page. Function calling and structured outputs are documented with
// sabia-4 only; for the other models those pages say nothing, so they are
// not listed as capabilities (unknown, not refused).
var MaritacaModels = []MaritacaModel{
	{ID: "S5", Aliases: []string{"s5"}, ContextWindow: 1_000_000, MaxOutputTokens: 65_536, Capabilities: []string{"reasoning", "web_search", "image_generation"},
		Prices: MaritacaPrices{Input: "0.50", Output: "2.50", CachedInput: "0.05", NightInput: "0.35", NightOutput: "1.75", FlexInput: "0.25", FlexOutput: "1.25", BatchInput: "0.25", BatchOutput: "1.25"}},
	{ID: "S5-br-sp", Aliases: []string{"s5-br-sp"}, ContextWindow: 1_000_000, MaxOutputTokens: 65_536, Domestic: true, Capabilities: []string{"reasoning"},
		Prices: MaritacaPrices{Input: "0.65", Output: "3.25", CachedInput: "0.065", NightInput: "0.455", NightOutput: "2.275", FlexInput: "0.325", FlexOutput: "1.625", BatchInput: "0.325", BatchOutput: "1.625"}},
	{ID: "S5-nano", Aliases: []string{"s5-nano"}, ContextWindow: 256_000, MaxOutputTokens: 32_768, Capabilities: []string{"function_calling", "reasoning", "web_search", "image_generation"},
		Prices: MaritacaPrices{Input: "0.10", Output: "0.60", CachedInput: "0.01", NightInput: "0.07", NightOutput: "0.42", FlexInput: "0.05", FlexOutput: "0.30", BatchInput: "0.05", BatchOutput: "0.30"}},
	{ID: "sabia-4-thinking", ContextWindow: 1_000_000, MaxOutputTokens: 32_768, Capabilities: []string{"reasoning", "web_search", "code_execution", "data_ocean", "image_generation"},
		Prices: MaritacaPrices{Input: "5.00", Output: "40.00", CachedInput: "1.25", NightInput: "3.50", NightOutput: "28.00", FlexInput: "2.50", FlexOutput: "20.00", BatchInput: "2.50", BatchOutput: "20.00"}},
	{ID: "sabia-4-thinking-br-sp", ContextWindow: 1_000_000, MaxOutputTokens: 32_768, Domestic: true, Capabilities: []string{"reasoning"},
		Prices: MaritacaPrices{Input: "6.50", Output: "52.00", CachedInput: "1.63", NightInput: "4.55", NightOutput: "36.40", FlexInput: "3.25", FlexOutput: "26.00", BatchInput: "3.25", BatchOutput: "26.00"}},
	{ID: "sabia-4", Aliases: []string{"sabia-4-2026-01-06"}, ContextWindow: 128_000, MaxOutputTokens: 32_768, Capabilities: []string{"function_calling", "structured_outputs", "web_search", "code_execution", "data_ocean", "image_generation"},
		Prices: MaritacaPrices{Input: "5.00", Output: "20.00", CachedInput: "1.25", NightInput: "3.50", NightOutput: "14.00", FlexInput: "2.50", FlexOutput: "10.00", BatchInput: "2.50", BatchOutput: "10.00"}},
	{ID: "sabia-4-br-sp", ContextWindow: 128_000, MaxOutputTokens: 32_768, Domestic: true,
		Prices: MaritacaPrices{Input: "6.50", Output: "26.00", CachedInput: "1.63", NightInput: "4.55", NightOutput: "18.20", FlexInput: "3.25", FlexOutput: "13.00", BatchInput: "3.25", BatchOutput: "13.00"}},
	{ID: "sabiazinho-4", Aliases: []string{"sabiazinho-4-2026-01-06", "sabia-4-small", "sabiazim-4"}, ContextWindow: 128_000, MaxOutputTokens: 32_768, Capabilities: []string{"web_search"},
		Prices: MaritacaPrices{Input: "1.00", Output: "4.00", CachedInput: "0.25", NightInput: "0.70", NightOutput: "2.80", FlexInput: "0.50", FlexOutput: "2.00", BatchInput: "0.50", BatchOutput: "2.00"}},
	{ID: "sabiazinho-4-br-sp", ContextWindow: 128_000, MaxOutputTokens: 32_768, Domestic: true,
		Prices: MaritacaPrices{Input: "1.30", Output: "5.20", CachedInput: "0.33", NightInput: "0.91", NightOutput: "3.64", FlexInput: "0.65", FlexOutput: "2.60", BatchInput: "0.65", BatchOutput: "2.60"}},
}

// LookupMaritacaModel finds a model of the published list by its ID or one
// of its aliases, exactly as the provider spells them.
func LookupMaritacaModel(id string) (MaritacaModel, bool) {
	for _, m := range MaritacaModels {
		if m.ID == id {
			return m, true
		}
		for _, alias := range m.Aliases {
			if alias == id {
				return m, true
			}
		}
	}
	return MaritacaModel{}, false
}

// SameMaritacaModel says two IDs name the same published model: an answer
// that reports sabiazinho-4 for a request to sabia-4-small is billed the
// same prices.
func SameMaritacaModel(a, b string) bool {
	x, ok1 := LookupMaritacaModel(a)
	y, ok2 := LookupMaritacaModel(b)
	return ok1 && ok2 && x.ID == y.ID
}

// brasilia is UTC-3 all year: Brazil has had no daylight saving time
// since 2019, and a fixed zone needs no time zone database in the image.
var brasilia = time.FixedZone("BRT", -3*60*60)

// MaritacaNightHours says the night prices are in force at t: from 22:00
// to 06:00 Brasília time (BRT), the window the prices page gives.
func MaritacaNightHours(t time.Time) bool {
	h := t.In(brasilia).Hour()
	return h >= 22 || h < 6
}

// MaritacaProvider says a connection is Maritaca AI's API: the maritaca
// preset, or an OpenAI-protocol connection to its official host.
func (p Provider) MaritacaProvider() bool {
	if p.Protocol != "openai" {
		return false
	}
	if p.Preset == "maritaca" {
		return true
	}
	u, err := url.Parse(p.BaseURL)
	return err == nil && strings.EqualFold(u.Hostname(), "chat.maritaca.ai")
}

// maritacaCapabilities are the alias capabilities a Maritaca AI target can
// serve: Chat Completions and the Responses API, natively; Messages and
// GenerateContent translated through Chat Completions. Batches go through
// models[].batch, not a capability.
var maritacaCapabilities = map[string]bool{"chat": true, "responses": true, "messages": true, "generate_content": true}

// maritacaRefusal says why Maritaca AI cannot serve a capability.
func maritacaRefusal(capability string) string {
	switch capability {
	case "embeddings":
		return "Maritaca AI has no embeddings model or endpoint (its embeddings guide uses another provider)"
	case "images", "image_edits":
		return "Maritaca AI has no image endpoint; it generates images only as the built-in image_generation tool of a chat or Responses request"
	}
	return "Maritaca AI documents only Chat Completions, the Responses API and the Batch API"
}

// validateMaritacaTargets refuses, when the configuration loads, an alias
// whose target is Maritaca AI and whose capability the provider has no API
// for, with the reason.
func validateMaritacaTargets(c *Config) error {
	maritaca := map[string]bool{}
	for _, p := range c.Providers {
		if p.MaritacaProvider() {
			maritaca[p.ID] = true
		}
	}
	if len(maritaca) == 0 {
		return nil
	}
	for _, m := range c.Models {
		if m.Supports("passthrough") {
			continue
		}
		for _, t := range m.Targets {
			if !maritaca[t.Provider] {
				continue
			}
			for _, capability := range m.Capabilities {
				if !maritacaCapabilities[capability] {
					return fmt.Errorf("model %q: target %q cannot serve %s: %s", m.ID, t.Provider, capability, maritacaRefusal(capability))
				}
			}
		}
	}
	return nil
}
