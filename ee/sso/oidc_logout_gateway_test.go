package sso

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func storedOIDCCookie(t *testing.T, s *gateway.Server, f *gatewaytest.FakeOIDC, subject, sid, userID string, started time.Time) *http.Cookie {
	t.Helper()
	claims := f.Claims("test-nonce")
	claims["sub"] = subject
	if sid != "" {
		claims["sid"] = sid
	}
	expiry := time.Now().Add(8 * time.Hour)
	marker, e := moduleOf(s).recordVerifiedOIDCSession(context.Background(), gatewaytest.Running(s), f.Sign(t, claims), userID, started, expiry)
	if e != nil {
		t.Fatal(e)
	}
	return &http.Cookie{Name: eehooks.AdminCookie, Value: gatewaytest.SignSession(s, fmt.Sprintf("%d.%s.%s", expiry.Unix(), marker, corekit.RandomHex(24)), gatewaytest.Running(s))}
}

func TestOIDCBackchannelLogoutRevokesOnlyFederatedMatchingSessionsAcrossReplicas(t *testing.T) {
	s, f, db, _, userID := oidcLogoutFixture(t)
	started, e := db.OIDCSessionClock(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	one := storedOIDCCookie(t, s, f, "subject-one", "sid-one", userID, started)
	two := storedOIDCCookie(t, s, f, "subject-one", "sid-two", userID, started)
	other := storedOIDCCookie(t, s, f, "subject-two", "sid-other", userID, started)
	c := gatewaytest.Running(s)
	replica := newGateway(t, c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	replica.SetStore(db, 0)
	local := &http.Cookie{Name: eehooks.AdminCookie, Value: gatewaytest.SignSession(s, fmt.Sprintf("%d.%s.%s", time.Now().Add(time.Hour).Unix(), userID, corekit.RandomHex(24)), c)}
	// A bootstrap administrator's session, opened as an operator opens it.
	adminToken := "oidc_logout_bootstrap_token_with_enough_entropy"
	adminHash := sha256.Sum256([]byte(adminToken))
	t.Setenv("OIDC_TEST_ADMIN_HASH", hex.EncodeToString(adminHash[:]))
	c.Admin.TokenSHA256Env = "OIDC_TEST_ADMIN_HASH"
	login := gatewaytest.AdminRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+adminToken+`"}`)
	if login.Code != 200 {
		t.Fatal("bootstrap login", login.Code, login.Body.String())
	}
	bootstrap := login.Result().Cookies()[0]
	for _, cookie := range []*http.Cookie{one, two, other, local, bootstrap} {
		if w := gatewaytest.OIDCSessionRequest(replica, cookie); w.Code != 200 {
			t.Fatal("initial session", w.Code, w.Body.String())
		}
	}
	var logs bytes.Buffer
	gatewaytest.SetLogger(s, slog.New(slog.NewJSONHandler(&logs, nil)))
	claims := gatewaytest.LogoutClaims(f)
	claims["sid"] = "sid-one"
	token := f.Sign(t, claims)
	w := gatewaytest.SendOIDCLogout(s, token)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(w.Code, w.Body.String())
	}
	if gatewaytest.OIDCSessionRequest(replica, one).Code != 401 {
		t.Fatal("matching sid not revoked")
	}
	for _, cookie := range []*http.Cookie{two, other, local, bootstrap} {
		if w := gatewaytest.OIDCSessionRequest(replica, cookie); w.Code != 200 {
			t.Fatal("unrelated/local session revoked", w.Code)
		}
	}
	if gatewaytest.SendOIDCLogout(replica, token).Code != 400 {
		t.Fatal("cross-replica replay accepted")
	}
	// When both identifiers are present, neither can broaden the other's scope.
	mismatch := gatewaytest.LogoutClaims(f)
	mismatch["sub"] = "subject-two"
	mismatch["sid"] = "sid-two"
	if gatewaytest.SendOIDCLogout(s, f.Sign(t, mismatch)).Code != 200 || gatewaytest.OIDCSessionRequest(replica, two).Code != 200 || gatewaytest.OIDCSessionRequest(replica, other).Code != 200 {
		t.Fatal("subject/sid intersection broadened revocation")
	}
	sidOnly := gatewaytest.LogoutClaims(f)
	delete(sidOnly, "sub")
	sidOnly["sid"] = "sid-two"
	if gatewaytest.SendOIDCLogout(s, f.Sign(t, sidOnly)).Code != 200 || gatewaytest.OIDCSessionRequest(replica, two).Code != 401 || gatewaytest.OIDCSessionRequest(replica, other).Code != 200 {
		t.Fatal("sid-only logout scope incorrect")
	}
	if w = gatewaytest.SendOIDCLogout(s, f.Sign(t, gatewaytest.LogoutClaims(f))); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if gatewaytest.OIDCSessionRequest(replica, two).Code != 401 || gatewaytest.OIDCSessionRequest(replica, other).Code != 200 {
		t.Fatal("sub logout scope incorrect")
	}
	for _, value := range []string{token, "sid-one", "subject-one", claims["jti"].(string), "client-secret"} {
		if strings.Contains(logs.String(), value) || strings.Contains(w.Body.String(), value) {
			t.Fatal("logout secret/identity diagnostic leak")
		}
	}
	unknown := gatewaytest.LogoutClaims(f)
	unknown["sub"] = "unknown-subject"
	if gatewaytest.SendOIDCLogout(s, f.Sign(t, unknown)).Code != 200 {
		t.Fatal("unknown valid subject must succeed")
	}
	c.Features["oidc_backchannel_logout"] = false
	if gatewaytest.OIDCSessionRequest(replica, other).Code != 401 {
		t.Fatal("managed federation cookie survived flag off")
	}
	if gatewaytest.OIDCSessionRequest(replica, local).Code != 200 {
		t.Fatal("local cookie changed by flag")
	}
	if gatewaytest.SendOIDCLogout(s, f.Sign(t, gatewaytest.LogoutClaims(f))).Code != 404 {
		t.Fatal("flag off endpoint")
	}
}

