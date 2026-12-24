package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

func migrateKeySourceCIDRs(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_managed_keys ADD COLUMN allowed_source_cidrs TEXT[] NOT NULL DEFAULT '{}' CHECK(cardinality(allowed_source_cidrs)<=64), ADD COLUMN source_cidr_version BIGINT NOT NULL DEFAULT 0 CHECK(source_cidr_version>=0); INSERT INTO gateway_schema_migrations(version)VALUES(118)`)
	return err
}

func (s *Store) ManagedKeySourceCIDRs(ctx context.Context, id string, teamIDs []string) (ManagedKey, error) {
	k, err := scanManagedKey(s.pool.QueryRow(ctx, `SELECT `+managedKeyColumns+` FROM gateway_managed_keys k WHERE id=$1 AND deleted_at IS NULL AND ($2::text[] IS NULL OR team_id=ANY($2)) AND EXISTS(SELECT 1 FROM gateway_teams t WHERE t.id=k.team_id AND t.deleted_at IS NULL)`, id, teamIDs), false)
	if errors.Is(err, pgx.ErrNoRows) {
		return k, ErrIdentityNotFound
	}
	return k, err
}

// SetManagedKeySourceCIDRs changes only this parent key's network ceiling.
// Rotation, source-policy changes and lifecycle operations lock the same key.
func (s *Store) SetManagedKeySourceCIDRs(ctx context.Context, id string, cidrs []string, version int64, requestID, userID string) (ManagedKey, error) {
	var k ManagedKey
	normalized, err := config.NormalizeSourceCIDRs(cidrs)
	if err != nil || version < 0 {
		return k, errors.New("invalid key source policy")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return k, err
	}
	defer tx.Rollback(ctx)
	if err = authorizeScopedKeyTarget(ctx, tx, userID, id, ""); err != nil {
		return k, err
	}
	var teamID string
	if err = tx.QueryRow(ctx, `SELECT t.id FROM gateway_teams t JOIN gateway_managed_keys k ON k.team_id=t.id WHERE k.id=$1 AND k.deleted_at IS NULL AND t.deleted_at IS NULL FOR UPDATE OF t`, id).Scan(&teamID); errors.Is(err, pgx.ErrNoRows) {
		return k, ErrIdentityNotFound
	} else if err != nil {
		return k, err
	}
	var current int64
	if err = tx.QueryRow(ctx, `SELECT source_cidr_version FROM gateway_managed_keys WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, id).Scan(&current); errors.Is(err, pgx.ErrNoRows) {
		return k, ErrIdentityNotFound
	} else if err != nil {
		return k, err
	}
	if current != version {
		return k, ErrConflict
	}
	k, err = scanManagedKey(tx.QueryRow(ctx, `UPDATE gateway_managed_keys SET allowed_source_cidrs=$2,source_cidr_version=source_cidr_version+1,updated_at=CASE WHEN allowed_source_cidrs IS DISTINCT FROM $2 THEN clock_timestamp() ELSE updated_at END WHERE id=$1 RETURNING `+managedKeyColumns, id, normalized), false)
	if err != nil {
		return k, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id)VALUES('key.source_cidrs',$1,$2,$3)`, id, auditActor(ctx), requestID); err != nil {
		return k, err
	}
	return k, tx.Commit(ctx)
}

func applyManagedSourceCIDRs(k *config.Key, raw []string) error {
	values, err := config.NormalizeSourceCIDRs(raw)
	if err != nil {
		return errors.New("invalid persisted key source policy")
	}
	k.AllowedSourceCIDRs, k.ManagedSourceCIDRProof = values, true
	return nil
}
