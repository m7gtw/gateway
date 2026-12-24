package gateway

import (
	"context"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Budgets switched back on count the real spend of their windows
// (the ledger side is store/quota_backfill.go).
// Budgets are boot flags, so this runs once at start: with every quota flag
// off it opens an off period (after budgets were used); with one on it
// closes the period and charges the requests served meanwhile.

func quotaFlagsOn(c *config.Config) bool {
	return c.Features["budget_limits"] || c.Features["tpm_limits"] || c.Features["tpd_limits"]
}

// ReconcileQuotaOffPeriods records or charges the off periods; it logs what
// it did and never stops the gateway. Recording a period is one statement
// and is done before it returns, so before the gateway serves: run in the
// background, it raced the shutdown of a gateway that stopped at once,
// which cancelled it or closed the database under it, and the period went
// unrecorded. It gets no deadline of its own, as before: one cut
// short would serve the period unrecorded, so budgets switched back on
// would never charge it; the session's statement_timeout still bounds it.
// Charging the periods may take long, so it runs in the background; the
// channel closes when it ends, and a shutdown waits for it before the
// database closes.
func (s *Server) ReconcileQuotaOffPeriods(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	st := s.store
	if st == nil {
		close(done)
		return done
	}
	c := s.config.Load()
	if !quotaFlagsOn(c) {
		defer close(done)
		opened, err := st.OpenQuotaOffPeriod(ctx)
		switch {
		case err != nil:
			s.log.WarnContext(ctx, "quota_off_period_not_recorded", "error", err)
		case opened:
			s.log.WarnContext(ctx, "quota_off_period_opened", "detail", "budgets were in use and every quota flag is off: requests are not limited until budget_limits, tpm_limits or tpd_limits is on again, which then charges them to their windows")
		}
		return done
	}
	go func() {
		defer close(done)
		s.chargeQuotaOffPeriods(ctx, st, c)
	}()
	return done
}

// chargeQuotaOffPeriods closes the open period and charges every period
// not charged yet to the windows it spent in.
func (s *Server) chargeQuotaOffPeriods(ctx context.Context, st *store.Store, c *config.Config) {
	periods, err := st.CloseQuotaOffPeriods(ctx)
	if err != nil {
		s.log.ErrorContext(ctx, "quota_backfill_failed", "error", err)
		return
	}
	for _, p := range periods {
		charged, unpriced, err := st.BackfillQuotaPeriod(ctx, c.Quotas, p, func(l store.QuotaBackfillLine) (store.QuotaAdmission, bool) {
			return quotaBackfillAdmission(c, l)
		})
		if err != nil {
			s.log.ErrorContext(ctx, "quota_backfill_failed", "period", p.ID, "charged", charged, "error", err)
			return
		}
		s.log.InfoContext(ctx, "quota_backfill_done", "period", p.ID, "from", p.StartedAt, "to", p.EndedAt, "charged", charged, "unpriced", unpriced)
		if unpriced > 0 {
			s.log.WarnContext(ctx, "quota_backfill_unpriced", "period", p.ID, "lines", unpriced, "detail", "requests of the off period without an approved rate or a configured provider are not counted by budgets")
		}
	}
}

// quotaBackfillAdmission is the admission a live request of that line would
// have made: its recorded identity, the provider connection as configured
// now, the measured tokens, and the same flags as quotaIdentity.
func quotaBackfillAdmission(c *config.Config, l store.QuotaBackfillLine) (store.QuotaAdmission, bool) {
	var provider *config.Provider
	for i := range c.Providers {
		if c.Providers[i].ID == l.Provider {
			provider = &c.Providers[i]
			break
		}
	}
	if provider == nil {
		return store.QuotaAdmission{}, false
	}
	if l.UpstreamModel == "" {
		// No charge line: the alias's target on that provider, when only
		// one can have served it; otherwise it is left unpriced.
		m, ok := c.ResolveModel(l.Model)
		if !ok || m == nil {
			return store.QuotaAdmission{}, false
		}
		for _, t := range m.Targets {
			if t.Provider != provider.ID {
				continue
			}
			if l.UpstreamModel != "" && l.UpstreamModel != t.Model {
				return store.QuotaAdmission{}, false
			}
			l.UpstreamModel = t.Model
		}
		if l.UpstreamModel == "" {
			return store.QuotaAdmission{}, false
		}
	}
	a := store.QuotaAdmission{RequestID: l.RequestID, TraceID: l.TraceID, KeyID: l.KeyID, TeamID: l.Team, Model: l.Model,
		ProviderID: provider.ID, UpstreamModel: l.UpstreamModel, Connection: config.QuotaConnection(*provider),
		InputTokens: l.Input, OutputTokens: l.Output, ReasoningBounded: true,
		AttributionGroup: l.AttributionGroup, Tenant: l.Organization, ProjectID: l.ProjectID, OwnerUserID: l.OwnerUserID,
		CustomerOrg: l.CustomerOrg, CustomerTeam: l.CustomerTeam, CustomerMember: l.CustomerMember}
	if c.Features["end_user_budgets"] {
		a.EndUser = l.EndUser
	}
	if c.Features[config.AIToolBudgetsFlag] {
		// The client the request log recorded: the tool's counter
		// is charged for the off period as the subject's is.
		a.Client = l.Client
	}
	a.AttributionGroupsEnabled = c.Features["attribution_groups"]
	if m, ok := c.ResolveModel(l.Model); ok && m != nil {
		a.CanonicalModel = m.ID
	}
	if l.Tokens != nil {
		a.ServiceTier = l.Tokens.ServiceTier
	}
	applyQuotaFlags(c, &a)
	if _, plan := provider.SubscriptionProfile(); plan || l.Covered {
		// A person's own plan paid, so no dollar budget counts the
		// request, as at its live admission; token ceilings still do.
		a.EnforceBudget = false
	}
	return a, true
}
