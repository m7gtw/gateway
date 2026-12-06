package sso

import (
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// The lookup of a federated OIDC console session (oidcLogoutSessionUserID,
// on every console request of a session signed in through the provider)
// had a fixed 2 s bound: a database that held gateway_oidc_sessions longer
// failed the session's request. It now takes the admin step bound
// (storage.database.admin_timeout; this fixture sets no bounds, so the
// shipped default of 5 s): held 3.6 s, the session still reads as signed
// in.
func TestSSOStepsFollowTheDatabaseBoundsPostgres(t *testing.T) {
	s, f, db, databaseURL, userID := oidcLogoutFixture(t)
	// The fixture's own database, where gatewaytest.HoldTables takes it.
	t.Setenv("TEST_OWNERSHIP_DATABASE_URL", databaseURL)
	started, err := db.OIDCSessionClock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cookie := storedOIDCCookie(t, s, f, "subject-one", "sid-bounds", userID, started)
	if w := gatewaytest.OIDCSessionRequest(s, cookie); w.Code != 200 {
		t.Fatal("the session before the hold", w.Code, w.Body.String())
	}
	released := gatewaytest.HoldTables(t, 3600*time.Millisecond, "gateway_oidc_sessions")
	start := time.Now()
	w := gatewaytest.OIDCSessionRequest(s, cookie)
	took := time.Since(start)
	<-released
	if w.Code != 200 {
		t.Fatalf("a session lookup held 3.6 s answered %d after %v: %s", w.Code, took, w.Body.String())
	}
	if took < 3*time.Second {
		t.Fatal("the lookup did not wait for the held table", took)
	}
}
