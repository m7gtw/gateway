package gateway

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

type resolvedPrice struct {
	Alias            string     `json:"alias"`
	ProviderID       string     `json:"provider_id"`
	ModelID          string     `json:"model_id"`
	Status           string     `json:"status"`
	Source           string     `json:"source,omitempty"`
	SourceURL        string     `json:"source_url,omitempty"`
	FetchedAt        *time.Time `json:"fetched_at,omitempty"`
	Stale            bool       `json:"stale"`
	InputPerMillion  string     `json:"input_per_million,omitempty"`
	OutputPerMillion string     `json:"output_per_million,omitempty"`
	// Unit and UnitPrice price a media alias: USD per image,
	// per character spoken or per second transcribed.
	Unit      string `json:"unit,omitempty"`
	UnitPrice string `json:"unit_price,omitempty"`
	// ImageTokens prices a GPT Image alias by token, when Unit
	// is per_million_image_tokens; the text rates above then stay empty, so
	// nothing that reads text rates (cost routing, /v1/model/info) mistakes
	// them for a chat price.
	ImageTokens       *imageTokenPrices `json:"image_tokens,omitempty"`
	ContextLength     *int              `json:"context_length,omitempty"`
	Parameters        []string          `json:"parameters,omitempty"`
	Metadata          json.RawMessage   `json:"metadata,omitempty"`
	MetadataSource    string            `json:"metadata_source,omitempty"`
	MetadataSourceURL string            `json:"metadata_source_url,omitempty"`
	MetadataFetchedAt *time.Time        `json:"metadata_fetched_at,omitempty"`
	MetadataStale     bool              `json:"metadata_stale,omitempty"`
	PublishedPricing  json.RawMessage   `json:"published_pricing,omitempty"`
	ratePricing       json.RawMessage
	Reason            string `json:"reason,omitempty"`
	// Manual says the manual price book supplied the price, which wins
	// over every automatic price; the JSON name is the
	// older one, kept for API clients. Override says an automatic price
	// was available and the manual entry replaced it.
	Manual        bool   `json:"manual_fallback"`
	Override      bool   `json:"override,omitempty"`
	EffectiveFrom string `json:"effective_from,omitempty"`
	// Confidence records the rule that selected the rate; Votes
	// lists every catalog that priced the target, agreeing or not.
	Confidence string      `json:"confidence,omitempty"`
	Votes      []priceVote `json:"votes,omitempty"`
	// SourcesDisagree also records disagreement when an override supplies the rate.
	SourcesDisagree bool `json:"sources_disagree,omitempty"`
	// ServiceTiers are the prices of the service tiers an answer may
	// report, each with its own source: the cost map entry that
	// priced the standard rate, or the manual price book, which wins for
	// every tier it names.
	ServiceTiers map[string]resolvedServiceTier `json:"service_tiers,omitempty"`
	// unreadableTiers are tiers the winning catalog publishes in a shape
	// the reader cannot price; only a manual tier price prices them.
	unreadableTiers map[string]bool
	// CacheReadPerMillion, PriceWindow and Native come from a provider's
	// own price list (Maritaca AI): the cached-input price, the
	// time-of-day window in force ("night") and the prices in the currency
	// the provider publishes, with the rate they were converted at.
	CacheReadPerMillion string        `json:"cache_read_per_million,omitempty"`
	PriceWindow         string        `json:"price_window,omitempty"`
	Native              *nativePrices `json:"native_prices,omitempty"`
	// inputModalities is what the catalogs that list the target name as
	// its input (text, image, audio, file), for modality routing;
	// modalitiesListed says a catalog that enumerates input modalities
	// listed it, so a kind missing from inputModalities is ruled out.
	inputModalities  []string
	modalitiesListed bool
	// Other community billing evidence, used only when the base price mixes votes.
	alternateRatePricing []catalogModel
}

