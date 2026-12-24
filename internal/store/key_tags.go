package store

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

func (s *Store) ManagedKeyTags(ctx context.Context, id string, teams []string) (KeyTags, error) {
	var v KeyTags
	e := s.pool.QueryRow(ctx, `SELECT id,tags_version,tags,team_id FROM gateway_managed_keys WHERE id=$1 AND deleted_at IS NULL AND ($2::text[] IS NULL OR team_id=ANY($2))`, id, teams).Scan(&v.KeyID, &v.Version, &v.Tags, &v.Team)
	if errors.Is(e, pgx.ErrNoRows) {
		e = ErrIdentityNotFound
	}
	return v, e
}
func (s *Store) SetManagedKeyTags(ctx context.Context, id string, tags map[string]string, version int64, userID, requestID string) (KeyTags, error) {
	var out KeyTags
	if tags == nil || config.ValidateKeyTags(tags) != nil {
		return out, ErrKeyPolicy
	}
	tags = config.CloneKeyTags(tags)
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	key, e := lockRotationKey(ctx, tx, id, userID)
	if e != nil {
		return out, e
	}
	if e = keySecurityAction(ctx, tx, key.team, "key_metadata_tags"); e != nil {
		return out, e
	}
	if e = enforceKeyPolicy(ctx, nil, tags, false, true); e != nil {
		return out, e
	}
	out.KeyID, out.Team = id, key.team
	e = tx.QueryRow(ctx, `UPDATE gateway_managed_keys SET tags=$2,tags_version=tags_version+1,updated_at=CASE WHEN tags IS DISTINCT FROM $2 THEN clock_timestamp() ELSE updated_at END WHERE id=$1 AND tags_version=$3 RETURNING tags_version,tags`, id, tags, version).Scan(&out.Version, &out.Tags)
	if errors.Is(e, pgx.ErrNoRows) {
		return out, ErrConflict
	}
	if e != nil {
		return out, e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id)VALUES('key.tags',$1,$2,$3)`, id, auditActor(ctx), requestID); e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}
