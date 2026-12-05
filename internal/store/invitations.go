package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrInvitationInvalid deliberately covers unknown, used, revoked and expired
// tokens: the public acceptance endpoint must not reveal which one applies.
var ErrInvitationInvalid = identityrepo.ErrInvitationInvalid
var ErrInvitationRoleDisabled = identityrepo.ErrInvitationRoleDisabled

type Invitation = identityrepo.Invitation

func migrateInvitations(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=38)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	for _, q := range []string{
		`CREATE TABLE gateway_console_invitations(id TEXT PRIMARY KEY,name TEXT NOT NULL CHECK(char_length(name) BETWEEN 2 AND 128),role TEXT NOT NULL,team_ids TEXT[] NOT NULL,roles JSONB NOT NULL DEFAULT '{}'::jsonb CHECK(jsonb_typeof(roles)='object'),token_sha256 BYTEA NOT NULL UNIQUE,created_by TEXT NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT now(),expires_at TIMESTAMPTZ NOT NULL,accepted_at TIMESTAMPTZ,accepted_user_id TEXT REFERENCES gateway_console_users(id),revoked_at TIMESTAMPTZ,batch_key TEXT,batch_row INTEGER,CHECK(expires_at>created_at),CHECK((batch_key IS NULL)=(batch_row IS NULL)),UNIQUE(batch_key,batch_row))`,
		`CREATE INDEX gateway_console_invitations_pending_idx ON gateway_console_invitations(created_at DESC,id) WHERE accepted_at IS NULL AND revoked_at IS NULL`,
		`INSERT INTO gateway_schema_migrations(version) VALUES(38)`,
	} {
		if _, e := tx.Exec(ctx, q); e != nil {
			return e
		}
	}
	return nil
}

const invitationColumns = `id,name,role,team_ids,roles,created_by,created_at,expires_at,accepted_at,coalesce(accepted_user_id,''),revoked_at,CASE WHEN accepted_at IS NOT NULL THEN 'accepted' WHEN revoked_at IS NOT NULL THEN 'revoked' WHEN expires_at<=now() THEN 'expired' ELSE 'pending' END,coalesce(email,''),sso_only,emailed_at,coalesce(organization_id,'')`

func scanInvitation(row pgx.Row) (Invitation, error) {
	var inv Invitation
	var roles map[string]string
	err := row.Scan(&inv.ID, &inv.Name, &inv.Role, &inv.TeamIDs, &roles, &inv.CreatedBy, &inv.CreatedAt, &inv.ExpiresAt, &inv.AcceptedAt, &inv.AcceptedUserID, &inv.RevokedAt, &inv.Status, &inv.Email, &inv.SSOOnly, &inv.EmailedAt, &inv.OrganizationID)
	inv.Memberships = []Membership{}
	for _, teamID := range inv.TeamIDs {
		inv.Memberships = append(inv.Memberships, Membership{TeamID: teamID, Role: membershipRole(inv.Role, roles, teamID)})
	}
	return inv, err
}

// CreateInvitation stores only the token hash. Teams are checked now and again
// at acceptance, because they may be deleted while the invitation is pending.
func (s *Store) CreateInvitation(ctx context.Context, id, name, role string, teamIDs []string, roles map[string]string, digest []byte, expires time.Time, actor, requestID string) (Invitation, error) {
	inv, _, err := s.CreateInvitationInBatch(ctx, id, name, role, teamIDs, roles, digest, expires, "", 0, actor, requestID)
	return inv, err
}

// CreateInvitationInBatch makes bulk imports idempotent: a repeated
// (batch key, row) returns the existing invitation with created=false and no
// new token, so retrying a partially applied import never duplicates people.
func (s *Store) CreateInvitationInBatch(ctx context.Context, id, name, role string, teamIDs []string, roles map[string]string, digest []byte, expires time.Time, batchKey string, batchRow int, actor, requestID string) (Invitation, bool, error) {
	return s.CreateInvitationDelivered(ctx, id, name, role, teamIDs, roles, digest, expires, batchKey, batchRow, InvitationDelivery{}, actor, requestID)
}

// InvitationDelivery carries the e-mail address and the SSO-only mode of an
// invitation (invitation_email).
type InvitationDelivery struct {
	Email   string
	SSOOnly bool
}

// CreateInvitationDelivered is CreateInvitationInBatch with delivery fields.
func (s *Store) CreateInvitationDelivered(ctx context.Context, id, name, role string, teamIDs []string, roles map[string]string, digest []byte, expires time.Time, batchKey string, batchRow int, delivery InvitationDelivery, actor, requestID string) (Invitation, bool, error) {
	if batchKey != "" {
		// A batch key is the importing organization's (invitationScope;
		// none for a global administrator): another organization's row
		// with the same key is neither read nor in the way (migration 420).
		existing, err := scanInvitation(s.pool.QueryRow(ctx, `SELECT `+invitationColumns+` FROM gateway_console_invitations WHERE batch_key=$1 AND batch_row=$2 AND COALESCE(organization_id,'')=$3`, batchKey, batchRow, invitationScope(ctx)))
		if err == nil {
			return existing, false, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return existing, false, err
		}
	}
	inv, err := s.createInvitation(ctx, id, name, role, teamIDs, roles, digest, expires, batchKey, batchRow, delivery, actor, requestID)
	if errors.Is(err, ErrIdentityExists) && batchKey != "" {
		// A concurrent retry inserted the same row first.
		existing, e := scanInvitation(s.pool.QueryRow(ctx, `SELECT `+invitationColumns+` FROM gateway_console_invitations WHERE batch_key=$1 AND batch_row=$2 AND COALESCE(organization_id,'')=$3`, batchKey, batchRow, invitationScope(ctx)))
		if e == nil {
			return existing, false, nil
		}
	}
	return inv, err == nil, err
}

