package gateway

import (
	"encoding/json"
	"math/big"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// nativePrices are the prices a provider publishes in its own currency,
// beside the USD prices converted from them: the frozen snapshot
// keeps the rate, and the valuation reports both amounts.
type nativePrices struct {
	Currency            string                      `json:"currency"`
	PerUSD              string                      `json:"per_usd"`
	InputPerMillion     string                      `json:"input_per_million"`
	OutputPerMillion    string                      `json:"output_per_million"`
	CacheReadPerMillion string                      `json:"cache_read_per_million,omitempty"`
	ServiceTiers        map[string]nativeTierPrices `json:"service_tiers,omitempty"`
}

type nativeTierPrices struct {
	InputPerMillion     string `json:"input_per_million"`
	OutputPerMillion    string `json:"output_per_million"`
	CacheReadPerMillion string `json:"cache_read_per_million,omitempty"`
}

// convertToUSD divides a native price by the units per USD, rounded at the
// 18 decimals a frozen rate holds and trimmed of trailing zeros.
func convertToUSD(native, perUSD string) (string, bool) {
	n, ok1 := new(big.Rat).SetString(native)
	r, ok2 := new(big.Rat).SetString(perUSD)
	if !ok1 || !ok2 || r.Sign() <= 0 || n.Sign() < 0 {
		return "", false
	}
	out := strings.TrimRight(new(big.Rat).Quo(n, r).FloatString(18), "0")
	return strings.TrimSuffix(out, "."), true
}

// maritacaPrice prices a target of a Maritaca AI connection from the list
// the provider publishes (price_source_maritaca), when nothing else
// priced it. The night prices apply to a request sent from 22:00 to 06:00
// Brasília time; Flex and Batch are service tiers the answer reports; the
// cached-input price is the same in every window and tier, as the prices
// page says the discounts never combine. Prices are BRL, converted to USD
// at fx.price_rates.BRL.
func maritacaPrice(c *config.Config, provider config.Provider, item *resolvedPrice, now time.Time) {
	if !c.Features["price_source_maritaca"] || item.Status != "unknown" {
		return
	}
	if preset, ok := connectionPreset(provider); !ok || preset.ID != "maritaca" {
		return
	}
	m, ok := config.LookupMaritacaModel(item.ModelID)
	if !ok {
		item.Reason = "model_not_published"
		return
	}
	perUSD, ok := c.FX.FXPriceRate(config.MaritacaCurrency)
	if !ok {
		item.Reason = "price_currency_unconvertible"
		return
	}
	p := m.Prices
	input, output, window := p.Input, p.Output, ""
	if config.MaritacaNightHours(now) {
		input, output, window = p.NightInput, p.NightOutput, "night"
	}
	usd := func(native string) string {
		v, _ := convertToUSD(native, perUSD)
		return v
	}
	tier := func(in, out string) resolvedServiceTier {
		return resolvedServiceTier{RateSnapshotServiceTier: store.RateSnapshotServiceTier{InputPerMillion: usd(in), OutputPerMillion: usd(out), CacheReadPerMillion: usd(p.CachedInput),
			Source: "provider_docs", SourceURL: config.MaritacaPricesURL, EffectiveFrom: config.MaritacaPricesRead}}
	}
	item.InputPerMillion, item.OutputPerMillion, item.CacheReadPerMillion = usd(input), usd(output), usd(p.CachedInput)
	item.Status, item.Reason, item.PriceWindow = "available", "", window
	item.Source, item.SourceURL, item.Confidence, item.EffectiveFrom = "provider_docs", config.MaritacaPricesURL, "provider_published", config.MaritacaPricesRead
	item.ServiceTiers = map[string]resolvedServiceTier{"flex": tier(p.FlexInput, p.FlexOutput), config.BatchServiceTier: tier(p.BatchInput, p.BatchOutput)}
	item.Native = &nativePrices{Currency: config.MaritacaCurrency, PerUSD: perUSD, InputPerMillion: input, OutputPerMillion: output, CacheReadPerMillion: p.CachedInput,
		ServiceTiers: map[string]nativeTierPrices{"flex": {p.FlexInput, p.FlexOutput, p.CachedInput}, config.BatchServiceTier: {p.BatchInput, p.BatchOutput, p.CachedInput}}}
	window2 := m.ContextWindow
	item.ContextLength = &window2
	capabilities := m.Capabilities
	if capabilities == nil {
		capabilities = []string{}
	}
	item.Metadata, _ = json.Marshal(map[string]any{"max_output_tokens": m.MaxOutputTokens, "capabilities": capabilities, "domestic_inference": m.Domestic, "canonical_id": m.ID})
	item.MetadataSource, item.MetadataSourceURL = "provider_docs", config.MaritacaModelsURL
}

// maritacaSnapshot copies what the list adds to a frozen rate: the cached
// input price, the window in force and the conversion.
func maritacaSnapshot(p resolvedPrice, rate *store.RateSnapshot) {
	if p.Native == nil || rate == nil {
		return
	}
	rate.CacheReadPerMillion, rate.PriceWindow = p.CacheReadPerMillion, p.PriceWindow
	rate.NativeCurrency, rate.NativePerUSD = p.Native.Currency, p.Native.PerUSD
}

// maritacaSameModel says an answer's model is the requested one under
// another published ID (sabiazinho-4 for sabia-4-small), billed the same
// prices, on a rate the published list priced.
func maritacaSameModel(rate *store.RateSnapshot, model string) bool {
	return rate != nil && rate.NativeCurrency == config.MaritacaCurrency && rate.SourceURL == config.MaritacaPricesURL && config.SameMaritacaModel(rate.ModelID, model)
}

// maritacaBuiltInTools says a request turns on one of Maritaca AI's
// built-in tools (web search, code execution, Data Ocean, image
// generation): a body flag on Chat Completions or a tool type on the
// Responses API. Each use is billed apart from the tokens, which the price
// list does not value, so such a request is not valued at all.
func maritacaBuiltInTools(payload []byte) bool {
	var body map[string]json.RawMessage
	if json.Unmarshal(payload, &body) != nil {
		return false
	}
	for _, flag := range []string{"web_search", "code_execution", "data_ocean", "image_generation", "web_search_filters"} {
		if raw, ok := body[flag]; ok && string(raw) != "false" && string(raw) != "null" {
			return true
		}
	}
	var tools []struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(body["tools"], &tools)
	for _, tool := range tools {
		switch tool.Type {
		case "web_search", "code_interpreter", "data_ocean", "image_generation":
			return true
		}
	}
	return false
}
