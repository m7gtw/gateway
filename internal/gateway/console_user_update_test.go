package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/store"
)

func TestConsoleUserUpdateRechecksRoleAndMembershipWithPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	s, bootstrap := adminFixture(t)
	s.SetStore(db, 0)
	for _, feature := range []string{"console_users", "team_scoped_console", "team_management", "identity_management"} {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[feature] = true })
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	csrf := strings.Split(bootstrap, ".")[1]
	makeTeam := func(name string) string {
		t.Helper()
		w := adminProviderRequest(s, "POST", "/api/admin/teams", bootstrap, csrf, `{"name":"`+name+`"}`)
		if w.Code != 201 {
			t.Fatalf("create team: %d %s", w.Code, w.Body.String())
		}
		var team struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &team); err != nil {
			t.Fatal(err)
		}
		return team.ID
	}
	one, two := makeTeam("Edit membership one"), makeTeam("Edit membership two")
	create := adminProviderRequest(s, "POST", "/api/admin/users", bootstrap, csrf, `{"name":"Mutable viewer","role":"viewer"}`)
	if create.Code != 201 {
		t.Fatalf("create user: %d %s", create.Code, create.Body.String())
	}
	var initial struct {
		User struct {
			ID      string `json:"id"`
			Version int64  `json:"version"`
		} `json:"user"`
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(create.Body.Bytes(), &initial); err != nil {
		t.Fatal(err)
	}
	if initial.User.Version != 0 {
		t.Fatalf("initial version: %d", initial.User.Version)
	}
	login := adminProviderRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+initial.Secret+`"}`)
	if login.Code != 200 {
		t.Fatalf("login: %d %s", login.Code, login.Body.String())
	}
	cookie := login.Result().Cookies()[0].String()
	path := "/api/admin/users/" + initial.User.ID
	if got := adminProviderRequest(s, "PUT", path, cookie, strings.Split(cookie, ".")[2], `{"version":0,"name":"Escalate","role":"admin"}`); got.Code != 403 {
		t.Fatalf("viewer self promotion: %d", got.Code)
	}
	if got := adminProviderRequest(s, "PUT", path, bootstrap, "wrong", `{"version":0,"name":"Wrong CSRF","role":"viewer"}`); got.Code != 403 {
		t.Fatalf("update without CSRF: %d", got.Code)
	}
	for _, body := range []string{`{"name":"No version","role":"viewer"}`, `{"version":-1,"name":"Bad version","role":"viewer"}`} {
		if got := adminProviderRequest(s, "PUT", path, bootstrap, csrf, body); got.Code != 400 {
			t.Fatalf("invalid version: %d", got.Code)
		}
	}
	update := func(version int64, role, teamID string) *httptest.ResponseRecorder {
		t.Helper()
		body := fmt.Sprintf(`{"version":%d,"name":"Mutable viewer","role":"%s"`, version, role)
		if teamID != "" {
			body += `,"team_ids":["` + teamID + `"]`
		}
		body += `}`
		r := httptest.NewRequest("PUT", path, strings.NewReader(body))
		r.Header.Set("Cookie", bootstrap)
		r.Header.Set("X-CSRF-Token", csrf)
		r.Header.Set("X-Request-Id", "membership-edit-test")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if got := update(0, "team_viewer", one); got.Code != 200 || !strings.Contains(got.Body.String(), `"version":1`) {
		t.Fatalf("first update: %d %s", got.Code, got.Body.String())
	}
	if got := update(0, "team_viewer", two); got.Code != 409 {
		t.Fatalf("stale update: %d", got.Code)
	}
	if got := update(1, "team_viewer", "unknown-team"); got.Code != 400 {
		t.Fatalf("inactive team: %d", got.Code)
	}
	if got := adminGet(s, "/api/admin/config", cookie); got.Code != 200 || !strings.Contains(got.Body.String(), one) || strings.Contains(got.Body.String(), two) || !strings.Contains(got.Body.String(), `"admin_role":"team_viewer"`) {
		t.Fatalf("session scope after update: %d %s", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/admin/analytics?team="+two, cookie); got.Code != 403 {
		t.Fatalf("other team after update: %d", got.Code)
	}
	if got := update(1, "team_viewer", two); got.Code != 200 || !strings.Contains(got.Body.String(), `"version":2`) {
		t.Fatalf("replace membership: %d %s", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/admin/config", cookie); got.Code != 200 || strings.Contains(got.Body.String(), one) || !strings.Contains(got.Body.String(), two) {
		t.Fatalf("session after membership swap: %d %s", got.Code, got.Body.String())
	}
	if got := update(2, "admin", ""); got.Code != 200 {
		t.Fatalf("promote: %d %s", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/admin/users", cookie); got.Code != 200 {
		t.Fatalf("promotion not effective: %d", got.Code)
	}
	if got := update(3, "viewer", ""); got.Code != 200 {
		t.Fatalf("demote: %d %s", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/admin/users", cookie); got.Code != 403 {
		t.Fatalf("demotion not effective: %d", got.Code)
	}
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var actor, requestID string
	if err := conn.QueryRow(ctx, `SELECT actor,request_id FROM gateway_identity_audit WHERE action='console_user.update' AND target_id=$1 ORDER BY id DESC LIMIT 1`, initial.User.ID).Scan(&actor, &requestID); err != nil {
		t.Fatal(err)
	}
	if actor != "bootstrap_admin" || requestID != "membership-edit-test" {
		t.Fatalf("audit: %q %q", actor, requestID)
	}
	var wg sync.WaitGroup
	results := make([]error, 2)
	for i, teams := range [][]string{{one, two}, {two, one}} {
		wg.Add(1)
		go func(i int, teams []string) {
			defer wg.Done()
			_, results[i] = db.UpdateConsoleUser(ctx, initial.User.ID, "Concurrent viewer", "team_viewer", teams, 4, "bootstrap_admin", "race-membership")
		}(i, teams)
	}
	wg.Wait()
	if !((results[0] == nil && errors.Is(results[1], store.ErrConflict)) || (results[1] == nil && errors.Is(results[0], store.ErrConflict))) {
		t.Fatalf("concurrent updates: %v %v", results[0], results[1])
	}
	if got := adminProviderRequest(s, "DELETE", path, bootstrap, csrf, ""); got.Code != 204 {
		t.Fatalf("disable: %d", got.Code)
	}
	if got := update(4, "viewer", ""); got.Code != 404 {
		t.Fatalf("disabled update: %d", got.Code)
	}
	if got := adminGet(s, "/api/admin/session", cookie); got.Code != 401 {
		t.Fatalf("disabled session: %d", got.Code)
	}
}
