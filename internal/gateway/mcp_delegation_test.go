package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

func TestMCPSubmissionsTeamScopedReviewPostgres(t *testing.T) {
	var variant atomic.Int32
	mcp := fakeMutableMCP(t, &variant)
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	asAdmin := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	editLiveConfig(s, func(c *config.Config) {
		for _, f := range []string{"mcp_registry", "mcp_execution", "mcp_connect"} {
			c.Features[f] = true
		}
		c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25", AllowLoopbackHTTP: true}
	})
	var team, other store.Team
	json.Unmarshal(asAdmin("POST", "/api/admin/teams", `{"name":"Weather"}`).Body.Bytes(), &team)
	json.Unmarshal(asAdmin("POST", "/api/admin/teams", `{"name":"Elsewhere"}`).Body.Bytes(), &other)
	_, teamAdmin := namedConsoleUser(t, s, admin, csrf, "team_admin", team.ID)
	_, viewer := namedConsoleUser(t, s, admin, csrf, "viewer")
	asTeam := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, teamAdmin, strings.Split(teamAdmin, ".")[2], body)
	}
	body := func(id, teamID string) string {
		return `{"id":"` + id + `","name":"Weather","endpoint_url":"` + mcp.URL + `","team_id":"` + teamID + `","notes":"we need forecasts"}`
	}
	if got := asTeam("POST", "/api/v1/admin/mcp/submissions", body("weather", team.ID)); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["mcp_submissions"] = true })
	if got := asTeam("POST", "/api/v1/admin/mcp/submissions", body("weather", other.ID)); got.Code != 403 {
		t.Fatal("submitted for another team", got.Code)
	}
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/mcp/submissions", viewer, strings.Split(viewer, ".")[2], body("weather", team.ID)); got.Code != 403 {
		t.Fatal("viewer submitted", got.Code)
	}
	if got := asTeam("POST", "/api/v1/admin/mcp/submissions", `{"id":"bad","name":"x","endpoint_url":"https://u:p@x.example.com/mcp","team_id":"`+team.ID+`"}`); got.Code != 400 {
		t.Fatal("credential URL accepted", got.Code)
	}
	created := asTeam("POST", "/api/v1/admin/mcp/submissions", body("weather", team.ID))
	if created.Code != 201 || !strings.Contains(created.Body.String(), `"status":"pending_review"`) {
		t.Fatal(created.Code, created.Body.String())
	}
	// A team administrator cannot test, approve or read the review queue.
	for _, path := range []string{"/api/v1/admin/mcp/managed-servers/weather/test", "/api/v1/admin/mcp/managed-servers/weather/approve"} {
		if got := asTeam("POST", path, `{}`); got.Code != 403 {
			t.Fatal("team admin reviewed", path, got.Code)
		}
	}
	if got := adminGet(s, "/api/v1/admin/mcp/managed-servers", teamAdmin); got.Code != 403 {
		t.Fatal("team admin read the queue", got.Code)
	}
	// The reviewer sees the submission and its team; grants stay with it.
	var snap struct {
		SnapshotID int64 `json:"snapshot_id"`
	}
	json.Unmarshal(asAdmin("POST", "/api/v1/admin/mcp/managed-servers/weather/test", "").Body.Bytes(), &snap)
	var queue struct {
		Data []store.MCPManagedServer `json:"data"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/mcp/managed-servers", admin).Body.Bytes(), &queue)
	if len(queue.Data) != 1 || queue.Data[0].Source != "submission" || queue.Data[0].SubmittedTeam != team.ID {
		t.Fatalf("%+v", queue.Data)
	}
	approve := func(teams string) *httptest.ResponseRecorder {
		json.Unmarshal(adminGet(s, "/api/v1/admin/mcp/managed-servers", admin).Body.Bytes(), &queue)
		return asAdmin("POST", "/api/v1/admin/mcp/managed-servers/weather/approve", `{"snapshot_id":`+jsonInt(snap.SnapshotID)+`,"version":`+jsonInt(queue.Data[0].Version)+`,"tools":[{"name":"lookup","allowed_team_ids":[`+teams+`]}]}`)
	}
	if got := approve(`"` + team.ID + `","` + other.ID + `"`); got.Code != 400 || !strings.Contains(got.Body.String(), "submission_grant_forbidden") {
		t.Fatal("submission granted to another team", got.Code, got.Body.String())
	}
	if got := approve(`"` + team.ID + `"`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	var mine struct {
		Data []store.MCPSubmission `json:"data"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/mcp/submissions", teamAdmin).Body.Bytes(), &mine)
	if len(mine.Data) != 1 || mine.Data[0].Status != "active" || len(mine.Data[0].TeamTools) != 1 || mine.Data[0].TeamTools[0] != "lookup" {
		t.Fatalf("%+v", mine.Data)
	}
	if got := asTeam("DELETE", "/api/v1/admin/mcp/submissions/weather", `{"version":`+jsonInt(mine.Data[0].Version)+`}`); got.Code != 409 {
		t.Fatal("active submission withdrawn", got.Code)
	}
	// Another team's administrator neither sees nor withdraws it.
	_, otherAdmin := namedConsoleUser(t, s, admin, csrf, "team_admin", other.ID)
	json.Unmarshal(adminGet(s, "/api/v1/admin/mcp/submissions", otherAdmin).Body.Bytes(), &mine)
	if len(mine.Data) != 0 {
		t.Fatal("submission visible to another team")
	}
	if got := asTeam("POST", "/api/v1/admin/mcp/submissions", body("weather-2", team.ID)); got.Code != 201 {
		t.Fatal(got.Code)
	}
	if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/mcp/submissions/weather-2", otherAdmin, strings.Split(otherAdmin, ".")[2], `{"version":0}`); got.Code != 404 {
		t.Fatal("foreign withdraw", got.Code)
	}
	if got := asTeam("DELETE", "/api/v1/admin/mcp/submissions/weather-2", `{"version":0}`); got.Code != 204 {
		t.Fatal("own withdraw", got.Code)
	}
}

