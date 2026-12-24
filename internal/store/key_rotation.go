package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

var ErrRotationPending = identityrepo.ErrRotationPending
var ErrRotationInactive = identityrepo.ErrRotationInactive
var ErrRotationPrimary = identityrepo.ErrRotationPrimary
var ErrRotationInput = identityrepo.ErrRotationInput

type RotateManagedKeyInput = identityrepo.RotateManagedKeyInput

type KeyRotationResult = identityrepo.KeyRotationResult

type lockedRotationKey struct {
	team    string
	role    string
	models  []string
	scopes  []string
	version int64
	expires *time.Time
	owner   *config.KeyOwner
	tags    map[string]string
}

// GatewayToolScopeError refuses a rotation, or a change of owner, of a key
// that holds Scope, one of the scopes that let a key act as its owner on
// the gateway's own tools, for an actor who could not grant it. It is
// decided after the actor's reach: a key outside it is ErrIdentityNotFound
// whatever it holds, so a refusal never tells such an actor what a key it
// cannot see holds.
type GatewayToolScopeError struct{ Scope string }

func (e *GatewayToolScopeError) Error() string { return "the key holds " + e.Scope }

// refuseGatewayToolScope is the GatewayToolScopeError of the first scope of
// refuse a key holds, nil for none.
func refuseGatewayToolScope(scopes, refuse []string) error {
	for _, scope := range refuse {
		if slices.Contains(scopes, scope) {
			return &GatewayToolScopeError{Scope: scope}
		}
	}
	return nil
}

