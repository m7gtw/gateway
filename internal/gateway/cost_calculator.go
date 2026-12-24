package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

type costEstimateRequest struct {
	Source, ModelID, Alias, ProviderID, ServiceTier                            string
	InputTokens, OutputTokens, Quantity, Unit, ExpectedBasisID, RequestsPerDay *string
}

type advisoryCostQuote struct {
	Status                    string     `json:"status"`
	Currency                  string     `json:"currency"`
	BasisID                   string     `json:"basis_id"`
	Source                    string     `json:"source"`
	RateSource                string     `json:"rate_source,omitempty"`
	ModelID                   string     `json:"model_id"`
	Alias                     string     `json:"alias,omitempty"`
	ProviderID                string     `json:"provider_id,omitempty"`
	SourceURL                 string     `json:"source_url,omitempty"`
	FetchedAt                 *time.Time `json:"fetched_at,omitempty"`
	Stale                     bool       `json:"stale"`
	Confidence                string     `json:"confidence,omitempty"`
	Unit                      string     `json:"unit"`
	InputPerMillion           string     `json:"input_per_million,omitempty"`
	OutputPerMillion          string     `json:"output_per_million,omitempty"`
	UnitPrice                 string     `json:"unit_price,omitempty"`
	InputTokens               string     `json:"input_tokens,omitempty"`
	OutputTokens              string     `json:"output_tokens,omitempty"`
	Quantity                  string     `json:"quantity,omitempty"`
	KnownSubtotalUSD          *string    `json:"known_subtotal_usd,omitempty"`
	TotalUSD                  *string    `json:"total_usd,omitempty"`
	RequestsPerDay            string     `json:"requests_per_day"`
	DailyUSD                  *string    `json:"daily_usd,omitempty"`
	ThirtyDayUSD              *string    `json:"thirty_day_usd,omitempty"`
	KnownDailySubtotalUSD     *string    `json:"known_daily_subtotal_usd,omitempty"`
	KnownThirtyDaySubtotalUSD *string    `json:"known_thirty_day_subtotal_usd,omitempty"`
	Reason                    string     `json:"reason,omitempty"`
	EstimateBasis             []string   `json:"basis,omitempty"`
	EffectiveFrom             string     `json:"effective_from,omitempty"`
	Manual                    bool       `json:"manual_fallback,omitempty"`
	Override                  bool       `json:"override,omitempty"`
	// ServiceTier is the tier the quote prices; omitted for the
	// standard tier.
	ServiceTier string   `json:"service_tier,omitempty"`
	Warnings    []string `json:"warnings"`
	Coverage    []string `json:"coverage"`
}

var estimateInteger = lazyregexp.New(`^(0|[1-9][0-9]{0,17})$`)
var estimateQuantity = lazyregexp.New(`^(0|[1-9][0-9]{0,17})(\.[0-9]{1,9})?$`)
var estimateBasis = lazyregexp.New(`^[a-f0-9]{64}$`)