func TestMCPSessionManagementScopedAndAuditedPostgres(t *testing.T) {
	s, db, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	editLiveConfig(s, func(c *config.Config) {
		for _, f := range []string{"mcp_registry", "mcp_execution", "mcp_ingress"} {
			c.Features[f] = true
		}
		c.MCPExecution = config.MCPExecutionConfig{ProtocolVersion: "2025-11-25"}
	})
	var team, other store.Team
	json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Weather"}`).Body.Bytes(), &team)
	json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Elsewhere"}`).Body.Bytes(), &other)
	ctx := context.Background()
	open := func(teamID string) (store.MCPIngressSession, string) {
		m, token, err := db.CreateMCPIngressSession(ctx, store.MCPIngressSession{KeyID: "key-" + teamID[len(teamID)-4:], TeamID: teamID, ServerID: "internal", ProtocolVersion: "2025-11-25"}, time.Hour, 16)
		if err != nil {
			t.Fatal(err)
		}
		return m, token
	}
	mineSession, mineToken := open(team.ID)
	theirs, _ := open(other.ID)
	_, teamAdmin := namedConsoleUser(t, s, admin, csrf, "team_admin", team.ID)
	_, viewer := namedConsoleUser(t, s, admin, csrf, "viewer")
	if got := adminGet(s, "/api/v1/admin/mcp/sessions", admin); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["mcp_session_management"] = true })
	var listed struct {
		Data []store.MCPIngressSession `json:"data"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/mcp/sessions", teamAdmin).Body.Bytes(), &listed)
	if len(listed.Data) != 1 || listed.Data[0].ID != mineSession.ID {
		t.Fatal("team scope", listed.Data)
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/mcp/sessions?team_id="+other.ID, teamAdmin).Body.Bytes(), &listed)
	if len(listed.Data) != 0 {
		t.Fatal("filter widened the scope")
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/mcp/sessions", viewer).Body.Bytes(), &listed)
	if len(listed.Data) != 2 {
		t.Fatal("viewer scope", len(listed.Data))
	}
	terminate := func(cookie, id string) *httptest.ResponseRecorder {
		parts := strings.Split(cookie, ".")
		return adminProviderRequest(s, "POST", "/api/v1/admin/mcp/sessions/"+id+"/terminate", cookie, parts[len(parts)-2], `{}`)
	}
	if got := terminate(viewer, mineSession.ID); got.Code != 403 {
		t.Fatal("viewer terminated", got.Code)
	}
	if got := terminate(teamAdmin, theirs.ID); got.Code != 404 {
		t.Fatal("foreign session terminated", got.Code)
	}
	ended := terminate(teamAdmin, mineSession.ID)
	if ended.Code != 200 || !strings.Contains(ended.Body.String(), `"termination_reason":"team_administrator"`) {
		t.Fatal(ended.Code, ended.Body.String())
	}
	if _, err := db.UseMCPIngressSession(ctx, mineToken, mineSession.KeyID, "internal", time.Hour); err != store.ErrIdentityNotFound {
		t.Fatal("terminated session still usable", err)
	}
	if got := terminate(teamAdmin, mineSession.ID); got.Code != 404 {
		t.Fatal("second termination", got.Code)
	}
	if got := terminate(admin, theirs.ID); got.Code != 200 || !strings.Contains(got.Body.String(), `"termination_reason":"administrator"`) {
		t.Fatal(got.Code, got.Body.String())
	}
	conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var audited int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit WHERE action='mcp_session.terminate' AND target_id=ANY($1)`, []string{mineSession.ID, theirs.ID}).Scan(&audited); err != nil || audited != 2 {
		t.Fatal("termination audit", audited, err)
	}
}
