package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"math/rand/v2"
	"slices"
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
	if _, e := s.SetManagedKeyOwner(ctx, k.ID, &config.KeyOwner{Kind: "user", ID: ownerID}, 0, nil, "owner-bind"); e != nil {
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

// keyModelCredential is the model's account of one credential of a key.
type keyModelCredential struct {
	id               string
	version          int64
	digest           []byte
	pending          bool // prepared, not activated (cancelled ones stay so)
	retired          bool // retired by hand
	retiring, ended  bool // has a retirement time; that time has passed
	expires, expired bool // has an expiry; that time has passed
}

// live is whether the credential may authenticate, the key aside.
func (c *keyModelCredential) live() bool {
	return !c.pending && !c.retired && !c.ended && !(c.expires && c.expired)
}

// keyModelKey is the model's account of one managed key and its
// scheduled rotation.
type keyModelKey struct {
	id              string
	revoked         bool
	primary         int64
	credentials     []*keyModelCredential
	schedule        string // "", prepared, armed, activated or cancelled
	scheduleVersion int64
	scheduled       *keyModelCredential
	parent          int64 // the current version when the schedule was prepared
	overlap         int
	expiresIn       string
	nonce           []byte
}

func (k *keyModelKey) current() *keyModelCredential { return k.credentials[k.primary] }

// expired is the key's own expiry, which is its current credential's.
func (k *keyModelKey) expired() bool {
	c := k.current()
	return c.expires && c.expired
}

// otherLive is whether a credential other than the current one still
// authenticates (a rotation's overlap).
func (k *keyModelKey) otherLive() bool {
	for _, c := range k.credentials {
		if c.version != k.primary && c.live() {
			return true
		}
	}
	return false
}

// succeed moves the key to a new current credential, the previous one
// retiring at once or after an overlap.
func (k *keyModelKey) succeed(next *keyModelCredential, overlap int) {
	old := k.current()
	old.retiring = true
	old.ended = overlap == 0
	next.pending = false
	k.primary = next.version
}

// keyModelOperations is what a step draws from; revocation and expiry end
// a key for good, so they are drawn least.
var keyModelOperations = []string{"create", "rotate", "rotate", "rotate", "retire", "overlap ends", "expire", "revoke", "prepare", "prepare", "confirm", "confirm", "activate", "activate", "cancel"}

// keyModelRefusals are the operations the fixed seeds must also see refused.
var keyModelRefusals = []string{"rotate", "retire", "revoke", "prepare", "confirm", "activate", "cancel"}

// TestKeyLifecycleUnderRandomOperationsPostgres runs seeded random
// sequences of what operators and time do to managed keys (create with or
// without an expiry, rotate with or without an overlap, retire an earlier
// credential, an overlap or an expiry passing, revoke, and the scheduled
// rotation's prepare, confirm, activate and cancel) and predicts each
// answer from a model. After every step every secret ever issued is
// presented: exactly the ones the model holds live authenticate, as their
// own key, so a revoked or expired key, a retired or ended credential and a
// prepared one never do; and no key ever has two current credentials, a
// current credential that is not its own, or two credentials past the
// current one still live.
func TestKeyLifecycleUnderRandomOperationsPostgres(t *testing.T) {
	covered := map[string]int{}
	allFixed := runPropertySeeds(t, []uint64{1, 2, 3, 4}, func(t *testing.T, seed uint64) {
		for op, n := range runKeyModel(t, seed, 100) {
			covered[op] += n
		}
	})
	if allFixed {
		for _, op := range slices.Compact(slices.Sorted(slices.Values(keyModelOperations))) {
			if covered[op+": done"] == 0 {
				t.Errorf("the fixed seeds never completed %q: add a seed that does", op)
			}
		}
		for _, op := range keyModelRefusals {
			if covered[op+": refused"] == 0 {
				t.Errorf("the fixed seeds never saw %q refused: add a seed that does", op)
			}
		}
		if covered["retire: a prepared credential"] == 0 {
			t.Error("the fixed seeds never retired the credential of a pending rotation: add a seed that does")
		}
	}
}

// A prepared credential that is retired never becomes live: the rotation
// that would activate it is cancelled, activation is refused, the secret
// never authenticates and the key keeps its current credential.
func TestRetiredPreparedCredentialNeverActivatesPostgres(t *testing.T) {
	for _, confirmed := range []bool{false, true} {
		t.Run(fmt.Sprintf("confirmed=%v", confirmed), func(t *testing.T) {
			s, _, ctx, k := lifecycleFixture(t)
			secret := sha256.Sum256([]byte("prepared then retired"))
			nonce := sha256.Sum256([]byte("prepared then retired nonce"))
			var now time.Time
			if e := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
				t.Fatal(e)
			}
			schedule, e := s.PrepareManagedKeyRotation(ctx, PrepareManagedKeyRotationInput{KeyID: k.ID, ActivateAt: now.Add(time.Hour), Digest: secret[:], ConfirmationDigest: nonce[:]})
			if e != nil {
				t.Fatal(e)
			}
			if confirmed {
				if schedule, e = s.ConfirmManagedKeyRotation(ctx, ConfirmManagedKeyRotationInput{KeyID: k.ID, Version: schedule.Version, Digest: nonce[:]}); e != nil {
					t.Fatal(e)
				}
			}
			if e = s.RetireManagedCredential(ctx, k.ID, schedule.CredentialID, 0, "", "retire-prepared"); e != nil {
				t.Fatal(e)
			}
			if _, e = s.pool.Exec(ctx, `UPDATE gateway_key_rotation_schedules SET activate_at=clock_timestamp()-interval '1 second' WHERE key_id=$1`, k.ID); e != nil {
				t.Fatal(e)
			}
			if e = s.activateKeySchedule(ctx, k.ID, "", schedule.Version, "activate-retired"); e == nil {
				t.Fatal("the rotation of a retired credential activated")
			}
			if result, e := s.RunKeyLifecycle(ctx); e != nil || result.Activated != 0 {
				t.Fatal("the lifecycle worker activated a retired credential", result, e)
			}
			if found, e := s.LookupManagedKey(ctx, secret[:]); e != nil || found != nil {
				t.Fatal("a retired prepared secret authenticates", found, e)
			}
			var version int64
			var status string
			if e = s.pool.QueryRow(ctx, `SELECT k.credential_version,r.status FROM gateway_managed_keys k JOIN gateway_key_rotation_schedules r ON r.key_id=k.id WHERE k.id=$1`, k.ID).Scan(&version, &status); e != nil || version != 0 || status != "cancelled" {
				t.Fatal("the key moved or the rotation stayed open", version, status, e)
			}
		})
	}
}