func decodeCostEstimate(w http.ResponseWriter, r *http.Request) (costEstimateRequest, bool) {
	invalid := func() (costEstimateRequest, bool) {
		problem(w, 400, "invalid_request", "Invalid calculator selection or quantities")
		return costEstimateRequest{}, false
	}
	raw, ok := readAdminJSONObject(w, r, 16<<10)
	if !ok {
		return costEstimateRequest{}, false
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	input := costEstimateRequest{}
	for key, value := range fields {
		var text string
		if string(value) == "null" || json.Unmarshal(value, &text) != nil {
			return invalid()
		}
		switch key {
		case "source":
			input.Source = text
		case "model_id":
			input.ModelID = text
		case "alias":
			input.Alias = text
		case "provider_id":
			input.ProviderID = text
		case "input_tokens":
			input.InputTokens = &text
		case "output_tokens":
			input.OutputTokens = &text
		case "quantity":
			input.Quantity = &text
		case "unit":
			input.Unit = &text
		case "requests_per_day":
			input.RequestsPerDay = &text
		case "expected_basis_id":
			input.ExpectedBasisID = &text
		case "service_tier":
			// default names the standard tier; the others need their own
			// published price.
			text = config.RequestedPriceTier(text)
			if text != "default" && !config.PricedServiceTier(text) {
				return invalid()
			}
			if text != "default" {
				input.ServiceTier = text
			}
		default:
			return invalid()
		}
	}
	if len(input.ModelID) == 0 || len(input.ModelID) > 4096 || strings.TrimSpace(input.ModelID) == "" {
		return invalid()
	}
	switch input.Source {
	case "configured":
		if input.Alias == "" || input.ProviderID == "" || len(input.Alias) > 4096 || len(input.ProviderID) > 4096 {
			return invalid()
		}
	case "openrouter", "deepinfra", "cost_map", "modelsdev":
		if _, present := fields["alias"]; present {
			return invalid()
		}
		if _, present := fields["provider_id"]; present {
			return invalid()
		}
	default:
		return invalid()
	}
	if input.RequestsPerDay != nil && !estimateInteger.MatchString(*input.RequestsPerDay) {
		return invalid()
	}
	if input.ExpectedBasisID != nil && !estimateBasis.MatchString(*input.ExpectedBasisID) {
		return invalid()
	}
	if input.Quantity != nil || input.Unit != nil {
		if input.Quantity == nil || input.Unit == nil || input.InputTokens != nil || input.OutputTokens != nil || !estimateQuantity.MatchString(*input.Quantity) {
			return invalid()
		}
		switch *input.Unit {
		case "per_image", "per_character", "per_audio_second", "per_video_second":
		default:
			return invalid()
		}
	} else {
		if input.InputTokens == nil && input.OutputTokens == nil {
			return invalid()
		}
		for _, count := range []*string{input.InputTokens, input.OutputTokens} {
			if count != nil && !estimateInteger.MatchString(*count) {
				return invalid()
			}
		}
	}
	return input, true
}

func newAdvisoryQuote(input costEstimateRequest) advisoryCostQuote {
	// A quote prices one service tier: the standard one unless the
	// request names another, which then replaces the standard rates.
	coverage, tier := "published_base_rates_only", "standard_service_tier_only"
	if input.ServiceTier != "" {
		coverage, tier = "published_service_tier_rates_only", "service_tier_"+input.ServiceTier+"_only"
	}
	return advisoryCostQuote{Status: "unknown", Currency: "USD", Source: input.Source, ModelID: input.ModelID, Alias: input.Alias, ProviderID: input.ProviderID, Unit: "per_million_text_tokens", ServiceTier: input.ServiceTier, Warnings: []string{"advisory_only", "excludes_cache_and_context_tiers", tier, "excludes_image_token_and_hosted_tool_pricing", "excludes_discounts_margins_taxes_and_fees", "provider_minimums_and_rounding_excluded", "not_a_budget_reservation_or_invoice"}, Coverage: []string{coverage}}
}

// quoteServiceTier replaces a quote's standard rates with the requested
// tier's published ones, with that tier's source; a tier no source prices
// leaves the quote unknown rather than quoting the standard rate.
func quoteServiceTier(quote *advisoryCostQuote, tier string, tiers map[string]resolvedServiceTier) {
	if tier == "" || quote.Status == "unknown" || quote.Unit != "per_million_text_tokens" {
		return
	}
	priced, ok := tiers[tier]
	if !ok {
		quote.Status, quote.Reason, quote.InputPerMillion, quote.OutputPerMillion = "unknown", "service_tier_unpriced", "", ""
		return
	}
	quote.InputPerMillion, quote.OutputPerMillion = priced.InputPerMillion, priced.OutputPerMillion
	quote.RateSource, quote.SourceURL, quote.FetchedAt, quote.Stale = priced.Source, priced.SourceURL, priced.FetchedAt, priced.Stale
	quote.EffectiveFrom, quote.Manual, quote.Override = priced.EffectiveFrom, priced.Manual, priced.Override
	quote.Confidence = "single_source"
	if priced.Confidence != "" {
		quote.Confidence = priced.Confidence
	} else if priced.Manual {
		quote.Confidence = "manual"
	}
}

func quoteContextTier(quote *advisoryCostQuote, input *string, snapshot *store.RateSnapshot, reason string) {
	for i, warning := range quote.Warnings {
		if warning == "excludes_cache_and_context_tiers" {
			quote.Warnings[i] = "excludes_cache_pricing"
		}
	}
	if quote.Status == "unknown" || quote.Status == "conflict" || quote.Unit != "per_million_text_tokens" {
		return
	}
	var count int64
	if input != nil {
		count, _ = strconv.ParseInt(*input, 10, 64)
	}
	if reason == "" && !snapshot.AboveLongContext(count) {
		return
	}
	if reason == "" {
		prices, unpriced := snapshot.TokenPricesForInput(count)
		reason = unpriced
		if unpriced == "" {
			quote.Status, quote.Reason = "available", ""
			quote.InputPerMillion, quote.OutputPerMillion = prices.Input, prices.Output
			if quote.Confidence == "corroborated" {
				quote.Confidence = "single_source"
			}
			quote.Coverage = []string{"published_long_context_rates_only"}
			return
		}
	}
	quote.Status, quote.Reason = "unknown", reason
	quote.InputPerMillion, quote.OutputPerMillion = "", ""
	quote.Coverage = []string{"long_context_rates_unavailable"}
}

func (s *Server) estimateAdvisoryCost(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	c := s.current(r)
	if !c.Features["advisory_cost_calculator"] || !c.Features["external_model_catalog"] {
		problem(w, 404, "feature_disabled", "Advisory cost calculator is disabled")
		return
	}
	input, ok := decodeCostEstimate(w, r)
	if !ok {
		return
	}
	// timeout-policy:outbound the price catalog fetches; the estimate reads no database
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	quote := newAdvisoryQuote(input)
	var basisEvidence any
	var rawPricing json.RawMessage
	var configuredPrice *resolvedPrice
	var sourceErr error
	var tiers map[string]resolvedServiceTier
	var baseSource string
	if input.Source == "configured" {
		if !c.Features["automatic_price_catalog"] {
			problem(w, 404, "feature_disabled", "Configured quotes require the automatic price catalog")
			return
		}
		var model *config.Model
		var target config.Target
		for i := range c.Models {
			m := &c.Models[i]
			if m.ID != input.Alias {
				continue
			}
			for _, t := range m.Targets {
				if t.Provider == input.ProviderID && t.Model == input.ModelID {
					model = m
					target = t
					break
				}
			}
		}
		if model == nil {
			problem(w, 404, "target_not_found", "Configured model target not found")
			return
		}
		selected := *c
		chosen := *model
		chosen.Targets = []config.Target{target}
		selected.Models = []config.Model{chosen}
		selected.Providers = nil
		for _, p := range c.Providers {
			if p.ID == target.Provider {
				selected.Providers = []config.Provider{p}
				break
			}
		}
		prices := resolvePrices(&selected, s.pricingFeeds(ctx, &selected), time.Now())
		if len(prices) != 1 {
			s.fail(w, r, 503, "pricing_unavailable", "Advisory rates unavailable", errors.New("selected target did not resolve to exactly one advisory rate profile"))
			return
		}
		item := prices[0]
		configuredPrice = &item
		basisEvidence = item
		baseSource, rawPricing, tiers = item.Source, item.textPriceEvidence(), item.ServiceTiers
		if !item.Manual && !bytes.Equal(rawPricing, item.PublishedPricing) {
			basisEvidence = struct {
				Item resolvedPrice
				Rate json.RawMessage
			}{item, rawPricing}
		}
		if !item.Manual && len(item.alternateRatePricing) > 0 {
			alternate := make([]json.RawMessage, 0, len(item.alternateRatePricing))
			for _, model := range item.alternateRatePricing {
				alternate = append(alternate, model.Pricing)
			}
			basisEvidence = struct {
				Chosen    any
				Alternate []json.RawMessage
			}{basisEvidence, alternate}
		}
		quote.Status, quote.Reason, quote.RateSource = item.Status, item.Reason, item.Source
		quote.SourceURL, quote.FetchedAt, quote.Stale, quote.Confidence = item.SourceURL, item.FetchedAt, item.Stale, item.Confidence
		quote.InputPerMillion, quote.OutputPerMillion, quote.UnitPrice = item.InputPerMillion, item.OutputPerMillion, item.UnitPrice
		quote.EffectiveFrom, quote.Manual, quote.Override = item.EffectiveFrom, item.Manual, item.Override
		if capability := mediaCapability(chosen); capability != "" {
			quote.Unit = mediaRates[capability].unit
		} else if item.Unit != "" {
			quote.Unit = item.Unit
		}
		if item.Unit == store.ImageTokenUnit {
			// A quote counts one unit; a GPT Image price has four token
			// categories whose counts only the answer reports.
			quote.Status, quote.Reason, quote.Unit = "unknown", "image_token_quote_unsupported", item.Unit
		}
		if item.SourcesDisagree {
			quote.Warnings = append(quote.Warnings, "sources_disagree")
		}
	} else {
		snapshot, stale, err := s.cachedCatalog(ctx, input.Source, input.Source, "", catalogURLs[input.Source], catalogAuth{})
		if err != nil {
			sourceErr = err
			quote.Warnings = append(quote.Warnings, "catalog_unavailable")
		}
		var model *catalogModel
		for i := range snapshot.Models {
			if snapshot.Models[i].ID == input.ModelID {
				model = &snapshot.Models[i]
				break
			}
		}
		if model == nil {
			model = &catalogModel{ID: input.ModelID, Source: input.Source}
		}
		basisEvidence = model.Pricing
		baseSource, rawPricing = input.Source, model.Pricing
		quote.RateSource = input.Source
		quote.SourceURL = snapshot.SourceURL
		if !snapshot.FetchedAt.IsZero() {
			quote.FetchedAt = &snapshot.FetchedAt
		}
		quote.Stale = stale
		quote.Confidence = "single_source"
		if input.Source == "openrouter" || input.Source == "deepinfra" {
			quote.Confidence = "provider_published"
		}
		quote.Reason = "text_token_rates_unpublished"
		for capability, profile := range mediaRates {
			if input.Source == "cost_map" && model.Mode == profile.mode {
				quote.Unit = profile.unit
				quote.Reason = "media_unit_unpublished"
				if _, price, known := mediaRate(*model, capability); known {
					quote.UnitPrice = price
					quote.Status = "available"
					quote.Reason = ""
				}
				break
			}
		}
		if quote.Unit == "per_million_text_tokens" {
			quote.InputPerMillion, quote.OutputPerMillion, _ = textTokenRates(*model)
			switch {
			case quote.InputPerMillion != "" && quote.OutputPerMillion != "":
				quote.Status = "available"
				quote.Reason = ""
			case quote.InputPerMillion != "" || quote.OutputPerMillion != "":
				quote.Status = "partial"
				quote.Reason = "partial_published_rates"
			}
			if (input.Source == "cost_map" || input.Source == "modelsdev") && quote.InputPerMillion == "0" && quote.OutputPerMillion == "0" {
				quote.Status = "unknown"
				quote.Reason = "zero_rate_needs_corroboration"
				quote.InputPerMillion = ""
				quote.OutputPerMillion = ""
			}
			if input.Source == "cost_map" {
				tiers = catalogServiceTiers(*model, pricingFeed{snapshot: snapshot, stale: stale})
			}
		}
	}
	if quote.Status == "unknown" && input.Unit != nil && (quote.Unit == "per_million_text_tokens" || quote.Unit == store.ImageTokenUnit && *input.Unit == "per_image") {
		quote.Unit = *input.Unit
	}
	baseQuote := quote
	quoteServiceTier(&quote, input.ServiceTier, tiers)
	// Bind only the rate identity/provenance, never requested quantities. This is
	// content-version detection, not a signature or a financial authorization.
	basisJSON, basisErr := json.Marshal(struct {
		Rate     advisoryCostQuote `json:"rate"`
		Evidence any               `json:"evidence"`
	}{quote, basisEvidence})
	if basisErr != nil {
		s.fail(w, r, 500, "invalid_price_basis", "Cannot identify the advisory rate basis", basisErr)
		return
	}
	digest := sha256.Sum256(basisJSON)
	quote.BasisID = hex.EncodeToString(digest[:])
	if input.Quantity != nil {
		if quote.Unit == "per_million_text_tokens" {
			problem(w, 422, "unsupported_quote_profile", "This source does not publish a matching media unit")
			return
		}
		if quote.Unit != *input.Unit {
			problem(w, 422, "unit_mismatch", "Requested unit does not match the published rate")
			return
		}
	} else if quote.Unit != "per_million_text_tokens" {
		problem(w, 422, "unit_mismatch", "This model requires its published media unit")
		return
	}
	if input.ServiceTier != "" && quote.Unit != "per_million_text_tokens" {
		problem(w, 422, "unsupported_quote_profile", "Service tiers price text tokens only")
		return
	}
	var snapshot store.RateSnapshot
	var contextReason string
	if configuredPrice != nil {
		contextReason = configuredPrice.applyTextPriceEvidence(&snapshot)
	} else {
		contextReason = catalogTextPrices(baseSource, rawPricing, &snapshot)
	}
	baseSnapshot := snapshot
	if tier, ok := tiers[input.ServiceTier]; ok {
		if tier.LongContext != nil {
			snapshot.LongContext = tier.LongContext
		} else if snapshot.LongContext != nil {
			snapshot.LongContext = &store.RateSnapshotLongTier{ThresholdTokens: snapshot.LongContext.ThresholdTokens}
		}
	}
	quoteContextTier(&quote, input.InputTokens, &snapshot, contextReason)
	if quote.Status != "available" && quote.Unit != store.ImageTokenUnit {
		baseSnapshot.Unit, baseSnapshot.Currency = baseQuote.Unit, "USD"
		baseSnapshot.InputPerMillion, baseSnapshot.OutputPerMillion = baseQuote.InputPerMillion, baseQuote.OutputPerMillion
		baseSnapshot.ServiceTiers = snapshotServiceTiers(tiers)
		baseSnapshot.UnitPrice = baseQuote.UnitPrice
		count := int64(0)
		if input.InputTokens != nil {
			count, _ = strconv.ParseInt(*input.InputTokens, 10, 64)
		}
		evidence := s.estimateEvidence(c, input.ProviderID, input.ModelID, "")
		prices, unitPrice, reason, basis := evidence.QuoteRates(&baseSnapshot, input.ServiceTier, count, quote.Unit)
		if unitPrice != "" || prices.Input != "" && prices.Output != "" {
			quote.InputPerMillion, quote.OutputPerMillion, quote.UnitPrice = prices.Input, prices.Output, unitPrice
			quote.Status, quote.Reason, quote.EstimateBasis = "estimated", reason, basis
			quote.Coverage = []string{"conservative_rate_estimate"}
			estimateJSON, err := json.Marshal([]any{quote.BasisID, quote.Unit, prices, unitPrice, basis})
			if err != nil {
				s.fail(w, r, 500, "invalid_price_basis", "Cannot identify the advisory rate basis", err)
				return
			}
			hash := sha256.Sum256(estimateJSON)
			quote.BasisID = hex.EncodeToString(hash[:])
		}

	}
	if sourceErr != nil && quote.Status == "unknown" {
		s.fail(w, r, http.StatusServiceUnavailable, "pricing_unavailable", "Advisory rates unavailable", sourceErr)
		return
	}
	if input.ExpectedBasisID != nil && *input.ExpectedBasisID != quote.BasisID {
		problem(w, 409, "price_basis_changed", "The reference rate changed; review a new quote")
		return
	}
	calculateAdvisoryQuote(&quote, input)
	if quote.Stale {
		quote.Warnings = append(quote.Warnings, "stale_reference_rate")
	}
	corekit.WriteManagedJSON(w, 200, quote)
}
