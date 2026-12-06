package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

func TestConsoleUsersLifecycleWithPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	s, bootstrapCookie := adminFixture(t)
	s.SetStore(db, 0)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["console_users"] = true })
	csrf := strings.Split(bootstrapCookie, ".")[1]
	if got := adminProviderRequest(s, "POST", "/api/admin/users", bootstrapCookie, "wrong", `{"name":"Alice","role":"viewer"}`); got.Code != 403 {
		t.Fatalf("csrf = %d", got.Code)
	}
	if got := adminProviderRequest(s, "POST", "/api/admin/users", bootstrapCookie, csrf, `{"name":"Alice","role":"owner"}`); got.Code != 400 {
		t.Fatalf("unknown role = %d", got.Code)
	}
	create := func(name, role string) (string, string) {
		t.Helper()
		got := adminProviderRequest(s, "POST", "/api/admin/users", bootstrapCookie, csrf, `{"name":"`+name+`","role":"`+role+`"}`)
		if got.Code != 201 || got.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("create = %d %s", got.Code, got.Body.String())
		}
		var out struct {
			User struct {
				ID string `json:"id"`
			} `json:"user"`
			Secret string `json:"secret"`
		}
		if err := json.Unmarshal(got.Body.Bytes(), &out); err != nil || !strings.HasPrefix(out.User.ID, "usr_") || !strings.HasPrefix(out.Secret, "gw_console_") {
			t.Fatalf("created user = %s (%v)", got.Body.String(), err)
		}
		return out.User.ID, out.Secret
	}
	viewerID, viewerSecret := create("Alice", "viewer")
	if got := adminGet(s, "/api/admin/users", bootstrapCookie); got.Code != 200 || !strings.Contains(got.Body.String(), viewerID) || strings.Contains(got.Body.String(), viewerSecret) {
		t.Fatalf("list = %d %s", got.Code, got.Body.String())
	}
	login := func(token string) (*httptest.ResponseRecorder, string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/api/admin/login", strings.NewReader(`{"token":"`+token+`"}`))
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(loginBodyRecorder{ResponseRecorder: w}, r)
		cookie := ""
		if len(w.Result().Cookies()) != 0 {
			cookie = w.Result().Cookies()[0].String()
		}
		return w, cookie
	}
	viewerLogin, viewerCookie := login(viewerSecret)
	if viewerLogin.Code != 200 || !strings.Contains(viewerLogin.Body.String(), `"role":"viewer"`) || !strings.Contains(viewerLogin.Body.String(), viewerID) {
		t.Fatalf("viewer login = %d %s", viewerLogin.Code, viewerLogin.Body.String())
	}
	if got := adminGet(s, "/api/admin/config", viewerCookie); got.Code != 200 || !strings.Contains(got.Body.String(), `"can_manage":false`) {
		t.Fatalf("viewer config = %d %s", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/admin/users", viewerCookie); got.Code != 403 {
		t.Fatalf("viewer user inventory = %d", got.Code)
	}
	viewerCSRF := strings.Split(viewerCookie, ".")[2]
	if got := adminProviderRequest(s, "POST", "/api/admin/teams", viewerCookie, viewerCSRF, `{"name":"Denied"}`); got.Code != 403 {
		t.Fatalf("viewer mutation = %d", got.Code)
	}
	adminID, adminSecret := create("Bob", "admin")
	adminLogin, adminCookie := login(adminSecret)
	if adminLogin.Code != 200 || !strings.Contains(adminLogin.Body.String(), `"role":"admin"`) {
		t.Fatalf("named admin login = %d %s", adminLogin.Code, adminLogin.Body.String())
	}
	adminCSRF := strings.Split(adminCookie, ".")[2]
	if got := adminProviderRequest(s, "POST", "/api/admin/users", adminCookie, adminCSRF, `{"name":"Carol","role":"viewer"}`); got.Code != 201 {
		t.Fatalf("named admin create = %d %s", got.Code, got.Body.String())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["team_management"] = true })
	team := adminProviderRequest(s, "POST", "/api/admin/teams", adminCookie, adminCSRF, `{"name":"Named admin team"}`)
	if team.Code != 201 {
		t.Fatalf("named admin team = %d %s", team.Code, team.Body.String())
	}
	var teamInfo struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(team.Body.Bytes(), &teamInfo); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var actor string
	if err := conn.QueryRow(ctx, `SELECT actor FROM gateway_identity_audit WHERE action='team.create' AND target_id=$1`, teamInfo.ID).Scan(&actor); err != nil || actor != adminID {
		t.Fatalf("audit actor = %q (%v)", actor, err)
	}
	t.Setenv("TEST_NAMED_DATABASE_URL", databaseURL)
	s.base.Storage.DatabaseURLEnv = "TEST_NAMED_DATABASE_URL"
	s.base.Features["feature_management"] = true
	s.base.Features["metrics_endpoint"] = true
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	feature := adminProviderRequest(s, "PUT", "/api/admin/features/metrics_endpoint", adminCookie, adminCSRF, fmt.Sprintf(`{"version":%d,"enabled":false}`, s.version.Load()))
	if feature.Code != 200 {
		t.Fatalf("named admin feature = %d %s", feature.Code, feature.Body.String())
	}
	if err := conn.QueryRow(ctx, `SELECT actor FROM gateway_control_audit WHERE action='feature.set' AND target_id='metrics_endpoint'`).Scan(&actor); err != nil || actor != adminID {
		t.Fatalf("control audit actor = %q (%v)", actor, err)
	}
	if got := adminGet(s, "/api/admin/session", strings.Replace(viewerCookie, viewerID, adminID, 1)); got.Code != 401 {
		t.Fatalf("tampered named session = %d", got.Code)
	}
	s.SetStore(nil, 0)
	if got := adminGet(s, "/api/admin/session", viewerCookie); got.Code != 401 {
		t.Fatalf("named session during storage outage = %d", got.Code)
	}
	s.SetStore(db, 0)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["console_users"] = false })
	if got := adminGet(s, "/api/admin/session", viewerCookie); got.Code != 401 {
		t.Fatalf("disabled feature session = %d", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["console_users"] = true })
	if got := adminProviderRequest(s, "DELETE", "/api/admin/users/"+viewerID, bootstrapCookie, csrf, ""); got.Code != 204 {
		t.Fatalf("disable viewer = %d %s", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/admin/session", viewerCookie); got.Code != 401 {
		t.Fatalf("revoked viewer cookie = %d", got.Code)
	}
	if got, _ := login(viewerSecret); got.Code != 401 {
		t.Fatalf("revoked viewer token = %d", got.Code)
	}
	if got := adminProviderRequest(s, "DELETE", "/api/admin/users/"+adminID, bootstrapCookie, csrf, ""); got.Code != 204 {
		t.Fatalf("disable admin = %d", got.Code)
	}
	if got := adminGet(s, "/api/admin/session", adminCookie); got.Code != 401 {
		t.Fatalf("revoked admin cookie = %d", got.Code)
	}
	if got := adminGet(s, "/api/admin/session", bootstrapCookie); got.Code != 200 {
		t.Fatalf("bootstrap recovery = %d", got.Code)
	}
}

