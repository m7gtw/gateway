package store

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestNamedOIDCLogoutSkewFloor(t *testing.T) {
	for _, tc := range []struct{ changed, want time.Time }{
		{time.Unix(100, 0), time.Unix(130, 0)},
		{time.Unix(100, 1), time.Unix(131, 0)},
		{time.Unix(100, 999999999), time.Unix(131, 0)},
	} {
		if got := namedOIDCLogoutFloor(tc.changed); !got.Equal(tc.want) {
			t.Fatalf("generation changed at %v: got %v, want %v", tc.changed, got, tc.want)
		}
	}
}
func namedOIDCStoreFixture(t *testing.T) (*Store, *config.Config, []config.NamedOIDCProvider, string) {
	t.Helper()
	s := validatorStore(t)
	t.Setenv("NAMED_OIDC_TEST_SECRET", "synthetic-client-secret")
	ctx := t.Context()
	admin := ownershipUser(t, s, ctx, "admin")
	user := ownershipUser(t, s, ctx, "viewer")
	if e := s.EnsureCustomRoleBase(ctx, config.CustomRolesConfig{}); e != nil {
		t.Fatal(e)
	}
	p := config.NamedOIDCProvider{ID: "realm-one", OIDC: config.OIDC{Label: "Realm one", SessionEpoch: "epoch-one", IssuerURL: "https://issuer.example/realm/one", ClientID: "client-one", ClientSecretEnv: "NAMED_OIDC_TEST_SECRET", RedirectURL: "https://console.example/api/v1/admin/auth/oidc/realm-one/callback", SubjectUsers: map[string]string{"same-subject": user}}}
	base := []config.NamedOIDCProvider{p}
	c := &config.Config{Features: map[string]bool{"ui": true, "console_users": true, "oidc_login": true, "oidc_providers": true, "oidc_provider_management": true}}
	c.Admin.OIDCProviders = config.CloneNamedOIDCProviders(base)
	if e := s.EnsureOIDCProviderBase(ctx, base, 0, c.Features); e != nil {
		t.Fatal(e)
	}
	return s, c, base, admin
}
func TestNamedOIDCProviderPolicyAndAtomicSessionPostgres(t *testing.T) {
	s, c, base, admin := namedOIDCStoreFixture(t)
	ctx := t.Context()
	fp := config.NamedOIDCProvidersFingerprint(base)
	version := int64(0)
	authority := func() context.Context {
		return WithOIDCProviderContext(WithCustomRoleContext(WithAuditActor(ctx, admin), config.CustomRolesConfig{}, false), c, version, base)
	}
	generation := func() int64 {
		t.Helper()
		var g int64
		if e := s.pool.QueryRow(ctx, `SELECT generation FROM gateway_named_oidc_generations WHERE id=$1`, base[0].ID).Scan(&g); e != nil || g <= 0 {
			t.Fatal("current generation unavailable", g, e)
		}
		return g
	}

	first := generation()
	label := base[0].Policy()
	label.Label = "Renamed"
	var e error
	version, e = s.SetOIDCProvider(authority(), base[0].ID, &label, version, fp, "label-only")
	if e != nil {
		t.Fatal(e)
	}
	if generation() != first {
		t.Fatal("label edit revoked identity")
	}
	changed := label
	changed.SessionEpoch = "epoch-two"
	version, e = s.SetOIDCProvider(authority(), base[0].ID, &changed, version, fp, "security-change")
	if e != nil {
		t.Fatal(e)
	}
	second := generation()
	if second <= first {
		t.Fatal("security change did not revoke")
	}
	version, e = s.SetOIDCProvider(authority(), base[0].ID, &label, version, fp, "security-restore")
	if e != nil {
		t.Fatal(e)
	}
	if generation() <= second {
		t.Fatal("restoring security revived old generation")
	}
	unknown := label
	unknown.SubjectUsers = map[string]string{"same-subject": "usr_ffffffffffffffffffffffffffffffff"}
	if _, e = s.SetOIDCProvider(authority(), base[0].ID, &unknown, version, fp, "missing-user"); !errors.Is(e, ErrOIDCProviderInvalid) {
		t.Fatal("unknown local identity admitted", e)
	}
	prior := generation()
	off := map[string]bool{}
	for k, v := range c.Features {
		off[k] = v
	}
	off["oidc_providers"] = false
	if e = s.EnsureOIDCProviderBase(ctx, base, version, off); e != nil {
		t.Fatal(e)
	}
	if generation() <= prior {
		t.Fatal("boot flag-off did not revoke")
	}
	prior = generation()
	if e = s.EnsureOIDCProviderBase(ctx, base, version, c.Features); e != nil {
		t.Fatal(e)
	}
	if generation() <= prior {
		t.Fatal("boot flag restore revived authority")
	}
	prior = generation()
	drift := config.CloneNamedOIDCProviders(base)
	drift[0].ClientID = "reviewed-new-client"
	if e = s.EnsureOIDCProviderBase(ctx, drift, version, c.Features); e != nil {
		t.Fatal(e)
	}
	if _, _, e = s.NamedOIDCGeneration(ctx, base[0].ID, fp, config.NamedOIDCAuthenticationFingerprint(base[0], c.Features)); !errors.Is(e, ErrOIDCProviderAuthority) {
		t.Fatal("old captured trust consumed another profile generation", e)
	}
	cat, e := s.OIDCProviderCatalog(ctx, drift)
	if e != nil || !cat.BaseMismatch {
		t.Fatal("unadopted trust drift ignored", e)
	}
	if e = s.EnsureOIDCProviderBase(ctx, base, version, c.Features); e != nil {
		t.Fatal(e)
	}
	if generation() <= prior {
		t.Fatal("observed trust drift restored old generation")
	}
	prior = generation()
	if e = s.EnsureOIDCProviderBase(ctx, nil, version, c.Features); e != nil {
		t.Fatal(e)
	}
	if _, _, e = s.NamedOIDCGeneration(ctx, base[0].ID, fp, config.NamedOIDCAuthenticationFingerprint(base[0], c.Features)); e == nil {
		t.Fatal("removed profile remained current")
	}
	if _, e = s.OIDCProviderCatalog(ctx, base); !errors.Is(e, ErrOIDCProviderAuthority) {
		t.Fatal("missing generation advertised as valid catalog authority", e)
	}
	if e = s.EnsureOIDCProviderBase(ctx, base, version, c.Features); e != nil {
		t.Fatal(e)
	}
	if generation() <= prior {
		t.Fatal("removed ID recreation revived generation")
	}
	// The admission transaction owns live user, control, mapping and generation.
	var now time.Time
	if e = s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		t.Fatal(e)
	}
	session := OIDCFederatedSession{SessionHash: strings.Repeat("a", 64), IssuerKey: strings.Repeat("b", 64), TrustFingerprint: strings.Repeat("c", 32), UserID: base[0].SubjectUsers["same-subject"], SubjectHash: strings.Repeat("d", 64), TokenIssuedAt: now, CallbackStartedAt: now, ExpiresAt: now.Add(8 * time.Hour)}
	current := generation()
	if e = s.CreateNamedOIDCFederatedSession(authority(), base[0].ID, current, "same-subject", session); e != nil {
		t.Fatal("current approved link did not issue", e)
	}
	session.SessionHash = strings.Repeat("e", 64)
	if e = s.CreateNamedOIDCFederatedSession(authority(), base[0].ID, first, "same-subject", session); !errors.Is(e, ErrOIDCProviderAuthority) {
		t.Fatal("stale generation issued session", e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_console_users SET disabled_at=clock_timestamp() WHERE id=$1`, session.UserID); e != nil {
		t.Fatal(e)
	}
	if e = s.CreateNamedOIDCFederatedSession(authority(), base[0].ID, current, "same-subject", session); !errors.Is(e, ErrIdentityNotFound) {
		t.Fatal("disabled local user issued", e)
	}
	var count int
	if e = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_oidc_sessions`).Scan(&count); e != nil || count != 1 {
		t.Fatal("denied issuance created a session", count, e)
	}
	canceled, cancel := context.WithCancel(authority())
	cancel()
	if e = s.CreateNamedOIDCFederatedSession(canceled, base[0].ID, current, "same-subject", session); !errors.Is(e, context.Canceled) {
		t.Fatal("cancelled issuance changed outcome", e)
	}
	// Previous tolerated-future logout assertions cannot cross security generations.
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_named_oidc_generations SET changed_at=$1 WHERE id=$2`, now, base[0].ID); e != nil {
		t.Fatal(e)
	}
	event := OIDCLogoutEvent{IssuerKey: strings.Repeat("b", 64), SubjectHash: strings.Repeat("d", 64), JTIHash: strings.Repeat("f", 64), IssuedAt: now.Truncate(time.Second).Add(20 * time.Second), ExpiresAt: now.Add(time.Minute)}
	if e = s.ApplyNamedOIDCLogout(ctx, base[0].ID, fp, current, event); !errors.Is(e, ErrOIDCLogoutInvalid) {
		t.Fatal("prior generation future-iat crossed floor", e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_named_oidc_generations SET changed_at=$1 WHERE id=$2`, now.Add(-31*time.Second), base[0].ID); e != nil {
		t.Fatal(e)
	}
	event.IssuedAt = now.Truncate(time.Second)
	if e = s.ApplyNamedOIDCLogout(ctx, base[0].ID, fp, current, event); e != nil {
		t.Fatal("valid current-generation logout failed", e)
	}
	if _, e = s.OIDCFederatedSessionUser(ctx, strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 32)); !errors.Is(e, ErrOIDCSessionRevoked) {
		t.Fatal("logout did not revoke exact profile session", e)
	}
}

