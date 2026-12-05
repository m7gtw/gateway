package store

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
)

// ResiliencePolicyPresence describes stored profiles, including explicit
// default-valued objects. Effective defaults never invent stored presence.
type ResiliencePolicyPresence struct {
	StateTimeout   bool
	StateRetention bool
	HealthChecks   bool
	SharedCircuit  bool
}
type resilienceMutationKey struct{}
type resilienceMutation struct {
	Version int64
	Base    ResiliencePolicyPresence
}

func WithResiliencePolicyMutation(ctx context.Context, version int64, base ResiliencePolicyPresence) context.Context {
	return context.WithValue(ctx, resilienceMutationKey{}, resilienceMutation{version, base})
}
func resilienceMutationBase(ctx context.Context) ResiliencePolicyPresence {
	v, _ := ctx.Value(resilienceMutationKey{}).(resilienceMutation)
	return v.Base
}
func lockResilienceMutation(ctx context.Context, tx pgx.Tx) error {
	if _, ok := ctx.Value(resilienceMutationKey{}).(resilienceMutation); !ok {
		return nil
	}
	actor := auditActor(ctx)
	if actor == "bootstrap_admin" {
		return nil
	}
	var role string
	e := tx.QueryRow(ctx, `SELECT role FROM gateway_console_users WHERE id=$1 AND disabled_at IS NULL FOR UPDATE`, actor).Scan(&role)
	if errors.Is(e, pgx.ErrNoRows) || e == nil && (role != "admin" && role != "operator") {
		return ErrTeamForbidden
	}
	return e
}
func checkResilienceMutation(ctx context.Context, tx pgx.Tx, version int64, before, after ResiliencePolicyPresence) error {
	v, ok := ctx.Value(resilienceMutationKey{}).(resilienceMutation)
	if !ok {
		return nil
	}
	if v.Version != version {
		return ErrConflict
	}
	if a, ok := ctx.Value(entitlementGrantVersionKey{}).(entitlementGrantVersion); ok && a.version != version {
		return ErrConflict
	}
	actions := []string{}
	if before.HealthChecks || after.HealthChecks || before.StateRetention || after.StateRetention || before.StateTimeout || after.StateTimeout {
		actions = append(actions, "active_health_checks", "health_based_routing")
	}
	if before.SharedCircuit || after.SharedCircuit || before.StateRetention || after.StateRetention || before.StateTimeout || after.StateTimeout {
		actions = append(actions, "shared_circuit_breaker")
	}
	return checkEntitlementGrant(ctx, tx, nil, actions)
}