func TestOIDCLogoutCallbackRaceReplayAtomicityAndStorageFailure(t *testing.T) {
	s, f, db, databaseURL, userID := oidcLogoutFixture(t)
	started, e := db.OIDCSessionClock(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	claims := gatewaytest.LogoutClaims(f)
	claims["sid"] = "racing-idp-session"
	raw := f.Sign(t, claims)
	if w := gatewaytest.SendOIDCLogout(s, raw); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	login := f.Claims("nonce")
	login["sid"] = "racing-idp-session"
	login["iat"] = time.Now().Add(time.Second).Unix() // Even a newer assertion cannot revive a callback already started before logout.
	if _, e = moduleOf(s).recordVerifiedOIDCSession(context.Background(), gatewaytest.Running(s), f.Sign(t, login), userID, started, time.Now().Add(time.Hour)); !errors.Is(e, store.ErrOIDCSessionRevoked) {
		t.Fatal("racing callback recreated session", e)
	}
	// New unmatched sid is independent when the logout included a sid.
	after, e := db.OIDCSessionClock(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	fresh := storedOIDCCookie(t, s, f, "subject-one", "new-idp-session", userID, after)
	if gatewaytest.OIDCSessionRequest(s, fresh).Code != 200 {
		t.Fatal("fresh independent IdP session denied")
	}
	concurrent := f.Sign(t, gatewaytest.LogoutClaims(f))
	var accepted, replayed atomic.Int32
	var wg sync.WaitGroup
	replicas := make([]*gateway.Server, 4)
	for i := range replicas {
		replica := newGateway(t, gatewaytest.Running(s), slog.New(slog.NewTextHandler(io.Discard, nil)))
		replica.SetStore(db, 0)
		if _, e := moduleOf(replica).getOIDC(context.Background(), gatewaytest.Running(replica)); e != nil {
			t.Fatal(e)
		}
		replicas[i] = replica
	}
	for _, replica := range replicas {
		wg.Add(1)
		go func(replica *gateway.Server) {
			defer wg.Done()
			w := gatewaytest.SendOIDCLogout(replica, concurrent)
			if w.Code == 200 {
				accepted.Add(1)
			} else if w.Code == 400 {
				replayed.Add(1)
			} else {
				t.Errorf("concurrent logout status %d", w.Code)
			}
		}(replica)
	}
	wg.Wait()
	if accepted.Load() != 1 || replayed.Load() != 3 {
		t.Fatal("replay transaction not atomic", accepted.Load(), replayed.Load())
	}
	conn, e := pgx.Connect(context.Background(), databaseURL)
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close(context.Background())
	if _, e = conn.Exec(context.Background(), `ALTER TABLE gateway_oidc_sessions RENAME TO gateway_oidc_sessions_unavailable`); e != nil {
		t.Fatal(e)
	}
	if gatewaytest.OIDCSessionRequest(s, fresh).Code != 401 {
		t.Fatal("storage failure accepted federated session")
	}
	retryToken := f.Sign(t, gatewaytest.LogoutClaims(f))
	captured, logs := gatewaytest.CaptureLogger()
	gatewaytest.SetLogger(s, captured)
	if gatewaytest.SendOIDCLogout(s, retryToken).Code != 503 {
		t.Fatal("failed revocation reported success")
	}
	// The failure says why, at Error, and never carries the assertion.
	failed := logs.One(t, "oidc_backchannel_logout_failed")
	if failed.Level != slog.LevelError || failed.Attrs["stage"] != "revocation" || !strings.Contains(failed.Attrs["error"], "gateway_oidc_sessions") || strings.Contains(logs.Dump(), retryToken) {
		t.Fatalf("%+v", failed)
	}
	if _, e = conn.Exec(context.Background(), `ALTER TABLE gateway_oidc_sessions_unavailable RENAME TO gateway_oidc_sessions`); e != nil {
		t.Fatal(e)
	}
	if gatewaytest.SendOIDCLogout(s, retryToken).Code != 200 {
		t.Fatal("failed transaction consumed replay token")
	}
}

func TestOIDCBackchannelActualCallbackPersistsOpaqueSessionAndPreservesLocalLogin(t *testing.T) {
	s, f, _, databaseURL, userID := oidcLogoutFixture(t)
	start := httptest.NewRecorder()
	s.Handler().ServeHTTP(start, httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/start", nil))
	location, _ := url.Parse(start.Header().Get("Location"))
	f.Nonce = location.Query().Get("nonce")
	f.Challenge = location.Query().Get("code_challenge")
	callback := httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/callback?code=backchannel-login&state="+location.Query().Get("state"), nil)
	callback.AddCookie(start.Result().Cookies()[0])
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, callback)
	if w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	var cookie *http.Cookie
	for _, candidate := range w.Result().Cookies() {
		if candidate.Name == eehooks.AdminCookie {
			cookie = candidate
		}
	}
	if cookie == nil {
		t.Fatal("no federated cookie")
	}
	// the registry marker travels inside the federated MFA
	// wrapper (mfav1:oidc:<epoch>:<base64 marker>); the opacity is checked on
	// the decoded marker, where a base64 wrapper cannot hide an identifier.
	parts := strings.Split(cookie.Value, ".")
	wrapper := []string{}
	if len(parts) > 1 {
		wrapper = strings.Split(parts[1], ":")
	}
	if len(wrapper) != 4 || wrapper[0] != "mfav1" || wrapper[1] != "oidc" {
		t.Fatal("federated cookie lacks the MFA wrapper", cookie.Value)
	}
	inner, e := base64.RawURLEncoding.DecodeString(wrapper[3])
	if e != nil || !strings.HasPrefix(string(inner), "oidcs:") || strings.Contains(string(inner)+cookie.Value, userID) || strings.Contains(string(inner)+cookie.Value, "subject-one") {
		t.Fatal("federated cookie not opaque", string(inner))
	}
	if gatewaytest.OIDCSessionRequest(s, cookie).Code != 200 {
		t.Fatal("new callback session rejected")
	}
	legacy := &http.Cookie{Name: eehooks.AdminCookie, Value: gatewaytest.SignSession(s, fmt.Sprintf("%d.oidc:%s:%s.%s", time.Now().Add(time.Hour).Unix(), oidcFingerprint(gatewaytest.Running(s).Admin.OIDC), userID, corekit.RandomHex(24)), gatewaytest.Running(s))}
	if gatewaytest.OIDCSessionRequest(s, legacy).Code != 401 {
		t.Fatal("legacy cookie bypassed managed session registry")
	}
	if w = gatewaytest.SendOIDCLogout(s, f.Sign(t, gatewaytest.LogoutClaims(f))); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if gatewaytest.OIDCSessionRequest(s, cookie).Code != 401 {
		t.Fatal("callback session survived logout")
	}
	login := httptest.NewRequest("POST", "http://localhost:8080/api/v1/admin/login", strings.NewReader(`{"token":"local-console-user-secret-for-logout-test"}`))
	login.Header.Set("Content-Type", "application/json")
	local := httptest.NewRecorder()
	s.Handler().ServeHTTP(loginBodyRecorder{ResponseRecorder: local}, login)
	if local.Code != 200 {
		t.Fatal("IdP logout revoked local console token", local.Code, local.Body.String())
	}
	conn, e := pgx.Connect(context.Background(), databaseURL)
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close(context.Background())
	var body string
	if e = conn.QueryRow(context.Background(), `SELECT row_to_json(s)::text FROM gateway_oidc_sessions s LIMIT 1`).Scan(&body); e != nil {
		t.Fatal(e)
	}
	for _, value := range []string{"subject-one", "sid-one", "local-console-user-secret-for-logout-test", "never-expose-this-token"} {
		if strings.Contains(body, value) {
			t.Fatal("session table contains plain upstream identity/token")
		}
	}
	// Open migration twice preserves revocations; no backfill promotes legacy cookies.
	second, e := openTestStore(context.Background(), databaseURL)
	if e != nil {
		t.Fatal(e)
	}
	defer second.Close()
	if _, e = second.OIDCFederatedSessionUser(context.Background(), strings.Repeat("0", 64), oidcIssuerKey(gatewaytest.Running(s).Admin.OIDC), oidcFingerprint(gatewaytest.Running(s).Admin.OIDC)); !errors.Is(e, store.ErrOIDCSessionRevoked) {
		t.Fatal("missing managed session accepted", e)
	}
}

func TestOIDCLogoutEndpointBoundsAndNoCookieCSRFRequirement(t *testing.T) {
	f := gatewaytest.NewFakeOIDC(t)
	s := gatewayOIDC(t, f)
	editConfig(s, func(cfg *config.Config) { cfg.Features["oidc_backchannel_logout"] = true })
	for _, test := range []struct {
		name, contentType, body, path string
		status                        int
	}{
		{"no-form", "application/json", `{"logout_token":"x"}`, "", 400}, {"two-values", "application/x-www-form-urlencoded", "logout_token=x&logout_token=y", "", 400}, {"query-only", "application/x-www-form-urlencoded", "", "?logout_token=not-in-post", 400}, {"oversize", "application/x-www-form-urlencoded", "logout_token=" + strings.Repeat("x", 70<<10), "", 400}, {"garbage", "application/x-www-form-urlencoded", "logout_token=garbage", "", 400},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "http://localhost:8080/api/v1/admin/auth/oidc/backchannel-logout"+test.path, strings.NewReader(test.body))
			r.Header.Set("Content-Type", test.contentType)
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(gatewaytest.LogoutRecorder{ResponseRecorder: w}, r)
			if w.Code != test.status || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal(w.Code, w.Body.String())
			}
		})
	}
	// A valid IdP request without a cookie/CSRF reaches storage and fails closed when DB is absent.
	if w := gatewaytest.SendOIDCLogout(s, f.Sign(t, gatewaytest.LogoutClaims(f))); w.Code != 503 {
		t.Fatal("public signed IdP request did not reach storage", w.Code, w.Body.String())
	}
	for range cap(moduleOf(s).st().oidcLogoutLimit) {
		moduleOf(s).st().oidcLogoutLimit <- struct{}{}
	}
	if w := gatewaytest.SendOIDCLogout(s, f.Sign(t, gatewaytest.LogoutClaims(f))); w.Code != 503 {
		t.Fatal("logout admission not bounded")
	}
}