// Lock order matches membership edits and team deletion: named user, team, key.
// Parent revocation remains the authoritative kill switch for every credential.
func lockRotationKey(ctx context.Context, tx pgx.Tx, keyID, userID string) (lockedRotationKey, error) {
	var key lockedRotationKey
	if err := tx.QueryRow(ctx, `SELECT team_id FROM gateway_managed_keys WHERE id=$1 AND deleted_at IS NULL`, keyID).Scan(&key.team); errors.Is(err, pgx.ErrNoRows) {
		return key, ErrIdentityNotFound
	} else if err != nil {
		return key, err
	}
	role, err := authorizeScopedKeyAction(ctx, tx, userID, key.team, "keys:rotate")
	if errors.Is(err, ErrTeamForbidden) && !errors.Is(err, ErrActionNotDelegated) {
		return key, ErrIdentityNotFound
	} else if err != nil {
		return key, err
	}
	key.role = role
	if err = keySecurityControl(ctx, tx); err != nil {
		return key, err
	}
	var active bool
	if err := tx.QueryRow(ctx, `SELECT deleted_at IS NULL FROM gateway_teams WHERE id=$1 FOR UPDATE`, key.team).Scan(&active); errors.Is(err, pgx.ErrNoRows) {
		return key, ErrIdentityNotFound
	} else if err != nil {
		return key, err
	}
	if !active {
		return key, ErrIdentityNotFound
	}
	var revoked *time.Time
	var ownerKind, ownerID string
	if err := tx.QueryRow(ctx, `SELECT credential_version,expires_at,revoked_at,allowed_models,scopes,coalesce(owner_kind,''),coalesce(owner_id,''),tags FROM gateway_managed_keys WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, keyID).Scan(&key.version, &key.expires, &revoked, &key.models, &key.scopes, &ownerKind, &ownerID, &key.tags); errors.Is(err, pgx.ErrNoRows) {
		return key, ErrIdentityNotFound
	} else if err != nil {
		return key, err
	}
	if recovery, _ := ctx.Value(keyRecoveryKey{}).(bool); revoked != nil && !recovery {
		return key, ErrRotationInactive
	}
	if ownerKind != "" {
		key.owner = &config.KeyOwner{Kind: ownerKind, ID: ownerID}
	}
	return key, nil
}

func (s *Store) RotateManagedKey(ctx context.Context, in RotateManagedKeyInput) (KeyRotationResult, error) {
	var out KeyRotationResult
	if in.Version < 0 || in.OverlapSeconds < 0 || in.OverlapSeconds > 86400 || len(in.Digest) != 32 {
		return out, ErrRotationInput
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	key, err := lockRotationKey(ctx, tx, in.KeyID, in.UserID)
	if err != nil {
		return out, err
	}
	if err = refuseGatewayToolScope(key.scopes, in.RefuseScopes); err != nil {
		return out, err
	}
	if key.version != in.Version {
		return out, ErrConflict
	}
	if err := rotationTeamPolicy(ctx, tx, key, in.BasePolicies, in.PolicyEnabled); err != nil {
		return out, err
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return out, err
	}
	if v, ok := keySecurityPolicy(ctx); ok && v.config.Features["key_policies"] {
		if err = validateOwnerTx(ctx, tx, key.team, key.owner); err != nil {
			return out, err
		}
	}
	if err = enforceKeyPolicy(ctx, key.owner, key.tags, false, false); err != nil {
		return out, err
	}
	var policy *config.KeyPolicy
	if v, ok := keySecurityPolicy(ctx); ok && v.config.Features["key_policies"] {
		policy = &v.policy.KeyPolicy
	}
	expiry, err := resolveKeyExpiry(in.ExpiresAt, in.ExpiresIn, now, policy)
	if err != nil {
		return out, err
	}
	var scheduled bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_key_rotation_schedules WHERE key_id=$1 AND status IN('prepared','armed','blocked'))`, in.KeyID).Scan(&scheduled); err != nil {
		return out, err
	}
	if scheduled {
		return out, ErrKeySchedulePending
	}
	if key.expires != nil && !key.expires.After(now) {
		return out, ErrRotationInactive
	}
	var pending bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_key_credentials WHERE key_id=$1 AND version<>$2 AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at>$3) AND (retire_at IS NULL OR retire_at>$3))`, in.KeyID, key.version, now).Scan(&pending); err != nil {
		return out, err
	}
	if pending {
		return out, ErrRotationPending
	}
	var old KeyCredential
	if err := tx.QueryRow(ctx, `SELECT id,expires_at FROM gateway_key_credentials WHERE key_id=$1 AND version=$2 AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at>$3) AND (retire_at IS NULL OR retire_at>$3) FOR UPDATE`, in.KeyID, key.version, now).Scan(&old.ID, &old.ExpiresAt); errors.Is(err, pgx.ErrNoRows) {
		return out, ErrRotationInactive
	} else if err != nil {
		return out, err
	}
	retireAt := now.Add(time.Duration(in.OverlapSeconds) * time.Second)
	if old.ExpiresAt != nil && old.ExpiresAt.Before(retireAt) {
		retireAt = *old.ExpiresAt
	}
	if _, err := tx.Exec(ctx, `UPDATE gateway_key_credentials SET retire_at=$2 WHERE id=$1`, old.ID, retireAt); err != nil {
		return out, err
	}
	var next int64
	if err = tx.QueryRow(ctx, `SELECT COALESCE(MAX(version),-1)+1 FROM gateway_key_credentials WHERE key_id=$1`, in.KeyID).Scan(&next); err != nil {
		return out, err
	}
	out.KeyID, out.Version, out.PreviousCredentialID, out.PreviousRetireAt = in.KeyID, next, old.ID, retireAt
	out.Credential.Version = out.Version
	out.Credential.ReplacesID = old.ID
	out.Credential.Status = "active"
	if err := tx.QueryRow(ctx, `INSERT INTO gateway_key_credentials (key_id,version,secret_sha256,expires_at,replaces_id,request_id) VALUES ($1,$2,$3,$4,$5,$6) RETURNING id,created_at,expires_at,request_id`, in.KeyID, out.Version, in.Digest, expiry, old.ID, in.RequestID).Scan(&out.Credential.ID, &out.Credential.CreatedAt, &out.Credential.ExpiresAt, &out.Credential.RequestID); err != nil {
		return out, duplicate(err)
	}
	origin := keyLifecycleOrigin(ctx)
	if _, err = tx.Exec(ctx, `UPDATE gateway_key_credentials SET origin_trace_id=$2,origin_span_id=$3 WHERE id=$1`, out.Credential.ID, origin.TraceID, origin.SpanID); err != nil {
		return out, err
	}
	if _, err := tx.Exec(ctx, `UPDATE gateway_managed_keys SET credential_version=$2,expires_at=$3,secret_sha256=$4,updated_at=clock_timestamp() WHERE id=$1`, in.KeyID, out.Version, expiry, in.Digest); err != nil {
		return out, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('key.rotate',$1,$2,$3)`, in.KeyID, auditActor(ctx), in.RequestID); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

