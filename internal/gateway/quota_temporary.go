package gateway

import (
	"context"
	"github.com/m7gtw/gateway/internal/store"
)

func (s *Server) logQuotaTemporaryDenial(ctx context.Context, exceeded *store.QuotaExceeded) {
	if s.log == nil || exceeded == nil || exceeded.TemporaryDecision == nil {
		return
	}
	d := exceeded.TemporaryDecision
	s.log.InfoContext(ctx, "quota_temporary_budget_refused", "policy_id", exceeded.PolicyID, "dimension", exceeded.Dimension, "budget_observed_at", d.ObservedAt, "effective_budget_usd", d.EffectiveBudgetUSD, "temporary_increase_applied", d.Applied, "temporary_increases_enabled", d.Enabled, "quota_version", d.QuotaVersion, "quota_base_fingerprint", d.BaseFingerprint)
}