func TestNamedOIDCScopedTeamDeletionWaitFencePostgres(t *testing.T) {
	s, c, base, admin := namedOIDCStoreFixture(t)
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	user := base[0].SubjectUsers["same-subject"]
	if _, e := s.pool.Exec(ctx, `UPDATE gateway_console_users SET role='user' WHERE id=$1`, user); e != nil {
		t.Fatal(e)
	}
	if _, e := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source)VALUES('named-team','Named team','console')`); e != nil {
		t.Fatal(e)
	}
	if _, e := s.pool.Exec(ctx, `INSERT INTO gateway_console_user_teams(user_id,team_id)VALUES($1,'named-team')`, user); e != nil {
		t.Fatal(e)
	}
	c.Features["granular_rbac"], c.Features["team_scoped_console"] = true, true
	fp := config.NamedOIDCProvidersFingerprint(base)
	generation, _, e := s.NamedOIDCGeneration(ctx, base[0].ID, fp, config.NamedOIDCAuthenticationFingerprint(base[0], c.Features))
	if e != nil {
		t.Fatal(e)
	}
	var now time.Time
	if e = s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		t.Fatal(e)
	}
	blocked, e := s.pool.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer blocked.Rollback(context.Background())
	var pid int32
	if e = blocked.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); e != nil {
		t.Fatal(e)
	}
	// DeleteTeam owns this same row lock before tombstoning; keep its deletion
	// uncommitted until the issuing transaction demonstrably waits for this team.
	if _, e = blocked.Exec(ctx, `UPDATE gateway_teams SET deleted_at=clock_timestamp() WHERE id='named-team'`); e != nil {
		t.Fatal(e)
	}
	session := OIDCFederatedSession{SessionHash: strings.Repeat("1", 64), IssuerKey: strings.Repeat("2", 64), TrustFingerprint: strings.Repeat("3", 32), UserID: user, SubjectHash: strings.Repeat("4", 64), TokenIssuedAt: now, CallbackStartedAt: now, ExpiresAt: now.Add(time.Hour)}
	authority := WithOIDCProviderContext(WithCustomRoleContext(WithAuditActor(ctx, admin), config.CustomRolesConfig{}, false), c, 0, base)
	done := make(chan error, 1)
	go func() {
		done <- s.CreateNamedOIDCFederatedSession(authority, base[0].ID, generation, "same-subject", session)
	}()
	for {
		var waiting bool
		if e = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting); e != nil {
			t.Fatal("team wait witness failed", e)
		}
		if waiting {
			break
		}
		select {
		case e := <-done:
			t.Fatal("issuer did not lock admitted team", e)
		default:
		}
		runtime.Gosched()
	}
	if e = blocked.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	if e = <-done; !errors.Is(e, ErrTeamForbidden) {
		t.Fatal("deleted sole team admitted a scoped session", e)
	}
	var count int
	if e = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_oidc_sessions`).Scan(&count); e != nil || count != 0 {
		t.Fatal("denied scoped issuance created session", count, e)
	}
}

