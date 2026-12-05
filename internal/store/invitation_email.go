package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// E-mail delivery of console invitations (invitation_email). The
// console override of the SMTP settings is one versioned row whose body is
// NULL while delivery follows the YAML base; the password is ciphertext the
// gateway seals with the provider keyring. Invitations gain the address they
// were sent to, an SSO-only mode and the time they were mailed; expiry is
// recorded once in the audit trail by a sweep.

// ErrInvitationSSOOnly refuses the token acceptance of an invitation that
// only pre-provisions a user for SSO sign-in.
var ErrInvitationSSOOnly = errors.New("invitation requires single sign-on")

// InvitationEmailRecord is the console override of the delivery settings.
// Body is nil when delivery follows the YAML base.
type InvitationEmailRecord struct {
	Body               []byte
	PasswordCiphertext []byte
	Version            int64
	UpdatedBy          string
	UpdatedAt          time.Time
}

func migrateInvitationEmail(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=172)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_invitation_email_settings(
 id SMALLINT PRIMARY KEY CHECK(id=1),
 body JSONB CHECK(body IS NULL OR (jsonb_typeof(body)='object' AND octet_length(body::text)<=4096)),
 password_ciphertext BYTEA CHECK(password_ciphertext IS NULL OR octet_length(password_ciphertext)<=4096),
 version BIGINT NOT NULL CHECK(version>0),
 updated_by TEXT NOT NULL,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 CHECK(body IS NOT NULL OR password_ciphertext IS NULL));
ALTER TABLE gateway_console_invitations ADD COLUMN email TEXT CHECK(email IS NULL OR char_length(email) BETWEEN 3 AND 320),
 ADD COLUMN sso_only BOOLEAN NOT NULL DEFAULT false,
 ADD COLUMN emailed_at TIMESTAMPTZ,
 ADD COLUMN expiry_audited_at TIMESTAMPTZ;
CREATE INDEX gateway_console_invitations_expiry_idx ON gateway_console_invitations(expires_at) WHERE accepted_at IS NULL AND revoked_at IS NULL AND expiry_audited_at IS NULL;
ALTER TABLE gateway_federated_identities ADD COLUMN origin TEXT NOT NULL DEFAULT 'jit' CHECK(origin IN('jit','invitation'));
INSERT INTO gateway_schema_migrations(version) VALUES(172)`)
	return e
}

// InvitationEmailSettings returns the console override, or nil and version 0
// when none was ever written.
func (s *Store) InvitationEmailSettings(ctx context.Context) (*InvitationEmailRecord, error) {
	r := &InvitationEmailRecord{}
	err := s.pool.QueryRow(ctx, `SELECT body,password_ciphertext,version,updated_by,updated_at FROM gateway_invitation_email_settings WHERE id=1`).Scan(&r.Body, &r.PasswordCiphertext, &r.Version, &r.UpdatedBy, &r.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return &InvitationEmailRecord{}, nil
	}
	return r, err
}

// SetInvitationEmailSettings replaces the override when version matches the
// stored one (0 before the first write). A nil body reverts to the YAML base
// and drops the stored password. keepPassword keeps the stored ciphertext.
func (s *Store) SetInvitationEmailSettings(ctx context.Context, body, passwordCiphertext []byte, keepPassword bool, version int64, actor, requestID string) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var current int64
	var stored []byte
	err = tx.QueryRow(ctx, `SELECT version,password_ciphertext FROM gateway_invitation_email_settings WHERE id=1 FOR UPDATE`).Scan(&current, &stored)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	if current != version {
		return 0, ErrConflict
	}
	if body == nil && current == 0 {
		return 0, ErrIdentityNotFound
	}
	if keepPassword && body != nil {
		passwordCiphertext = stored
	}
	if body == nil {
		passwordCiphertext = nil
	}
	next := current + 1
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_invitation_email_settings(id,body,password_ciphertext,version,updated_by) VALUES(1,$1,$2,$3,$4) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body,password_ciphertext=EXCLUDED.password_ciphertext,version=EXCLUDED.version,updated_by=EXCLUDED.updated_by,updated_at=clock_timestamp()`, body, passwordCiphertext, next, actor); err != nil {
		return 0, err
	}
	action := "invitation_email.update"
	if body == nil {
		action = "invitation_email.revert"
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ($1,'invitation_email',$2,$3)`, action, actor, requestID); err != nil {
		return 0, err
	}
	return next, tx.Commit(ctx)
}

// RecordInvitationEmail audits one delivery attempt of a pending invitation.
// A failed delivery revokes the invitation in the same transaction, so no
// token that never reached its recipient stays usable.
func (s *Store) RecordInvitationEmail(ctx context.Context, id string, delivered bool, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	update, action := `UPDATE gateway_console_invitations SET emailed_at=clock_timestamp() WHERE id=$1 AND accepted_at IS NULL AND revoked_at IS NULL`, "invitation.email_sent"
	if !delivered {
		update, action = `UPDATE gateway_console_invitations SET revoked_at=now() WHERE id=$1 AND accepted_at IS NULL AND revoked_at IS NULL`, "invitation.email_failed"
	}
	tag, err := tx.Exec(ctx, update, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIdentityNotFound
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ($1,$2,$3,$4)`, action, id, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AuditExpiredInvitations records, once, each pending invitation whose
// expiry has passed. It returns how many it recorded (at most limit).
func (s *Store) AuditExpiredInvitations(ctx context.Context, limit int, requestID string) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `WITH expired AS (
 SELECT id FROM gateway_console_invitations WHERE accepted_at IS NULL AND revoked_at IS NULL AND expiry_audited_at IS NULL AND expires_at<=now() ORDER BY expires_at,id LIMIT $1 FOR UPDATE SKIP LOCKED),
marked AS (UPDATE gateway_console_invitations i SET expiry_audited_at=now() FROM expired e WHERE i.id=e.id RETURNING i.id)
INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) SELECT 'invitation.expire',id,'system',$2 FROM marked`, limit, requestID)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), tx.Commit(ctx)
}

