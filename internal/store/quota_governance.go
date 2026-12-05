package store

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"strings"
)

type QuotaAccount = quotarepo.QuotaAccount
type QuotaAttribution = quotarepo.QuotaAttribution

var ErrQuotaGovernanceInvalid = quotarepo.ErrQuotaGovernanceInvalid

func (s *Store) QuotaAccounts(ctx context.Context) ([]QuotaAccount, error) {
	rows, e := s.pool.Query(ctx, `SELECT id,kind,name,COALESCE(parent_id,''),version,disabled,created_at FROM gateway_quota_accounts ORDER BY created_at DESC,id LIMIT 500`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []QuotaAccount{}
	for rows.Next() {
		var v QuotaAccount
		if e = rows.Scan(&v.ID, &v.Kind, &v.Name, &v.ParentID, &v.Version, &v.Disabled, &v.CreatedAt); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func quotaGovernanceAudit(ctx context.Context, tx pgx.Tx, action, id, request string, version int64) error {
	_, e := tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version)VALUES($1,$2,$3,$4,$5)`, action, id, auditActor(ctx), request, version)
	return e
}
func (s *Store) WriteQuotaAccount(ctx context.Context, v QuotaAccount, request string) (QuotaAccount, error) {
	if (v.Kind != "project" && v.Kind != "organization") || strings.TrimSpace(v.Name) != v.Name || len(v.Name) < 1 || len(v.Name) > 100 || v.Version < 0 || v.Kind == "organization" && v.ParentID != "" {
		return v, ErrQuotaGovernanceInvalid
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return v, e
	}
	defer tx.Rollback(ctx)
	if e = quotaAdminTx(ctx, tx); e != nil {
		return v, e
	}
	// Consistent lock order: quota state, then accounts and attribution. Admission takes the same state lock first.
	if _, e = tx.Exec(ctx, `SELECT id FROM gateway_quota_state WHERE id=1 FOR UPDATE`); e != nil {
		return v, e
	}
	if _, e = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(78113934)`); e != nil {
		return v, e
	}
	if v.ParentID != "" {
		var kind string
		var disabled bool
		if e = tx.QueryRow(ctx, `SELECT kind,disabled FROM gateway_quota_accounts WHERE id=$1 FOR SHARE`, v.ParentID).Scan(&kind, &disabled); e != nil || kind != "organization" || disabled {
			return v, ErrQuotaGovernanceInvalid
		}
	}
	if v.ID == "" {
		if v.Version != 0 {
			return v, ErrConflict
		}
		var count int
		if e = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_accounts`).Scan(&count); e != nil {
			return v, e
		}
		if count >= 500 {
			return v, ErrQuotaGovernanceInvalid
		}
		e = tx.QueryRow(ctx, `INSERT INTO gateway_quota_accounts(kind,name,parent_id,disabled)VALUES($1,$2,NULLIF($3,''),$4) RETURNING id,version,created_at`, v.Kind, v.Name, v.ParentID, v.Disabled).Scan(&v.ID, &v.Version, &v.CreatedAt)
	} else {
		var old QuotaAccount
		if e = tx.QueryRow(ctx, `SELECT kind,COALESCE(parent_id,''),version FROM gateway_quota_accounts WHERE id=$1 FOR UPDATE`, v.ID).Scan(&old.Kind, &old.ParentID, &old.Version); errors.Is(e, pgx.ErrNoRows) {
			return v, ErrIdentityNotFound
		}
		if e != nil {
			return v, e
		}
		if old.Version != v.Version {
			return v, ErrConflict
		}
		if old.Kind != v.Kind || old.ParentID != v.ParentID {
			return v, ErrQuotaGovernanceInvalid
		}
		e = tx.QueryRow(ctx, `UPDATE gateway_quota_accounts SET name=$2,disabled=$3,version=version+1 WHERE id=$1 RETURNING version,created_at`, v.ID, v.Name, v.Disabled).Scan(&v.Version, &v.CreatedAt)
	}
	if e != nil {
		return v, e
	}
	if e = quotaGovernanceAudit(ctx, tx, "quota.account.upsert", v.ID, request, v.Version); e != nil {
		return v, e
	}
	return v, tx.Commit(ctx)
}
func (s *Store) QuotaAttributions(ctx context.Context) ([]QuotaAttribution, error) {
	rows, e := s.pool.Query(ctx, `SELECT key_id,COALESCE(user_id,''),COALESCE(project_id,''),COALESCE(organization_id,''),version,disabled FROM gateway_quota_attributions ORDER BY key_id LIMIT 500`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []QuotaAttribution{}
	for rows.Next() {
		var v QuotaAttribution
		if e = rows.Scan(&v.KeyID, &v.UserID, &v.ProjectID, &v.OrganizationID, &v.Version, &v.Disabled); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (s *Store) WriteQuotaAttribution(ctx context.Context, v QuotaAttribution, request string) (QuotaAttribution, error) {
	if v.KeyID == "" || v.Version < 0 || v.UserID == "" && v.ProjectID == "" && v.OrganizationID == "" && !v.Disabled {
		return v, ErrQuotaGovernanceInvalid
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return v, e
	}
	defer tx.Rollback(ctx)
	if e = quotaAdminTx(ctx, tx); e != nil {
		return v, e
	}
	if _, e = tx.Exec(ctx, `SELECT id FROM gateway_quota_state WHERE id=1 FOR UPDATE`); e != nil {
		return v, e
	}
	// Owner user is a financial attribution, never inferred from principal/email/claim. Require a live team membership.
	var team string
	if e = tx.QueryRow(ctx, `SELECT k.team_id FROM gateway_managed_keys k JOIN gateway_teams t ON t.id=k.team_id WHERE k.id=$1 AND k.deleted_at IS NULL AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at>clock_timestamp()) AND t.deleted_at IS NULL FOR SHARE OF k,t`, v.KeyID).Scan(&team); e != nil {
		return v, ErrQuotaGovernanceInvalid
	}
	if v.UserID != "" {
		var ok bool
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_console_users u JOIN gateway_effective_user_teams m ON m.user_id=u.id WHERE u.id=$1 AND u.disabled_at IS NULL AND m.team_id=$2)`, v.UserID, team).Scan(&ok); e != nil {
			return v, e
		}
		if !ok {
			return v, ErrQuotaGovernanceInvalid
		}
	}
	if v.ProjectID != "" {
		var parent string
		var disabled bool
		var kind string
		if e = tx.QueryRow(ctx, `SELECT kind,COALESCE(parent_id,''),disabled FROM gateway_quota_accounts WHERE id=$1 FOR SHARE`, v.ProjectID).Scan(&kind, &parent, &disabled); e != nil || kind != "project" || disabled || parent != v.OrganizationID {
			return v, ErrQuotaGovernanceInvalid
		}
	}
	if v.OrganizationID != "" {
		var ok bool
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_quota_accounts WHERE id=$1 AND kind='organization' AND NOT disabled)`, v.OrganizationID).Scan(&ok); e != nil {
			return v, e
		}
		if !ok {
			return v, ErrQuotaGovernanceInvalid
		}
	}
	if _, e = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(78113934)`); e != nil {
		return v, e
	}
	var count int
	if e = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_attributions`).Scan(&count); e != nil {
		return v, e
	}
	var current int64
	e = tx.QueryRow(ctx, `SELECT version FROM gateway_quota_attributions WHERE key_id=$1 FOR UPDATE`, v.KeyID).Scan(&current)
	if e != nil && !errors.Is(e, pgx.ErrNoRows) {
		return v, e
	}
	if current != v.Version {
		return v, ErrConflict
	}
	if current == 0 && count >= 500 {
		return v, ErrQuotaGovernanceInvalid
	}
	v.Version++
	_, e = tx.Exec(ctx, `INSERT INTO gateway_quota_attributions(key_id,user_id,project_id,organization_id,version,disabled)VALUES($1,NULLIF($2,''),NULLIF($3,''),NULLIF($4,''),$5,$6)ON CONFLICT(key_id)DO UPDATE SET user_id=EXCLUDED.user_id,project_id=EXCLUDED.project_id,organization_id=EXCLUDED.organization_id,version=EXCLUDED.version,disabled=EXCLUDED.disabled`, v.KeyID, v.UserID, v.ProjectID, v.OrganizationID, v.Version, v.Disabled)
	if e != nil {
		return v, e
	}
	if e = quotaGovernanceAudit(ctx, tx, "quota.attribution.upsert", v.KeyID, request, v.Version); e != nil {
		return v, e
	}
	return v, tx.Commit(ctx)
}

func quotaAttributionTx(ctx context.Context, tx pgx.Tx, key, team string) (QuotaAttribution, error) {
	v := QuotaAttribution{KeyID: key}
	var raw QuotaAttribution
	e := tx.QueryRow(ctx, `SELECT COALESCE(a.user_id,''),COALESCE(a.project_id,''),COALESCE(a.organization_id,''),a.version,a.disabled FROM gateway_quota_attributions a WHERE a.key_id=$1 FOR SHARE`, key).Scan(&raw.UserID, &raw.ProjectID, &raw.OrganizationID, &raw.Version, &raw.Disabled)
	if errors.Is(e, pgx.ErrNoRows) {
		return v, nil
	}
	if e != nil {
		return v, e
	}
	if raw.Disabled {
		return v, nil
	}
	// Disabling an attributed entity or removing membership cannot silently remove its budget ceiling.
	if raw.UserID != "" {
		var ok bool
		e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_console_users u JOIN gateway_effective_user_teams m ON m.user_id=u.id JOIN gateway_teams t ON t.id=m.team_id WHERE u.id=$1 AND u.disabled_at IS NULL AND m.team_id=$2 AND t.deleted_at IS NULL)`, raw.UserID, team).Scan(&ok)
		if e != nil {
			return v, e
		}
		if !ok {
			return v, ErrQuotaGovernanceInvalid
		}
	}
	for _, pair := range []struct{ id, kind string }{{raw.ProjectID, "project"}, {raw.OrganizationID, "organization"}} {
		if pair.id == "" {
			continue
		}
		var ok bool
		e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_quota_accounts WHERE id=$1 AND kind=$2 AND NOT disabled)`, pair.id, pair.kind).Scan(&ok)
		if e != nil {
			return v, e
		}
		if !ok {
			return v, ErrQuotaGovernanceInvalid
		}
	}
	raw.KeyID = key
	return raw, nil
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
	case "project", "organization":
		var ok bool
		e := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_quota_accounts WHERE id=$1 AND kind=$2 AND NOT disabled)`, id, subject).Scan(&ok)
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
