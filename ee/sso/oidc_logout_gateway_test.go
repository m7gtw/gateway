package sso

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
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