// RetireManagedCredential never retires the current credential: revoke the key
// identity for that. Repeated retirement is idempotent and does not duplicate audit.
// A prepared credential is stored revoked until its rotation activates it;
// retiring one ends that for good: it loses its pending activation, which
// activation requires, and the rotation that names it is cancelled.
func (s *Store) RetireManagedCredential(ctx context.Context, keyID, credentialID string, version int64, userID, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	key, err := lockRotationKey(ctx, tx, keyID, userID)
	if err != nil {
		return err
	}
	if key.version != version {
		return ErrConflict
	}
	var generation int64
	var revoked *time.Time
	var pending bool
	if err := tx.QueryRow(ctx, `SELECT version,revoked_at,pending_activation FROM gateway_key_credentials WHERE key_id=$1 AND id=$2 FOR UPDATE`, keyID, credentialID).Scan(&generation, &revoked, &pending); errors.Is(err, pgx.ErrNoRows) {
		return ErrIdentityNotFound
	} else if err != nil {
		return err
	}
	if generation == key.version {
		return ErrRotationPrimary
	}
	if pending {
		if _, err := tx.Exec(ctx, `UPDATE gateway_key_credentials SET pending_activation=false WHERE id=$1`, credentialID); err != nil {
			return err
		}
		cancelled, err := tx.Exec(ctx, `UPDATE gateway_key_rotation_schedules SET status='cancelled',version=version+1,cancelled_at=clock_timestamp(),request_id=$3 WHERE key_id=$1 AND credential_id=$2 AND status IN('prepared','armed','blocked')`, keyID, credentialID, requestID)
		if err != nil {
			return err
		}
		if cancelled.RowsAffected() == 1 {
			if err = keyScheduleAudit(ctx, tx, "key.rotation.cancel", keyID, requestID); err != nil {
				return err
			}
		}
		if err := touchLockedManagedKey(ctx, tx, keyID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('key.credential.retire',$1,$2,$3)`, credentialID, auditActor(ctx), requestID); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if revoked != nil {
		return tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, `UPDATE gateway_key_credentials SET revoked_at=clock_timestamp() WHERE id=$1`, credentialID); err != nil {
		return err
	}
	if err := touchLockedManagedKey(ctx, tx, keyID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('key.credential.retire',$1,$2,$3)`, credentialID, auditActor(ctx), requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func rotationTeamPolicy(ctx context.Context, tx pgx.Tx, key lockedRotationKey, base []config.TeamPolicy, enabled bool) error {
	if key.role != "team_admin" {
		return nil
	}
	for _, model := range key.models {
		if model == "*" {
			return ErrTeamForbidden
		}
	}
	for _, scope := range key.scopes {
		if scope == "route:*" || scope == "mcp:read" || scope == "mcp:execute" {
			return ErrTeamForbidden
		}
	}
	if !enabled {
		return nil
	}
	var policy *config.TeamPolicy
	for i := range base {
		if base[i].Team == key.team {
			policy = &base[i]
			break
		}
	}
	var override config.TeamPolicy
	override.Team = key.team
	err := tx.QueryRow(ctx, `SELECT allowed_models,scopes FROM gateway_team_policy_overrides WHERE team_id=$1`, key.team).Scan(&override.AllowedModels, &override.Scopes)
	if err == nil {
		policy = &override
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if policy == nil {
		return ErrTeamPolicyRequired
	}
	for _, model := range key.models {
		if !containsPolicyValue(policy.AllowedModels, model) {
			return ErrTeamForbidden
		}
	}
	for _, scope := range key.scopes {
		if !containsPolicyValue(policy.Scopes, scope) {
			return ErrTeamForbidden
		}
	}
	return nil
}