// addModalities records what one catalog lists as the target's input. The
// cost map's list is derived from flags whose absence says nothing, so only
// what it names counts.
func (r *resolvedPrice) addModalities(source string, listed []string) {
	if len(listed) == 0 {
		return
	}
	for _, v := range listed {
		v = strings.ToLower(v)
		if v == "pdf" {
			v = "file"
		}
		if slices.Contains(config.InputModalities, v) && !slices.Contains(r.inputModalities, v) {
			r.inputModalities = append(r.inputModalities, v)
		}
	}
	if source != "cost_map" {
		r.modalitiesListed = true
	}
}

type pricingFeed struct {
	snapshot catalogSnapshot
	stale    bool
	err      error
}

// Pricing is advisory and evaluated per target, never by public alias alone.
func (s *Server) adminPricing(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	c := s.current(r)
	if !c.Features["automatic_price_catalog"] {
		problem(w, 404, "feature_disabled", "Automatic price catalog is disabled")
		return
	}
	// timeout-policy:outbound the public pricing catalogs the page compares (each fetch bounded at 5 s by cachedCatalog)
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	items := resolvePrices(c, s.pricingFeeds(ctx, c), time.Now())
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	out := map[string]any{"generated_at": time.Now().UTC(), "currency": "USD", "unit": "per_million_text_tokens", "items": items}
	// What valued usage applies on top of these rates.
	if c := s.current(r); c.Features["cost_adjustments"] {
		out["adjustments"] = c.CostAdjustments
	}
	_ = json.NewEncoder(w).Encode(out)
}