func (s *Store) createInvitation(ctx context.Context, id, name, role string, teamIDs []string, roles map[string]string, digest []byte, expires time.Time, batchKey string, batchRow int, delivery InvitationDelivery, actor, requestID string) (Invitation, error) {
	ordered := append([]string{}, teamIDs...)
	sort.Strings(ordered)
	if roles == nil {
		roles = map[string]string{}
	}
	rawRoles, err := json.Marshal(roles)
	if err != nil {
		return Invitation{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Invitation{}, err
	}
	defer tx.Rollback(ctx)
	for _, teamID := range ordered {
		if err = lockActiveTeam(ctx, tx, teamID); err != nil {
			return Invitation{}, err
		}
	}
	// An organization admin's invitation, or one a global
	// administrator places in an organization, joins that organization.
	org, err := invitationOrganization(ctx, tx, role, ordered)
	if err != nil {
		return Invitation{}, err
	}
	inv, err := scanInvitation(tx.QueryRow(ctx, `INSERT INTO gateway_console_invitations(id,name,role,team_ids,roles,token_sha256,created_by,expires_at,batch_key,batch_row,email,sso_only,organization_id) VALUES($1,$2,$3,$4,$5::jsonb,$6,$7,$8,NULLIF($9,''),CASE WHEN $9='' THEN NULL ELSE $10::integer END,NULLIF($11,''),$12,NULLIF($13,'')) RETURNING `+invitationColumns, id, name, role, ordered, rawRoles, digest, actor, expires, batchKey, batchRow, delivery.Email, delivery.SSOOnly, org))
	if err != nil {
		return inv, duplicate(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id,organization_id) VALUES ('invitation.create',$1,$2,$3,$4)`, id, actor, requestID, org); err != nil {
		return inv, err
	}
	return inv, tx.Commit(ctx)
}

func (s *Store) ListInvitations(ctx context.Context, includeClosed bool) ([]Invitation, error) {
	out := []Invitation{}
	rows, err := s.pool.Query(ctx, `SELECT `+invitationColumns+` FROM gateway_console_invitations WHERE ($1 OR (accepted_at IS NULL AND revoked_at IS NULL AND expires_at>now())) AND ($2='' OR organization_id=$2) ORDER BY created_at DESC,id DESC LIMIT 200`, includeClosed, organizationScope(ctx))
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		inv, err := scanInvitation(rows)
		if err != nil {
			return out, err
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

func (s *Store) RevokeInvitation(ctx context.Context, id, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE gateway_console_invitations SET revoked_at=now() WHERE id=$1 AND accepted_at IS NULL AND revoked_at IS NULL AND ($2='' OR organization_id=$2)`, id, organizationScope(ctx))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIdentityNotFound
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id,organization_id) SELECT 'invitation.revoke',$1,$2,$3,COALESCE(organization_id,'') FROM gateway_console_invitations WHERE id=$1`, id, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AcceptInvitation consumes the invitation and creates the user in one
// transaction. The row lock makes a replay or a concurrent second accept see
// the invitation as used. roleEnabled re-checks the current role flags.
func (s *Store) AcceptInvitation(ctx context.Context, inviteDigest, userDigest []byte, roleEnabled func(string) bool, requestID string) (ConsoleUser, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ConsoleUser{}, err
	}
	defer tx.Rollback(ctx)
	inv, err := scanInvitation(tx.QueryRow(ctx, `SELECT `+invitationColumns+` FROM gateway_console_invitations WHERE token_sha256=$1 FOR UPDATE`, inviteDigest))
	if errors.Is(err, pgx.ErrNoRows) {
		return ConsoleUser{}, ErrInvitationInvalid
	}
	if err != nil {
		return ConsoleUser{}, err
	}
	if inv.Status != "pending" {
		return ConsoleUser{}, ErrInvitationInvalid
	}
	if inv.SSOOnly {
		return ConsoleUser{}, ErrInvitationSSOOnly
	}
	if !roleEnabled(inv.Role) {
		return ConsoleUser{}, ErrInvitationRoleDisabled
	}
	roles := map[string]string{}
	for _, m := range inv.Memberships {
		roles[m.TeamID] = m.Role
	}
	if err = invitationIssuerLive(ctx, tx, inv); err != nil {
		return ConsoleUser{}, err
	}
	if inv.OrganizationID != "" {
		ctx = WithUserOrganization(ctx, inv.OrganizationID)
	}
	u, err := createConsoleUserTx(ctx, tx, inv.Name, inv.Role, inv.TeamIDs, roles, userDigest, "invitation:"+inv.ID, requestID)
	if err != nil {
		return u, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_console_invitations SET accepted_at=now(),accepted_user_id=$2 WHERE id=$1`, inv.ID, u.ID); err != nil {
		return u, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id,organization_id) VALUES ('invitation.accept',$1,$2,$3,$4)`, inv.ID, "invitation:"+inv.ID, requestID, inv.OrganizationID); err != nil {
		return u, err
	}
	return u, tx.Commit(ctx)
}