func TestOIDCLogoutSessionEpochRolloutRollbackDoesNotReviveLegacyOrChangeLocalCookies(t *testing.T) {
	s, f, db, _, userID := oidcLogoutFixture(t)
	c := gatewaytest.Running(s)
	c.Features["oidc_backchannel_logout"] = false
	c.Admin.OIDC.SessionEpoch = ""
	oldFingerprint := oidcFingerprint(c.Admin.OIDC)
	expiry := time.Now().Add(time.Hour).Unix()
	local := &http.Cookie{Name: eehooks.AdminCookie, Value: gatewaytest.SignSession(s, fmt.Sprintf("%d.%s.%s", expiry, userID, corekit.RandomHex(24)), c)}
	legacy := &http.Cookie{Name: eehooks.AdminCookie, Value: gatewaytest.SignSession(s, fmt.Sprintf("%d.oidc:%s:%s.%s", expiry, oldFingerprint, userID, corekit.RandomHex(24)), c)}
	if gatewaytest.OIDCSessionRequest(s, local).Code != 200 || gatewaytest.OIDCSessionRequest(s, legacy).Code != 200 {
		t.Fatal("original login profile changed")
	}
	c.Features["oidc_backchannel_logout"] = true
	c.Admin.OIDC.SessionEpoch = "activation-v1"
	if oidcFingerprint(c.Admin.OIDC) == oldFingerprint || gatewaytest.OIDCSessionRequest(s, legacy).Code != 401 {
		t.Fatal("activation epoch did not invalidate legacy")
	}
	started, e := db.OIDCSessionClock(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	managed := storedOIDCCookie(t, s, f, "subject-one", "epoch-session", userID, started)
	if gatewaytest.OIDCSessionRequest(s, managed).Code != 200 {
		t.Fatal("managed session not accepted")
	}
	c.Features["oidc_backchannel_logout"] = false // Keep the epoch during rollback.
	if gatewaytest.OIDCSessionRequest(s, legacy).Code != 401 || gatewaytest.OIDCSessionRequest(s, managed).Code != 401 || gatewaytest.OIDCSessionRequest(s, local).Code != 200 {
		t.Fatal("rollback revived legacy/managed or invalidated local cookie")
	}
	currentFingerprint := oidcFingerprint(c.Admin.OIDC)
	rollbackLegacy := &http.Cookie{Name: eehooks.AdminCookie, Value: gatewaytest.SignSession(s, fmt.Sprintf("%d.oidc:%s:%s.%s", expiry, currentFingerprint, userID, corekit.RandomHex(24)), c)}
	if gatewaytest.OIDCSessionRequest(s, rollbackLegacy).Code != 200 {
		t.Fatal("flag-off OIDC login unavailable")
	}
	c.Features["oidc_backchannel_logout"] = true
	c.Admin.OIDC.SessionEpoch = "activation-v2"
	c.Features["oidc_backchannel_logout"] = false
	if gatewaytest.OIDCSessionRequest(s, rollbackLegacy).Code != 401 || gatewaytest.OIDCSessionRequest(s, local).Code != 200 {
		t.Fatal("reactivation/rollback epoch isolation failed")
	}
}

// This uses real TCP because a context timeout or a recorder-only test cannot
// prove that a blocked net/http request body read and cleanup are interrupted.
func TestOIDCLogoutSlowBodyDeadlineAndSaturatedConnectionClose(t *testing.T) {
	f := gatewaytest.NewFakeOIDC(t)
	s := gatewayOIDC(t, f)
	editConfig(s, func(cfg *config.Config) { cfg.Features["oidc_backchannel_logout"] = true })
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	address := strings.TrimPrefix(server.URL, "http://")
	slow := func() (net.Conn, *bufio.Reader) {
		conn, e := net.DialTimeout("tcp", address, time.Second)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = fmt.Fprintf(conn, "POST /api/v1/admin/auth/oidc/backchannel-logout HTTP/1.1\r\nHost: %s\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 1000\r\n\r\nlogout_token=partial", address); e != nil {
			conn.Close()
			t.Fatal(e)
		}
		return conn, bufio.NewReader(conn)
	}
	for range cap(moduleOf(s).st().oidcLogoutLimit) {
		moduleOf(s).st().oidcLogoutLimit <- struct{}{}
	}
	conn, reader := slow()
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	response, e := http.ReadResponse(reader, nil)
	if e != nil {
		conn.Close()
		t.Fatal("saturated slow body was not rejected", e)
	}
	if response.StatusCode != 503 || !response.Close {
		t.Fatal("saturated response did not close unread input", response.StatusCode, response.Close)
	}
	response.Body.Close()
	conn.Close()
	for range cap(moduleOf(s).st().oidcLogoutLimit) {
		<-moduleOf(s).st().oidcLogoutLimit
	}
	started := time.Now()
	conn, reader = slow()
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(14 * time.Second))
	response, e = http.ReadResponse(reader, nil)
	if e != nil {
		t.Fatal("read deadline did not produce bounded error", e)
	}
	if response.StatusCode != 400 || !response.Close {
		t.Fatal("partial input error contract", response.StatusCode, response.Close)
	}
	_, e = io.ReadAll(response.Body)
	response.Body.Close()
	if e != nil {
		t.Fatal(e)
	}
	if elapsed := time.Since(started); elapsed < 9*time.Second || elapsed > 13*time.Second {
		t.Fatal("body read/cleanup outside operation bound", elapsed)
	}
}

