package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func lifecycleFixture(t *testing.T) (*Store, *config.Config, context.Context, ManagedKey) {
	t.Helper()
	s := validatorStore(t)
	ctx := t.Context()
	if _, e := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source)VALUES('lifecycle-team','Lifecycle','console')`); e != nil {
		t.Fatal(e)
	}
	c := &config.Config{Features: map[string]bool{"key_policies": true, "key_metadata_tags": true, "scheduled_key_rotation": true, "key_expiry_warnings": true}, Security: config.SecurityConfig{KeyPolicy: &config.KeyPolicy{MaxExpiringLifetime: "1h"}, KeyLifecycle: &config.KeyLifecycle{WarningBefore: []string{"0s"}}}}
	c.KeySecurityBaseFingerprint = c.Security.KeySecurityFingerprint()
	var version int64
	if e := s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&version); e != nil {
		t.Fatal(e)
	}
	ctx = WithKeyLifecycleOrigin(WithKeySecurityContext(ctx, c, version), "12345678901234567890123456789012", "1234567890123456")
	hash := sha256.Sum256([]byte(t.Name()))
	k, e := s.CreateManagedKeyResolved(ctx, ManagedKey{ID: "key-lifecycle", Alias: "Lifecycle", Principal: "app", Kind: "virtual", Team: "lifecycle-team", AllowedModels: []string{"public"}, Scopes: []string{"route:chat"}}, hash[:], "issuance-request", version, "", nil, false, "")
	if e != nil {
		t.Fatal(e)
	}
	if k.ExpiresAt != nil {
		t.Fatal("Never issuance forced expiry")
	}
	return s, c, ctx, k
}
func TestKeyLifecycleTwoPhaseAtomicActivationAndWarningsPostgres(t *testing.T) {
	s, c, ctx, k := lifecycleFixture(t)
	hash := sha256.Sum256([]byte("prepared-current-synthetic"))
	nonce := sha256.Sum256([]byte("independent-confirmation"))
	var now time.Time
	if e := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		t.Fatal(e)
	}
	in := PrepareManagedKeyRotationInput{KeyID: k.ID, Version: 0, CredentialVersion: 0, ActivateAt: now.Add(time.Hour), OverlapSeconds: 0, ExpiresIn: "1h", Digest: hash[:], ConfirmationDigest: nonce[:], RequestID: "prepare-request", TraceID: "12345678901234567890123456789012", SpanID: "1234567890123456"}
	if _, e := s.pool.Exec(ctx, `UPDATE gateway_managed_keys SET expires_at=$2 WHERE id=$1`, k.ID, now.Add(time.Minute)); e != nil {
		t.Fatal(e)
	}
	if _, e := s.PrepareManagedKeyRotation(ctx, in); !errors.Is(e, ErrKeyScheduleInput) {
		t.Fatal("known current expiry permits impossible activation", e)
	}
	if _, e := s.pool.Exec(ctx, `UPDATE gateway_managed_keys SET expires_at=NULL WHERE id=$1`, k.ID); e != nil {
		t.Fatal(e)
	}

	prepared, e := s.PrepareManagedKeyRotation(ctx, in)
	if e != nil {
		t.Fatal(e)
	}
	if prepared.Status != "prepared" || prepared.ParentCredentialVersion != 0 || prepared.CredentialVersion != 1 || prepared.ExpiresAt != nil {
		t.Fatal("bad prepared state", prepared)
	}
	if found, e := s.lookupManagedCredential(ctx, hash[:]); e != nil || found != nil {
		t.Fatal("unarmed secret authenticates", e)
	}
	if _, e = s.ConfirmManagedKeyRotation(ctx, ConfirmManagedKeyRotationInput{KeyID: k.ID, Version: prepared.Version, Digest: make([]byte, 32)}); !errors.Is(e, ErrKeyConfirmation) {
		t.Fatal("wrong nonce admitted", e)
	}
	armed, e := s.ConfirmManagedKeyRotation(ctx, ConfirmManagedKeyRotationInput{KeyID: k.ID, Version: prepared.Version, Digest: nonce[:], RequestID: "confirm-request", TraceID: in.TraceID, SpanID: in.SpanID})
	if e != nil {
		t.Fatal(e)
	}
	if found, e := s.lookupManagedCredential(ctx, hash[:]); e != nil || found != nil {
		t.Fatal("armed early secret authenticates", e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_key_rotation_schedules SET activate_at=clock_timestamp()-interval '1 second' WHERE key_id=$1`, k.ID); e != nil {
		t.Fatal(e)
	}
	var successes atomic.Int32
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			e := s.activateKeySchedule(ctx, k.ID, "", armed.Version, "confirm-request")
			if e == nil {
				successes.Add(1)
			} else if !errors.Is(e, ErrConflict) {
				t.Error(e)
			}
		})
	}
	wg.Wait()
	if successes.Load() != 1 {
		t.Fatal("activation not atomic", successes.Load())
	}
	if found, e := s.lookupManagedCredential(ctx, hash[:]); e != nil || found == nil {
		t.Fatal("new secret not active", e)
	}
	var exact bool
	if e = s.pool.QueryRow(ctx, `SELECT c.expires_at=r.activated_at+interval '1 hour' AND old.retire_at=r.activated_at AND k.credential_version=1 FROM gateway_key_rotation_schedules r JOIN gateway_key_credentials c ON c.id=r.credential_id JOIN gateway_managed_keys k ON k.id=r.key_id JOIN gateway_key_credentials old ON old.key_id=k.id AND old.version=0 WHERE k.id=$1`, k.ID).Scan(&exact); e != nil || !exact {
		t.Fatal("relative expiry/old retirement not actual-activation anchored", e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_key_credentials SET expires_at=clock_timestamp()-interval '1 second' WHERE key_id=$1 AND version=1`, k.ID); e != nil {
		t.Fatal(e)
	}
	deniedCtx := WithEntitlementGrantGuard(ctx, func(before, after []string) error { return ErrEntitlementLicense })
	denied, e := s.RunKeyLifecycle(deniedCtx)
	if !errors.Is(e, ErrEntitlementLicense) || denied.Warnings != 0 {
		t.Fatal("license-denied warning produced", denied, e)
	}
	var count int
	if e = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_alert_events`).Scan(&count); e != nil || count != 0 {
		t.Fatal("denied outbox inserted", count, e)
	}
	result, e := s.RunKeyLifecycle(ctx)
	if e != nil || result.Warnings != 1 || len(result.Events) != 1 || result.Events[0].TraceID != in.TraceID || result.Events[0].SpanID != in.SpanID {
		t.Fatal("warning/origin missing", result, e)
	}
	again, e := s.RunKeyLifecycle(ctx)
	if e != nil || again.Warnings != 0 {
		t.Fatal("warning dedupe", again, e)
	}
	var detail string
	if e = s.pool.QueryRow(ctx, `SELECT detail::text FROM gateway_alert_events WHERE event='key_expired'`).Scan(&detail); e != nil {
		t.Fatal(e)
	}
	_ = detail
	_ = c
}
func TestKeyLifecycleCancelRecoveryVersionAndOptionalRotatePostgres(t *testing.T) {
	s, c, ctx, k := lifecycleFixture(t)
	hash := sha256.Sum256([]byte("pending-cancel"))
	nonce := sha256.Sum256([]byte("nonce-cancel"))
	var now time.Time
	if e := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		t.Fatal(e)
	}
	prepared, e := s.PrepareManagedKeyRotation(ctx, PrepareManagedKeyRotationInput{KeyID: k.ID, ActivateAt: now.Add(time.Hour), Digest: hash[:], ConfirmationDigest: nonce[:]})
	if e != nil {
		t.Fatal(e)
	}
	off := *c
	off.Features = map[string]bool{}
	off.KeySecurityOverride = &config.KeySecurityPolicy{}
	off.KeySecurityStoredBase = "changed"
	offctx := WithKeySecurityContext(ctx, &off, 0)
	cancelled, e := s.CancelManagedKeyRotation(offctx, k.ID, prepared.Version, "", "cancel-request", "")
	if e != nil || cancelled.Status != "cancelled" {
		t.Fatal("off/base-mismatch cancellation trapped", e)
	}
	replacement := sha256.Sum256([]byte("manual-never"))
	rotated, e := s.RotateManagedKey(ctx, RotateManagedKeyInput{KeyID: k.ID, Version: 0, Digest: replacement[:], OverlapSeconds: 0})
	if e != nil {
		t.Fatal(e)
	}
	if rotated.Version != 2 || rotated.Credential.ExpiresAt != nil {
		t.Fatal("cancelled generation reused or Never forced", rotated)
	}
	if found, e := s.lookupManagedCredential(ctx, hash[:]); e != nil || found != nil {
		t.Fatal("cancelled secret authenticates", e)
	}
}
func TestKeyLifecycleMetadataProspectiveRepairAndPolicyCASPostgres(t *testing.T) {
	s, c, ctx, k := lifecycleFixture(t)
	tags, e := s.SetManagedKeyTags(ctx, k.ID, map[string]string{"env": "prod"}, 0, "", "tags-request")
	if e != nil || tags.Version != 1 || tags.Tags["env"] != "prod" {
		t.Fatal(tags, e)
	}
	if _, e = s.SetManagedKeyTags(ctx, k.ID, map[string]string{}, 0, "", "stale"); !errors.Is(e, ErrConflict) {
		t.Fatal("tag CAS", e)
	}
	current, e := s.ManagedKeyTags(ctx, k.ID, nil)
	if e != nil || current.Team != k.Team {
		t.Fatal(current, e)
	}
	policy := c.EffectiveKeySecurity()
	policy.KeyPolicy.RequiredTags = []string{"env"}
	newVersion, e := s.SetKeySecurityPolicy(ctx, &policy, c.Security.KeySecurityFingerprint(), 0, "policy-request")
	if e != nil || newVersion != 1 {
		t.Fatal(newVersion, e)
	}
	if _, e = s.SetManagedKeyTags(ctx, k.ID, map[string]string{}, 1, "", "old-snapshot"); !errors.Is(e, ErrConflict) {
		t.Fatal("stale policy context writes", e)
	}
	fresh := *c
	fresh.Security.KeyPolicy = &policy.KeyPolicy
	fresh.KeySecurityOverride = &policy
	fresh.KeySecurityStoredBase = c.Security.KeySecurityFingerprint()
	freshctx := WithKeySecurityContext(ctx, &fresh, 1)
	if _, e = s.SetManagedKeyTags(freshctx, k.ID, map[string]string{}, 1, "", "required-clear"); !errors.Is(e, ErrKeyPolicy) {
		t.Fatal("required tag removed", e)
	}
	cancelled, stop := context.WithCancel(freshctx)
	stop()
	if _, e = s.SetManagedKeyTags(cancelled, k.ID, map[string]string{"env": "dev"}, 1, "", "cancelled"); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}

