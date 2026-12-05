package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// v73: the key actions a team delegates to its plain members.
func migrateTeamMemberPermissions(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=73)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_teams ADD COLUMN member_permissions TEXT[] NOT NULL DEFAULT '{}' CHECK(member_permissions <@ ARRAY['keys:create','keys:rotate','keys:revoke','keys:delete']::TEXT[]);
INSERT INTO gateway_schema_migrations(version) VALUES(73)`)
	return e
}

// TeamMemberPermissions reads what a live team delegates to its members.
func (s *Store) TeamMemberPermissions(ctx context.Context, teamID string) ([]string, error) {
	out := []string{}
	err := s.pool.QueryRow(ctx, `SELECT member_permissions FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL`, teamID).Scan(&out)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrIdentityNotFound
	}
	return out, err
}

// SetTeamMemberPermissions replaces the delegated actions. A scoped user
// must administer the team; a plain member never widens its own team.
func (s *Store) SetTeamMemberPermissions(ctx context.Context, teamID string, actions []string, requestID, scopedUserID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if scopedUserID != "" {
		if _, err := authorizeScopedKey(ctx, tx, scopedUserID, teamID); errors.Is(err, ErrTeamForbidden) {
			return ErrIdentityNotFound
		} else if err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE gateway_teams SET member_permissions=$2 WHERE id=$1 AND deleted_at IS NULL`, teamID, actions)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIdentityNotFound
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('team.member_permissions',$1,$2,$3)`, teamID, auditActor(ctx), requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// MemberKeyActions maps each live team of a user to the key actions it
// delegates to members, so the console offers only what will be allowed.
func (s *Store) MemberKeyActions(ctx context.Context, userID string) (map[string][]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT t.id,t.member_permissions FROM gateway_effective_user_teams m JOIN gateway_teams t ON t.id=m.team_id WHERE m.user_id=$1 AND t.deleted_at IS NULL AND cardinality(t.member_permissions)>0 ORDER BY t.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var team string
		var actions []string
		if err := rows.Scan(&team, &actions); err != nil {
			return nil, err
		}
		out[team] = actions
	}
	return out, rows.Err()
}
