package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// migrateCacheGroups (migration 446) adds what cache groups (cache_groups)
// keep: a managed key's group with the version that guards its edits, like
// the key's other policies, and the group tag of a stored chat answer, which
// a purge by group deletes by. The key columns are added with a constant
// default and the tag without one, so PostgreSQL stores all three in the
// catalog without rewriting or scanning either table: existing keys have no
// group and existing answers stay in the default space.
func migrateCacheGroups(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=446)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_managed_keys ADD COLUMN cache_group TEXT NOT NULL DEFAULT '', ADD COLUMN cache_group_version BIGINT NOT NULL DEFAULT 0;
ALTER TABLE gateway_semantic_cache ADD COLUMN cache_group BYTEA;
INSERT INTO gateway_schema_migrations(version) VALUES(446)`)
	return e
}

// SetManagedKeyCacheGroup changes only this key's cache group; empty
// removes it. The same team lock and team administration check as the
// key's other policies apply, so a team administrator changes only keys of
// teams they still administer, in their organization. Repeating an accepted
// write with the version it was sent with is refused as a conflict, so it
// is recorded once.
func (s *Store) SetManagedKeyCacheGroup(ctx context.Context, id, group string, version int64, requestID, userID string) (ManagedKey, error) {
	var k ManagedKey
	if version < 0 {
		return k, errors.New("invalid key cache group version")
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
	if err = tx.QueryRow(ctx, `SELECT cache_group_version FROM gateway_managed_keys WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, id).Scan(&current); errors.Is(err, pgx.ErrNoRows) {
		return k, ErrIdentityNotFound
	} else if err != nil {
		return k, err
	}
	if current != version {
		return k, ErrConflict
	}
	k, err = scanManagedKey(tx.QueryRow(ctx, `UPDATE gateway_managed_keys SET cache_group=$2,cache_group_version=cache_group_version+1,updated_at=CASE WHEN cache_group IS DISTINCT FROM $2 THEN clock_timestamp() ELSE updated_at END WHERE id=$1 RETURNING `+managedKeyColumns, id, group), false)
	if err != nil {
		return k, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id)VALUES('key.cache_group',$1,$2,$3)`, id, auditActor(ctx), requestID); err != nil {
		return k, err
	}
	return k, tx.Commit(ctx)
}
