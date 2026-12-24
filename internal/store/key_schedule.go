package store

import (
	"context"
	"crypto/subtle"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"time"
)

const scheduleColumns = `key_id,version,credential_id,credential_version,parent_credential_version,status,activate_at,overlap_seconds,expires_at,expires_in,created_at,confirmed_at,activated_at,cancelled_at,last_error,request_id,trace_id`

func scanKeySchedule(row pgx.Row) (v KeyRotationSchedule, e error) {
	e = row.Scan(&v.KeyID, &v.Version, &v.CredentialID, &v.CredentialVersion, &v.ParentCredentialVersion, &v.Status, &v.ActivateAt, &v.OverlapSeconds, &v.ExpiresAt, &v.ExpiresIn, &v.CreatedAt, &v.ConfirmedAt, &v.ActivatedAt, &v.CancelledAt, &v.LastError, &v.RequestID, &v.TraceID)
	return
}
func (s *Store) ManagedKeyRotationSchedule(ctx context.Context, id string, teams []string) (KeyRotationScheduleView, error) {
	var out KeyRotationScheduleView
	tx, e := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	e = tx.QueryRow(ctx, `SELECT id,credential_version,team_id FROM gateway_managed_keys WHERE id=$1 AND deleted_at IS NULL AND ($2::text[] IS NULL OR team_id=ANY($2))`, id, teams).Scan(&out.KeyID, &out.CredentialVersion, &out.Team)
	if errors.Is(e, pgx.ErrNoRows) {
		return out, ErrIdentityNotFound
	}
	if e != nil {
		return out, e
	}
	v, e := scanKeySchedule(tx.QueryRow(ctx, `SELECT `+scheduleColumns+` FROM gateway_key_rotation_schedules WHERE key_id=$1`, id))
	if e == nil {
		out.Version = v.Version
		out.Schedule = &v
	} else if !errors.Is(e, pgx.ErrNoRows) {
		return out, e
	}
	return out, tx.Commit(ctx)
}
func keyScheduleVersion(ctx context.Context, tx pgx.Tx, id string) (v KeyRotationSchedule, exists bool, e error) {
	v, e = scanKeySchedule(tx.QueryRow(ctx, `SELECT `+scheduleColumns+` FROM gateway_key_rotation_schedules WHERE key_id=$1 FOR UPDATE`, id))
	if errors.Is(e, pgx.ErrNoRows) {
		return v, false, nil
	}
	return v, e == nil, e
}
func (s *Store) PrepareManagedKeyRotation(ctx context.Context, in PrepareManagedKeyRotationInput) (KeyRotationSchedule, error) {
	var out KeyRotationSchedule
	if in.Version < 0 || in.CredentialVersion < 0 || len(in.Digest) != 32 || len(in.ConfirmationDigest) != 32 || in.OverlapSeconds < 0 || in.OverlapSeconds > 86400 || !config.ValidKeyExpiry(in.ActivateAt) {
		return out, ErrKeyScheduleInput
	}
	if !in.ExpiresAt.IsZero() && in.ExpiresIn != "" {
		return out, ErrKeyExpiry
	}
	if in.ExpiresIn != "" {
		if _, e := config.ParseKeyDuration(in.ExpiresIn, false); e != nil {
			return out, ErrKeyExpiry
		}
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	key, e := lockRotationKey(ctx, tx, in.KeyID, in.UserID)
	if e != nil {
		return out, e
	}
	if e = refuseGatewayToolScope(key.scopes, in.RefuseScopes); e != nil {
		return out, e
	}
	if e = keySecurityAction(ctx, tx, key.team, "scheduled_key_rotation"); e != nil {
		return out, e
	}
	if key.version != in.CredentialVersion {
		return out, ErrConflict
	}
	if e = validateOwnerTx(ctx, tx, key.team, key.owner); e != nil {
		return out, e
	}
	if c, ok := keySecurityPolicy(ctx); ok {
		if e = rotationTeamPolicy(ctx, tx, key, c.config.TeamPolicies, c.config.Features["team_policy_enforcement"]); e != nil {
			return out, e
		}
	}
	if e = enforceKeyPolicy(ctx, key.owner, key.tags, false, false); e != nil {
		return out, e
	}
	prior, exists, e := keyScheduleVersion(ctx, tx, in.KeyID)
	if e != nil {
		return out, e
	}
	if prior.Version != in.Version {
		return out, ErrConflict
	}
	if exists && (prior.Status == "prepared" || prior.Status == "armed" || prior.Status == "blocked") {
		return out, ErrKeySchedulePending
	}
	var now time.Time
	if e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		return out, e
	}
	if !in.ActivateAt.After(now) {
		return out, ErrKeyScheduleInput
	}
	if key.expires != nil && !in.ActivateAt.Before(*key.expires) {
		return out, ErrKeyScheduleInput
	}
	if key.expires != nil && !key.expires.After(now) {
		return out, ErrRotationInactive
	}
	var expiry *time.Time
	var p *config.KeyPolicy
	if v, ok := keySecurityPolicy(ctx); ok && v.config.Features["key_policies"] {
		p = &v.policy.KeyPolicy
	}
	expiry, e = resolveKeyExpiry(in.ExpiresAt, in.ExpiresIn, in.ActivateAt, p)
	if e != nil {
		return out, e
	}
	if in.ExpiresIn != "" {
		expiry = nil
	}
	var pending bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_key_credentials WHERE key_id=$1 AND version<>$2 AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at>$3) AND (retire_at IS NULL OR retire_at>$3))`, in.KeyID, key.version, now).Scan(&pending); e != nil {
		return out, e
	}
	if pending {
		return out, ErrRotationPending
	}
	var next int64
	if e = tx.QueryRow(ctx, `SELECT COALESCE(MAX(version),-1)+1 FROM gateway_key_credentials WHERE key_id=$1`, in.KeyID).Scan(&next); e != nil {
		return out, e
	}
	var credential string
	if e = tx.QueryRow(ctx, `INSERT INTO gateway_key_credentials(key_id,version,secret_sha256,expires_at,revoked_at,pending_activation,request_id)VALUES($1,$2,$3,$4,$5,true,$6)RETURNING id`, in.KeyID, next, in.Digest, expiry, now, in.RequestID).Scan(&credential); e != nil {
		return out, duplicate(e)
	}
	out, e = scanKeySchedule(tx.QueryRow(ctx, `INSERT INTO gateway_key_rotation_schedules(key_id,version,credential_id,credential_version,parent_credential_version,status,activate_at,overlap_seconds,expires_at,expires_in,confirmation_sha256,actor_user_id,request_id,trace_id,span_id)VALUES($1,$2,$3,$4,$5,'prepared',$6,$7,$8,$9,$10,$11,$12,$13,$14)ON CONFLICT(key_id)DO UPDATE SET version=EXCLUDED.version,credential_id=EXCLUDED.credential_id,credential_version=EXCLUDED.credential_version,parent_credential_version=EXCLUDED.parent_credential_version,status='prepared',activate_at=EXCLUDED.activate_at,overlap_seconds=EXCLUDED.overlap_seconds,expires_at=EXCLUDED.expires_at,expires_in=EXCLUDED.expires_in,confirmation_sha256=EXCLUDED.confirmation_sha256,actor_user_id=EXCLUDED.actor_user_id,created_at=clock_timestamp(),confirmed_at=NULL,activated_at=NULL,cancelled_at=NULL,last_error='',request_id=EXCLUDED.request_id,trace_id=EXCLUDED.trace_id,span_id=EXCLUDED.span_id RETURNING `+scheduleColumns, in.KeyID, in.Version+1, credential, next, key.version, in.ActivateAt.UTC(), in.OverlapSeconds, expiry, in.ExpiresIn, in.ConfirmationDigest, in.UserID, in.RequestID, in.TraceID, in.SpanID))
	if e != nil {
		return out, e
	}
	if e = touchLockedManagedKey(ctx, tx, in.KeyID); e != nil {
		return out, e
	}
	if e = keyScheduleAudit(ctx, tx, "key.rotation.prepare", in.KeyID, in.RequestID); e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}
func (s *Store) ConfirmManagedKeyRotation(ctx context.Context, in ConfirmManagedKeyRotationInput) (KeyRotationSchedule, error) {
	var out KeyRotationSchedule
	if len(in.Digest) != 32 {
		return out, ErrKeyConfirmation
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	key, e := lockRotationKey(ctx, tx, in.KeyID, in.UserID)
	if e != nil {
		return out, e
	}
	if e = refuseGatewayToolScope(key.scopes, in.RefuseScopes); e != nil {
		return out, e
	}
	if e = keySecurityAction(ctx, tx, key.team, "scheduled_key_rotation"); e != nil {
		return out, e
	}
	v, exists, e := keyScheduleVersion(ctx, tx, in.KeyID)
	if e != nil {
		return out, e
	}
	if !exists {
		return out, ErrIdentityNotFound
	}
	if v.Version != in.Version || v.ParentCredentialVersion != key.version {
		return out, ErrConflict
	}
	if v.Status != "prepared" {
		return out, ErrKeyScheduleState
	}
	var digest []byte
	if e = tx.QueryRow(ctx, `SELECT confirmation_sha256 FROM gateway_key_rotation_schedules WHERE key_id=$1`, in.KeyID).Scan(&digest); e != nil {
		return out, e
	}
	if subtle.ConstantTimeCompare(digest, in.Digest) != 1 {
		return out, ErrKeyConfirmation
	}
	if e = validateOwnerTx(ctx, tx, key.team, key.owner); e != nil {
		return out, e
	}
	if c, ok := keySecurityPolicy(ctx); ok {
		if e = rotationTeamPolicy(ctx, tx, key, c.config.TeamPolicies, c.config.Features["team_policy_enforcement"]); e != nil {
			return out, e
		}
	}
	if e = enforceKeyPolicy(ctx, key.owner, key.tags, false, false); e != nil {
		return out, e
	}
	out, e = scanKeySchedule(tx.QueryRow(ctx, `UPDATE gateway_key_rotation_schedules SET status='armed',version=version+1,confirmed_at=clock_timestamp(),actor_user_id=$2,request_id=$3,trace_id=$4,span_id=$5 WHERE key_id=$1 RETURNING `+scheduleColumns, in.KeyID, in.UserID, in.RequestID, in.TraceID, in.SpanID))
	if e != nil {
		return out, e
	}
	if e = touchLockedManagedKey(ctx, tx, in.KeyID); e != nil {
		return out, e
	}
	if e = keyScheduleAudit(ctx, tx, "key.rotation.confirm", in.KeyID, in.RequestID); e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}
func (s *Store) CancelManagedKeyRotation(ctx context.Context, id string, version int64, userID, requestID, traceID string) (KeyRotationSchedule, error) {
	ctx = context.WithValue(ctx, keyRecoveryKey{}, true)
	var out KeyRotationSchedule
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	_, e = lockRotationKey(ctx, tx, id, userID)
	if e != nil {
		return out, e
	}
	v, exists, e := keyScheduleVersion(ctx, tx, id)
	if e != nil {
		return out, e
	}
	if !exists {
		return out, ErrIdentityNotFound
	}
	if v.Version != version {
		return out, ErrConflict
	}
	if v.Status != "prepared" && v.Status != "armed" && v.Status != "blocked" {
		return out, ErrKeyScheduleState
	}
	out, e = scanKeySchedule(tx.QueryRow(ctx, `UPDATE gateway_key_rotation_schedules SET status='cancelled',version=version+1,cancelled_at=clock_timestamp(),request_id=$2,trace_id=$3 WHERE key_id=$1 RETURNING `+scheduleColumns, id, requestID, traceID))
	if e != nil {
		return out, e
	}
	if e = touchLockedManagedKey(ctx, tx, id); e != nil {
		return out, e
	}
	if e = keyScheduleAudit(ctx, tx, "key.rotation.cancel", id, requestID); e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}

// touchLockedManagedKey records a change stored in a rotation or credential
// row. The caller already holds the key row lock.
func touchLockedManagedKey(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `UPDATE gateway_managed_keys SET updated_at=clock_timestamp() WHERE id=$1`, id)
	return err
}

func keyScheduleAudit(ctx context.Context, tx pgx.Tx, action, id, request string) error {
	_, e := tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id)VALUES($1,$2,$3,$4)`, action, id, auditActor(ctx), request)
	return e
}