// pricingFeeds reads every public catalog the providers need, through the
// catalog cache, in parallel.
func (s *Server) pricingFeeds(ctx context.Context, c *config.Config) map[string]pricingFeed {
	needed := map[string]bool{}
	for _, p := range c.Providers {
		for _, ref := range pricingSources(c, p) {
			needed[ref.Source] = true
		}
	}
	feeds := map[string]pricingFeed{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for source := range needed {
		wg.Add(1)
		go func(source string) {
			defer corekit.RecoverWorker(s.log, "pricingFeeds")
			defer wg.Done()
			snapshot, stale, err := s.cachedCatalog(ctx, source, source, "", catalogURLs[source], catalogAuth{})
			if err != nil && ctx.Err() == nil {
				s.log.WarnContext(ctx, "pricing_catalog_unavailable", "source", source, "error", upstreamCause(err))
			}
			mu.Lock()
			feeds[source] = pricingFeed{snapshot, stale, err}
			mu.Unlock()
		}(source)
	}
	wg.Wait()
	return feeds
}

func resolvePrices(c *config.Config, feeds map[string]pricingFeed, now time.Time) []resolvedPrice {
	items := []resolvedPrice{}
	providers := map[string]config.Provider{}
	for _, p := range c.Providers {
		providers[p.ID] = p
	}
	for _, alias := range c.Models {
		for _, target := range alias.Targets {
			item := resolvedPrice{Alias: alias.ID, ProviderID: target.Provider, ModelID: target.Model, Status: "unknown", Reason: "no_verified_catalog_source"}
			provider := providers[target.Provider]
			refs := pricingSources(c, provider)
			if provider.AuthType() == "none" {
				item.Reason = "self_hosted_no_published_price"
			}
			type sourced struct {
				vote  priceVote
				feed  pricingFeed
				model catalogModel
			}
			// A media alias is priced per image, character or second, from the
			// catalogs that publish those units.
			if capability := mediaCapability(alias); capability != "" && !tokenPricedSpeech(provider, capability) {
				items = append(items, resolveMediaPrice(c, item, capability, refs, feeds, now))
				continue
			}
			found := []sourced{}
			listed := false
			for _, ref := range refs {
				feed, exists := feeds[ref.Source]
				if !exists || feed.err != nil {
					continue
				}
				model, ok := findCatalogModel(feed.snapshot, ref, target.Model)
				if !ok {
					continue
				}
				listed = true
				item.addModalities(ref.Source, model.InputModalities)
				// Metadata comes from the first catalog that lists the model.
				if item.MetadataSource == "" && (model.ContextLength != nil || len(model.Parameters) > 0 || len(model.Metadata) > 0 || len(model.Pricing) > 0) {
					item.ContextLength, item.Parameters, item.Metadata, item.PublishedPricing = model.ContextLength, model.Parameters, model.Metadata, model.Pricing
					item.MetadataSource, item.MetadataSourceURL, item.MetadataFetchedAt, item.MetadataStale = ref.Source, feed.snapshot.SourceURL, &feed.snapshot.FetchedAt, feed.stale
				}
				if input, output := publishedTextTokenRates(model); input != "" || output != "" {
					found = append(found, sourced{vote: priceVote{Source: ref.Source, Provider: ref.Provider, InputPerMillion: input, OutputPerMillion: output, Direct: ref.Direct}, feed: feed, model: model})
				}
			}
			switch {
			case len(refs) > 0 && len(found) == 0 && listed:
				item.Reason = "text_token_rates_unpublished"
			case len(refs) > 0 && len(found) == 0:
				item.Reason = "model_not_published"
				for _, ref := range refs {
					if f, ok := feeds[ref.Source]; !ok || f.err != nil {
						item.Reason = "catalog_unavailable"
					}
				}
			}
			if len(found) > 0 {
				votes := make([]priceVote, len(found))
				for i, f := range found {
					votes[i] = f.vote
				}
				item.Votes = votes
				decision := decideVotes(votes)
				switch {
				case decision.confidence == "":
					item.Reason = "zero_rate_needs_corroboration"
				case decision.input == "" || decision.output == "":
					item.Reason = "text_token_rates_unpublished"
				default:
					winner := decision.vote
					item.SourcesDisagree = decision.confidence == higherOfDisagreeing
					var chosen sourced
					for _, f := range found {
						if f.vote == winner {
							chosen = f
							item.Source, item.SourceURL, item.FetchedAt, item.Stale = winner.Source, f.feed.snapshot.SourceURL, &f.feed.snapshot.FetchedAt, f.feed.stale
							item.ratePricing = f.model.Pricing
							if winner.Source == "cost_map" && !winner.Direct {
								item.ServiceTiers = catalogServiceTiers(f.model, f.feed)
								_, item.unreadableTiers = costMapServiceTiers(f.model.Pricing)
							}
						} else if !winner.Direct && !f.vote.Direct {
							item.alternateRatePricing = append(item.alternateRatePricing, f.model)
						}
					}
					if len(item.alternateRatePricing) > 0 {
						item.ServiceTiers = disagreeingServiceTiers(chosen.model, chosen.feed, item.ServiceTiers, item.alternateRatePricing, feeds)
					}
					item.InputPerMillion, item.OutputPerMillion, item.Status, item.Reason, item.Confidence = decision.input, decision.output, "available", "", decision.confidence
				}
			}
			// A provider that documents its API as free has no catalog to read
			// a rate from; its own page is the published price.
			if item.Status == "unknown" {
				if preset, ok := connectionPreset(provider); ok && preset.FreeSource != "" {
					item.InputPerMillion, item.OutputPerMillion, item.Status, item.Reason = "0", "0", "available", ""
					item.Source, item.SourceURL, item.Confidence = "provider_docs", preset.FreeSource, "provider_published"
				}
			}
			// Maritaca AI publishes its prices on its own pages, in BRL.
			maritacaPrice(c, provider, &item, now)
			// Catalog_review: only an approved archive rate replaces the
			// catalogs' vote.
			if catalogReviewOn(c) {
				approvedCatalogRate(c, &item, now)
			}
			// An explicit manual entry wins over every automatic price:
			// the catalogs, an approved archive rate and
			// a documented free tier. A media unit price never
			// prices text.
			if manual, ok := effectiveManualPrice(c, target.Provider, target.Model, "", now); ok {
				item.Override = item.Status == "available" && !item.Stale
				item.InputPerMillion, item.OutputPerMillion, item.Status, item.Reason = manual.InputPerMillion, manual.OutputPerMillion, "available", ""
				item.Source, item.SourceURL, item.Manual, item.EffectiveFrom = "manual", manual.SourceURL, true, manual.EffectiveFrom
				item.FetchedAt, item.Stale, item.Confidence = nil, false, "manual"
				// A manual entry is the whole price, in USD.
				item.CacheReadPerMillion, item.PriceWindow, item.Native = "", "", nil
				if item.SourcesDisagree {
					item.ServiceTiers, item.unreadableTiers = nil, nil
				}
			}
			if item.Status == "available" {
				manualServiceTiers(&item, c, target.Provider, target.Model, now)
			}
			items = append(items, item)
		}
	}
	return items
}

// mediaRates are the cost map fields that price media, by capability:
// the catalog mode, the price field and the unit it is in.
var mediaRates = map[string]struct {
	mode   string
	fields []string
	unit   string
}{
	"images":               {"image_generation", []string{"output_cost_per_image"}, "per_image"},
	"audio_speech":         {"audio_speech", []string{"input_cost_per_character"}, "per_character"},
	"audio_transcriptions": {"audio_transcription", []string{"input_cost_per_second"}, "per_audio_second"},
	// The cost map names the video field two ways (gen4_turbo uses the longer).
	"video": {"video_generation", []string{"output_cost_per_second", "output_cost_per_video_per_second"}, "per_video_second"},
}

// tokenPricedSpeech says a speech target is billed by the tokens its answer
// reports, not by the characters of its request: Gemini text to speech.
// Its price is the model's text rates, input and output.
func tokenPricedSpeech(p config.Provider, capability string) bool {
	return capability == "audio_speech" && p.Protocol == "gemini"
}

// mediaCapability is the media capability an alias serves alone, if any.
func mediaCapability(m config.Model) string {
	// An Images alias may serve generations and edits: both are
	// priced as the model's image generation.
	if len(m.Capabilities) == 2 && m.Supports("images") && m.Supports("image_edits") || len(m.Capabilities) == 1 && m.Supports("image_edits") {
		return "images"
	}
	if len(m.Capabilities) == 1 {
		if _, ok := mediaRates[m.Capabilities[0]]; ok {
			return m.Capabilities[0]
		}
	}
	return ""
}

// mediaRate reads a media unit price from a catalog model.
func mediaRate(model catalogModel, capability string) (unit, price string, ok bool) {
	rate, known := mediaRates[capability]
	if !known || model.Source != "cost_map" || model.Mode != rate.mode {
		return "", "", false
	}
	var pricing map[string]json.RawMessage
	if json.Unmarshal(model.Pricing, &pricing) != nil {
		return "", "", false
	}
	for _, field := range rate.fields {
		if price, ok = normalizedRate(pricing[field], 1); ok {
			return rate.unit, price, true
		}
	}
	return "", "", false
}

// effectiveManualPrice is the manual price book entry in force for one exact
// provider and model in one unit ("" for text rates), when
// manual_price_catalog is on. Validation keeps one entry per provider and
// model, so there is at most one.
func effectiveManualPrice(c *config.Config, providerID, modelID, unit string, now time.Time) (config.ManualPrice, bool) {
	if !c.Features["manual_price_catalog"] {
		return config.ManualPrice{}, false
	}
	for _, manual := range c.PriceBook {
		effective, err := time.Parse(time.RFC3339, manual.EffectiveFrom)
		if manual.ProviderID == providerID && manual.ModelID == modelID && manual.Unit == unit && err == nil && !effective.After(now) {
			return manual, true
		}
	}
	return config.ManualPrice{}, false
}

// resolveMediaPrice prices one media target from the first catalog that
// publishes its unit. A manual entry in the same unit wins over
// it, and prices a model no catalog prices in that
// unit, such as a Replicate image model.
func resolveMediaPrice(c *config.Config, item resolvedPrice, capability string, refs []priceRef, feeds map[string]pricingFeed, now time.Time) resolvedPrice {
	item = resolveCatalogMediaPrice(c, item, capability, refs, feeds)
	manual, ok := effectiveManualPrice(c, item.ProviderID, item.ModelID, mediaRates[capability].unit, now)
	if !ok {
		return item
	}
	item.Override = item.Status == "available" && !item.Stale
	// A catalog's token prices for an image model are not the manual unit.
	item.Unit, item.UnitPrice, item.ImageTokens, item.Status, item.Reason = manual.Unit, manual.UnitPrice, nil, "available", ""
	item.Source, item.SourceURL, item.Manual, item.EffectiveFrom = "manual", manual.SourceURL, true, manual.EffectiveFrom
	item.FetchedAt, item.Stale, item.Confidence = nil, false, "manual"
	return item
}

// resolveCatalogMediaPrice prices one media target from the first catalog
// that publishes its unit.
func resolveCatalogMediaPrice(c *config.Config, item resolvedPrice, capability string, refs []priceRef, feeds map[string]pricingFeed) resolvedPrice {
	listed := false
	for _, ref := range refs {
		feed, exists := feeds[ref.Source]
		if !exists || feed.err != nil {
			continue
		}
		model, ok := findCatalogModel(feed.snapshot, ref, item.ModelID)
		if !ok {
			continue
		}
		listed = true
		if unit, price, ok := mediaRate(model, capability); ok {
			item.Unit, item.UnitPrice, item.Status, item.Reason, item.Confidence = unit, price, "available", "", "single_source"
			item.Source, item.SourceURL, item.FetchedAt, item.Stale = ref.Source, feed.snapshot.SourceURL, &feed.snapshot.FetchedAt, feed.stale
			item.PublishedPricing = model.Pricing
			return item
		}
		// A GPT Image model is priced per token, by category.
		if capability == "images" && c.Features["image_token_pricing"] {
			if prices, ok := imageTokenRate(model); ok {
				item.Unit, item.ImageTokens, item.Status, item.Reason, item.Confidence = store.ImageTokenUnit, prices, "available", "", "single_source"
				item.Source, item.SourceURL, item.FetchedAt, item.Stale = ref.Source, feed.snapshot.SourceURL, &feed.snapshot.FetchedAt, feed.stale
				item.PublishedPricing = model.Pricing
				return item
			}
		}
	}
	switch {
	case listed:
		item.Reason = "media_unit_unpublished"
	case len(refs) > 0:
		item.Reason = "model_not_published"
		for _, ref := range refs {
			if f, ok := feeds[ref.Source]; !ok || f.err != nil {
				item.Reason = "catalog_unavailable"
			}
		}
	}
	return item
}

// imageTokenPrices are a GPT Image model's prices in USD per million
// tokens: text and image input, image output and, when the
// catalog publishes it, text output.
type imageTokenPrices struct {
	TextInputPerMillion   string `json:"text_input_per_million"`
	TextOutputPerMillion  string `json:"text_output_per_million,omitempty"`
	ImageInputPerMillion  string `json:"image_input_per_million"`
	ImageOutputPerMillion string `json:"image_output_per_million"`
}

// imageTokenRate reads a cost map image model priced per token:
// input_cost_per_token, input_cost_per_image_token and
// output_cost_per_image_token, all required, and output_cost_per_token when
// present. A context-tiered price is another profile and is not read.
func imageTokenRate(model catalogModel) (*imageTokenPrices, bool) {
	if model.Source != "cost_map" || model.Mode != "image_generation" || valuationTieredPrice(model.Pricing) {
		return nil, false
	}
	var pricing map[string]json.RawMessage
	if json.Unmarshal(model.Pricing, &pricing) != nil {
		return nil, false
	}
	textIn, okText := normalizedRate(pricing["input_cost_per_token"], 1000000)
	imageIn, okImageIn := normalizedRate(pricing["input_cost_per_image_token"], 1000000)
	imageOut, okImageOut := normalizedRate(pricing["output_cost_per_image_token"], 1000000)
	if !okText || !okImageIn || !okImageOut {
		return nil, false
	}
	prices := &imageTokenPrices{TextInputPerMillion: textIn, ImageInputPerMillion: imageIn, ImageOutputPerMillion: imageOut}
	if raw, has := pricing["output_cost_per_token"]; has {
		textOut, ok := normalizedRate(raw, 1000000)
		if !ok {
			return nil, false
		}
		prices.TextOutputPerMillion = textOut
	}
	return prices, true
}

var publishedDecimal = lazyregexp.New(`^[0-9]+(?:\.[0-9]+)?(?:[eE][+-]?[0-9]{1,3})?$`)

// Use rational arithmetic to avoid floating point currency drift and reject sentinels (-1).
func normalizedRate(raw json.RawMessage, multiplier int64) (string, bool) {
	value := strings.TrimSpace(string(raw))
	if len(value) > 0 && value[0] == '"' {
		if json.Unmarshal(raw, &value) != nil {
			return "", false
		}
	}
	if len(value) == 0 || len(value) > 80 || !publishedDecimal.MatchString(value) {
		return "", false
	}
	rate, ok := new(big.Rat).SetString(value)
	if !ok || rate.Sign() < 0 {
		return "", false
	}
	rate.Mul(rate, big.NewRat(multiplier, 1))
	// 18 decimal places preserves published precision without scientific notation.
	result := strings.TrimRight(strings.TrimRight(rate.FloatString(18), "0"), ".")
	if result == "" {
		result = "0"
	}
	rounded, ok := new(big.Rat).SetString(result)
	if !ok || rounded.Cmp(rate) != 0 {
		return "", false
	}
	return result, true
}

func textTokenRates(model catalogModel) (string, string, bool) {
	input, output := publishedTextTokenRates(model)
	return input, output, input != "" && output != ""
}

// publishedTextTokenRates preserves a published direction when the catalog
// omits the other. An invalid price field invalidates the row.
func publishedTextTokenRates(model catalogModel) (string, string) {
	var pricing map[string]json.RawMessage
	if json.Unmarshal(model.Pricing, &pricing) != nil {
		return "", ""
	}
	inputField, outputField, multiplier := "", "", int64(1000000)
	switch model.Source {
	case "deepinfra":
		if model.Mode != "text-generation" {
			return "", ""
		}
		var kind string
		_ = json.Unmarshal(pricing["type"], &kind)
		if kind != "tokens" {
			return "", ""
		}
		inputField, outputField, multiplier = "cents_per_input_token", "cents_per_output_token", 10000
	case "openrouter":
		if len(model.OutputModalities) > 0 {
			text := false
			for _, modality := range model.OutputModalities {
				// Decision models (System One) are billed per input and
				// output token like text, with output usually free.
				if modality == "text" || modality == "decisions" {
					text = true
				}
			}
			if !text {
				return "", ""
			}
		}
		inputField, outputField = "prompt", "completion"
	case "cost_map":
		if model.Mode == "embedding" {
			// Embeddings bill input only; the cost map often omits the output
			// rate, which is zero, not unknown.
			input, ok := normalizedRate(pricing["input_cost_per_token"], multiplier)
			if !ok {
				return "", ""
			}
			output := "0"
			if raw, has := pricing["output_cost_per_token"]; has {
				var okOutput bool
				if output, okOutput = normalizedRate(raw, multiplier); !okOutput {
					return "", ""
				}
			}
			return input, output
		}
		if model.Mode != "chat" && model.Mode != "responses" && model.Mode != "completion" {
			return "", ""
		}
		inputField, outputField = "input_cost_per_token", "output_cost_per_token"
	case "modelsdev":
		text := false
		for _, modality := range model.OutputModalities {
			text = text || modality == "text"
		}
		if !text {
			return "", ""
		}
		// Already USD per million tokens.
		inputField, outputField, multiplier = "input", "output", 1
	default:
		return "", ""
	}
	input, okInput := normalizedRate(pricing[inputField], multiplier)
	output, okOutput := normalizedRate(pricing[outputField], multiplier)
	missing := func(field string) bool {
		raw := string(pricing[field])
		return raw == "" || raw == "null"
	}
	if !okInput && !missing(inputField) || !okOutput && !missing(outputField) {
		return "", ""
	}
	return input, output
}
