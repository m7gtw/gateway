package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"sort"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

const registryWorkloadMethod = "Same workload per original public offer with published context tiers; exact native USD per request, day and thirty days; complete compatible rows rank cheapest per request, partial or uncertain profiles never rank; excludes cache, nonstandard service tiers, tools, discounts, minimums, rounding, taxes and fees"
const registryWorkloadProfileVersion = "public-base-workload-v1"

type registryWorkloadScope struct {
	AllModels bool     `json:"all_models"`
	Models    []string `json:"models"`
}
type registryWorkloadCoverage struct {
	SourceModels   int `json:"source_models"`
	SourceOffers   int `json:"source_offers"`
	ProfileModels  int `json:"profile_models"`
	ProfileOffers  int `json:"profile_offers"`
	ExcludedModels int `json:"excluded_models"`
	ExcludedOffers int `json:"excluded_offers"`
}
type registryWorkloadRow struct {
	ModelGroupID         string            `json:"model_group_id"`
	ModelID              string            `json:"model_id"`
	Mode                 string            `json:"mode,omitempty"`
	OfferID              string            `json:"offer_id"`
	Provider             string            `json:"provider"`
	Compatibility        string            `json:"compatibility"`
	CompatibilityReasons []string          `json:"compatibility_reasons"`
	Quote                advisoryCostQuote `json:"quote"`
	Rank                 *int              `json:"rank,omitempty"`
}
type registryWorkloadComparison struct {
	Sources                  []registrySource         `json:"sources"`
	Method                   string                   `json:"method"`
	Warnings                 []string                 `json:"warnings"`
	GeneralBenchmarksEnabled bool                     `json:"general_benchmarks_enabled"`
	DocsEnabled              bool                     `json:"docs_enabled"`
	DocsURL                  string                   `json:"docs_site_url"`
	HubEnabled               bool                     `json:"hub_enabled"`
	LifecycleEnabled         bool                     `json:"lifecycle_enabled"`
	HistoryEnabled           bool                     `json:"history_enabled"`
	RSSEnabled               bool                     `json:"rss_enabled"`
	CodingBenchmarksEnabled  bool                     `json:"coding_benchmarks_enabled"`
	ValueBenchmarksEnabled   bool                     `json:"value_benchmarks_enabled"`
	CostComparisonEnabled    bool                     `json:"cost_comparison_enabled"`
	BasisID                  string                   `json:"basis_id"`
	Scope                    registryWorkloadScope    `json:"scope"`
	Coverage                 registryWorkloadCoverage `json:"coverage"`
	Workload                 registryAppliedWorkload  `json:"workload"`
	Total                    int                      `json:"total"`
	Limit                    int                      `json:"limit"`
	Offset                   int                      `json:"offset"`
	Rows                     []registryWorkloadRow    `json:"rows"`
}

var errWorkloadBasisChanged = errors.New("workload basis changed")
var errWorkloadModelMissing = errors.New("selected workload model missing")

