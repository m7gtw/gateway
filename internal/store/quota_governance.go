package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

type QuotaAttribution = quotarepo.QuotaAttribution

var ErrQuotaGovernanceInvalid = quotarepo.ErrQuotaGovernanceInvalid

func quotaGovernanceAudit(ctx context.Context, tx pgx.Tx, action, id, request string, version int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version)
		VALUES($1,$2,$3,$4,$5)`, action, id, auditActor(ctx), request, version)
	return err
}

func (s *Store) QuotaSubjectExists(ctx context.Context, subject, id string) (bool, error) {
	switch subject {
	case "key", "team":
		return s.RateSubjectExists(ctx, subject, id)
	case "end_user":
		return s.RateSubjectExists(ctx, "team", id)
	case "user":
		var ok bool
		e := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_console_users WHERE id=$1 AND disabled_at IS NULL)`, id).Scan(&ok)
		return ok, e
	case "organization":
		var ok bool
		e := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_organizations WHERE id=$1 AND deleted_at IS NULL)`, id).Scan(&ok)
		return ok, e
	case "project":
		team, project, valid := config.SplitProject(id)
		if !valid {
			return false, nil
		}
		var ok bool
		e := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_projects p JOIN gateway_teams t ON t.id=p.team_id
			WHERE p.team_id=$1 AND p.id=$2 AND NOT p.disabled AND t.deleted_at IS NULL)`, team, project).Scan(&ok)
		return ok, e
	case "tenant":
		return s.TenantExists(ctx, id)
	case "membership":
		// A user within one team: an active user that is an effective
		// member of the active team.
		user, team, valid := config.SplitMembership(id)
		if !valid {
			return false, nil
		}
		var ok bool
		e := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_console_users u JOIN gateway_effective_user_teams m ON m.user_id=u.id JOIN gateway_teams t ON t.id=m.team_id WHERE u.id=$1 AND u.disabled_at IS NULL AND m.team_id=$2 AND t.deleted_at IS NULL)`, user, team).Scan(&ok)
		return ok, e
	}
	return false, fmt.Errorf("unsupported quota subject")
}
