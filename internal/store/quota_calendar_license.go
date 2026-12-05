package store

import (
	"context"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

type quotaCalendarMutationKey struct{}
type quotaCalendarMutation struct{ controlVersion int64 }

func WithQuotaCalendarMutation(ctx context.Context, controlVersion int64) context.Context {
	return context.WithValue(ctx, quotaCalendarMutationKey{}, quotaCalendarMutation{controlVersion})
}

// Called after quotaAdminTx owns the actor lock and before the quota row lock.
// Keep identity→control→quota→trial ordering and hold this shared fence until commit.
func lockQuotaCalendarMutation(ctx context.Context, tx pgx.Tx) error {
	policy, ok := ctx.Value(quotaCalendarMutationKey{}).(quotaCalendarMutation)
	if !ok {
		return nil
	}
	var version int64
	if e := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR SHARE`).Scan(&version); e != nil {
		return e
	}
	if version != policy.controlVersion {
		return ErrConflict
	}
	if authority, ok := ctx.Value(entitlementGrantVersionKey{}).(entitlementGrantVersion); ok && authority.version != version {
		return ErrConflict
	}
	return nil
}

type quotaBasePresence struct {
	Calendar, Lifetime, Temporary, Global, Provider bool
}

func checkQuotaCalendarMutation(ctx context.Context, tx pgx.Tx, action, id string, before, after []config.QuotaPolicy, oldBase, newBase quotaBasePresence) error {
	if _, ok := ctx.Value(quotaCalendarMutationKey{}).(quotaCalendarMutation); !ok {
		return nil
	}
	selected, lifetime, temporary, global, provider := false, false, false, false, false
	switch action {
	case "quota.policy.upsert", "quota.policy.revert":
		for _, policies := range [][]config.QuotaPolicy{before, after} {
			for _, p := range policies {
				if p.ID == id {
					global = global || p.Subject == "global"
					provider = provider || p.Subject == "provider"
					if config.QuotaPolicyExtendedPeriod(p) {
						selected = true
					}
					if config.QuotaPolicyLifetimePeriod(p) {
						lifetime = true
					}
					if p.TemporaryBudgetIncrease != nil {
						temporary = true
					}
				}
			}
		}
	case "quota.base.adopt":
		selected = oldBase.Calendar || newBase.Calendar
		lifetime = oldBase.Lifetime || newBase.Lifetime
		temporary = oldBase.Temporary || newBase.Temporary
		global = oldBase.Global || newBase.Global
		provider = oldBase.Provider || newBase.Provider
		for _, policies := range [][]config.QuotaPolicy{before, after} {
			for _, p := range policies {
				global = global || p.Subject == "global"
				provider = provider || p.Subject == "provider"
				if config.QuotaPolicyExtendedPeriod(p) {
					selected = true
				}
				if config.QuotaPolicyLifetimePeriod(p) {
					lifetime = true
				}
				if p.TemporaryBudgetIncrease != nil {
					temporary = true
				}
			}
		}
	}
	actions := []string{}
	if selected {
		actions = append(actions, "calendar_budget_periods")
	}
	if lifetime {
		actions = append(actions, "lifetime_budget_limits")
	}
	if temporary {
		actions = append(actions, "temporary_budget_increases")
	}
	if global {
		actions = append(actions, "global_budget_limits")
	}
	if provider {
		actions = append(actions, "provider_budget_limits")
	}
	return checkEntitlementGrant(ctx, tx, nil, actions)
}