func runKeyModel(t *testing.T, seed uint64, steps int) map[string]int {
	s, _, ctx, first := lifecycleFixture(t)
	r := rand.New(rand.NewPCG(seed, 274))
	trail := &propertyTrail{}
	ran := map[string]int{}
	issued := 0
	secret := func() []byte {
		issued++
		digest := sha256.Sum256(fmt.Appendf(nil, "seed %d secret %d", seed, issued))
		return digest[:]
	}
	credentialID := func(key string, version int64) string {
		var id string
		if err := s.pool.QueryRow(ctx, `SELECT id FROM gateway_key_credentials WHERE key_id=$1 AND version=$2`, key, version).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	firstDigest := sha256.Sum256([]byte(t.Name()))
	keys := []*keyModelKey{{id: first.ID, credentials: []*keyModelCredential{{id: credentialID(first.ID, 0), digest: firstDigest[:]}}}}
	expect := func(what string, err, want error) {
		t.Helper()
		if want == nil && err != nil || want != nil && !errors.Is(err, want) {
			t.Fatalf("%s: %v, want %v\n%s", what, err, want, trail)
		}
	}
	expiry := func() string {
		if r.IntN(2) == 0 {
			return ""
		}
		return "30m"
	}
	overlap := func() int {
		if r.IntN(2) == 0 {
			return 0
		}
		return 3600
	}
	dbNow := func() time.Time {
		var now time.Time
		if err := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		return now
	}
	for step := range steps {
		op := keyModelOperations[r.IntN(len(keyModelOperations))]
		if op == "create" && len(keys) >= 6 {
			op = "rotate"
		}
		if (op == "revoke" || op == "expire") && r.IntN(3) != 0 {
			// Both end a key for good: rarer still, so the other keys
			// live long enough to go through a scheduled rotation.
			op = "overlap ends"
		}
		// The later steps of a scheduled rotation go mostly to a key whose
		// schedule is at that step, so sequences reach activation.
		candidates := keys
		if states, ok := map[string][]string{"confirm": {"prepared"}, "activate": {"armed"}, "cancel": {"prepared", "armed"}}[op]; ok && r.IntN(4) != 0 {
			var at []*keyModelKey
			for _, k := range keys {
				if slices.Contains(states, k.schedule) {
					at = append(at, k)
				}
			}
			if len(at) > 0 {
				candidates = at
			}
		}
		k := candidates[r.IntN(len(candidates))]
		var want error
		switch op {
		case "create":
			var control int64
			if err := s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&control); err != nil {
				t.Fatal(err)
			}
			id, expiresIn, digest := fmt.Sprintf("key-model-%d", len(keys)), expiry(), secret()
			created, err := s.CreateManagedKeyResolved(ctx, ManagedKey{ID: id, Alias: id, Principal: "app", Kind: "virtual", Team: first.Team, AllowedModels: []string{"public"}, Scopes: []string{"route:chat"}}, digest, fmt.Sprintf("create-%d", step), control, "", nil, false, expiresIn)
			expect("key creation", err, nil)
			if (created.ExpiresAt != nil) != (expiresIn != "") {
				t.Fatalf("created with expiry %q: %v\n%s", expiresIn, created.ExpiresAt, trail)
			}
			keys = append(keys, &keyModelKey{id: id, credentials: []*keyModelCredential{{id: credentialID(id, 0), digest: digest, expires: expiresIn != ""}}})
			trail.add("step %d: create %s (expiry %q)", step, id, expiresIn)
		case "rotate":
			digest, gap, expiresIn := secret(), overlap(), expiry()
			_, err := s.RotateManagedKey(ctx, RotateManagedKeyInput{KeyID: k.id, Version: k.primary, Digest: digest, OverlapSeconds: gap, ExpiresIn: expiresIn, RequestID: fmt.Sprintf("rotate-%d", step)})
			switch {
			case k.revoked:
				want = ErrRotationInactive
			case k.schedule == "prepared" || k.schedule == "armed":
				want = ErrKeySchedulePending
			case k.expired():
				want = ErrRotationInactive
			case k.otherLive():
				want = ErrRotationPending
			}
			expect(fmt.Sprintf("rotation of %s", k.id), err, want)
			if want == nil {
				next := &keyModelCredential{version: int64(len(k.credentials)), digest: digest, expires: expiresIn != ""}
				next.id = credentialID(k.id, next.version)
				k.credentials = append(k.credentials, next)
				k.succeed(next, gap)
			}
			trail.add("step %d: rotate %s (overlap %d, expiry %q): %v", step, k.id, gap, expiresIn, want)
		case "retire":
			c := k.credentials[r.IntN(len(k.credentials))]
			err := s.RetireManagedCredential(ctx, k.id, c.id, k.primary, "", fmt.Sprintf("retire-%d", step))
			switch {
			case k.revoked:
				want = ErrRotationInactive
			case c.version == k.primary:
				want = ErrRotationPrimary
			}
			expect(fmt.Sprintf("retirement of %s version %d", k.id, c.version), err, want)
			if want == nil {
				// A retired credential never becomes live: retiring the
				// one a pending rotation would activate cancels it.
				c.retired = true
				if c == k.scheduled && (k.schedule == "prepared" || k.schedule == "armed") {
					k.schedule = "cancelled"
					k.scheduleVersion++
					ran["retire: a prepared credential"]++
				}
			}
			trail.add("step %d: retire %s version %d (prepared %v): %v", step, k.id, c.version, c.pending, want)
		case "overlap ends":
			if _, err := s.pool.Exec(ctx, `UPDATE gateway_key_credentials SET retire_at=clock_timestamp()-interval '1 second' WHERE key_id=$1 AND retire_at>clock_timestamp()`, k.id); err != nil {
				t.Fatal(err)
			}
			for _, c := range k.credentials {
				if c.retiring {
					c.ended = true
				}
			}
			trail.add("step %d: the overlap of %s ends", step, k.id)
		case "expire":
			for _, statement := range []string{
				`UPDATE gateway_key_credentials SET expires_at=clock_timestamp()-interval '1 second' WHERE key_id=$1 AND expires_at IS NOT NULL`,
				`UPDATE gateway_managed_keys SET expires_at=clock_timestamp()-interval '1 second' WHERE id=$1 AND expires_at IS NOT NULL`,
			} {
				if _, err := s.pool.Exec(ctx, statement, k.id); err != nil {
					t.Fatal(err)
				}
			}
			for _, c := range k.credentials {
				c.expired = c.expires
			}
			trail.add("step %d: the expiries of %s pass", step, k.id)
		case "revoke":
			if k.revoked {
				want = ErrIdentityNotFound
			}
			expect(fmt.Sprintf("revocation of %s", k.id), s.RevokeManagedKey(ctx, k.id, fmt.Sprintf("revoke-%d", step)), want)
			k.revoked = true
			trail.add("step %d: revoke %s", step, k.id)
		case "prepare":
			digest, gap, expiresIn := secret(), overlap(), expiry()
			nonce := sha256.Sum256(fmt.Appendf(nil, "seed %d nonce %d", seed, step))
			prepared, err := s.PrepareManagedKeyRotation(ctx, PrepareManagedKeyRotationInput{KeyID: k.id, Version: k.scheduleVersion, CredentialVersion: k.primary, ActivateAt: dbNow().Add(10 * time.Minute), OverlapSeconds: gap, ExpiresIn: expiresIn, Digest: digest, ConfirmationDigest: nonce[:], RequestID: fmt.Sprintf("prepare-%d", step)})
			switch {
			case k.revoked:
				want = ErrRotationInactive
			case k.schedule == "prepared" || k.schedule == "armed":
				want = ErrKeySchedulePending
			case k.expired():
				// Activation would come after the key's own expiry.
				want = ErrKeyScheduleInput
			case k.otherLive():
				want = ErrRotationPending
			}
			expect(fmt.Sprintf("preparation for %s", k.id), err, want)
			if want == nil {
				// A relative expiry is anchored at activation, not before.
				next := &keyModelCredential{version: int64(len(k.credentials)), digest: digest, pending: true}
				next.id = credentialID(k.id, next.version)
				k.credentials = append(k.credentials, next)
				k.schedule, k.scheduleVersion, k.scheduled, k.parent, k.overlap, k.expiresIn, k.nonce = "prepared", prepared.Version, next, k.primary, gap, expiresIn, nonce[:]
			}
			trail.add("step %d: prepare a rotation of %s: %v", step, k.id, want)
		case "confirm":
			wrong := r.IntN(4) == 0
			nonce := k.nonce
			if wrong || nonce == nil {
				nonce = make([]byte, 32)
			}
			armed, err := s.ConfirmManagedKeyRotation(ctx, ConfirmManagedKeyRotationInput{KeyID: k.id, Version: k.scheduleVersion, Digest: nonce, RequestID: fmt.Sprintf("confirm-%d", step)})
			switch {
			case k.revoked:
				want = ErrRotationInactive
			case k.schedule == "":
				want = ErrIdentityNotFound
			case k.parent != k.primary:
				// The key moved on since the schedule was prepared.
				want = ErrConflict
			case k.schedule != "prepared":
				want = ErrKeyScheduleState
			case wrong:
				want = ErrKeyConfirmation
			}
			expect(fmt.Sprintf("confirmation for %s", k.id), err, want)
			if want == nil {
				k.schedule, k.scheduleVersion = "armed", armed.Version
			}
			trail.add("step %d: confirm the rotation of %s (wrong nonce %v): %v", step, k.id, wrong, want)
		case "activate":
			if _, err := s.pool.Exec(ctx, `UPDATE gateway_key_rotation_schedules SET activate_at=clock_timestamp()-interval '1 second' WHERE key_id=$1`, k.id); err != nil {
				t.Fatal(err)
			}
			err := s.activateKeySchedule(ctx, k.id, "", k.scheduleVersion, fmt.Sprintf("activate-%d", step))
			switch {
			case k.revoked:
				want = ErrRotationInactive
			case k.schedule == "":
				want = ErrConflict
			case k.schedule != "armed":
				want = ErrKeyScheduleState
			case k.expired():
				want = ErrRotationInactive
			case k.otherLive():
				want = ErrRotationPending
			}
			expect(fmt.Sprintf("activation for %s", k.id), err, want)
			if want == nil {
				k.scheduled.expires, k.scheduled.expired = k.expiresIn != "", false
				k.succeed(k.scheduled, k.overlap)
				k.schedule = "activated"
				k.scheduleVersion++
			}
			trail.add("step %d: activate the rotation of %s: %v", step, k.id, want)
		case "cancel":
			_, err := s.CancelManagedKeyRotation(ctx, k.id, k.scheduleVersion, "", fmt.Sprintf("cancel-%d", step), "")
			switch {
			case k.schedule == "":
				want = ErrIdentityNotFound
			case k.schedule != "prepared" && k.schedule != "armed":
				want = ErrKeyScheduleState
			}
			expect(fmt.Sprintf("cancellation for %s", k.id), err, want)
			if want == nil {
				k.schedule = "cancelled"
				k.scheduleVersion++
			}
			trail.add("step %d: cancel the rotation of %s: %v", step, k.id, want)
		}
		outcome := "done"
		if want != nil {
			outcome = "refused"
		}
		ran[op+": "+outcome]++
		checkKeyModel(t, s, keys, trail)
	}
	return ran
}

