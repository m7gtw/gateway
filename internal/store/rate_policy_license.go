package store

import (
	"context"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

type ratePolicyMutationKey struct{}
type ratePolicyMutation struct {
	base    *config.RatePolicy
	version int64
}

func WithRatePolicyMutation(ctx context.Context, base *config.RatePolicy, version int64) context.Context {
	if base != nil {
		owned := *base
		base = &owned
	}
	return context.WithValue(ctx, ratePolicyMutationKey{}, ratePolicyMutation{base, version})
}
func checkRatePolicyMutation(ctx context.Context, tx pgx.Tx, previous, after *config.RatePolicy) error {
	policy, ok := ctx.Value(ratePolicyMutationKey{}).(ratePolicyMutation)
	if !ok {
		return nil
	}
	// The existing caller holds the control row lock. Fence captured policy and
	// Authority before classifying actions, including legacy/free changes.
	var version int64
	if err := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&version); err != nil {
		return err
	}
	if version != policy.version {
		return ErrConflict
	}
	if authority, ok := ctx.Value(entitlementGrantVersionKey{}).(entitlementGrantVersion); ok && authority.version != version {
		return ErrConflict
	}
	if previous == nil {
		previous = policy.base
	}
	if after == nil {
		after = policy.base
	}
	selected := map[string]bool{}
	for _, p := range []*config.RatePolicy{previous, after} {
		if p == nil {
			continue
		}
		switch p.Subject {
		case "model":
			selected["model_rate_limits"] = true
		case "key_model":
			selected["key_model_rate_limits"] = true
		}
		if p.IsModelRatePolicy() && p.EffectiveRateWindow() != "1m" {
			selected["long_window_rate_limits"] = true
		}
	}
	actions := []string{}
	for _, id := range []string{"model_rate_limits", "key_model_rate_limits", "long_window_rate_limits"} {
		if selected[id] {
			actions = append(actions, id)
		}
	}
	return checkEntitlementGrant(ctx, tx, nil, actions)
}
