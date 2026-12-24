package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

// Settle-on-disconnect overrides (stream_settle_overrides): a managed
// key's own on/off value, guarded by its version like the key's other
// policies, and the request log's record of the setting that applied to a
// stream (on:key, off:global...). Both columns are nullable or defaulted, so
// adding them rewrites nothing.
func migrateStreamSettleOverrides(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_managed_keys ADD COLUMN stream_settle_on_disconnect TEXT NOT NULL DEFAULT '' CHECK(stream_settle_on_disconnect IN ('','on','off')), ADD COLUMN stream_settle_version BIGINT NOT NULL DEFAULT 0 CHECK(stream_settle_version>=0);
ALTER TABLE gateway_usage_events ADD COLUMN IF NOT EXISTS stream_settle TEXT;
ALTER TABLE gateway_usage_events ADD CONSTRAINT gateway_usage_events_stream_settle_check CHECK(stream_settle IS NULL OR stream_settle IN ('on:key','off:key','on:alias','off:alias','on:global','off:global')) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(350)`)
	return err
}

// ManagedKeyStreamSettle reads one managed key for its override, within the
// caller's teams when teamIDs is not nil.
func (s *Store) ManagedKeyStreamSettle(ctx context.Context, id string, teamIDs []string) (ManagedKey, error) {
	return s.ManagedKeySourceCIDRs(ctx, id, teamIDs)
}

// SetManagedKeyStreamSettle changes only this key's settle-on-disconnect
// override: inherit (stored empty), on or off. The same team lock and team
// administration check as the key's source policy apply, so a team
// administrator changes only keys of teams they still administer, in their
// organization.
func (s *Store) SetManagedKeyStreamSettle(ctx context.Context, id, value string, version int64, requestID, userID string) (ManagedKey, error) {
	var k ManagedKey
	if !config.ValidStreamSettle(value) || version < 0 {
		return k, errors.New("invalid key stream settle override")
	}
	value = config.NormalizeStreamSettle(value)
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
	if err = tx.QueryRow(ctx, `SELECT stream_settle_version FROM gateway_managed_keys WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, id).Scan(&current); errors.Is(err, pgx.ErrNoRows) {
		return k, ErrIdentityNotFound
	} else if err != nil {
		return k, err
	}
	if current != version {
		return k, ErrConflict
	}
	k, err = scanManagedKey(tx.QueryRow(ctx, `UPDATE gateway_managed_keys SET stream_settle_on_disconnect=$2,stream_settle_version=stream_settle_version+1,updated_at=CASE WHEN stream_settle_on_disconnect IS DISTINCT FROM $2 THEN clock_timestamp() ELSE updated_at END WHERE id=$1 RETURNING `+managedKeyColumns, id, value), false)
	if err != nil {
		return k, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id)VALUES('key.stream_settle',$1,$2,$3)`, id, auditActor(ctx), requestID); err != nil {
		return k, err
	}
	return k, tx.Commit(ctx)
}
