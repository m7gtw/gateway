package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

type targetConditionMutationKey struct{}
type ModelPolicyPresence struct {
	HealthChecks       bool
	ConditionalRouting bool
	Passthrough        bool
	PassthroughUsage   bool
	SystemPrompt       *config.SystemPromptPolicy
}
type targetConditionMutation struct {
	Version       int64
	Before, After ModelPolicyPresence
}

func WithModelPolicyMutation(ctx context.Context, version int64, before, after ModelPolicyPresence) context.Context {
	before.SystemPrompt = config.CloneSystemPromptPolicy(before.SystemPrompt)
	after.SystemPrompt = config.CloneSystemPromptPolicy(after.SystemPrompt)
	return context.WithValue(ctx, targetConditionMutationKey{}, targetConditionMutation{version, before, after})
}

// The caller owns the control row lock. Fence even free/empty actions so a
// refreshed policy cannot be classified from an older authority snapshot.
func checkTargetConditionMutation(ctx context.Context, tx pgx.Tx, version int64) error {
	p, ok := ctx.Value(targetConditionMutationKey{}).(targetConditionMutation)
	if !ok {
		return nil
	}
	if p.Version != version {
		return ErrConflict
	}
	if a, ok := ctx.Value(entitlementGrantVersionKey{}).(entitlementGrantVersion); ok && a.version != version {
		return ErrConflict
	}
	actions := []string{}
	if p.Before.ConditionalRouting || p.After.ConditionalRouting {
		actions = append(actions, "conditional_routing")
	}
	if p.Before.SystemPrompt != nil || p.After.SystemPrompt != nil {
		actions = append(actions, "system_prompt")
	}
	if p.Before.Passthrough || p.After.Passthrough {
		actions = append(actions, "provider_passthrough")
	}
	if p.Before.PassthroughUsage || p.After.PassthroughUsage {
		actions = append(actions, "provider_passthrough_usage")
	}
	if p.Before.HealthChecks || p.After.HealthChecks {
		actions = append(actions, "active_health_checks", "health_based_routing")
	}
	return checkEntitlementGrant(ctx, tx, nil, actions)
}

func lockTargetConditionMutation(ctx context.Context, tx pgx.Tx) error {
	p, ok := ctx.Value(targetConditionMutationKey{}).(targetConditionMutation)
	if !ok {
		return nil
	}
	actor := auditActor(ctx)
	if actor == "bootstrap_admin" {
		return nil
	}
	var role string
	e := tx.QueryRow(ctx, `SELECT role FROM gateway_console_users WHERE id=$1 AND disabled_at IS NULL FOR UPDATE`, actor).Scan(&role)
	if errors.Is(e, pgx.ErrNoRows) || e == nil && (role != "admin" && (role != "operator" || !config.EqualSystemPromptPolicy(p.Before.SystemPrompt, p.After.SystemPrompt))) {
		return ErrTeamForbidden
	}
	return e
}