func registryWorkloadDigest(value any) string {
	raw, _ := json.Marshal(value)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func workloadPriceSource(snapshot registryResearchSnapshot) registrySource {
	for _, source := range snapshot.Sources {
		if source.Source == "cost_map" {
			return source
		}
	}
	return registrySource{}
}
func registryWorkloadBasis(snapshot registryResearchSnapshot, input registryWorkloadRequest, unit string) string {
	return registryWorkloadDigest(struct {
		Version, SourceHash, Unit string
		Scope                     registryWorkloadScope
	}{registryWorkloadProfileVersion, workloadPriceSource(snapshot).DataSHA256, unit, registryWorkloadScope{input.AllModels, append([]string{}, input.Models...)}})
}
func registryWorkloadQuote(offer registryOffer, rate registryWorkloadRate, source registrySource, input costEstimateRequest, workload registryAppliedWorkload, compatibility string) advisoryCostQuote {
	q := newAdvisoryQuote(costEstimateRequest{Source: "cost_map", ModelID: offer.ID, ProviderID: offer.Provider})
	q.RateSource = "cost_map"
	q.SourceURL = source.SourceURL
	stamp := source.FetchedAt
	q.FetchedAt = &stamp
	q.Stale = source.Stale
	q.Confidence = "single_source"
	q.Unit = workload.Unit
	q.InputPerMillion = rate.Input
	q.OutputPerMillion = rate.Output
	q.UnitPrice = rate.UnitPrice
	q.Reason = "base_rates_unpublished"
	if rate.HasRate {
		q.Status = "partial"
		if workload.Unit != "per_million_text_tokens" || rate.Input != "" && rate.Output != "" {
			q.Status = "available"
		}
	}
	if workload.Unit == "per_million_text_tokens" && rate.HasRate && (rate.Input == "" || rate.Input == "0") && (rate.Output == "" || rate.Output == "0") {
		q.Status = "unknown"
		q.Reason = "zero_rate_needs_corroboration"
	}
	if rate.Conflict {
		q.Status = "conflict"
		q.Reason = "conflicting_published_unit_rates"
	}
	if compatibility == "not_applicable" || compatibility == "incompatible" {
		q.Status = "unknown"
		q.Reason = "workload_" + compatibility
	}
	q.BasisID = registryWorkloadDigest(struct {
		Version, SourceHash, Unit, OfferID, Provider, Mode string
		Rate                                               registryWorkloadRate
		Limits                                             map[string]int64
	}{registryWorkloadProfileVersion, source.DataSHA256, workload.Unit, offer.ID, offer.Provider, offer.Mode, rate, offer.Limits})
	if workload.Unit == "per_million_text_tokens" {
		snapshot := store.RateSnapshot{LongContext: offer.longContext}
		reason := ""
		if offer.contextUnresolved {
			reason = "tiered_rate_unresolved"
		}
		quoteContextTier(&q, input.InputTokens, &snapshot, reason)
	}
	calculateAdvisoryQuote(&q, input)
	if q.Stale {
		q.Warnings = append(q.Warnings, "stale_reference_rate")
	}
	if compatibility == "unknown" {
		q.Warnings = append(q.Warnings, "published_workload_limits_unknown")
	}
	return q
}
func registryWorkloadRowClass(row registryWorkloadRow) int {
	if row.Compatibility == "compatible" && row.Quote.Status == "available" && row.Quote.TotalUSD != nil {
		return 0
	}
	if row.Compatibility == "unknown" && row.Quote.Status == "available" && row.Quote.TotalUSD != nil {
		return 1
	}
	if row.Compatibility == "incompatible" {
		return 4
	}
	if row.Compatibility == "not_applicable" {
		return 5
	}
	if row.Quote.Status == "partial" {
		return 2
	}
	return 3
}
func registryWorkloadLess(a, b registryWorkloadRow) bool {
	left, right := registryWorkloadRowClass(a), registryWorkloadRowClass(b)
	if left != right {
		return left < right
	}
	if left < 2 {
		aPrice, _ := new(big.Rat).SetString(*a.Quote.TotalUSD)
		bPrice, _ := new(big.Rat).SetString(*b.Quote.TotalUSD)
		if cmp := aPrice.Cmp(bPrice); cmp != 0 {
			return cmp < 0
		}
	}
	if a.ModelGroupID != b.ModelGroupID {
		return a.ModelGroupID < b.ModelGroupID
	}
	if a.Provider != b.Provider {
		return a.Provider < b.Provider
	}
	return a.OfferID < b.OfferID
}
func calculateRegistryWorkload(ctx context.Context, snapshot registryResearchSnapshot, input registryWorkloadRequest) (registryWorkloadComparison, error) {
	if e := ctx.Err(); e != nil {
		return registryWorkloadComparison{}, e
	}
	workload := appliedRegistryWorkload(input.Estimate)
	out := registryWorkloadComparison{Sources: append([]registrySource{}, snapshot.Sources...), Method: registryWorkloadMethod, Warnings: append([]string{}, snapshot.Warnings...), CostComparisonEnabled: true, Scope: registryWorkloadScope{input.AllModels, append([]string{}, input.Models...)}, Workload: workload, Limit: input.Limit, Offset: input.Offset, Rows: []registryWorkloadRow{}}
	out.BasisID = registryWorkloadBasis(snapshot, input, workload.Unit)
	if input.Estimate.ExpectedBasisID != nil && *input.Estimate.ExpectedBasisID != out.BasisID {
		return out, errWorkloadBasisChanged
	}
	selected := map[string]bool{}
	for _, id := range input.Models {
		selected[id] = false
	}
	source := workloadPriceSource(snapshot)
	out.Coverage.SourceModels = len(snapshot.Models)
	for _, model := range snapshot.Models {
		profileModel := false
		_, chosen := selected[model.ID]
		if chosen {
			selected[model.ID] = true
		}
		for _, offer := range model.Offers {
			if e := ctx.Err(); e != nil {
				return out, e
			}
			out.Coverage.SourceOffers++
			rate := registryWorkloadRates(offer, workload.Unit)
			profile := rate.Applicable && rate.HasRate
			if profile {
				profileModel = true
				out.Coverage.ProfileOffers++
			}
			if input.AllModels && !profile || !input.AllModels && !chosen {
				continue
			}
			compatibility, reasons := registryWorkloadCompatibility(offer, rate, workload)
			out.Rows = append(out.Rows, registryWorkloadRow{ModelGroupID: model.ID, ModelID: model.ModelID, Mode: model.Mode, OfferID: offer.ID, Provider: offer.Provider, Compatibility: compatibility, CompatibilityReasons: reasons, Quote: registryWorkloadQuote(offer, rate, source, input.Estimate, workload, compatibility)})
		}
		if profileModel {
			out.Coverage.ProfileModels++
		}
	}
	for _, found := range selected {
		if !found {
			return out, errWorkloadModelMissing
		}
	}
	out.Coverage.ExcludedModels = out.Coverage.SourceModels - out.Coverage.ProfileModels
	out.Coverage.ExcludedOffers = out.Coverage.SourceOffers - out.Coverage.ProfileOffers
	if e := ctx.Err(); e != nil {
		return out, e
	}
	sort.Slice(out.Rows, func(i, j int) bool { return registryWorkloadLess(out.Rows[i], out.Rows[j]) })
	rank := 0
	for i := range out.Rows {
		if registryWorkloadRowClass(out.Rows[i]) == 0 {
			rank++
			value := rank
			out.Rows[i].Rank = &value
		}
	}
	if e := ctx.Err(); e != nil {
		return out, e
	}
	out.Total = len(out.Rows)
	start := min(input.Offset, out.Total)
	end := min(start+input.Limit, out.Total)
	out.Rows = out.Rows[start:end]
	return out, nil
}
func (s *Server) publicRegistryWorkload(w http.ResponseWriter, r *http.Request) {
	if !s.registryEnabled(w, r) {
		return
	}
	c := s.current(r)
	if !c.Features["model_registry_cost_comparison"] {
		problem(w, 404, "feature_disabled", "Public workload comparison disabled")
		return
	}
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "Workload comparison accepts a JSON body only")
		return
	}
	input, ok := decodeRegistryWorkload(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), c.ModelRegistry.Timeout())
	defer cancel()
	if original := r.Context().Err(); original != nil {
		s.fail(w, r, 503, "comparison_cancelled", "Public workload comparison cancelled", original)
		return
	}
	select {
	case s.heavyLimit <- struct{}{}:
		defer func() { <-s.heavyLimit }()
	case <-ctx.Done():
		s.fail(w, r, 503, "comparison_unavailable", "Public workload planning budget exhausted", ctx.Err())
		return
	default:
		// gateway:problem-policy bounded operation capacity is exhausted
		problem(w, 503, "busy", "Public workload planning capacity is exhausted")
		return
	}
	if e := ctx.Err(); e != nil {
		s.fail(w, r, 503, "comparison_unavailable", "Public workload planning budget exhausted", e)
		return
	}
	snapshot, e := s.registrySnapshotWithin(r, r.Context(), ctx)
	if e != nil {
		s.fail(w, r, 503, "registry_unavailable", "Public workload source unavailable", e)
		return
	}
	out, e := calculateRegistryWorkload(ctx, snapshot, input)
	if original := r.Context().Err(); original != nil {
		s.fail(w, r, 503, "comparison_cancelled", "Public workload comparison cancelled", original)
		return
	}
	if errors.Is(e, errWorkloadBasisChanged) {
		problem(w, 409, "price_basis_changed", "Source, profile or selection basis changed; request and review a fresh comparison")
		return
	}
	if errors.Is(e, errWorkloadModelMissing) {
		problem(w, 404, "not_found", "One or more research model selections were not found")
		return
	}
	if e != nil {
		s.fail(w, r, 503, "comparison_unavailable", "Public workload computation unavailable", e)
		return
	}
	if e = r.Context().Err(); e != nil {
		s.fail(w, r, 503, "comparison_cancelled", "Public workload comparison cancelled", e)
		return
	}
	registryStaleHeader(w, out.Sources)
	out.GeneralBenchmarksEnabled = c.Features["model_registry_general_benchmarks"]
	out.DocsURL = c.DocsSite.Base()
	out.DocsEnabled = c.Features["docs_site"] && out.DocsURL != ""
	out.HubEnabled = c.Features["public_model_hub"]
	out.LifecycleEnabled = c.Features["model_registry_lifecycle"]
	out.HistoryEnabled = c.Features["model_registry_history"]
	out.RSSEnabled = c.Features["model_registry_rss"]
	out.CodingBenchmarksEnabled = c.Features["model_registry_coding_benchmarks"]
	out.ValueBenchmarksEnabled = c.Features["model_registry_value_benchmarks"]
	corekit.WriteManagedJSON(w, 200, out)
}