// checkKeyModel presents every secret ever issued and checks the store's
// structure against the model.
func checkKeyModel(t *testing.T, s *Store, keys []*keyModelKey, trail *propertyTrail) {
	t.Helper()
	ctx := t.Context()
	for _, k := range keys {
		for _, c := range k.credentials {
			found, err := s.LookupManagedKey(ctx, c.digest)
			if err != nil {
				t.Fatal(err)
			}
			if want := !k.revoked && c.live(); (found != nil) != want || found != nil && found.ID != k.id {
				t.Fatalf("%s version %d authenticates: %v, the model says %v (key revoked %v; credential pending %v, retired %v, retiring %v, ended %v, expires %v, expired %v)\n%s", k.id, c.version, found != nil, want, k.revoked, c.pending, c.retired, c.retiring, c.ended, c.expires, c.expired, trail)
			}
		}
		var current int64
		var digest []byte
		var currents, others int
		if err := s.pool.QueryRow(ctx, `SELECT k.credential_version,k.secret_sha256,
 (SELECT count(*) FROM gateway_key_credentials c WHERE c.key_id=k.id AND NOT c.pending_activation AND c.revoked_at IS NULL AND c.retire_at IS NULL AND (c.expires_at IS NULL OR c.expires_at>now())),
 (SELECT count(*) FROM gateway_key_credentials c WHERE c.key_id=k.id AND c.version<>k.credential_version AND NOT c.pending_activation AND c.revoked_at IS NULL AND (c.retire_at IS NULL OR c.retire_at>now()) AND (c.expires_at IS NULL OR c.expires_at>now()))
 FROM gateway_managed_keys k WHERE k.id=$1`, k.id).Scan(&current, &digest, &currents, &others); err != nil {
			t.Fatal(err)
		}
		if current != k.primary || !slices.Equal(digest, k.current().digest) {
			t.Fatalf("%s is at version %d, the model at %d (secret matches: %v)\n%s", k.id, current, k.primary, slices.Equal(digest, k.current().digest), trail)
		}
		// Never two current credentials, never two still live past it.
		if currents > 1 || others > 1 {
			t.Fatalf("%s has %d current credentials and %d earlier ones live\n%s", k.id, currents, others, trail)
		}
	}
}