// PendingSSOInvitation reports whether digest names a pending SSO-only
// invitation. It never says why one is not usable.
func (s *Store) PendingSSOInvitation(ctx context.Context, digest []byte) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_console_invitations WHERE token_sha256=$1 AND sso_only AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at>now())`, digest).Scan(&ok)
	return ok, err
}

// AcceptInvitationFederated consumes a pending SSO-only invitation for a
// verified federated identity in one transaction: it creates the invited user
// with the invitation's role and teams (checked now), links the identity to
// it and records the acceptance. The user gets no usable console token.
// emailAsserted reports that the IdP sent an e-mail at all; for an e-mailed
// invitation that e-mail must then be verified (verifiedEmail) and equal to
// the invited address, so an unverified or ambiguous one is refused.
func (s *Store) AcceptInvitationFederated(ctx context.Context, digest []byte, protocol, issuer, subject, verifiedEmail string, emailAsserted bool, roleEnabled func(string) bool, unusableTokenDigest []byte, requestID string) (ConsoleUser, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ConsoleUser{}, err
	}
	defer tx.Rollback(ctx)
	// The same federated MFA fence as a JIT creation: a policy change after
	// the assertion was verified refuses the claim.
	if err = lockFederatedMFAProof(ctx, tx); err != nil {
		return ConsoleUser{}, err
	}
	inv, err := scanInvitation(tx.QueryRow(ctx, `SELECT `+invitationColumns+` FROM gateway_console_invitations WHERE token_sha256=$1 FOR UPDATE`, digest))
	if errors.Is(err, pgx.ErrNoRows) {
		return ConsoleUser{}, ErrInvitationInvalid
	}
	if err != nil {
		return ConsoleUser{}, err
	}
	if inv.Status != "pending" || !inv.SSOOnly {
		return ConsoleUser{}, ErrInvitationInvalid
	}
	if inv.Email != "" && (emailAsserted || verifiedEmail != "") && !strings.EqualFold(inv.Email, verifiedEmail) {
		return ConsoleUser{}, ErrInvitationInvalid
	}
	if requireVerifiedEmail(ctx) && verifiedEmail == "" {
		// require_verified_email: no verified e-mail, no claim.
		return ConsoleUser{}, ErrInvitationInvalid
	}
	if err = invitationIssuerLive(ctx, tx, inv); err != nil {
		return ConsoleUser{}, err
	}
	if inv.OrganizationID != "" {
		// The invited user joins the invitation's organization; its teams are
		// checked against it again now.
		ctx = WithUserOrganization(ctx, inv.OrganizationID)
	}
	if !roleEnabled(inv.Role) {
		return ConsoleUser{}, ErrInvitationRoleDisabled
	}
	var linked bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_federated_identities WHERE protocol=$1 AND issuer=$2 AND subject=$3)`, protocol, issuer, subject).Scan(&linked); err != nil {
		return ConsoleUser{}, err
	}
	if linked {
		return ConsoleUser{}, ErrInvitationInvalid
	}
	roles := map[string]string{}
	for _, m := range inv.Memberships {
		roles[m.TeamID] = m.Role
	}
	u, err := createConsoleUserTx(ctx, tx, inv.Name, inv.Role, inv.TeamIDs, roles, unusableTokenDigest, "invitation:"+inv.ID, requestID)
	if err != nil {
		return u, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_federated_identities(protocol,issuer,subject,user_id,state,email,origin,decided_at,decided_by) VALUES($1,$2,$3,$4,'approved',$5,'invitation',now(),$6)`, protocol, issuer, subject, u.ID, inv.Email, "invitation:"+inv.ID); err != nil {
		return u, duplicate(err)
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_console_invitations SET accepted_at=now(),accepted_user_id=$2 WHERE id=$1`, inv.ID, u.ID); err != nil {
		return u, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id,organization_id) VALUES ('invitation.accept',$1,$2,$3,$4)`, inv.ID, "invitation:"+inv.ID+":"+protocol, requestID, inv.OrganizationID); err != nil {
		return u, err
	}
	return u, tx.Commit(ctx)
}

// FederatedLinkOrigin resolves a federated identity to its user, the link
// state and what created it ("jit" or "invitation"), so each feature only
// honors the links it made.
func (s *Store) FederatedLinkOrigin(ctx context.Context, protocol, issuer, subject string) (string, string, string, error) {
	var id, state, origin string
	err := s.pool.QueryRow(ctx, `SELECT user_id,state,origin FROM gateway_federated_identities WHERE protocol=$1 AND issuer=$2 AND subject=$3`, protocol, issuer, subject).Scan(&id, &state, &origin)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", ErrIdentityNotFound
	}
	return id, state, origin, err
}

// FederatedSessionOrigin returns the origin of the approved federated link of
// userID for protocol, or "" when there is none.
func (s *Store) FederatedSessionOrigin(ctx context.Context, protocol, userID string) (string, error) {
	var origin string
	err := s.pool.QueryRow(ctx, `SELECT origin FROM gateway_federated_identities WHERE protocol=$1 AND user_id=$2 AND state='approved'`, protocol, userID).Scan(&origin)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return origin, err
}