// lockTables takes ACCESS EXCLUSIVE locks on tables in a transaction of its
// own and returns the function that releases them: every statement that
// reads them waits, as on a database that does not answer in time.
func lockTables(t *testing.T, databaseURL string, tables string) func() {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE `+tables+` IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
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

// TestConsoleSessionStorageStallAnswers503Postgres: a named user's session
// whose lookup outlasts its bound (the users table locked) answers 503
// storage_unavailable, never the 401 that sends the console back to its
// sign-in page, and the session works again once the database answers. A
// user that was really disabled still gets 401.
func TestConsoleSessionStorageStallAnswers503Postgres(t *testing.T) {
	l := newOrgAdminLab(t)
	editLiveConfig(l.s, func(c *config.Config) { c.Features["console_users"] = true })
	id, secret := l.user(`{"name":"Ana","role":"admin"}`)
	cookie, _ := l.login(secret)
	if got := l.do(cookie, "", "GET", "/api/admin/session", ""); got.Code != 200 {
		t.Fatal("session before the stall", got.Code, got.Body.String())
	}
	// The lookup's own 2 s bounds it, not the fixture's 30 s: the admin
	// bound (which the lookup takes when larger) is lowered with admission.
	l.s.databaseBounds.admission.Store(int64(250 * time.Millisecond))
	l.s.databaseBounds.admin.Store(int64(250 * time.Millisecond))
	release := lockTables(t, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"), "gateway_console_users")
	started := time.Now()
	got := l.do(cookie, "", "GET", "/api/admin/session", "")
	if got.Code != 503 || !strings.Contains(got.Body.String(), `"storage_unavailable"`) {
		t.Fatalf("stalled session read = %d %s, want 503 storage_unavailable", got.Code, got.Body.String())
	}
	if took := time.Since(started); took > 10*time.Second {
		t.Fatal("the session lookup was not bounded", took)
	}
	// Every console request goes through the same session read.
	if got := l.do(cookie, "", "GET", "/api/admin/teams", ""); got.Code != 503 {
		t.Fatal("stalled page read", got.Code, got.Body.String())
	}
	release()
	if got := l.do(cookie, "", "GET", "/api/admin/session", ""); got.Code != 200 {
		t.Fatal("session after the stall", got.Code, got.Body.String())
	}
	if got := l.asAdmin("DELETE", "/api/admin/users/"+id, ""); got.Code != 200 && got.Code != 204 {
		t.Fatal("disable", got.Code, got.Body.String())
	}
	if got := l.do(cookie, "", "GET", "/api/admin/session", ""); got.Code != 401 {
		t.Fatal("a disabled user's session must stay a 401", got.Code, got.Body.String())
	}
}
