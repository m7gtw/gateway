package gateway

import (
	"context"
	"math/big"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

// StartValuationRefresh owns one bounded worker. Its returned channel closes
// only after all source fetches stop. The caller cancels ctx and waits on done
// during shutdown; inference never starts this worker or performs its fetches.
func (s *Server) StartValuationRefresh(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer corekit.RecoverWorker(s.log, "StartValuationRefresh")
		defer close(done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			if ctx.Err() != nil {
				return
			}
			if !s.Panicked() {
				s.refreshValuationPrices(ctx)
				s.backfillValuationPrices(ctx)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}

func (s *Server) refreshValuationPrices(ctx context.Context) {
	c := s.config.Load()
	if !c.Features["automatic_price_catalog"] || !c.Features["external_model_catalog"] {
		return
	}
	used := make(map[string]bool, len(c.Providers))
	for _, model := range c.Models {
		for _, target := range model.Targets {
			used[target.Provider] = true
		}
	}
	sources := enabledEstimateSources(c, used)
	var wg sync.WaitGroup
	for source := range sources {
		wg.Add(1)
		go func(source string) {
			defer corekit.RecoverWorker(s.log, "refreshValuationPrices")
			defer wg.Done()
			_, _, err := s.cachedCatalog(ctx, source, source, "", catalogURLs[source], catalogAuth{})
			if err != nil && ctx.Err() == nil {
				s.log.WarnContext(ctx, "valuation_catalog_refresh_failed", "source", source, "error", upstreamCause(err))
			}
		}(source)
	}
	wg.Wait()
}

func (s *Server) backfillValuationPrices(ctx context.Context) {
	c := s.config.Load()
	if s.store == nil {
		return
	}
	ctx, cancel := s.usageWriteContext(ctx)
	defer cancel()
	feeds := s.cachedValuationFeeds(c)
	priceLookupAt := time.Now()
	includeOrdinaryUsage := c.Features["usage_valuation"]
	var approvals []config.QuotaRate
	if includeOrdinaryUsage && c.Features["budget_limits"] && s.quotaRepository() != nil {
		catalog, err := s.quotaRepository().QuotaCatalog(ctx, c.Quotas)
		if err != nil {
			s.log.WarnContext(ctx, "valuation_backfill_quota_catalog", "error", err)
		}
		if err == nil && !catalog.BaseMismatch {
			approvals = catalog.Rates
		}
	}
	result, err := s.store.BackfillValuations(ctx, includeOrdinaryUsage, func(row store.ValuationBackfillRow) (store.UsageValuation, string) {
		e := row.Event
		if e.ErrorCode == "outcome_indeterminate" {
			return historicalRecoveryEstimate(c, row, feeds, priceLookupAt), "historical_recovery"
		}
		model, provider := "", e.Provider
		if row.ReservedProvider == provider {
			model = row.ProviderModel
		}
		if row.CapturedRate != nil {
			model, provider = row.CapturedRate.ModelID, row.CapturedRate.ProviderID
		}
		if row.ReservedRate != nil {
			model, provider = row.ReservedRate.Model, row.ReservedRate.ProviderID
		}
		if model == "" {
			if alias, _ := c.ResolveModel(e.Model); alias != nil {
				for _, target := range alias.Targets {
					if target.Provider != provider {
						continue
					}
					if model != "" && model != target.Model {
						return store.UsageValuation{}, ""
					}
					model = target.Model
				}
			}
		}
		if model == "" || provider == "" {
			return store.UsageValuation{}, ""
		}
		if row.Reason == "awaiting_approval" {
			connection := row.Connection
			if connection == "" && row.CapturedRate != nil {
				connection = row.CapturedRate.Connection
			}
			for _, approved := range approvals {
				if approved.ProviderID != provider || approved.Model != model || connection == "" || approved.Connection != connection || approved.Unit != "" {
					continue
				}
				if row.Proof != nil {
					if row.Proof.Model != model || row.Proof.Connection != connection {
						return store.UsageValuation{}, ""
					}
					e.Tokens = &row.Proof.Tokens
				} else if e.InputTokens == nil || e.OutputTokens == nil {
					return store.UsageValuation{}, ""
				}
				return usagerepo.EvaluateUsage(e, usagerepo.ApprovedRateSnapshot(approved), ""), "approved_rate"
			}
			return store.UsageValuation{}, ""
		}
		if e.InputTokens == nil || e.OutputTokens == nil {
			if row.ReservedRate == nil || row.ReservedAmount == nil {
				return store.UsageValuation{}, ""
			}
			return store.UsageValuation{State: usagerepo.ValuationEstimated, Reason: "reservation_estimate",
				Basis: []string{"Captured reservation amount for recovery without retained text or counters"},
				Rate:  usagerepo.ApprovedRateSnapshot(*row.ReservedRate), AmountUSD: row.ReservedAmount}, "reservation_recovery"
		}
		rate := row.CapturedRate
		if rate == nil && row.ReservedRate != nil && !row.ReservedRate.Estimated {
			rate = usagerepo.ApprovedRateSnapshot(*row.ReservedRate)
		}
		if rate == nil {
			rate, _, _ = resolveValuationRateAt(c, e.Model, provider, model, e.Operation, feeds, e.At)
		}
		value := usagerepo.EvaluateUsageWithEvidence(e, rate, "", estimateEvidenceFromFeeds(c, provider, model, e.Operation, feeds))
		if value.AmountUSD != nil {
			value.State, value.Reason = usagerepo.ValuationEstimated, "historical_rate_estimate"
			value.Basis = append(value.Basis, "Retained token counters and available price evidence")
		}
		return value, "historical_backfill"
	})
	if err != nil {
		s.log.WarnContext(ctx, "valuation_backfill_failed", "error", err)
		return
	}
	if result.Count > 0 {
		s.log.InfoContext(ctx, "valuation_backfill", "scanned", result.Count, "added", result.Added, "changed", result.Changed, "skipped", result.Skipped)
	}
}

// Older crash receipts may have neither a captured estimate nor a provider
// observation. Use any retained price evidence first, then compare the
// identifiable targets in the alias without asserting which one ran.
func historicalRecoveryEstimate(c *config.Config, row store.ValuationBackfillRow, feeds map[string]pricingFeed, now time.Time) store.UsageValuation {
	e := row.Event
	if e.Provider != "" && row.ReservedProvider != "" && row.ReservedProvider != e.Provider {
		row.ReservedProvider, row.ProviderModel, row.Connection = "", "", ""
		row.ReservedRate, row.ReservedAmount = nil, nil
	}
	if row.ReservedRate != nil && row.ReservedAmount != nil && (e.InputTokens == nil || e.OutputTokens == nil) {
		amount, ok := new(big.Rat).SetString(*row.ReservedAmount)
		if ok && amount.Sign() > 0 {
			return store.UsageValuation{State: usagerepo.ValuationEstimated, Reason: "reservation_estimate",
				Basis:     []string{"Captured reservation amount for the indeterminate send without retained usage counters"},
				Rate:      usagerepo.ApprovedRateSnapshot(*row.ReservedRate),
				AmountUSD: row.ReservedAmount}
		}
	}
	capability := imagePricingCapability(e.Operation)
	evaluate := func(provider, model string, rate *store.RateSnapshot) store.UsageValuation {
		evidence := estimateEvidenceFromFeeds(c, provider, model, capability, feeds)
		connection := ""
		if provider == row.ReservedProvider {
			connection = row.Connection
		}
		if rate != nil && rate.Connection != "" {
			connection = rate.Connection
		}
		if connection != "" && connection != evidence.Connection {
			return usagerepo.EvaluateUsageWithEvidence(e, rate, usagerepo.DurableOutcomeIndeterminate, usagerepo.EstimateEvidence{
				ProviderID: provider, ModelID: model, Connection: connection,
			})
		}
		if rate == nil {
			rate, _, _ = resolveValuationRateAt(c, e.Model, provider, model, capability, feeds, e.At)
		}
		if rate != nil {
			if value := usagerepo.EvaluateUsageWithEvidence(e, rate, usagerepo.DurableOutcomeIndeterminate, evidence); value.AmountUSD != nil {
				return value
			}
		}
		rate, _, _ = resolveValuationRateAt(c, e.Model, provider, model, capability, feeds, now)
		value := usagerepo.EvaluateUsageWithEvidence(e, rate, usagerepo.DurableOutcomeIndeterminate, evidence)
		if rate != nil && value.AmountUSD != nil {
			value.Basis = append(value.Basis, "Current published price used because the historical rate is unavailable")
		}
		return value
	}
	if row.CapturedRate != nil {
		if value := evaluate(row.CapturedRate.ProviderID, row.CapturedRate.ModelID, row.CapturedRate); value.AmountUSD != nil {
			return value
		}
	}
	if row.ReservedRate != nil {
		rate := usagerepo.ApprovedRateSnapshot(*row.ReservedRate)
		if value := evaluate(rate.ProviderID, rate.ModelID, rate); value.AmountUSD != nil {
			return value
		}
	}
	if row.ReservedProvider != "" && row.ProviderModel != "" {
		if value := evaluate(row.ReservedProvider, row.ProviderModel, nil); value.AmountUSD != nil {
			value.Basis = append(value.Basis, "Provider and upstream model retained on the reservation")
			return value
		}
	}
	alias, ok := c.ResolveModel(e.Model)
	// Receipts record the served canonical name. A later alias replacement
	// with the same name cannot establish the old request's model.
	if !ok || alias.ID != e.Model {
		return store.UsageValuation{}
	}
	var highest store.UsageValuation
	var highestAmount *big.Rat
	for _, target := range alias.Targets {
		if e.Provider != "" && target.Provider != e.Provider || row.ProviderModel != "" && target.Model != row.ProviderModel {
			continue
		}
		value := evaluate(target.Provider, target.Model, nil)
		if value.AmountUSD == nil {
			continue
		}
		amount, ok := new(big.Rat).SetString(*value.AmountUSD)
		if ok && (highestAmount == nil || amount.Cmp(highestAmount) > 0) {
			highest, highestAmount = value, amount
		}
	}
	if highestAmount != nil {
		highest.Basis = append(highest.Basis, "Highest usable estimate among current targets of the recorded canonical model matching retained evidence")
	}
	return highest
}
