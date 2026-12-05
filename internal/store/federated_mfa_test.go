package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestFederatedMFAEpochsStagingAndAtomicIssuancePostgres(t *testing.T) {
	s, c, named, admin := namedOIDCStoreFixture(t)
	ctx := WithAuditActor(t.Context(), admin)
	base := []config.FederatedMFAPolicy{}
	version := int64(0)
	id := named[0].ID
	authorityContext := func() context.Context {
		return WithFederatedMFAContext(WithCustomRoleContext(ctx, config.CustomRolesConfig{}, false), c, version, base)
	}
	ensure := func() {
		t.Helper()
		if e := s.EnsureFederatedMFABase(ctx, base, config.FederatedMFAProviders(c), version, c.Features["federated_mfa"]); e != nil {
			t.Fatal(e)
		}
	}
	current := func() FederatedMFAAuthority {
		t.Helper()
		a, e := s.FederatedMFAAuthority(authorityContext(), id)
		if e != nil {
			t.Fatal(e)
		}
		return a
	}
	ensure()
	initial := current()
	if initial.Epoch != 0 || initial.Policy != nil {
		t.Fatal("initial unprotected epoch")
	}
	policy := []config.FederatedMFAPolicy{{ProviderID: id, OIDC: &config.OIDCMFAProof{ContextClaim: "acr", RequiredAMR: []string{"otp"}}}}
	var e error
	version, e = s.SetFederatedMFA(authorityContext(), &policy, version, config.FederatedMFAFingerprint(base), "mfa-stage")
	if e != nil {
		t.Fatal(e)
	}
	c.Admin.FederatedMFA = config.CloneFederatedMFAPolicies(policy)
	if _, e = s.FederatedMFAAuthority(authorityContext(), id); !errors.Is(e, ErrFederatedMFARequired) {
		t.Fatal("flagOFF silently ignored staged requirement", e)
	}
	on := true
	version, e = s.SetFeatureOverride(ctx, "federated_mfa", &on, version, "mfa-enable")
	if e != nil {
		t.Fatal(e)
	}
	c.Features["federated_mfa"] = true
	ensure()
	first := current()
	if first.Epoch <= initial.Epoch || first.Policy == nil {
		t.Fatal("first requirement failed to revoke epoch0")
	}
	var now time.Time
	if e = s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		t.Fatal(e)
	}
	generation, _, e := s.NamedOIDCGeneration(ctx, id, config.NamedOIDCProvidersFingerprint(named), config.NamedOIDCAuthenticationFingerprint(named[0], c.Features))
	if e != nil {
		t.Fatal(e)
	}
	session := OIDCFederatedSession{SessionHash: strings.Repeat("a", 64), IssuerKey: strings.Repeat("b", 64), TrustFingerprint: strings.Repeat("c", 32), UserID: named[0].SubjectUsers["same-subject"], SubjectHash: strings.Repeat("d", 64), TokenIssuedAt: now, CallbackStartedAt: now, ExpiresAt: now.Add(time.Hour)}
	issue := func(a FederatedMFAAuthority, verified bool) error {
		return s.CreateNamedOIDCFederatedSession(WithOIDCProviderContext(WithFederatedMFAProof(authorityContext(), a, verified), c, version, named), id, generation, "same-subject", session)
	}
	if e = issue(first, false); !errors.Is(e, ErrFederatedMFAProof) {
		t.Fatal("unproven callback inserted session", e)
	}
	var count int
	if e = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_oidc_sessions WHERE session_hash=$1`, session.SessionHash).Scan(&count); e != nil || count != 0 {
		t.Fatal("denied issuance left durable row", e)
	}
	if e = issue(first, true); e != nil {
		t.Fatal("verified current proof did not issue", e)
	}
	oldVersion := version
	empty := []config.FederatedMFAPolicy{}
	version, e = s.SetFederatedMFA(authorityContext(), &empty, version, config.FederatedMFAFingerprint(base), "mfa-remove")
	if e != nil {
		t.Fatal(e)
	}
	c.Admin.FederatedMFA = empty
	removed := current()
	if removed.Policy != nil || removed.Epoch <= first.Epoch {
		t.Fatal("policy removal reset protection history")
	}
	if e = s.CommitFederatedMFAProof(WithFederatedMFAProof(authorityContext(), initial, true)); !errors.Is(e, ErrFederatedMFAAuthority) {
		t.Fatal("preMFA epoch0 revived after removal", e)
	}
	if e = s.CommitFederatedMFAProof(WithFederatedMFAProof(authorityContext(), first, true)); !errors.Is(e, ErrFederatedMFAAuthority) {
		t.Fatal("old MFA session revived after removal", e)
	}
	if _, e = s.SetFederatedMFA(authorityContext(), &policy, oldVersion, config.FederatedMFAFingerprint(base), "stale-mfa"); !errors.Is(e, ErrConflict) {
		t.Fatal("stale policy CAS accepted", e)
	}
	denied := WithEntitlementGrantGuard(authorityContext(), func(before, after []string) error { return ErrEntitlementLicense })
	if _, e = s.SetFederatedMFA(denied, &policy, version, config.FederatedMFAFingerprint(base), "license-denied"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("classified operator grant bypassed", e)
	}
	version, e = s.SetFederatedMFA(authorityContext(), &policy, version, config.FederatedMFAFingerprint(base), "mfa-restore")
	if e != nil {
		t.Fatal(e)
	}
	c.Admin.FederatedMFA = policy
	beforeFlag := current()
	off := false
	version, e = s.SetFeatureOverride(ctx, "federated_mfa", &off, version, "mfa-off")
	if e != nil {
		t.Fatal(e)
	}
	c.Features["federated_mfa"] = false
	ensure()
	if _, e = s.FederatedMFAAuthority(authorityContext(), id); !errors.Is(e, ErrFederatedMFARequired) {
		t.Fatal("required MFA flag-off accepted", e)
	}
	version, e = s.SetFeatureOverride(ctx, "federated_mfa", &on, version, "mfa-on")
	if e != nil {
		t.Fatal(e)
	}
	c.Features["federated_mfa"] = true
	ensure()
	afterFlag := current()
	if afterFlag.Epoch <= beforeFlag.Epoch {
		t.Fatal("flag restore revived previous MFA epoch")
	}
	if e = s.CommitFederatedMFAProof(WithFederatedMFAProof(authorityContext(), beforeFlag, true)); !errors.Is(e, ErrFederatedMFAAuthority) {
		t.Fatal("old epoch accepted after off/on", e)
	}
	other, e := s.FederatedMFAAuthority(authorityContext(), "saml")
	if e != nil || other.Epoch != 0 {
		t.Fatal("unrelated provider epoch changed", e)
	}
	cancelled, stop := context.WithCancel(authorityContext())
	stop()
	if _, e = s.FederatedMFAAuthority(cancelled, id); !errors.Is(e, context.Canceled) {
		t.Fatal("authority cancellation lost", e)
	}
}

func TestFederatedMFAWaitedIssuerAndLiveAdministratorPostgres(t *testing.T) {
	s, c, named, admin := namedOIDCStoreFixture(t)
	ctx, stop := context.WithTimeout(WithAuditActor(t.Context(), admin), 10*time.Second)
	defer stop()
	base := []config.FederatedMFAPolicy{}
	id := named[0].ID
	if e := s.EnsureFederatedMFABase(ctx, base, config.FederatedMFAProviders(c), 0, false); e != nil {
		t.Fatal(e)
	}
	oldContext := WithFederatedMFAContext(WithCustomRoleContext(ctx, config.CustomRolesConfig{}, false), c, 0, base)
	old, e := s.FederatedMFAAuthority(oldContext, id)
	if e != nil {
		t.Fatal(e)
	}
	generation, _, e := s.NamedOIDCGeneration(ctx, id, config.NamedOIDCProvidersFingerprint(named), config.NamedOIDCAuthenticationFingerprint(named[0], c.Features))
	if e != nil {
		t.Fatal(e)
	}
	var now time.Time
	if e = s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		t.Fatal(e)
	}
	user := named[0].SubjectUsers["same-subject"]
	held, e := s.pool.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer held.Rollback(context.Background())
	var blocker int
	if e = held.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&blocker); e != nil {
		t.Fatal(e)
	}
	if _, e = held.Exec(ctx, `SELECT id FROM gateway_console_users WHERE id=$1 FOR UPDATE`, user); e != nil {
		t.Fatal(e)
	}
	session := OIDCFederatedSession{SessionHash: strings.Repeat("1", 64), IssuerKey: strings.Repeat("2", 64), TrustFingerprint: strings.Repeat("3", 32), UserID: user, SubjectHash: strings.Repeat("4", 64), TokenIssuedAt: now, CallbackStartedAt: now, ExpiresAt: now.Add(time.Hour)}
	done := make(chan error, 1)
	go func() {
		done <- s.CreateNamedOIDCFederatedSession(WithOIDCProviderContext(WithFederatedMFAProof(oldContext, old, true), c, 0, named), id, generation, "same-subject", session)
	}()
	waitPromptSQLBlock(t, s, ctx, blocker, "FOR NO KEY UPDATE")
	policy := []config.FederatedMFAPolicy{{ProviderID: id, OIDC: &config.OIDCMFAProof{RequiredAMR: []string{"otp"}}}}
	version, e := s.SetFederatedMFA(oldContext, &policy, 0, config.FederatedMFAFingerprint(base), "waited-proof-policy")
	if e != nil {
		t.Fatal(e)
	}
	if e = held.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	if e = <-done; !errors.Is(e, ErrConflict) {
		t.Fatal("callback waiting before control ignored new MFA policy", e)
	}
	var count int
	if e = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_oidc_sessions WHERE session_hash=$1`, session.SessionHash).Scan(&count); e != nil || count != 0 {
		t.Fatal("waited old proof inserted session", e)
	}
	// A policy writer delayed on its actor row must see a committed role loss.
	hold, e := s.pool.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer hold.Rollback(context.Background())
	if e = hold.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&blocker); e != nil {
		t.Fatal(e)
	}
	if _, e = hold.Exec(ctx, `UPDATE gateway_console_users SET role='viewer' WHERE id=$1`, admin); e != nil {
		t.Fatal(e)
	}
	current := WithFederatedMFAContext(ctx, c, version, base)
	done = make(chan error, 1)
	go func() {
		_, e := s.SetFederatedMFA(current, nil, version, config.FederatedMFAFingerprint(base), "demoted-mfa-writer")
		done <- e
	}()
	waitPromptSQLBlock(t, s, ctx, blocker, "SELECT role FROM gateway_console_users")
	if e = hold.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	if e = <-done; !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("demoted administrator mutated MFA", e)
	}
	cat, e := s.FederatedMFACatalog(ctx, base)
	if e != nil || cat.Version != version || cat.Override == nil {
		t.Fatal("denied writer changed catalog", e)
	}
}