func TestKeyLifecycleInvalidOwnerBlocksAndDoesNotStarvePostgres(t *testing.T) {
	s, c, ctx, k := lifecycleFixture(t)
	ownerID := ownershipUser(t, s, ctx, "admin")
	if _, e := s.SetManagedKeyOwner(ctx, k.ID, &config.KeyOwner{Kind: "user", ID: ownerID}, 0, "owner-bind"); e != nil {
		t.Fatal(e)
	}
	hashB := sha256.Sum256([]byte("valid-later-key"))
	valid, e := s.CreateManagedKeyResolved(ctx, ManagedKey{ID: "key-lifecycle-z", Alias: "Valid", Principal: "svc", Kind: "service_account", Team: k.Team, AllowedModels: []string{"public"}, Scopes: []string{"route:chat"}}, hashB[:], "valid-create", 0, "", nil, false, "")
	if e != nil {
		t.Fatal(e)
	}
	var now time.Time
	if e = s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		t.Fatal(e)
	}
	for _, id := range []string{k.ID, valid.ID} {
		secret := sha256.Sum256([]byte("prepared-" + id))
		nonce := sha256.Sum256([]byte("nonce-" + id))
		p, e := s.PrepareManagedKeyRotation(ctx, PrepareManagedKeyRotationInput{KeyID: id, ActivateAt: now.Add(time.Hour), Digest: secret[:], ConfirmationDigest: nonce[:]})
		if e != nil {
			t.Fatal(e)
		}
		if _, e = s.ConfirmManagedKeyRotation(ctx, ConfirmManagedKeyRotationInput{KeyID: id, Version: p.Version, Digest: nonce[:]}); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_console_users SET disabled_at=clock_timestamp() WHERE id=$1`, ownerID); e != nil {
		t.Fatal(e)
	}
	replacement := sha256.Sum256([]byte("invalid-owner-immediate"))
	if _, e = s.RotateManagedKey(ctx, RotateManagedKeyInput{KeyID: k.ID, Version: 0, Digest: replacement[:]}); !errors.Is(e, ErrOwnerInvalid) {
		t.Fatal("active policy rotated invalid owner", e)
	}
	var unchanged bool
	if e = s.pool.QueryRow(ctx, `SELECT k.credential_version=0 AND c.retire_at IS NULL AND (SELECT count(*) FROM gateway_key_credentials WHERE key_id=k.id)=2 FROM gateway_managed_keys k JOIN gateway_key_credentials c ON c.key_id=k.id AND c.version=0 WHERE k.id=$1`, k.ID).Scan(&unchanged); e != nil || !unchanged {
		t.Fatal("denied manual rotation mutated credentials", e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_key_rotation_schedules SET activate_at=clock_timestamp()-interval '1 second' WHERE status='armed'`); e != nil {
		t.Fatal(e)
	}
	result, e := s.RunKeyLifecycle(ctx)
	if e != nil || result.Blocked != 1 || result.Activated != 1 {
		t.Fatal("invalid owner starved valid due schedule", result, e)
	}
	view, e := s.ManagedKeyRotationSchedule(ctx, k.ID, nil)
	if e != nil || view.Schedule == nil || view.Schedule.Status != "blocked" || view.Schedule.LastError != "identity_inactive" {
		t.Fatal("owner denial not blocked", view, e)
	}
	off := *c
	off.Features = map[string]bool{}
	offctx := WithKeySecurityContext(ctx, &off, 0)
	if _, e = s.CancelManagedKeyRotation(offctx, k.ID, view.Version, "", "recovery-cancel", ""); e != nil {
		t.Fatal(e)
	}
	rotated, e := s.RotateManagedKey(offctx, RotateManagedKeyInput{KeyID: k.ID, Version: 0, Digest: replacement[:]})
	if e != nil || rotated.Credential.ExpiresAt != nil {
		t.Fatal("policy off changed legacy rotation", e)
	}
}
