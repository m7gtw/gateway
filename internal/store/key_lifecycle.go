package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"time"
)

type KeyLifecycleEvent struct {
	Action, KeyID, CredentialID, RequestID, TraceID, SpanID string
	Version                                                 int64
}
type KeyLifecycleResult struct {
	Activated, Blocked, Warnings int
	Events                       []KeyLifecycleEvent
}

// RunKeyLifecycle is DB-only. Every activation reacquires user→control→team→key
// and checks the captured configuration version before touching either secret.
func (s *Store) RunKeyLifecycle(ctx context.Context) (KeyLifecycleResult, error) {
	var out KeyLifecycleResult
	v, ok := keySecurityPolicy(ctx)
	if !ok {
		return out, ErrKeyPolicy
	}
	if v.config.Features["scheduled_key_rotation"] {
		rows, e := s.pool.Query(ctx, `SELECT key_id,version,actor_user_id,request_id,trace_id,span_id,credential_id FROM gateway_key_rotation_schedules WHERE status='armed' AND activate_at<=clock_timestamp() ORDER BY activate_at,key_id LIMIT $1`, v.policy.KeyLifecycle.BatchLimit())
		if e != nil {
			return out, e
		}
		type due struct {
			id, user, request, trace, span, credential string
			version                                    int64
		}
		var work []due
		for rows.Next() {
			var d due
			if e = rows.Scan(&d.id, &d.version, &d.user, &d.request, &d.trace, &d.span, &d.credential); e != nil {
				rows.Close()
				return out, e
			}
			work = append(work, d)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return out, e
		}
		for _, d := range work {
			e = s.activateKeySchedule(WithAuditActor(ctx, d.user), d.id, d.user, d.version, d.request)
			if e == nil {
				out.Activated++
				out.Events = append(out.Events, KeyLifecycleEvent{Action: "activated", KeyID: d.id, CredentialID: d.credential, RequestID: d.request, TraceID: d.trace, SpanID: d.span, Version: d.version})
				continue
			}
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			if errors.Is(e, errKeySecuritySnapshot) {
				return out, e
			}
			if keyActivationPolicyError(e) {
				// Lock the key before the schedule, as in activation and cancellation.
				tag, err := s.pool.Exec(ctx, `WITH locked_key AS (
 SELECT id FROM gateway_managed_keys WHERE id=$1 FOR UPDATE
), blocked AS (
 UPDATE gateway_key_rotation_schedules SET status='blocked',version=version+1,last_error=$3
 FROM locked_key WHERE key_id=locked_key.id AND version=$2 AND status='armed' RETURNING key_id
)
UPDATE gateway_managed_keys SET updated_at=clock_timestamp() FROM blocked WHERE id=blocked.key_id`, d.id, d.version, keyActivationErrorCode(e))
				if err != nil {
					return out, err
				}
				out.Blocked += int(tag.RowsAffected())
				if tag.RowsAffected() > 0 {
					out.Events = append(out.Events, KeyLifecycleEvent{Action: "blocked", KeyID: d.id, CredentialID: d.credential, RequestID: d.request, TraceID: d.trace, SpanID: d.span, Version: d.version})
				}
				continue
			}
			return out, e
		}
	}
	if v.config.Features["key_expiry_warnings"] {
		for _, raw := range v.policy.KeyLifecycle.WarningBefore {
			d, e := config.ParseKeyDuration(raw, true)
			if e != nil {
				return out, ErrKeyPolicy
			}
			events, e := s.keyExpiryNotices(ctx, d, v.policy.KeyLifecycle.BatchLimit(), false)
			out.Warnings += len(events)
			out.Events = append(out.Events, events...)
			if e != nil {
				return out, e
			}
		}
	}
	if v.config.Features[config.EventWebhooksFlag] {
		events, err := s.keyExpiryNotices(ctx, 0, v.policy.KeyLifecycle.BatchLimit(), true)
		out.Events = append(out.Events, events...)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}
func keyActivationPolicyError(e error) bool {
	return errors.Is(e, ErrCustomRoleDenied) || errors.Is(e, ErrOwnerInvalid) || errors.Is(e, ErrKeyPolicy) || errors.Is(e, ErrKeyExpiry) || errors.Is(e, ErrKeyFeatureDisabled) || errors.Is(e, ErrKeyPlanForbidden) || errors.Is(e, ErrTeamForbidden) || errors.Is(e, ErrIdentityNotFound) || errors.Is(e, ErrRotationInactive) || errors.Is(e, ErrConflict) || errors.Is(e, ErrRotationPending) || errors.Is(e, ErrKeyScheduleState) || errors.Is(e, ErrEntitlementLicense)
}
func keyActivationErrorCode(e error) string {
	switch {
	case errors.Is(e, ErrCustomRoleDenied):
		return "custom_role_denied"
	case errors.Is(e, ErrConflict):
		return "parent_or_configuration_changed"
	case errors.Is(e, ErrKeyExpiry):
		return "expiration_invalid"
	case errors.Is(e, ErrKeyPolicy):
		return "key_policy_rejected"
	case errors.Is(e, ErrKeyFeatureDisabled):
		return "feature_disabled"
	case errors.Is(e, ErrKeyPlanForbidden), errors.Is(e, ErrEntitlementLicense):
		return "entitlement_unavailable"
	case errors.Is(e, ErrRotationPending):
		return "retiring_credential_present"
	default:
		return "identity_inactive"
	}
}
func (s *Store) activateKeySchedule(ctx context.Context, id, user string, version int64, request string) error {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	key, e := lockRotationKey(ctx, tx, id, user)
	if e != nil {
		return e
	}
	if e = keySecurityAction(ctx, tx, key.team, "scheduled_key_rotation"); e != nil {
		return e
	}
	v, exists, e := keyScheduleVersion(ctx, tx, id)
	if e != nil {
		return e
	}
	if !exists || v.Version != version {
		return ErrConflict
	}
	if v.Status != "armed" {
		return ErrKeyScheduleState
	}
	if v.ParentCredentialVersion != key.version {
		return ErrConflict
	}
	var now time.Time
	if e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		return e
	}
	if now.Before(v.ActivateAt) {
		return ErrKeyScheduleState
	}
	if key.expires != nil && !key.expires.After(now) {
		return ErrRotationInactive
	}
	if e = validateOwnerTx(ctx, tx, key.team, key.owner); e != nil {
		return e
	}
	if c, ok := keySecurityPolicy(ctx); ok {
		if e = rotationTeamPolicy(ctx, tx, key, c.config.TeamPolicies, c.config.Features["team_policy_enforcement"]); e != nil {
			return e
		}
	}
	if e = enforceKeyPolicy(ctx, key.owner, key.tags, false, false); e != nil {
		return e
	}
	var policy *config.KeyPolicy
	if c, ok := keySecurityPolicy(ctx); ok && c.config.Features["key_policies"] {
		policy = &c.policy.KeyPolicy
	}
	var absolute time.Time
	if v.ExpiresAt != nil {
		absolute = *v.ExpiresAt
	}
	expiry, e := resolveKeyExpiry(absolute, v.ExpiresIn, now, policy)
	if e != nil {
		return e
	}
	var pending bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_key_credentials WHERE key_id=$1 AND version<>$2 AND NOT pending_activation AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at>$3) AND (retire_at IS NULL OR retire_at>$3))`, id, key.version, now).Scan(&pending); e != nil {
		return e
	}
	if pending {
		return ErrRotationPending
	}
	var oldID string
	var oldExpiry *time.Time
	if e = tx.QueryRow(ctx, `SELECT id,expires_at FROM gateway_key_credentials WHERE key_id=$1 AND version=$2 AND NOT pending_activation AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at>$3) AND (retire_at IS NULL OR retire_at>$3)FOR UPDATE`, id, key.version, now).Scan(&oldID, &oldExpiry); errors.Is(e, pgx.ErrNoRows) {
		return ErrRotationInactive
	} else if e != nil {
		return e
	}
	retire := now.Add(time.Duration(v.OverlapSeconds) * time.Second)
	if oldExpiry != nil && oldExpiry.Before(retire) {
		retire = *oldExpiry
	}
	var originTrace, originSpan string
	if e = tx.QueryRow(ctx, `SELECT trace_id,span_id FROM gateway_key_rotation_schedules WHERE key_id=$1`, id).Scan(&originTrace, &originSpan); e != nil {
		return e
	}
	var digest []byte
	if e = tx.QueryRow(ctx, `UPDATE gateway_key_credentials SET pending_activation=false,revoked_at=NULL,expires_at=$2,replaces_id=$3,created_at=$4,origin_trace_id=$6,origin_span_id=$7 WHERE id=$1 AND key_id=$5 AND pending_activation AND revoked_at IS NOT NULL RETURNING secret_sha256`, v.CredentialID, expiry, oldID, now, id, originTrace, originSpan).Scan(&digest); errors.Is(e, pgx.ErrNoRows) {
		return ErrConflict
	} else if e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `UPDATE gateway_key_credentials SET retire_at=$2 WHERE id=$1`, oldID, retire); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `UPDATE gateway_managed_keys SET credential_version=$2,expires_at=$3,secret_sha256=$4,updated_at=clock_timestamp() WHERE id=$1`, id, v.CredentialVersion, expiry, digest); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `UPDATE gateway_key_rotation_schedules SET status='activated',version=version+1,activated_at=$2,expires_at=$3,last_error='' WHERE key_id=$1`, id, now, expiry); e != nil {
		return e
	}
	if e = keyScheduleAudit(ctx, tx, "key.rotation.activate", id, request); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
func (s *Store) keyExpiryNotices(ctx context.Context, threshold time.Duration, limit int, webhook bool) ([]KeyLifecycleEvent, error) {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback(ctx)
	if e = keySecurityControl(ctx, tx); e != nil {
		return nil, e
	}
	flag := "key_expiry_warnings"
	if webhook {
		flag = config.EventWebhooksFlag
	}
	if e = checkEntitlementGrant(ctx, tx, nil, []string{flag}); e != nil {
		return nil, e
	}
	var now time.Time
	if e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		return nil, e
	}
	event := "key_expiring"
	if threshold == 0 {
		event = "key_expired"
	}
	prefix := "key-expiry:"
	if webhook {
		event, prefix = "webhook_key_expired", "webhook-key-expiry:"
	}
	rows, e := tx.Query(ctx, `SELECT k.id,c.id,k.team_id,c.expires_at,c.request_id,c.origin_trace_id,c.origin_span_id FROM gateway_managed_keys k JOIN gateway_key_credentials c ON c.key_id=k.id AND c.version=k.credential_version JOIN gateway_teams t ON t.id=k.team_id WHERE k.deleted_at IS NULL AND k.revoked_at IS NULL AND t.deleted_at IS NULL AND NOT c.pending_activation AND c.revoked_at IS NULL AND c.expires_at IS NOT NULL AND c.expires_at<=$1::timestamptz+($2::bigint*interval '1 second') AND ($2=0 OR c.expires_at>$1) AND (NOT $5::boolean OR c.expires_at>$1::timestamptz-interval '7 days') AND NOT EXISTS(SELECT 1 FROM gateway_alert_events a WHERE a.dedupe_key=$4||k.id||':'||c.id||':'||extract(epoch FROM c.expires_at)::text||':'||$2::text) ORDER BY c.expires_at,k.id LIMIT $3 FOR UPDATE OF c SKIP LOCKED`, now, int64(threshold/time.Second), limit, prefix, webhook)
	if e != nil {
		return nil, e
	}
	type notice struct {
		id, credential, team, request, trace, span string
		expires                                    time.Time
	}
	var list []notice
	for rows.Next() {
		var v notice
		if e = rows.Scan(&v.id, &v.credential, &v.team, &v.expires, &v.request, &v.trace, &v.span); e != nil {
			rows.Close()
			return nil, e
		}
		list = append(list, v)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return nil, e
	}
	events := []KeyLifecycleEvent{}
	for _, v := range list {
		raw, _ := json.Marshal(map[string]string{"key_id": v.id, "credential_id": v.credential, "team": v.team, "expires_at": v.expires.UTC().Format(time.RFC3339Nano), "threshold_seconds": fmt.Sprint(int64(threshold / time.Second)), "request_id": v.request, "trace_id": v.trace, "span_id": v.span}) // SQL builds the same canonical database timestamp dedupe representation.
		tag, err := tx.Exec(ctx, `INSERT INTO gateway_alert_events(event,subject,detail,dedupe_key)VALUES($1,$2,$3,$7||$2||':'||$4||':'||extract(epoch FROM $5::timestamptz)::text||':'||$6::bigint::text)ON CONFLICT(dedupe_key)DO NOTHING`, event, v.id, raw, v.credential, v.expires, int64(threshold/time.Second), prefix)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() > 0 {
			events = append(events, KeyLifecycleEvent{Action: event, KeyID: v.id, CredentialID: v.credential, RequestID: v.request, TraceID: v.trace, SpanID: v.span})
		}
	}
	return events, tx.Commit(ctx)
}

// Fixed event IDs contain no secret or externally supplied payload.
func KeyLifecycleOperationID(key string, version int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", key, version)))
	return "key-lifecycle-" + hex.EncodeToString(sum[:8])
}
