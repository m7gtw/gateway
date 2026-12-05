package gateway

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"
)

// A revoke/storage failure between authorization and a handler's identity lookup
// must never erase the scoped identity and broaden the query to every team.
func TestAuthorizedRequestPreservesScopeAcrossConcurrentRevocationWithPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, _ := adminFixture(t)
	s.SetStore(db, 0)
	for _, flag := range []string{"console_users", "team_scoped_console", "granular_rbac"} {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[flag] = true })
	}
	if err := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("scoped-request-snapshot-token"))
	user, err := db.CreateConsoleUser(context.Background(), "Scoped snapshot", "user", []string{"platform"}, digest[:], "test", "create-snapshot")
	if err != nil {
		t.Fatal(err)
	}
	cookie := s.signSession(fmt.Sprintf("%d.%s.%s", time.Now().Add(time.Hour).Unix(), user.ID, "snapshot-csrf"), s.config.Load())
	request := httptest.NewRequest("GET", "http://localhost/api/admin/logs", nil)
	request.Header.Set("Cookie", adminCookie+"="+cookie)
	request.Pattern = "GET /api/admin/logs"
	if !s.requireSession(httptest.NewRecorder(), request, false) {
		t.Fatal("request authorization failed")
	}
	if err := db.DisableConsoleUser(context.Background(), user.ID, "test", "disable-snapshot"); err != nil {
		t.Fatal(err)
	}
	session, ok := s.readSession(request)
	if !ok || session.Role != "user" || len(session.TeamIDs) != 1 || session.TeamIDs[0] != "platform" {
		t.Fatal("authorized identity lost its scope")
	}
	if _, allowed := scopedTeam(httptest.NewRecorder(), session, "other-team"); allowed {
		t.Fatal("revocation broadened request scope")
	}
	next := httptest.NewRequest("GET", "http://localhost/api/admin/logs", nil)
	next.Header.Set("Cookie", adminCookie+"="+cookie)
	next.Pattern = "GET /api/admin/logs"
	if s.requireSession(httptest.NewRecorder(), next, false) {
		t.Fatal("new request retained revoked access")
	}
}
