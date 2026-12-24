package gateway

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

type catalogEstimateIndex struct {
	all                         usagerepo.EstimateScope // Direct catalog for a single connection vendor.
	providers, models, families map[string]*usagerepo.EstimateScope
	modelFamilies               map[string][]string
}

var pricingFamilySuffix = lazyregexp.New(`(?i)(-(latest|preview|experimental|[0-9]{4}-[0-9]{2}-[0-9]{2}|[0-9]{8}|[0-9]+([.][0-9]+)*[bBkK]?))+$`)

func pricingModelStem(id string) string {
	return pricingFamilySuffix.ReplaceAllString(strings.ToLower(id), "")
}

func buildCatalogEstimateIndex(snapshot catalogSnapshot) *catalogEstimateIndex {
	index := &catalogEstimateIndex{providers: make(map[string]*usagerepo.EstimateScope), models: make(map[string]*usagerepo.EstimateScope),
		families: make(map[string]*usagerepo.EstimateScope), modelFamilies: make(map[string][]string)}
	scope := func(scopes map[string]*usagerepo.EstimateScope, key string) *usagerepo.EstimateScope {
		if scopes[key] == nil {
			scopes[key] = &usagerepo.EstimateScope{}
		}
		return scopes[key]
	}
	for _, model := range snapshot.Models {
		provider, id := model.Provider, model.ID
		if snapshot.Source == "openrouter" {
			provider, _, _ = strings.Cut(strings.TrimPrefix(id, "~"), "/")
			id = strings.TrimPrefix(id, "~")
		}
		shortID := strings.TrimPrefix(id, provider+"/")
		family := strings.ToLower(strings.TrimSpace(model.priceFamily))
		if family == "" {
			family = pricingModelStem(shortID)
		}
		if family != "" && !slices.Contains(index.modelFamilies[shortID], family) {
			index.modelFamilies[shortID] = append(index.modelFamilies[shortID], family)
		}
		scopes := []*usagerepo.EstimateScope{scope(index.models, id)}
		if shortID != id {
			scopes = append(scopes, scope(index.models, shortID))
		}
		if provider != "" {
			scopes = append(scopes, scope(index.providers, provider))
		}
		if family != "" {
			scopes = append(scopes, scope(index.families, family))
		}
		if snapshot.Source == "openrouter" || snapshot.Source == "deepinfra" {
			scopes = append(scopes, &index.all)
		}
		rate := usagerepo.RateSnapshot{Currency: "USD", Unit: "per_million_text_tokens"}
		if in, out := publishedTextTokenRates(model); in != "" && !isZero(in) || out != "" && !isZero(out) {
			rate.InputPerMillion, rate.OutputPerMillion = in, out
			catalogTokenPrices(snapshot.Source, model.Pricing, &rate)
			for _, target := range scopes {
				target.AddRate(rate)
			}
		}
		for capability, profile := range mediaRates {
			if model.Mode != profile.mode {
				continue
			}
			if unit, price, ok := mediaRate(model, capability); ok && !isZero(price) {
				for _, target := range scopes {
					target.AddRate(usagerepo.RateSnapshot{Unit: unit, UnitPrice: price})
				}
			}
		}
	}
	return index
}

func enabledEstimateSources(c *config.Config, usedProviders map[string]bool) map[string]bool {
	sources := make(map[string]bool)
	if c.Features["external_model_catalog"] && c.Features["automatic_price_catalog"] {
		if c.Features["price_source_cost_map"] {
			sources["cost_map"] = true
		}
		if c.Features["price_source_modelsdev"] {
			sources["modelsdev"] = true
		}
		for _, provider := range c.Providers {
			if usedProviders != nil && !usedProviders[provider.ID] {
				continue
			}
			for _, ref := range pricingSources(c, provider) {
				sources[ref.Source] = true
			}
		}
	}
	return sources
}

func (s *Server) estimateEvidence(c *config.Config, providerID, model, capability string) usagerepo.EstimateEvidence {
	return estimateEvidenceFromFeeds(c, providerID, model, capability, s.cachedValuationFeeds(c))
}

func (s *Server) cachedValuationFeeds(c *config.Config) map[string]pricingFeed {
	sources := enabledEstimateSources(c, nil)
	s.catalogMu.Lock()
	feeds := make(map[string]pricingFeed, len(sources))
	for source := range sources {
		if snapshot, ok := s.catalogCache[source]; ok {
			feeds[source] = pricingFeed{snapshot: snapshot, stale: time.Since(snapshot.FetchedAt) >= 15*time.Minute || time.Since(snapshot.FetchedAt) < 0}
		}
	}
	s.catalogMu.Unlock()
	return feeds
}

