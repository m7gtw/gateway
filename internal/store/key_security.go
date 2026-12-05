package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/identityrepo"
)

type keySecuritySnapshotError struct{}

func (keySecuritySnapshotError) Error() string { return "key security configuration changed" }
func (keySecuritySnapshotError) Unwrap() error { return ErrConflict }

var errKeySecuritySnapshot error = keySecuritySnapshotError{}

var ErrKeyExpiry = errors.New("invalid explicit key expiration")
var ErrKeyPolicy = errors.New("key policy rejected")
var ErrKeyFeatureDisabled = errors.New("key lifecycle feature disabled")
var ErrKeyPlanForbidden = errors.New("key lifecycle action not granted by team plan")
var ErrKeySchedulePending = errors.New("a pending key rotation already exists")
var ErrKeyScheduleState = errors.New("key rotation schedule state does not permit this action")
var ErrKeyConfirmation = errors.New("key rotation confirmation does not match")
var ErrKeyScheduleInput = errors.New("invalid key rotation schedule")

type KeyPolicyViolation struct{ Reason string }

func (e *KeyPolicyViolation) Error() string { return "key policy rejected: " + e.Reason }
func (e *KeyPolicyViolation) Unwrap() error { return ErrKeyPolicy }

type KeyTags = identityrepo.KeyTags
type KeyRotationSchedule = identityrepo.KeyRotationSchedule
type KeyRotationScheduleView = identityrepo.KeyRotationScheduleView
type PrepareManagedKeyRotationInput = identityrepo.PrepareManagedKeyRotationInput
type ConfirmManagedKeyRotationInput = identityrepo.ConfirmManagedKeyRotationInput

type keySecurityContextKey struct{}
type keySecurityContext struct {
	config  *config.Config
	version int64
	policy  config.KeySecurityPolicy
	base    config.KeySecurityPolicy
}

// Config is an immutable admitted control snapshot. The policy copy owns its
// slices so callers cannot change a transaction's constraints after admission.
func WithKeySecurityContext(ctx context.Context, c *config.Config, version int64) context.Context {
	base := c.EffectiveKeySecurity()
	if c.KeySecurityBase != nil {
		base = c.KeySecurityBase.Normalized()
	}
	return context.WithValue(ctx, keySecurityContextKey{}, keySecurityContext{c, version, c.EffectiveKeySecurity(), base})
}
func keySecurityControl(ctx context.Context, tx pgx.Tx) error {
	v, ok := ctx.Value(keySecurityContextKey{}).(keySecurityContext)
	if !ok {
		return nil
	}
	var version int64
	if e := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR SHARE`).Scan(&version); e != nil {
		return e
	}
	if version != v.version {
		return errKeySecuritySnapshot
	}
	if recovery, _ := ctx.Value(keyRecoveryKey{}).(bool); !recovery && v.config.KeySecurityOverride != nil && v.config.KeySecurityBaseFingerprint != "" && v.config.KeySecurityStoredBase != v.config.KeySecurityBaseFingerprint && (v.config.Features["key_policies"] || v.config.Features["scheduled_key_rotation"] || v.config.Features["key_expiry_warnings"]) {
		return &KeyPolicyViolation{"policy_base_changed"}
	}
	return nil
}
func keySecurityPolicy(ctx context.Context) (keySecurityContext, bool) {
	v, ok := ctx.Value(keySecurityContextKey{}).(keySecurityContext)
	return v, ok
}
func keySecurityAction(ctx context.Context, tx pgx.Tx, team, action string) error {
	v, ok := keySecurityPolicy(ctx)
	if !ok {
		return nil
	}
	if !v.config.Features[action] {
		return ErrKeyFeatureDisabled
	}
	if e := checkEntitlementGrant(ctx, tx, nil, []string{action}); e != nil {
		return e
	}
	if v.config.Features["feature_plan_entitlements"] {
		allowed, e := entitledResourceTeams(ctx, tx, []string{team}, v.config.EntitlementPolicy(), action)
		if e != nil {
			return e
		}
		if len(allowed) == 0 {
			return ErrKeyPlanForbidden
		}
	}
	return nil
}
func resolveKeyExpiry(at time.Time, relative string, now time.Time, policy *config.KeyPolicy) (*time.Time, error) {
	if !at.IsZero() && relative != "" {
		return nil, ErrKeyExpiry
	}
	if relative != "" {
		d, e := config.ParseKeyDuration(relative, false)
		if e != nil {
			return nil, ErrKeyExpiry
		}
		at = now.Add(d)
	}
	if at.IsZero() {
		return nil, nil
	}
	at = at.UTC()
	if !config.ValidKeyExpiry(at) || !at.After(now) {
		return nil, ErrKeyExpiry
	}
	if policy != nil {
		d, e := config.ParseKeyDuration(policy.Normalized().MaxExpiringLifetime, true)
		if e != nil {
			return nil, ErrKeyPolicy
		}
		if d > 0 && at.After(now.Add(d)) {
			return nil, &KeyPolicyViolation{"expiry_exceeds_maximum"}
		}
	}
	return &at, nil
}
func enforceKeyPolicy(ctx context.Context, owner *config.KeyOwner, tags map[string]string, ownerOnly, tagsOnly bool) error {
	v, ok := keySecurityPolicy(ctx)
	if !ok || !v.config.Features["key_policies"] {
		return nil
	}
	p := v.policy.KeyPolicy
	if p.RequireOwner && !v.config.Features["identity_ownership"] || len(p.RequiredTags) > 0 && !v.config.Features["key_metadata_tags"] {
		return ErrKeyFeatureDisabled
	}
	if !tagsOnly && p.RequireOwner && owner == nil {
		return &KeyPolicyViolation{"owner_required"}
	}
	if !ownerOnly {
		for _, tag := range p.RequiredTags {
			if tags[tag] == "" {
				return &KeyPolicyViolation{"tags_required"}
			}
		}
	}
	return nil
}

type keyOriginKey struct{}
type keyOrigin struct{ TraceID, SpanID string }

func WithKeyLifecycleOrigin(ctx context.Context, trace, span string) context.Context {
	return context.WithValue(ctx, keyOriginKey{}, keyOrigin{trace, span})
}
func keyLifecycleOrigin(ctx context.Context) keyOrigin {
	v, _ := ctx.Value(keyOriginKey{}).(keyOrigin)
	return v
}

type keyRecoveryKey struct{}
