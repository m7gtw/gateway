package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/controlrepo"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

var ErrAccessGroupNotFound = controlrepo.ErrAccessGroupNotFound
var ErrAccessGroupInUse = controlrepo.ErrAccessGroupInUse

func migrateAccessGroups(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=39)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_access_group_overrides(id TEXT PRIMARY KEY,body JSONB NOT NULL CHECK(jsonb_typeof(body)='object'),updated_at TIMESTAMPTZ NOT NULL DEFAULT now()); INSERT INTO gateway_schema_migrations(version) VALUES(39)`)
	return e
}

func accessGroupOverrides(ctx context.Context, tx pgx.Tx) (map[string]config.AccessGroup, error) {
	out := map[string]config.AccessGroup{}
	rows, err := tx.Query(ctx, `SELECT id,body FROM gateway_access_group_overrides`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var raw []byte
		if err = rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var g config.AccessGroup
		if err = json.Unmarshal(raw, &g); err != nil || g.ID != id {
			return nil, errors.New("access group override malformed")
		}
		out[id] = g
	}
	return out, rows.Err()
}

// GroupReferences counts active managed keys and console team policies that
// reference the group, so editing UIs can show impact and deletion can refuse
// to strand a reference.
func (s *Store) GroupReferences(ctx context.Context, ref string) (int64, int64, error) {
	var keys, policies int64
	err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_managed_keys WHERE $1=ANY(allowed_models) AND deleted_at IS NULL AND revoked_at IS NULL),(SELECT count(*) FROM gateway_team_policy_overrides WHERE $1=ANY(allowed_models))`, ref).Scan(&keys, &policies)
	return keys, policies, err
}

func (s *Store) UpsertAccessGroup(ctx context.Context, group config.AccessGroup, expectedVersion int64, requestID string) (int64, error) {
	body, err := json.Marshal(group)
	if err != nil {
		return 0, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, err
	}
	if version != expectedVersion {
		return version, ErrConflict
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_access_group_overrides(id,body) VALUES($1,$2) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body,updated_at=now()`, group.ID, body); err != nil {
		return 0, err
	}
	version++
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES('access_group.upsert',$1,$2,$3,$4)`, group.ID, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}

// DeleteAccessGroupOverride reverts to the YAML group or removes a console
// group. Removal is refused while active managed keys or console team policies
// still reference it; the check runs under the configuration lock, and key
// creation takes the same lock, so a new reference cannot race the removal.
func (s *Store) DeleteAccessGroupOverride(ctx context.Context, id string, removesGroup bool, expectedVersion int64, requestID string) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, err
	}
	if version != expectedVersion {
		return version, ErrConflict
	}
	if removesGroup {
		var inUse bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_managed_keys WHERE $1=ANY(allowed_models) AND deleted_at IS NULL AND revoked_at IS NULL) OR EXISTS(SELECT 1 FROM gateway_team_policy_overrides WHERE $1=ANY(allowed_models))`, config.AccessGroupPrefix+id).Scan(&inUse); err != nil {
			return 0, err
		}
		if inUse {
			return version, ErrAccessGroupInUse
		}
	}
	result, err := tx.Exec(ctx, `DELETE FROM gateway_access_group_overrides WHERE id=$1`, id)
	if err != nil {
		return 0, err
	}
	if result.RowsAffected() == 0 {
		return version, ErrAccessGroupNotFound
	}
	version++
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES('access_group.delete',$1,$2,$3,$4)`, id, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}
