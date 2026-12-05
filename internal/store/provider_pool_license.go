package store

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

type providerPoolMutationKey struct{}
type providerPoolMutation struct {
	base            *config.Provider
	cooldownsActive bool
	version         *int64
}

func WithProviderPoolMutation(ctx context.Context, base *config.Provider, cooldownsActive bool, version ...int64) context.Context {
	if base != nil {
		owned := *base
		owned.Credentials = config.CloneProviderCredentials(base.Credentials)
		owned.Network = config.CloneProviderNetwork(base.Network)
		if base.CredentialCooldownStatuses != nil {
			v := append([]int{}, (*base.CredentialCooldownStatuses)...)
			owned.CredentialCooldownStatuses = &v
		}
		base = &owned
	}
	var captured *int64
	if len(version) > 0 {
		v := version[0]
		captured = &v
	}
	return context.WithValue(ctx, providerPoolMutationKey{}, providerPoolMutation{base, cooldownsActive, captured})
}

// ProviderCooldownPolicyChanged compares effective policy, not source spellings.
// Entry removal cannot erase a custom child policy while readonly. Defaults and
// ordering alone do not turn a free weight/secret/primary edit into a child edit.
func ProviderCooldownPolicyChanged(before, after config.Provider, active bool) bool {
	a, b := before.EffectiveCredentialCooldownStatuses(), after.EffectiveCredentialCooldownStatuses()
	slices.Sort(a)
	slices.Sort(b)
	if !slices.Equal(a, b) {
		return true
	}
	old := map[string]config.ProviderCredential{}
	for _, v := range before.Credentials {
		old[v.ID] = v
	}
	next := map[string]bool{}
	for _, v := range after.Credentials {
		next[v.ID] = true
		prior, ok := old[v.ID]
		if ok && prior.CooldownDuration() != v.CooldownDuration() {
			return true
		}
		if !ok && v.CooldownDuration() != (config.ProviderCredential{}).CooldownDuration() {
			return true
		}
		if active && len(b) > 0 && v.CooldownDuration() > 0 && !v.Disabled && (!ok || prior.Disabled) {
			return true
		}
	}
	for _, v := range before.Credentials {
		if !next[v.ID] && v.CooldownDuration() != (config.ProviderCredential{}).CooldownDuration() {
			return true
		}
	}
	return false
}
func checkProviderPoolMutation(ctx context.Context, tx pgx.Tx, previous, after *config.Provider) error {
	policy, ok := ctx.Value(providerPoolMutationKey{}).(providerPoolMutation)
	if !ok {
		return nil
	}
	// A stale false flag must not suppress a classified action. Fence both
	// captured snapshots before deriving actions, including free/no-op edits.
	authority, hasAuthority := ctx.Value(entitlementGrantVersionKey{}).(entitlementGrantVersion)
	if policy.version != nil || hasAuthority {
		var version int64
		if err := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&version); err != nil {
			return err
		}
		if policy.version != nil && version != *policy.version || hasAuthority && version != authority.version {
			return ErrConflict
		}
	}
	if previous == nil {
		previous = policy.base
	}
	if after == nil {
		after = policy.base
	}
	before, next := config.Provider{}, config.Provider{}
	if previous != nil {
		before = *previous
	}
	if after != nil {
		next = *after
	}
	actions := []string{}
	if before.HasCredentialPool() || next.HasCredentialPool() {
		actions = append(actions, "provider_credential_pools")
	}
	if ProviderCooldownPolicyChanged(before, next, policy.cooldownsActive) {
		actions = append(actions, "provider_credential_cooldowns")
	}
	if before.Network != nil || next.Network != nil {
		actions = append(actions, "provider_network")
	}
	return checkEntitlementGrant(ctx, tx, nil, actions)
}

func lockProviderMutationActor(ctx context.Context, tx pgx.Tx) error {
	if _, ok := ctx.Value(providerPoolMutationKey{}).(providerPoolMutation); !ok {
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