func estimateEvidenceFromFeeds(c *config.Config, providerID, model, capability string, feeds map[string]pricingFeed) usagerepo.EstimateEvidence {
	evidence := usagerepo.EstimateEvidence{ProviderID: providerID, ModelID: model}
	var refs []priceRef
	for _, provider := range c.Providers {
		if provider.ID == providerID {
			refs = pricingSources(c, provider)
			evidence.Connection = config.QuotaConnection(provider)
			evidence.DiscountPercent, evidence.MarginPercent, evidence.MarginFixedUSD = c.CostAdjustmentsFor(providerID)
			if !tokenPricedSpeech(provider, capability) {
				evidence.MediaUnit = mediaRates[capability].unit
			}
			break
		}
	}
	enabled := enabledEstimateSources(c, nil)
	indexes := make(map[string]*catalogEstimateIndex, len(feeds))
	families := []string{}
	for source, feed := range feeds {
		if !enabled[source] || feed.err != nil {
			continue
		}
		index := feed.snapshot.estimateIndex
		if index == nil {
			index = buildCatalogEstimateIndex(feed.snapshot)
		}
		indexes[source] = index
		if scope := index.models[model]; scope != nil {
			evidence.SameModel = append(evidence.SameModel, scope)
		}
		for _, family := range index.modelFamilies[model] {
			if !slices.Contains(families, family) {
				families = append(families, family)
			}
		}
	}
	if len(families) == 0 {
		families = append(families, pricingModelStem(model))
	}
	for _, index := range indexes {
		for _, family := range families {
			if scope := index.families[family]; scope != nil {
				evidence.Family = append(evidence.Family, scope)
			}
		}
	}
	for _, ref := range refs {
		if index := indexes[ref.Source]; index != nil {
			scope := index.providers[ref.Provider]
			if ref.Direct && ref.Provider == "" {
				scope = &index.all
			}
			if scope != nil {
				evidence.Provider = append(evidence.Provider, scope)
			}
		}
	}
	return evidence
}

func catalogPriceFamily(raw json.RawMessage) string {
	var family string
	_ = json.Unmarshal(raw, &family)
	return family
}

// captureBudgetEstimate prepares only a fallback. An approval read by the
// ledger in the admission transaction always takes precedence.
func (s *Server) captureBudgetEstimate(c *config.Config, admission *store.QuotaAdmission, capability string) {
	if !admission.EnforceBudget || admission.ProfileError != "" || admission.ProviderID == "" || admission.Images != 0 || admission.ImageOutputs != 0 {
		return
	}
	feeds := s.cachedValuationFeeds(c)
	evidence := estimateEvidenceFromFeeds(c, admission.ProviderID, admission.UpstreamModel, capability, feeds)
	if admission.Unit != "" && evidence.MediaUnit == "" {
		return
	}
	rate, _, _ := resolveValuationRate(c, admission.Model, admission.ProviderID, admission.UpstreamModel, capability, feeds)

	fallback := evidence.BudgetRate(rate, admission.InputTokens, admission.Unit, admission.ServiceTier, admission.Realtime)
	fallback.Connection, fallback.Variant = admission.Connection, admission.Variant
	if fallback.Unit != "" && fallback.UnitUSD == "" || fallback.Unit == "" && (fallback.InputUSDPerMillion == "" || fallback.OutputUSDPerMillion == "") {
		return
	}
	admission.EstimatedRate = &fallback
}

func targetPriceable(c *config.Config, alias string, target config.Target, capability string, feeds map[string]pricingFeed) bool {
	capability = imagePricingCapability(capability)
	rate, _, _ := resolveValuationRate(c, alias, target.Provider, target.Model, capability, feeds)
	if rate != nil {
		return true
	}
	evidence := estimateEvidenceFromFeeds(c, target.Provider, target.Model, capability, feeds)
	prices, unitPrice, _, _ := evidence.QuoteRates(nil, "", 0, evidence.MediaUnit)
	if evidence.MediaUnit != "" {
		return unitPrice != ""
	}
	return prices.Input != "" && prices.Output != ""
}

func modelPriceRequired(w http.ResponseWriter, alias string) {
	problem(w, 422, "model_price_required", "Model alias "+strconv.Quote(alias)+" requires a price. Add the target's rate to price_book in YAML or to the console Price book.")
}

func (s *Server) admitTargetPrice(r *http.Request, alias string, target config.Target, capability string) bool {
	u := usageFor(r)
	c := s.current(r)
	var feeds map[string]pricingFeed
	if u != nil {
		feeds = u.valuationFeeds
	}
	if feeds == nil {
		feeds = s.cachedValuationFeeds(c)
	}
	if u != nil {
		u.valuationFeeds = feeds
		if u.subscription != "" || providerBatchReplay(r) {
			return true
		}
		if u.quota != nil && u.quota.reservation != nil {
			if rate := u.quota.reservation.Rate; rate != nil && rate.ProviderID == target.Provider && rate.Model == target.Model {
				return true
			}
		}
	}
	return targetPriceable(c, alias, target, capability, feeds)
}
