package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Native console MFA against PostgreSQL: real handlers, real SQL,
// TOTP codes computed per RFC 6238 at pinned timesteps.

type mfaFixture struct {
	rotationFixture
	clock *time.Time
}

func newMFAFixture(t *testing.T, flags ...string) mfaFixture {
	t.Helper()
	f := newRotationFixture(t)
	t.Setenv("TEST_NATIVE_MFA_KEY", strings.Repeat("ab", 32))
	for _, c := range []*config.Config{f.server.base, f.server.config.Load()} {
		c.Storage.ProviderEncryptionKeyEnv = "TEST_NATIVE_MFA_KEY"
		for _, flag := range append([]string{"local_mfa", "local_totp", "local_mfa_recovery"}, flags...) {
			c.Features[flag] = true
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := f.server.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	clock := time.Unix(1_900_000_000, 0)
	old := nativeMFANow
	nativeMFANow = func() time.Time { return clock }
	t.Cleanup(func() { nativeMFANow = old })
	return mfaFixture{f, &clock}
}

func (m mfaFixture) tick() { *m.clock = m.clock.Add(30 * time.Second) }

type mfaJar map[string]string

func (j mfaJar) header() string {
	parts := []string{}
	for k, v := range j {
		parts = append(parts, k+"="+v)
	}
	return strings.Join(parts, "; ")
}
func (j mfaJar) take(w *httptest.ResponseRecorder) {
	for _, c := range w.Result().Cookies() {
		if c.MaxAge < 0 || c.Value == "" {
			delete(j, c.Name)
		} else {
			j[c.Name] = c.Value
		}
	}
}

func mfaCall(s *Server, method, path string, jar mfaJar, csrf, challenge, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if len(jar) > 0 {
		r.Header.Set("Cookie", jar.header())
	}
	if csrf != "" {
		r.Header.Set("X-CSRF-Token", csrf)
	}
	if challenge != "" {
		r.Header.Set(mfaChallengeHeader, challenge)
	}
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	if strings.HasSuffix(path, "/login") {
		s.Handler().ServeHTTP(loginBodyRecorder{ResponseRecorder: w}, r)
	} else {
		s.Handler().ServeHTTP(w, r)
	}
	jar.take(w)
	return w
}

func mfaJSON(t *testing.T, w *httptest.ResponseRecorder, want int) map[string]any {
	t.Helper()
	if w.Code != want {
		t.Fatalf("status %d want %d: %s", w.Code, want, w.Body.String())
	}
	out := map[string]any{}
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func (m mfaFixture) user(t *testing.T, role string) (store.ConsoleUser, string) {
	t.Helper()
	token := "gw_user_" + corekit.RandomHex(20)
	digest := sha256.Sum256([]byte(token))
	teams := []string{}
	if corekit.ScopedConsoleRole(role) {
		teams = []string{"platform"}
	}
	u, err := m.db.CreateConsoleUser(context.Background(), "MFA user "+corekit.RandomHex(3), role, teams, digest[:], "test", "mfa-user")
	if err != nil {
		t.Fatal(err)
	}
	return u, token
}

func (m mfaFixture) login(t *testing.T, s *Server, token string, jar mfaJar) *httptest.ResponseRecorder {
	return mfaCall(s, "POST", "/api/admin/login", jar, "", "", `{"token":"`+token+`"}`)
}

func (m mfaFixture) code(secret string, offset int64) string {
	raw, err := totpBase32.DecodeString(secret)
	if err != nil {
		panic(err)
	}
	return totpCode(raw, "SHA1", 6, m.clock.Unix()/30+offset)
}

// enrollFromSession enrolls TOTP from an authenticated session and returns
// the base32 secret, recovery codes and the reissued session's CSRF.
func (m mfaFixture) enrollFromSession(t *testing.T, s *Server, jar mfaJar, csrf string) (string, []string) {
	t.Helper()
	begin := mfaJSON(t, mfaCall(s, "POST", "/api/admin/mfa/totp/begin", jar, csrf, "", `{}`), 200)
	secret := begin["secret"].(string)
	if !strings.HasPrefix(begin["otpauth_uri"].(string), "otpauth://totp/m7gtw:") || !strings.HasPrefix(begin["qr_data_uri"].(string), "data:image/png;base64,") {
		t.Fatalf("provisioning payload %v", begin["otpauth_uri"])
	}
	confirm := mfaJSON(t, mfaCall(s, "POST", "/api/admin/mfa/totp/confirm", jar, csrf, "", `{"factor_id":"`+begin["factor_id"].(string)+`","code":"`+m.code(secret, 0)+`"}`), 200)
	codes := []string{}
	for _, c := range confirm["recovery_codes"].([]any) {
		codes = append(codes, c.(string))
	}
	return secret, codes
}

func TestNativeMFATOTPLoginReplayRecoveryAndReplicasPostgres(t *testing.T) {
	m := newMFAFixture(t)
	s := m.server
	user, token := m.user(t, "viewer")
	jar := mfaJar{}
	plain := mfaJSON(t, m.login(t, s, token, jar), 200)
	oldCookie := jar[adminCookie]
	csrf := plain["csrf_token"].(string)
	secret, codes := m.enrollFromSession(t, s, jar, csrf)
	if len(codes) != 10 || jar[adminCookie] == oldCookie {
		t.Fatal("first factor must return a recovery batch and reissue the session")
	}
	// The pre-enrollment cookie is a one-factor session: refused now.
	if w := mfaCall(s, "GET", "/api/admin/session", mfaJar{adminCookie: oldCookie}, "", "", ""); w.Code != 401 {
		t.Fatal("unprotected cookie survived enrollment", w.Code)
	}
	if got := mfaJSON(t, mfaCall(s, "GET", "/api/admin/session", jar, "", "", ""), 200); got["mfa_method"] != "totp" || got["user_id"] != user.ID {
		t.Fatalf("reissued session %v", got)
	}

	// A second replica shares only PostgreSQL.
	replica := newReplicaLike(t, m)
	m.tick()
	login := mfaJar{}
	pending := mfaJSON(t, m.login(t, s, token, login), 202)
	if pending["authenticated"] != false || pending["stage"] != "verify" || login[adminCookie] != "" || login[mfaPendingCookie] == "" || pending["role"] != nil {
		t.Fatalf("pending view leaked authority: %v %v", pending, login)
	}
	challenge := pending["challenge_csrf_token"].(string)
	// Browsers scope the pending cookie by path: it must reach both the
	// canonical /api/v1/admin and the legacy /api/admin MFA routes.
	if w := m.login(t, s, token, mfaJar{}); true {
		for _, c := range w.Result().Cookies() {
			if c.Name == mfaPendingCookie && (!strings.HasPrefix("/api/v1/admin/mfa/verify", c.Path) || !strings.HasPrefix("/api/admin/mfa/verify", c.Path) || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode) {
				t.Fatalf("pending cookie scope %+v", c)
			}
		}
	}
	// The pending browser holds no administrative authority anywhere.
	if w := mfaCall(replica, "GET", "/api/admin/config", login, "", challenge, ""); w.Code != 401 {
		t.Fatal("pending flow reached an admin route", w.Code)
	}
	if got := mfaJSON(t, mfaCall(replica, "GET", "/api/admin/session", login, "", "", ""), 202); got["challenge_csrf_token"] != challenge {
		t.Fatal("reload must resume the same pending flow")
	}
	if w := mfaCall(replica, "POST", "/api/admin/mfa/verify", login, "", "wrong", `{"method":"totp","code":"`+m.code(secret, 0)+`"}`); w.Code != 401 {
		t.Fatal("challenge CSRF not enforced", w.Code)
	}
	if w := mfaCall(replica, "POST", "/api/admin/mfa/verify", login, "", challenge, `{"method":"totp","code":"000000"}`); w.Code != 401 {
		t.Fatal("wrong code accepted", w.Code)
	}
	done := mfaJSON(t, mfaCall(replica, "POST", "/api/admin/mfa/verify", login, "", challenge, `{"method":"totp","code":"`+m.code(secret, 0)+`"}`), 200)
	if done["authenticated"] != true || login[adminCookie] == "" || login[mfaPendingCookie] != "" {
		t.Fatalf("completion %v %v", done, login)
	}
	if got := mfaJSON(t, mfaCall(s, "GET", "/api/admin/session", login, "", "", ""), 200); got["mfa_method"] != "totp" {
		t.Fatal("session from replica not accepted on the first replica")
	}
	// The same timestep is consumed for every replica.
	again := mfaJar{}
	p2 := mfaJSON(t, m.login(t, s, token, again), 202)
	if w := mfaCall(s, "POST", "/api/admin/mfa/verify", again, "", p2["challenge_csrf_token"].(string), `{"method":"totp","code":"`+m.code(secret, 0)+`"}`); w.Code != 401 {
		t.Fatal("replayed TOTP accepted", w.Code)
	}
	// Recovery codes work once, then never again.
	ok := mfaJSON(t, mfaCall(s, "POST", "/api/admin/mfa/verify", again, "", p2["challenge_csrf_token"].(string), `{"method":"recovery","code":"`+codes[0]+`"}`), 200)
	if ok["mfa_method"] != "recovery" {
		t.Fatal("recovery login", ok)
	}
	third := mfaJar{}
	p3 := mfaJSON(t, m.login(t, replica, token, third), 202)
	if w := mfaCall(replica, "POST", "/api/admin/mfa/verify", third, "", p3["challenge_csrf_token"].(string), `{"method":"recovery","code":"`+codes[0]+`"}`); w.Code != 401 {
		t.Fatal("recovery code reused", w.Code)
	}
	// Cancel retires only the pending flow.
	if w := mfaCall(replica, "POST", "/api/admin/mfa/cancel", third, "", p3["challenge_csrf_token"].(string), `{}`); w.Code != 204 || third[mfaPendingCookie] != "" {
		t.Fatal("cancel", w.Code)
	}
}

func newRotationFixtureOn(t *testing.T, db *store.Store, url string) *Server {
	t.Helper()
	s, _ := adminFixture(t)
	for _, flag := range []string{"key_rotation", "identity_management", "team_management", "team_deletion", "key_deletion", "console_users", "team_scoped_console", "team_admin_console", "granular_rbac"} {
		s.base.Features[flag] = true
	}
	s.base.Storage.DatabaseURLEnv = "TEST_ROTATION_DATABASE_URL"
	s.SetStore(db, 0)
	return s
}

// newReplicaLike builds a second gateway process image over the same
// database, session key and configuration.
func newReplicaLike(t *testing.T, m mfaFixture) *Server {
	t.Helper()
	r := newRotationFixtureOn(t, m.db, m.url)
	for _, c := range []*config.Config{r.base, r.config.Load()} {
		c.Storage.ProviderEncryptionKeyEnv = "TEST_NATIVE_MFA_KEY"
		for _, flag := range []string{"local_mfa", "local_totp", "local_mfa_recovery", "local_webauthn"} {
			c.Features[flag] = m.server.config.Load().Features[flag]
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestNativeMFALockoutIsSharedAndRefusesTheRightCodePostgres(t *testing.T) {
	m := newMFAFixture(t)
	s := m.server
	_, token := m.user(t, "viewer")
	jar := mfaJar{}
	csrf := mfaJSON(t, m.login(t, s, token, jar), 200)["csrf_token"].(string)
	secret, _ := m.enrollFromSession(t, s, jar, csrf)
	m.tick()
	login := mfaJar{}
	ch := mfaJSON(t, m.login(t, s, token, login), 202)["challenge_csrf_token"].(string)
	replica := newReplicaLike(t, m)
	for i := 0; i < 5; i++ {
		target := s
		if i%2 == 1 {
			target = replica
		}
		if w := mfaCall(target, "POST", "/api/admin/mfa/verify", login, "", ch, `{"method":"totp","code":"111111"}`); w.Code != 401 {
			t.Fatalf("attempt %d: %d", i, w.Code)
		}
	}
	w := mfaCall(s, "POST", "/api/admin/mfa/verify", login, "", ch, `{"method":"totp","code":"`+m.code(secret, 0)+`"}`)
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatal("lockout must refuse even the right code", w.Code, w.Body.String())
	}
}

func TestNativeMFAFreshProofRemovalAndEpochPostgres(t *testing.T) {
	m := newMFAFixture(t)
	s := m.server
	_, token := m.user(t, "viewer")
	jar := mfaJar{}
	csrf := mfaJSON(t, m.login(t, s, token, jar), 200)["csrf_token"].(string)
	secret, _ := m.enrollFromSession(t, s, jar, csrf)
	proven := jar[adminCookie]
	if w := mfaCall(s, "DELETE", "/api/admin/mfa/totp", jar, csrf, "", ""); w.Code != 403 || !strings.Contains(w.Body.String(), "fresh_proof_required") {
		t.Fatal("removal without fresh proof", w.Code, w.Body.String())
	}
	if w := mfaCall(s, "POST", "/api/admin/mfa/recovery-codes", jar, csrf, "", `{}`); w.Code != 403 {
		t.Fatal("regeneration without fresh proof", w.Code)
	}
	mfaJSON(t, mfaCall(s, "POST", "/api/admin/mfa/challenge", jar, csrf, "", `{"purpose":"manage"}`), 200)
	m.tick()
	credit := mfaJSON(t, mfaCall(s, "POST", "/api/admin/mfa/verify", jar, csrf, "", `{"method":"totp","code":"`+m.code(secret, 0)+`"}`), 200)
	if credit["verified"] != true || credit["authenticated"] != nil {
		t.Fatal("manage proof", credit)
	}
	fresh := mfaJSON(t, mfaCall(s, "POST", "/api/admin/mfa/recovery-codes", jar, csrf, "", `{}`), 200)
	if len(fresh["recovery_codes"].([]any)) != 10 {
		t.Fatal("regenerated batch")
	}
	// The credit was single use.
	if w := mfaCall(s, "DELETE", "/api/admin/mfa/totp", jar, csrf, "", ""); w.Code != 403 {
		t.Fatal("credit reused", w.Code)
	}
	m.tick()
	mfaJSON(t, mfaCall(s, "POST", "/api/admin/mfa/verify", jar, csrf, "", `{"method":"recovery","code":"`+fresh["recovery_codes"].([]any)[0].(string)+`"}`), 200)
	removed := mfaJSON(t, mfaCall(s, "DELETE", "/api/admin/mfa/totp", jar, csrf, "", ""), 200)
	if removed["signed_out"] != true {
		t.Fatal("last factor removal must end the proven session", removed)
	}
	if w := mfaCall(s, "GET", "/api/admin/session", mfaJar{adminCookie: proven}, "", "", ""); w.Code != 401 {
		t.Fatal("old epoch session survived removal", w.Code)
	}
	if w := m.login(t, s, token, mfaJar{}); w.Code != 200 {
		t.Fatal("unrequired identity after voluntary removal", w.Code, w.Body.String())
	}
}

func TestNativeMFARequiredRoleEnrollAtLoginAndPolicyFencePostgres(t *testing.T) {
	m := newMFAFixture(t)
	s := m.server
	_, token := m.user(t, "viewer")
	before := mfaJar{}
	mfaJSON(t, m.login(t, s, token, before), 200)
	policy := mfaJSON(t, adminGet(s, "/api/admin/security/local-mfa", m.cookie), 200)
	effective := policy["effective"].(map[string]any)
	effective["required_roles"] = []string{"viewer"}
	body, _ := json.Marshal(map[string]any{"version": policy["version"], "expected_base_fingerprint": policy["base_fingerprint"], "local_mfa": effective})
	if w := adminProviderRequest(s, "PUT", "/api/admin/security/local-mfa", m.cookie, m.csrf, string(body)); w.Code != 204 {
		t.Fatal("policy put", w.Code, w.Body.String())
	}
	if w := mfaCall(s, "GET", "/api/admin/session", before, "", "", ""); w.Code != 401 {
		t.Fatal("unprotected session of a newly required role survived", w.Code)
	}
	login := mfaJar{}
	p := mfaJSON(t, m.login(t, s, token, login), 202)
	ch := p["challenge_csrf_token"].(string)
	if p["stage"] != "enroll" || len(p["enroll_methods"].([]any)) != 1 {
		t.Fatal("enroll stage", p)
	}
	if w := mfaCall(s, "POST", "/api/admin/mfa/verify", login, "", ch, `{"method":"totp","code":"123456"}`); w.Code != 409 {
		t.Fatal("verify at enroll stage", w.Code)
	}
	begin := mfaJSON(t, mfaCall(s, "POST", "/api/admin/mfa/totp/begin", login, "", ch, `{}`), 200)
	done := mfaJSON(t, mfaCall(s, "POST", "/api/admin/mfa/totp/confirm", login, "", ch, `{"factor_id":"`+begin["factor_id"].(string)+`","code":"`+m.code(begin["secret"].(string), 0)+`"}`), 200)
	if done["authenticated"] != true || len(done["recovery_codes"].([]any)) != 10 {
		t.Fatal("enroll-at-login completion", done)
	}
	csrf := done["csrf_token"].(string)
	// A required identity cannot drop its last factor even with a fresh proof.
	m.tick()
	mfaJSON(t, mfaCall(s, "POST", "/api/admin/mfa/verify", login, csrf, "", `{"method":"totp","code":"`+m.code(begin["secret"].(string), 0)+`"}`), 200)
	if w := mfaCall(s, "DELETE", "/api/admin/mfa/totp", login, csrf, "", ""); w.Code != 409 {
		t.Fatal("required last factor removed", w.Code)
	}
	// Relaxing the policy never revives the earlier one-factor cookie.
	policy = mfaJSON(t, adminGet(s, "/api/admin/security/local-mfa", m.cookie), 200)
	body, _ = json.Marshal(map[string]any{"version": policy["version"], "expected_base_fingerprint": policy["base_fingerprint"]})
	if w := adminProviderRequest(s, "DELETE", "/api/admin/security/local-mfa", m.cookie, m.csrf, string(body)); w.Code != 204 {
		t.Fatal("policy revert", w.Code, w.Body.String())
	}
	if w := mfaCall(s, "GET", "/api/admin/session", before, "", "", ""); w.Code != 401 {
		t.Fatal("relaxed policy revived an old one-factor cookie", w.Code)
	}
	// Turning the runtime switch off never downgrades the enrolled identity.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["local_mfa"] = false })
	if w := m.login(t, s, token, mfaJar{}); w.Code != 403 || !strings.Contains(w.Body.String(), "native_mfa_unavailable") {
		t.Fatal("switch off downgraded an enrolled identity", w.Code, w.Body.String())
	}
	if w := mfaCall(s, "GET", "/api/admin/session", login, "", "", ""); w.Code != 401 {
		t.Fatal("proven session usable while native MFA is off", w.Code)
	}
}

func TestNativeMFAAdminResetLatchAndPermissionsPostgres(t *testing.T) {
	m := newMFAFixture(t)
	s := m.server
	user, token := m.user(t, "viewer")
	jar := mfaJar{}
	csrf := mfaJSON(t, m.login(t, s, token, jar), 200)["csrf_token"].(string)
	m.enrollFromSession(t, s, jar, csrf)
	// A non-administrator cannot read or reset another identity's MFA.
	_, otherToken := m.user(t, "viewer")
	other := mfaJar{}
	otherCSRF := mfaJSON(t, m.login(t, s, otherToken, other), 200)["csrf_token"].(string)
	if w := mfaCall(s, "GET", "/api/admin/users/"+user.ID+"/mfa", other, "", "", ""); w.Code != 403 {
		t.Fatal("viewer read target MFA", w.Code)
	}
	if w := mfaCall(s, "POST", "/api/admin/users/"+user.ID+"/mfa/reset", other, otherCSRF, "", `{"version":1}`); w.Code != 403 {
		t.Fatal("viewer reset target MFA", w.Code)
	}
	if w := mfaCall(s, "GET", "/api/admin/security/local-mfa", other, "", "", ""); w.Code != 403 {
		t.Fatal("viewer read policy", w.Code)
	}
	status := mfaJSON(t, adminGet(s, "/api/admin/users/"+user.ID+"/mfa", m.cookie), 200)
	if status["enrolled"] != true || status["totp"] != true || status["recovery_remaining"].(float64) != 10 {
		t.Fatal("status", status)
	}
	if w := adminProviderRequest(s, "POST", "/api/admin/users/"+user.ID+"/mfa/reset", m.cookie, m.csrf, `{"version":999}`); w.Code != 409 {
		t.Fatal("stale version reset", w.Code)
	}
	reset := mfaJSON(t, adminProviderRequest(s, "POST", "/api/admin/users/"+user.ID+"/mfa/reset", m.cookie, m.csrf, `{"version":`+mfaJSONNumber(status["version"])+`}`), 200)
	ticket := reset["enrollment_ticket"].(string)
	if !canonicalOneTime(ticketPrefix, ticket) {
		t.Fatal("ticket form")
	}
	if w := mfaCall(s, "GET", "/api/admin/session", jar, "", "", ""); w.Code != 401 {
		t.Fatal("session survived reset", w.Code)
	}
	login := mfaJar{}
	p := mfaJSON(t, m.login(t, s, token, login), 202)
	ch := p["challenge_csrf_token"].(string)
	if p["stage"] != "ticket" {
		t.Fatal("reset must latch a restricted enrollment, not token-only access", p)
	}
	if w := mfaCall(s, "POST", "/api/admin/mfa/totp/begin", login, "", ch, `{}`); w.Code != 409 {
		t.Fatal("enroll before ticket", w.Code)
	}
	wrong, _ := oneTimeSecret(ticketPrefix)
	if w := mfaCall(s, "POST", "/api/admin/mfa/enrollment-ticket", login, "", ch, `{"ticket":"`+wrong+`"}`); w.Code != 401 {
		t.Fatal("wrong ticket", w.Code)
	}
	if got := mfaJSON(t, mfaCall(s, "POST", "/api/admin/mfa/enrollment-ticket", login, "", ch, `{"ticket":"`+ticket+`"}`), 200); got["stage"] != "enroll" {
		t.Fatal("ticket stage", got)
	}
	begin := mfaJSON(t, mfaCall(s, "POST", "/api/admin/mfa/totp/begin", login, "", ch, `{}`), 200)
	m.tick()
	mfaJSON(t, mfaCall(s, "POST", "/api/admin/mfa/totp/confirm", login, "", ch, `{"factor_id":"`+begin["factor_id"].(string)+`","code":"`+m.code(begin["secret"].(string), 0)+`"}`), 200)
	if got := mfaJSON(t, adminGet(s, "/api/admin/users/"+user.ID+"/mfa", m.cookie), 200); got["reset_pending"] != false || got["enrolled"] != true {
		t.Fatal("latch cleared only by a new factor", got)
	}
	// Audit rows record the journey without proof material.
	conn, err := pgx.Connect(context.Background(), m.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var actions string
	if err = conn.QueryRow(context.Background(), `SELECT string_agg(action||':'||actor||':'||target_id, ',' ORDER BY id) FROM gateway_identity_audit WHERE target_id=$1 AND action LIKE 'native_mfa.%'`, user.ID).Scan(&actions); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(actions, "native_mfa.totp_enroll:"+user.ID) || !strings.Contains(actions, "native_mfa.reset:bootstrap_admin") || strings.Count(actions, "native_mfa.totp_enroll") != 2 || strings.Contains(actions, ticket) {
		t.Fatal("audit journey", actions)
	}
}

func mfaJSONNumber(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestNativeMFASharedAdminProtectsBearerPostgres(t *testing.T) {
	m := newMFAFixture(t)
	s := m.server
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		v := true
		c.Admin.TokenBearer = &v
	}
	token := "gw_admin_test_token_with_enough_entropy"
	if w := adminGetBearer(s, "/api/admin/session", token); w.Code != 200 {
		t.Fatal("bearer before enrollment", w.Code)
	}
	jar := mfaJar{}
	for _, part := range strings.Split(m.cookie, "; ") {
		if k, v, ok := strings.Cut(part, "="); ok && k == adminCookie {
			jar[k] = v
		}
	}
	m.enrollFromSession(t, s, jar, m.csrf)
	if w := adminGetBearer(s, "/api/admin/session", token); w.Code != 401 {
		t.Fatal("shared Bearer stayed single-factor after enrollment", w.Code)
	}
	if w := mfaCall(s, "GET", "/api/admin/session", jar, "", "", ""); w.Code != 200 {
		t.Fatal("reissued shared session", w.Code, w.Body.String())
	}
	if w := adminGet(s, "/api/admin/session", m.cookie); w.Code != 401 {
		t.Fatal("old shared cookie survived enrollment", w.Code)
	}
	p := mfaJSON(t, m.login(t, s, token, mfaJar{}), 202)
	if p["principal_kind"] != "shared" {
		t.Fatal("shared pending", p)
	}

}

// Concurrent single-use proofs: one timestep, one recovery code and one
// pending completion each succeed exactly once under parallel replicas.
func TestNativeMFASingleUseUnderConcurrencyPostgres(t *testing.T) {
	m := newMFAFixture(t)
	s := m.server
	user, token := m.user(t, "viewer")
	jar := mfaJar{}
	csrf := mfaJSON(t, m.login(t, s, token, jar), 200)["csrf_token"].(string)
	secret, codes := m.enrollFromSession(t, s, jar, csrf)
	replica := newReplicaLike(t, m)
	m.tick()
	type flow struct {
		jar mfaJar
		ch  string
	}
	flows := []flow{}
	for i := 0; i < 3; i++ {
		j := mfaJar{}
		flows = append(flows, flow{j, mfaJSON(t, m.login(t, s, token, j), 202)["challenge_csrf_token"].(string)})
	}
	run := func(body string) int32 {
		var wins atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 12; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				target := s
				if i%2 == 1 {
					target = replica
				}
				f := flows[i%len(flows)]
				copyJar := mfaJar{}
				for k, v := range f.jar {
					copyJar[k] = v
				}
				if w := mfaCall(target, "POST", "/api/admin/mfa/verify", copyJar, "", f.ch, body); w.Code == 200 {
					wins.Add(1)
				}
			}(i)
		}
		wg.Wait()
		return wins.Load()
	}
	if n := run(`{"method":"totp","code":"` + m.code(secret, 0) + `"}`); n != 1 {
		t.Fatalf("one timestep admitted %d sign-ins", n)
	}
	// The eleven losing replays count as failures and lock the identity;
	// lift that lock here only to race the recovery code next.
	conn, err := pgx.Connect(context.Background(), m.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var locked bool
	if err = conn.QueryRow(context.Background(), `UPDATE gateway_native_mfa_principals SET locked_until=NULL,failures=0,failure_window_start=NULL WHERE principal=$1 RETURNING true`, user.ID).Scan(&locked); err != nil {
		t.Fatal(err)
	}
	live := []flow{}
	for _, f := range flows {
		if w := mfaCall(s, "GET", "/api/admin/session", f.jar, "", "", ""); w.Code == 202 {
			live = append(live, f)
		}
	}
	if len(live) != 2 {
		t.Fatalf("expected two live flows, got %d", len(live))
	}
	flows = live
	if n := run(`{"method":"recovery","code":"` + codes[1] + `"}`); n != 1 {
		t.Fatalf("one recovery code admitted %d sign-ins", n)
	}
}

// Regressions: a sibling pending flow cannot add a factor once one
// exists, a reset ticket opens enrollment for one flow only, and an
// administrator cannot reset their own factors (that would skip the proof).
func TestNativeMFASiblingFlowsTicketReuseAndSelfResetPostgres(t *testing.T) {
	m := newMFAFixture(t, "local_webauthn")
	s := m.server
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Admin.LocalMFA = &config.LocalMFAConfig{WebAuthn: config.LocalMFAWebAuthn{RPID: "localhost", Origins: []string{"http://localhost:8080"}}}
	}
	user, token := m.user(t, "viewer")
	policy := mfaJSON(t, adminGet(s, "/api/admin/security/local-mfa", m.cookie), 200)
	effective := policy["effective"].(map[string]any)
	effective["required_roles"] = []string{"viewer"}
	body, _ := json.Marshal(map[string]any{"version": policy["version"], "expected_base_fingerprint": policy["base_fingerprint"], "local_mfa": effective})
	if w := adminProviderRequest(s, "PUT", "/api/admin/security/local-mfa", m.cookie, m.csrf, string(body)); w.Code != 204 {
		t.Fatal("policy put", w.Code, w.Body.String())
	}
	a, b := mfaJar{}, mfaJar{}
	chA := mfaJSON(t, m.login(t, s, token, a), 202)["challenge_csrf_token"].(string)
	chB := mfaJSON(t, m.login(t, s, token, b), 202)["challenge_csrf_token"].(string)
	// B prepares an enrollment before A finishes.
	beginB := mfaJSON(t, mfaCall(s, "POST", "/api/admin/mfa/totp/begin", b, "", chB, `{}`), 200)
	beginA := mfaJSON(t, mfaCall(s, "POST", "/api/admin/mfa/totp/begin", a, "", chA, `{}`), 200)
	mfaJSON(t, mfaCall(s, "POST", "/api/admin/mfa/totp/confirm", a, "", chA, `{"factor_id":"`+beginA["factor_id"].(string)+`","code":"`+m.code(beginA["secret"].(string), 0)+`"}`), 200)
	if w := mfaCall(s, "POST", "/api/admin/mfa/totp/confirm", b, "", chB, `{"factor_id":"`+beginB["factor_id"].(string)+`","code":"`+m.code(beginB["secret"].(string), 0)+`"}`); w.Code == 200 {
		t.Fatal("sibling flow added a second factor without proof")
	}
	if w := mfaCall(s, "POST", "/api/admin/mfa/webauthn/register/options", b, "", chB, `{}`); w.Code == 200 {
		t.Fatal("sibling flow opened passkey registration without proof")
	}
	// Administrator reset: the ticket moves exactly one flow to enrollment.
	status := mfaJSON(t, adminGet(s, "/api/admin/users/"+user.ID+"/mfa", m.cookie), 200)
	ticket := mfaJSON(t, adminProviderRequest(s, "POST", "/api/admin/users/"+user.ID+"/mfa/reset", m.cookie, m.csrf, `{"version":`+mfaJSONNumber(status["version"])+`}`), 200)["enrollment_ticket"].(string)
	c, d := mfaJar{}, mfaJar{}
	chC := mfaJSON(t, m.login(t, s, token, c), 202)["challenge_csrf_token"].(string)
	chD := mfaJSON(t, m.login(t, s, token, d), 202)["challenge_csrf_token"].(string)
	mfaJSON(t, mfaCall(s, "POST", "/api/admin/mfa/enrollment-ticket", c, "", chC, `{"ticket":"`+ticket+`"}`), 200)
	if w := mfaCall(s, "POST", "/api/admin/mfa/enrollment-ticket", d, "", chD, `{"ticket":"`+ticket+`"}`); w.Code != 401 {
		t.Fatal("reset ticket reused by a second flow", w.Code)
	}
	// Self-reset is refused even for a global administrator.
	admin, adminToken := m.user(t, "admin")
	j := mfaJar{}
	csrf := mfaJSON(t, m.login(t, s, adminToken, j), 200)["csrf_token"].(string)
	m.enrollFromSession(t, s, j, csrf)
	self := mfaJSON(t, mfaCall(s, "GET", "/api/admin/users/"+admin.ID+"/mfa", j, "", "", ""), 200)
	if w := mfaCall(s, "POST", "/api/admin/users/"+admin.ID+"/mfa/reset", j, csrf, "", `{"version":`+mfaJSONNumber(self["version"])+`}`); w.Code != 409 || !strings.Contains(w.Body.String(), "mfa_self_reset") {
		t.Fatal("self reset", w.Code, w.Body.String())
	}
}

// one identity's session ceremonies are bounded like its pending sign-ins.
func TestNativeMFASessionFlowsAreBoundedPerPrincipalPostgres(t *testing.T) {
	m := newMFAFixture(t)
	s := m.server
	user, token := m.user(t, "viewer")
	for i := 0; i < 6; i++ {
		j := mfaJar{}
		csrf := mfaJSON(t, m.login(t, s, token, j), 200)["csrf_token"].(string)
		mfaJSON(t, mfaCall(s, "POST", "/api/admin/mfa/totp/begin", j, csrf, "", `{}`), 200)
		x := &mfaCtx{c: s.config.Load(), principal: user.ID, binding: sessionFlowBinding(user.ID, csrf)}
		if err := s.ensureSessionFlow(context.Background(), x, nil, ""); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := pgx.Connect(context.Background(), m.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var n int
	if err = conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_native_mfa_flows WHERE principal=$1 AND kind='session'`, user.ID).Scan(&n); err != nil || n != 3 {
		t.Fatalf("session flows per principal = %d (%v), want the default bound 3", n, err)
	}
}
