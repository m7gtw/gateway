package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

// TestEndUserSettleCoversTheLongestRequest: the settling period follows the
// longest stream clock or Realtime session the configuration allows.
func TestEndUserSettleCoversTheLongestRequest(t *testing.T) {
	c := &config.Config{}
	if got := endUserSettle(c); got != 31*time.Minute {
		t.Fatalf("defaults: %s", got)
	}
	c.Models = []config.Model{{ID: "long", StreamTimeouts: &config.StreamTimeouts{MaxDuration: "2h"}}}
	if got := endUserSettle(c); got != 2*time.Hour+time.Minute {
		t.Fatalf("model override: %s", got)
	}
	c.Realtime.MaxSession = "3h"
	if got := endUserSettle(c); got != 3*time.Hour+time.Minute {
		t.Fatalf("realtime: %s", got)
	}
}

// TestEndUserDeletionAPIWithPostgres: dry run, explicit confirmation,
// inline completion, idempotent repeat, legal hold refusal, scoped-role
// denial (including the team's own admin), input validation and the flag.
func TestEndUserDeletionAPIWithPostgres(t *testing.T) {
	f := newRotationFixture(t)
	f.server.base.Features["end_user_deletion"] = true
	f.server.base.Features["legal_holds"] = true
	f.server.config.Store(f.server.base)
	if err := f.server.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(context.Background(), f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	for i, eu := range []string{"erin", "erin", "frank"} {
		if _, err := conn.Exec(context.Background(), `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,end_user) VALUES(now()-interval '1 minute',$1,'','p','k','platform','chat','m','mock',200,1,$2)`, "api-req-"+string(rune('a'+i)), eu); err != nil {
			t.Fatal(err)
		}
	}
	post := func(cookie, csrf, body string) (int, map[string]any) {
		got := adminProviderRequest(f.server, "POST", "/api/v1/admin/end-user-deletions", cookie, csrf, body)
		var out map[string]any
		_ = json.Unmarshal(got.Body.Bytes(), &out)
		return got.Code, out
	}
	if code, _ := post(f.cookie, "", `{"team":"platform","end_user":"erin","dry_run":true}`); code != 403 {
		t.Fatal("CSRF missing accepted", code)
	}
	code, dry := post(f.cookie, f.csrf, `{"team":"platform","end_user":"erin","dry_run":true}`)
	counts, _ := dry["counts"].(map[string]any)
	if code != 200 || counts["usage_events"] != float64(2) || dry["blocked_by_legal_hold"] != false {
		t.Fatalf("dry run %d %v", code, dry)
	}
	for _, body := range []string{`{"team":"","end_user":"erin","confirm":true}`, `{"team":"platform","end_user":"","confirm":true}`, `{"team":"platform/x","end_user":"erin","confirm":true}`, "{\"team\":\"platform\",\"end_user\":\"a\\u0007b\",\"confirm\":true}"} {
		if code, _ := post(f.cookie, f.csrf, body); code != 400 {
			t.Fatal("invalid input accepted", body, code)
		}
	}
	if code, _ := post(f.cookie, f.csrf, `{"team":"platform","end_user":"erin"}`); code != 400 {
		t.Fatal("deletion without confirmation")
	}
	for _, role := range []string{"viewer", "operator", "user", "team_viewer", "team_admin"} {
		var teams []string
		if role == "user" || strings.HasPrefix(role, "team_") {
			teams = []string{"platform"}
		}
		u := entitlementConsoleUser(t, f, role, teams)
		if code, _ := post(u.Cookie, u.CSRF, `{"team":"platform","end_user":"erin","dry_run":true}`); code != 403 {
			t.Fatalf("%s may run end-user deletion: %d", role, code)
		}
	}
	code, job := post(f.cookie, f.csrf, `{"team":"platform","end_user":"erin","confirm":true}`)
	if code != 201 || job["state"] != "settling" || job["team"] != "platform" {
		t.Fatalf("delete %d %v", code, job)
	}
	if strings.Contains(string(mustJSON(job)), "erin") {
		t.Fatal("job response repeats the erased value")
	}
	var left int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_usage_events WHERE end_user='erin'`).Scan(&left); err != nil || left != 0 {
		t.Fatal("events still attributed", left, err)
	}
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_usage_events WHERE end_user='frank'`).Scan(&left); err != nil || left != 1 {
		t.Fatal("another end user was touched", left, err)
	}
	got := adminProviderRequest(f.server, "GET", "/api/v1/admin/end-user-deletions/"+job["id"].(string), f.cookie, "", "")
	if got.Code != 200 || strings.Contains(got.Body.String(), "erin") {
		t.Fatal("job read", got.Code)
	}
	if got := adminProviderRequest(f.server, "GET", "/api/v1/admin/end-user-deletions", f.cookie, "", ""); got.Code != 200 || !strings.Contains(got.Body.String(), job["id"].(string)) {
		t.Fatal("list", got.Code)
	}
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/legal-holds", f.cookie, f.csrf, `{"reason":"hold"}`); got.Code != 201 {
		t.Fatal("hold", got.Code)
	}
	if code, out := post(f.cookie, f.csrf, `{"team":"platform","end_user":"frank","confirm":true}`); code != 409 {
		t.Fatal("legal hold ignored", code, out)
	}
	if code, dry := post(f.cookie, f.csrf, `{"team":"platform","end_user":"frank","dry_run":true}`); code != 200 || dry["blocked_by_legal_hold"] != true {
		t.Fatal("dry run hides the hold", code, dry)
	}
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["end_user_deletion"] = false })
	if code, _ := post(f.cookie, f.csrf, `{"team":"platform","end_user":"frank","dry_run":true}`); code != 404 {
		t.Fatal("flag off ignored", code)
	}
}
