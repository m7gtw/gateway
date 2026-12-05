package gateway

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestInvitationsLifecycleAndBulkPostgres(t *testing.T) {
	s, db, admin := ownershipFixture(t, "http://localhost:12345/v1")
	_ = db
	csrf := strings.Split(admin, ".")[1]
	teamResp := adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Invite team"}`)
	var team struct{ ID string }
	json.Unmarshal(teamResp.Body.Bytes(), &team)
	invite := func(body string) (int, string, string) {
		got := adminProviderRequest(s, "POST", "/api/v1/admin/invitations", admin, csrf, body)
		var v struct {
			Token      string `json:"token"`
			AcceptPath string `json:"accept_path"`
			Invitation struct{ ID string }
		}
		json.Unmarshal(got.Body.Bytes(), &v)
		return got.Code, v.Token, v.Invitation.ID
	}
	accept := func(token string) (int, string) {
		got := adminProviderRequest(s, "POST", "/api/v1/admin/invitations/accept", "", "", `{"token":"`+token+`"}`)
		return got.Code, got.Body.String()
	}
	viewer := `{"name":"Invited viewer","role":"team_viewer","team_ids":["` + team.ID + `"],"expires_in_hours":24}`
	if code, _, _ := invite(viewer); code != 404 {
		t.Fatal("flag off", code)
	}
	if code, _ := accept("gw_invite_" + strings.Repeat("a", 64)); code != 404 {
		t.Fatal("accept with flag off", code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["user_invitations"] = true })
	for _, bad := range []string{`{"name":"x","role":"team_viewer","team_ids":["` + team.ID + `"],"expires_in_hours":24}`, `{"name":"Okay","role":"team_viewer","team_ids":["` + team.ID + `"],"expires_in_hours":0}`, `{"name":"Okay","role":"team_viewer","team_ids":[],"expires_in_hours":24}`, `{"name":"Okay","role":"viewer","team_ids":["` + team.ID + `"],"expires_in_hours":24}`} {
		if code, _, _ := invite(bad); code != 400 {
			t.Fatal("invalid invitation accepted", bad, code)
		}
	}
	code, token, id := invite(viewer)
	if code != 201 || !strings.HasPrefix(token, "gw_invite_") {
		t.Fatal("create", code)
	}
	// Listing never exposes the token.
	if got := adminGet(s, "/api/v1/admin/invitations", admin); got.Code != 200 || strings.Contains(got.Body.String(), token) || !strings.Contains(got.Body.String(), id) {
		t.Fatal("list", got.Code, got.Body.String())
	}
	// Two concurrent accepts: exactly one creates the user.
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	bodies := make(chan string, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, b := accept(token)
			codes <- c
			bodies <- b
		}()
	}
	wg.Wait()
	close(codes)
	close(bodies)
	got := map[int]int{}
	var secret string
	for c := range codes {
		got[c]++
	}
	for b := range bodies {
		var v struct {
			Secret string `json:"secret"`
		}
		if json.Unmarshal([]byte(b), &v) == nil && v.Secret != "" {
			secret = v.Secret
		}
	}
	if got[201] != 1 || got[410] != 1 || !strings.HasPrefix(secret, "gw_console_") {
		t.Fatal("single use", got)
	}
	login := adminProviderRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+secret+`"}`)
	if login.Code != 200 {
		t.Fatal("invited user cannot log in", login.Code)
	}
	if c, _ := accept(token); c != 410 {
		t.Fatal("replay", c)
	}
	// Revoked and expired invitations are indistinguishable from unknown ones.
	_, revokedToken, revokedID := invite(viewer)
	if got := adminDelete(s, "/api/v1/admin/invitations/"+revokedID, admin, csrf); got.Code != 204 {
		t.Fatal("revoke", got.Code)
	}
	if c, _ := accept(revokedToken); c != 410 {
		t.Fatal("revoked accepted", c)
	}
	_, expiredToken, expiredID := invite(viewer)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := testDBConn(t, ctx)
	if _, err := conn.Exec(ctx, `UPDATE gateway_console_invitations SET created_at=now()-interval '2 hours',expires_at=now()-interval '1 second' WHERE id=$1`, expiredID); err != nil {
		t.Fatal(err)
	}
	if c, _ := accept(expiredToken); c != 410 {
		t.Fatal("expired accepted", c)
	}
	// A role disabled after the invitation was sent is checked at acceptance.
	_, roleToken, _ := invite(viewer)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["team_scoped_console"] = false })
	if c, _ := accept(roleToken); c != 409 {
		t.Fatal("disabled role accepted", c)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["team_scoped_console"] = true })
	if c, _ := accept(roleToken); c != 201 {
		t.Fatal("pending invitation must survive a refused accept", c)
	}

	// Bulk: preview reports every row; apply refuses partial batches and is idempotent.
	bulk := func(body string) (int, string) {
		got := adminProviderRequest(s, "POST", "/api/v1/admin/users/bulk", admin, csrf, body)
		return got.Code, got.Body.String()
	}
	rows := `[{"name":"Bulk One","role":"team_viewer","team_ids":["` + team.ID + `"]},{"name":"bulk one","role":"team_viewer","team_ids":["` + team.ID + `"]},{"name":"Bulk Two","role":"team_viewer","team_ids":["missing_team"]}]`
	if c, _ := bulk(`{"dry_run":true,"expires_in_hours":24,"rows":` + rows + `}`); c != 404 {
		t.Fatal("bulk flag off", c)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["user_bulk_management"] = true })
	c, body := bulk(`{"dry_run":true,"expires_in_hours":24,"rows":` + rows + `}`)
	if c != 200 || !strings.Contains(body, `"invalid":1`) || !strings.Contains(body, "duplicate name") {
		t.Fatal("preview", c, body)
	}
	if c, _ := bulk(`{"dry_run":false,"idempotency_key":"import-0001","expires_in_hours":24,"rows":` + rows + `}`); c != 400 {
		t.Fatal("partial apply", c)
	}
	valid := `[{"name":"Bulk One","role":"team_viewer","team_ids":["` + team.ID + `"]},{"name":"Bulk Three","role":"team_admin","team_ids":["` + team.ID + `"]}]`
	c, body = bulk(`{"dry_run":false,"idempotency_key":"import-0002","expires_in_hours":24,"rows":` + valid + `}`)
	if c != 200 || !strings.Contains(body, `"created":2`) || strings.Count(body, `"token":"gw_invite_`) != 2 {
		t.Fatal("apply", c, body)
	}
	c, body = bulk(`{"dry_run":false,"idempotency_key":"import-0002","expires_in_hours":24,"rows":` + valid + `}`)
	if c != 200 || !strings.Contains(body, `"existing":2`) || strings.Contains(body, "gw_invite_") {
		t.Fatal("retry must not duplicate or re-reveal tokens", c, body)
	}
	if c, _ := bulk(`{"dry_run":false,"expires_in_hours":24,"rows":` + valid + `}`); c != 400 {
		t.Fatal("apply without idempotency key", c)
	}
	var actions []string
	if err := conn.QueryRow(ctx, `SELECT array_agg(DISTINCT action ORDER BY action) FROM gateway_identity_audit WHERE action LIKE 'invitation.%'`).Scan(&actions); err != nil || strings.Join(actions, ",") != "invitation.accept,invitation.create,invitation.revoke" {
		t.Fatal("audit", actions, err)
	}
}

func testDBConn(t *testing.T, ctx context.Context) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}
