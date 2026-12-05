package store

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

type quotaProviderRegistryKey struct{}

func WithQuotaProviderRegistry(ctx context.Context, ids []string) context.Context {
	known := map[string]bool{}
	for _, id := range ids {
		known[id] = true
	}
	return context.WithValue(ctx, quotaProviderRegistryKey{}, known)
}
func checkQuotaProviderRegistry(ctx context.Context, policies []config.QuotaPolicy) error {
	known, ok := ctx.Value(quotaProviderRegistryKey{}).(map[string]bool)
	for _, p := range policies {
		if p.Subject != "provider" {
			continue
		}
		if !ok || !known[p.SubjectID] {
			return ErrQuotaPolicyInvalid
		}
		if _, fenced := ctx.Value(quotaCalendarMutationKey{}).(quotaCalendarMutation); !fenced {
			return ErrConflict
		}
	}
	return nil
}
func (s *Store) ValidateQuotaProviderRegistry(ctx context.Context, base config.QuotaConfig, ids []string, expected int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR SHARE`).Scan(&version); err != nil {
		return err
	}
	if version != expected {
		return ErrConflict
	}
	v, err := quotaControlTx(ctx, tx, base, false)
	if err != nil {
		return err
	}
	providers := make([]config.Provider, 0, len(ids))
	for _, id := range ids {
		providers = append(providers, config.Provider{ID: id})
	}
	if config.ValidateQuotaProviderReferences(config.QuotaConfig{Policies: v.Policies}, providers) != nil {
		return ErrQuotaPolicyInvalid
	}
	return tx.Commit(ctx)
}

type quotaProviderDeletionKey struct{}
type quotaProviderDeletion struct {
	base      config.QuotaConfig
	remaining []string
}

func WithQuotaProviderDeletion(ctx context.Context, base config.QuotaConfig, remaining []string) context.Context {
	return context.WithValue(ctx, quotaProviderDeletionKey{}, quotaProviderDeletion{config.CloneQuotaConfig(base), append([]string(nil), remaining...)})
}

var ErrQuotaProviderInUse = errors.New("provider is referenced by an effective quota policy")

// The caller holds global control FOR UPDATE, preserving control→quota order.
func checkQuotaProviderDeletion(ctx context.Context, tx pgx.Tx, id string) error {
	reviewed, ok := ctx.Value(quotaProviderDeletionKey{}).(quotaProviderDeletion)
	if !ok {
		var required bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_quota_state s WHERE s.base_provider_budgets_present OR EXISTS(SELECT 1 FROM jsonb_each(s.policy_overrides)p WHERE p.value->>'subject'='provider' AND p.value->>'subject_id'=$1))`, id).Scan(&required)
		if err != nil {
			return err
		}
		if required {
			return ErrQuotaProviderInUse
		}
		return nil
	}
	v, err := quotaControlTx(ctx, tx, reviewed.base, false)
	if err != nil {
		return err
	}
	providers := make([]config.Provider, 0, len(reviewed.remaining))
	for _, id := range reviewed.remaining {
		providers = append(providers, config.Provider{ID: id})
	}
	if config.ValidateQuotaProviderReferences(config.QuotaConfig{Policies: v.Policies}, providers) != nil {
		return ErrQuotaProviderInUse
	}
	return nil
}