// TestFederatedSessionStorageStallAnswers503Postgres: a federated console
// session whose lookup outlasts its bound (the OIDC session table, or the
// control state the federated MFA epoch is read from, locked) answers 503
// storage_unavailable on every console request, never the 401 that sends
// the person back to the sign-in page; a session the identity provider
// logged out stays a 401.
func TestFederatedSessionStorageStallAnswers503Postgres(t *testing.T) {
	s, f, db, databaseURL, userID := oidcLogoutFixture(t)
	started, e := db.OIDCSessionClock(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	cookie := storedOIDCCookie(t, s, f, "subject-one", "sid-one", userID, started)
	if w := gatewaytest.OIDCSessionRequest(s, cookie); w.Code != 200 {
		t.Fatal("session before the stall", w.Code, w.Body.String())
	}
	for _, table := range []string{"gateway_oidc_sessions", "gateway_control_state"} {
		release := lockTable(t, databaseURL, table)
		w := gatewaytest.OIDCSessionRequest(s, cookie)
		release()
		if w.Code != 503 || !strings.Contains(w.Body.String(), `"storage_unavailable"`) {
			t.Fatalf("%s locked: session = %d %s, want 503 storage_unavailable", table, w.Code, w.Body.String())
		}
		if w := gatewaytest.OIDCSessionRequest(s, cookie); w.Code != 200 {
			t.Fatal("session after the stall", table, w.Code, w.Body.String())
		}
	}
	claims := gatewaytest.LogoutClaims(f)
	claims["sid"] = "sid-one"
	if w := gatewaytest.SendOIDCLogout(s, f.Sign(t, claims)); w.Code != 200 {
		t.Fatal("logout", w.Code, w.Body.String())
	}
	if w := gatewaytest.OIDCSessionRequest(s, cookie); w.Code != 401 {
		t.Fatal("a logged-out session must stay a 401", w.Code, w.Body.String())
	}
}

// lockTable holds an ACCESS EXCLUSIVE lock on table until the returned
// function (or the test's end) releases it.
func lockTable(t *testing.T, databaseURL, table string) func() {
	t.Helper()
	ctx := context.Background()
	conn, e := pgx.Connect(ctx, databaseURL)
	if e != nil {
		t.Fatal(e)
	}
	tx, e := conn.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if _, e := tx.Exec(ctx, `LOCK TABLE `+table+` IN ACCESS EXCLUSIVE MODE`); e != nil {
		t.Fatal(e)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			_ = tx.Rollback(ctx)
			_ = conn.Close(ctx)
		})
	}
	t.Cleanup(release)
	return release
}
