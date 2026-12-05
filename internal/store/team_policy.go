package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/identityrepo"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

var ErrTeamPolicyNotFound = identityrepo.ErrTeamPolicyNotFound

func (s *Store) TeamPolicyOverride(ctx context.Context, teamID string) (*config.TeamPolicy, error) {
	p := &config.TeamPolicy{Team: teamID}
	err := s.pool.QueryRow(ctx, `SELECT allowed_models,scopes FROM gateway_team_policy_overrides WHERE team_id=$1`, teamID).Scan(&p.AllowedModels, &p.Scopes)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return p, nil
}

func (s *Store) TeamPolicyOverrides(ctx context.Context, teamIDs []string) (map[string]config.TeamPolicy, error) {
	result := map[string]config.TeamPolicy{}
	rows, err := s.pool.Query(ctx, `SELECT team_id,allowed_models,scopes FROM gateway_team_policy_overrides WHERE team_id=ANY($1)`, teamIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p config.TeamPolicy
		if err := rows.Scan(&p.Team, &p.AllowedModels, &p.Scopes); err != nil {
			return nil, err
		}
		result[p.Team] = p
	}
	return result, rows.Err()
}

// A team's version serializes rename and policy edits, and also prevents a
// concurrent scoped key creation from using a stale policy snapshot.
func (s *Store) SetTeamPolicy(ctx context.Context, p config.TeamPolicy, expectedVersion int64, requestID string) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err := tx.QueryRow(ctx, `SELECT version FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, p.Team).Scan(&version); errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrIdentityNotFound
	} else if err != nil {
		return 0, err
	}
	if version != expectedVersion {
		return 0, ErrConflict
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_team_policy_overrides (team_id,allowed_models,scopes) VALUES ($1,$2,$3) ON CONFLICT (team_id) DO UPDATE SET allowed_models=EXCLUDED.allowed_models,scopes=EXCLUDED.scopes,updated_at=now()`, p.Team, p.AllowedModels, p.Scopes); err != nil {
		return 0, err
	}
	if err := tx.QueryRow(ctx, `UPDATE gateway_teams SET version=version+1 WHERE id=$1 RETURNING version`, p.Team).Scan(&version); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('team_policy.upsert',$1,$2,$3)`, p.Team, auditActor(ctx), requestID); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}

func (s *Store) DeleteTeamPolicyOverride(ctx context.Context, teamID string, expectedVersion int64, requestID string) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err := tx.QueryRow(ctx, `SELECT version FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, teamID).Scan(&version); errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrIdentityNotFound
	} else if err != nil {
		return 0, err
	}
	if version != expectedVersion {
		return 0, ErrConflict
	}
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_team_policy_overrides WHERE team_id=$1`, teamID)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() == 0 {
		return 0, ErrTeamPolicyNotFound
	}
	if err := tx.QueryRow(ctx, `UPDATE gateway_teams SET version=version+1 WHERE id=$1 RETURNING version`, teamID).Scan(&version); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('team_policy.revert',$1,$2,$3)`, teamID, auditActor(ctx), requestID); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}