func TestNamedOIDCLegacySameUserSessionLockOrderPostgres(t *testing.T) {
	s, c, base, admin := namedOIDCStoreFixture(t)
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	user := base[0].SubjectUsers["same-subject"]
	fp := config.NamedOIDCProvidersFingerprint(base)
	generation, _, e := s.NamedOIDCGeneration(ctx, base[0].ID, fp, config.NamedOIDCAuthenticationFingerprint(base[0], c.Features))
	if e != nil {
		t.Fatal(e)
	}
	var now time.Time
	if e = s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		t.Fatal(e)
	}
	legacy, e := s.pool.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer legacy.Rollback(context.Background())
	var pid int32
	if e = legacy.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); e != nil {
		t.Fatal(e)
	}
	if e = oidcLogoutTransaction(ctx, legacy); e != nil {
		t.Fatal(e)
	}
	session := OIDCFederatedSession{SessionHash: strings.Repeat("5", 64), IssuerKey: strings.Repeat("6", 64), TrustFingerprint: strings.Repeat("7", 32), UserID: user, SubjectHash: strings.Repeat("8", 64), TokenIssuedAt: now, CallbackStartedAt: now, ExpiresAt: now.Add(time.Hour)}
	authority := WithOIDCProviderContext(WithCustomRoleContext(WithAuditActor(ctx, admin), config.CustomRolesConfig{}, false), c, 0, base)
	done := make(chan error, 1)
	go func() {
		done <- s.CreateNamedOIDCFederatedSession(authority, base[0].ID, generation, "same-subject", session)
	}()
	// Prove the named issuer already owns its user fence and waits on the
	// exact legacy advisory holder; the next legacy INSERT must still take FK
	// KEY SHARE on this same user without a reverse lock cycle.
	for {
		var waiting bool
		if e = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting); e != nil {
			t.Fatal("advisory wait witness failed", e)
		}
		if waiting {
			break
		}
		select {
		case e := <-done:
			t.Fatal("named issuer bypassed held advisory", e)
		default:
		}
		runtime.Gosched()
	}
	old := session
	old.SessionHash = strings.Repeat("9", 64)
	old.IssuerKey = strings.Repeat("a", 64)
	if e = createOIDCFederatedSessionInTx(ctx, legacy, old, true); e != nil {
		t.Fatal("legacy same-user FK blocked behind named user fence", e)
	}
	if e = legacy.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	if e = <-done; e != nil {
		t.Fatal("named issuer failed after legitimate legacy commit", e)
	}
	var count int
	if e = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_oidc_sessions WHERE user_id=$1`, user).Scan(&count); e != nil || count != 2 {
		t.Fatal("same-user sessions not both committed", count, e)
	}
}
