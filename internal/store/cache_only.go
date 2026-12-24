package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// migrateKeyCacheOnly (migration 445) gives a managed key its cache-only
// setting (cache_only_requests) and the version that guards its edits, like
// the key's other policies. Both columns are added with a constant default
// and no constraint, which PostgreSQL stores in the catalog without
// rewriting or scanning the table: existing keys keep every value and are
// not cache-only.
func migrateKeyCacheOnly(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=445)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_managed_keys ADD COLUMN cache_only BOOLEAN NOT NULL DEFAULT false, ADD COLUMN cache_only_version BIGINT NOT NULL DEFAULT 0;
INSERT INTO gateway_schema_migrations(version) VALUES(445)`)
	return e
}

// SetManagedKeyCacheOnly changes only this key's cache-only setting. The
// same team lock and team administration check as the key's other policies
// apply, so a team administrator changes only keys of teams they still
// administer, in their organization. Repeating an accepted write with the
// version it was sent with is refused as a conflict, so it is recorded once.
func (s *Store) SetManagedKeyCacheOnly(ctx context.Context, id string, value bool, version int64, requestID, userID string) (ManagedKey, error) {
	var k ManagedKey
	if version < 0 {
		return k, errors.New("invalid key cache-only version")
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
	if err = tx.QueryRow(ctx, `SELECT cache_only_version FROM gateway_managed_keys WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, id).Scan(&current); errors.Is(err, pgx.ErrNoRows) {
		return k, ErrIdentityNotFound
	} else if err != nil {
		return k, err
	}
	if current != version {
		return k, ErrConflict
	}
	k, err = scanManagedKey(tx.QueryRow(ctx, `UPDATE gateway_managed_keys SET cache_only=$2,cache_only_version=cache_only_version+1,updated_at=CASE WHEN cache_only IS DISTINCT FROM $2 THEN clock_timestamp() ELSE updated_at END WHERE id=$1 RETURNING `+managedKeyColumns, id, value), false)
	if err != nil {
		return k, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id)VALUES('key.cache_only',$1,$2,$3)`, id, auditActor(ctx), requestID); err != nil {
		return k, err
	}
	return k, tx.Commit(ctx)
}
