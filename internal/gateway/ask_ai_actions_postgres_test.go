package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
)

type askActionResult struct {
	Answer    string            `json:"answer"`
	Steps     []askStep         `json:"steps"`
	Proposals []askProposalView `json:"proposals"`
}

func askWithActions(t *testing.T, s *Server, cookie, question string) askActionResult {
	t.Helper()
	got, _ := ask(s, cookie, question)
	var out askActionResult
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
		t.Fatalf("ask %d %s", got.Code, got.Body.String())
	}
	return out
}

func cookieCSRF(cookie string) string {
	parts := strings.Split(cookie, ".")
	switch len(parts) {
	case 4:
		return parts[2]
	case 3:
		return parts[1]
	default:
		return ""
	}
}

func decideProposal(s *Server, cookie, csrf, id, verb string) (*httptest.ResponseRecorder, map[string]any) {
	got := adminProviderRequest(s, "POST", "/api/v1/admin/ask/proposals/"+id+"/"+verb, cookie, csrf, ``)
	var out map[string]any
	_ = json.Unmarshal(got.Body.Bytes(), &out)
	return got, out
}

func testDB(t *testing.T) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func auditRows(t *testing.T, db *pgx.Conn, target string) map[string]string {
	t.Helper()
	rows, err := db.Query(context.Background(), `SELECT action,actor,request_id FROM gateway_identity_audit WHERE target_id=$1 UNION ALL SELECT action,actor,request_id FROM gateway_control_audit WHERE target_id=$1`, target)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var action, actor, rid string
		if err := rows.Scan(&action, &actor, &rid); err != nil {
			t.Fatal(err)
		}
		out[action] = actor + " " + rid
	}
	return out
}

func managedKeyRevoked(t *testing.T, db *pgx.Conn, id string) bool {
	t.Helper()
	var revoked bool
	if err := db.QueryRow(context.Background(), `SELECT revoked_at IS NOT NULL FROM gateway_managed_keys WHERE id=$1`, id).Scan(&revoked); err != nil {
		t.Fatal(err)
	}
	return revoked
}

// A proposal changes nothing until its owner confirms it from the
// same session; it runs once, through the admin handler as that user, is
// audited, and refuses expiry, replay, other sessions and missing CSRF.
func TestAskAIActionsConfirmLifecyclePostgres(t *testing.T) {
	script := &askScript{}
	s, _, admin, alpha, beta := askFixture(t, script)
	csrf := cookieCSRF(admin)
	db := testDB(t)
	created := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"ci","kind":"virtual","principal":"ci","team":"`+alpha+`","allowed_models":["public"],"scopes":["route:chat"]}`)
	var key struct {
		Key struct{ ID string } `json:"key"`
	}
	if created.Code != 201 || json.Unmarshal(created.Body.Bytes(), &key) != nil {
		t.Fatal(created.Code, created.Body.String())
	}
	revoke := toolReply([2]string{"propose_revoke_key", `{"key_id":"` + key.Key.ID + `","method":"DELETE","path":"/api/admin/teams/` + alpha + `"}`})

	// Flag off: no propose_* tool is offered and the decision routes are off.
	script.push(answerReply("read only"))
	askWithActions(t, s, admin, "hello")
	for _, name := range toolNames(script.requests()[len(script.requests())-1]) {
		if strings.HasPrefix(name, "propose_") {
			t.Fatalf("tool %s offered with ask_ai_actions off", name)
		}
	}
	if got, _ := decideProposal(s, admin, csrf, "askp_"+strings.Repeat("0", 32), "confirm"); got.Code != 404 {
		t.Fatalf("flag off confirm %d", got.Code)
	}

	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["ask_ai_actions"] = true })
	script.push(revoke, answerReply("Review the card to revoke it."))
	out := askWithActions(t, s, admin, "revoke key ci")
	names := toolNames(script.requests()[len(script.requests())-1])
	if !corekit.ContainsString(names, "propose_revoke_key") || !corekit.ContainsString(names, "propose_create_team") || corekit.ContainsString(names, "propose_set_budget") {
		t.Fatalf("offered tools %v", names)
	}
	if len(out.Proposals) != 1 || out.Steps[0].Status != 200 {
		t.Fatalf("proposal %+v", out)
	}
	p := out.Proposals[0]
	// The server built the request: the model's method and path are ignored.
	if p.Action != "key_revoke" || p.Method != "POST" || p.Path != "/api/admin/keys/"+key.Key.ID+"/revoke" || p.State != "pending" || !p.Card.Destructive || len(p.Card.Changes) != 1 {
		t.Fatalf("proposal %+v", p)
	}
	if !strings.Contains(lastToolMessages(t, script)[0], "Nothing has changed yet") {
		t.Fatal("model not told the change is pending")
	}
	if managedKeyRevoked(t, db, key.Key.ID) {
		t.Fatal("proposal executed without confirmation")
	}

	// Another user's session, or this session without its CSRF token,
	// cannot decide it.
	_, viewer := namedConsoleUser(t, s, admin, csrf, "viewer")
	if got, _ := decideProposal(s, viewer, cookieCSRF(viewer), p.ID, "confirm"); got.Code != 404 {
		t.Fatalf("other user confirm %d %s", got.Code, got.Body.String())
	}
	if got, _ := decideProposal(s, admin, "wrong-csrf", p.ID, "confirm"); got.Code != 403 {
		t.Fatalf("missing CSRF confirm %d", got.Code)
	}
	if managedKeyRevoked(t, db, key.Key.ID) {
		t.Fatal("refused confirmation executed")
	}

	got, body := decideProposal(s, admin, csrf, p.ID, "confirm")
	proposal, _ := body["proposal"].(map[string]any)
	if got.Code != 200 || proposal["state"] != "executed" || proposal["result_status"] != float64(204) || got.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("confirm %d %s", got.Code, got.Body.String())
	}
	if !managedKeyRevoked(t, db, key.Key.ID) {
		t.Fatal("confirmed revoke not applied")
	}
	rid := got.Header().Get("X-Request-Id")
	confirmAudit, keyAudit := auditRows(t, db, p.ID), auditRows(t, db, key.Key.ID)
	if confirmAudit["ask_ai.key_revoke.confirm"] != "bootstrap_admin "+rid || keyAudit["key.revoke"] != "bootstrap_admin "+rid+".ask-action" {
		t.Fatalf("audit %v %v (request %s)", confirmAudit, keyAudit, rid)
	}
	// Replay: decided once, never again.
	if got, body := decideProposal(s, admin, csrf, p.ID, "confirm"); got.Code != 409 || !strings.Contains(got.Body.String(), "proposal_decided") {
		t.Fatalf("replay %d %v", got.Code, body)
	}

	// Cancel declines without running; a cancelled proposal cannot be confirmed.
	script.push(toolReply([2]string{"propose_create_team", `{"name":"Gamma"}`}), answerReply("card"))
	team := askWithActions(t, s, admin, "create team Gamma").Proposals[0]
	if got, body := decideProposal(s, admin, csrf, team.ID, "cancel"); got.Code != 200 || body["proposal"].(map[string]any)["state"] != "cancelled" {
		t.Fatalf("cancel %d %v", got.Code, body)
	}
	if got, _ := decideProposal(s, admin, csrf, team.ID, "confirm"); got.Code != 409 {
		t.Fatalf("confirm after cancel %d", got.Code)
	}
	var teams int
	db.QueryRow(context.Background(), `SELECT count(*) FROM gateway_teams WHERE name='Gamma'`).Scan(&teams)
	if teams != 0 || auditRows(t, db, team.ID)["ask_ai.team_create.cancel"] == "" {
		t.Fatalf("cancelled team created (%d) or cancel unaudited", teams)
	}

	// A question that fails after proposing leaves no card waiting.
	script.push(toolReply([2]string{"propose_create_team", `{"name":"Orphan"}`}), `{}`)
	if got, _ := ask(s, admin, "create team Orphan"); got.Code != 502 {
		t.Fatalf("failed question %d", got.Code)
	}
	var orphan string
	db.QueryRow(context.Background(), `SELECT state FROM gateway_ask_ai_proposals WHERE card->>'title'='Create team Orphan'`).Scan(&orphan)
	if orphan != "cancelled" {
		t.Fatalf("orphan proposal state %q", orphan)
	}

	// Expiry is the database clock's: an expired proposal is refused.
	script.push(toolReply([2]string{"propose_create_team", `{"name":"Delta"}`}), answerReply("card"))
	late := askWithActions(t, s, admin, "create team Delta").Proposals[0]
	if _, err := db.Exec(context.Background(), `UPDATE gateway_ask_ai_proposals SET created_at=now()-interval '20 minutes', expires_at=now()-interval '10 minutes' WHERE id=$1`, late.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := decideProposal(s, admin, csrf, late.ID, "confirm"); got.Code != 410 {
		t.Fatalf("expired confirm %d %s", got.Code, got.Body.String())
	}
	db.QueryRow(context.Background(), `SELECT count(*) FROM gateway_teams WHERE name='Delta'`).Scan(&teams)
	if teams != 0 {
		t.Fatal("expired proposal executed")
	}

	// Create key: the secret is in the confirmation's answer only, never
	// stored with the proposal.
	script.push(toolReply([2]string{"propose_create_key", `{"team":"` + beta + `","alias":"assistant key","allowed_models":["public"],"expires_in":"30d"}`}), answerReply("card"))
	kp := askWithActions(t, s, admin, "create a key for beta").Proposals[0]
	got, body = decideProposal(s, admin, csrf, kp.ID, "confirm")
	secret, _ := body["secret"].(string)
	if got.Code != 201 || !strings.HasPrefix(secret, "gw_") || body["proposal"].(map[string]any)["state"] != "executed" {
		t.Fatalf("create key %d %s", got.Code, got.Body.String())
	}
	var stored string
	db.QueryRow(context.Background(), `SELECT coalesce(body::text,'')||card::text FROM gateway_ask_ai_proposals WHERE id=$1`, kp.ID).Scan(&stored)
	if strings.Contains(stored, secret) || strings.Contains(stored, "gw_") {
		t.Fatal("secret stored with the proposal")
	}
}

// The change runs with the confirming user's live permissions: a team
// administrator proposes only inside its teams, and loses the change when
// its membership changes before confirming.
func TestAskAIActionsRunAsTheUserPostgres(t *testing.T) {
	script := &askScript{}
	s, _, admin, alpha, beta := askFixture(t, script)
	csrf := cookieCSRF(admin)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["ask_ai_actions"] = true })
	db := testDB(t)
	userID, teamAdmin := namedConsoleUser(t, s, admin, csrf, "team_admin", alpha)
	taCSRF := cookieCSRF(teamAdmin)

	// Beta is not visible to this user: refused, nothing stored.
	script.push(toolReply([2]string{"propose_create_key", `{"team":"` + beta + `","alias":"x1","allowed_models":["public"]}`}), answerReply("no"))
	out := askWithActions(t, s, teamAdmin, "key for beta")
	if len(out.Proposals) != 0 || out.Steps[0].Status != 404 || out.Steps[0].Error != "team_not_found" {
		t.Fatalf("foreign team proposal %+v", out)
	}
	// A role without the route is not offered the tool; calling it anyway runs nothing.
	names := toolNames(script.requests()[len(script.requests())-1])
	if corekit.ContainsString(names, "propose_create_team") || !corekit.ContainsString(names, "propose_create_key") {
		t.Fatalf("team admin tools %v", names)
	}
	script.push(toolReply([2]string{"propose_create_team", `{"name":"Sneaky"}`}), answerReply("no"))
	if out := askWithActions(t, s, teamAdmin, "create team"); len(out.Proposals) != 0 || out.Steps[0].Error != "unknown_tool" {
		t.Fatalf("unoffered tool ran %+v", out)
	}

	script.push(toolReply([2]string{"propose_create_key", `{"team":"` + alpha + `","alias":"alpha bot","allowed_models":["public"]}`}), answerReply("card"))
	first := askWithActions(t, s, teamAdmin, "key for alpha").Proposals[0]
	got, _ := decideProposal(s, teamAdmin, taCSRF, first.ID, "confirm")
	var actor string
	db.QueryRow(context.Background(), `SELECT actor FROM gateway_identity_audit WHERE action='key.create' AND request_id=$1`, got.Header().Get("X-Request-Id")+".ask-action").Scan(&actor)
	if got.Code != 201 || actor != userID {
		t.Fatalf("team admin create %d actor %q %s", got.Code, actor, got.Body.String())
	}

	// Proposed while a member of Alpha, confirmed after moving to Beta.
	script.push(toolReply([2]string{"propose_create_key", `{"team":"` + alpha + `","alias":"alpha bot 2","allowed_models":["public"]}`}), answerReply("card"))
	second := askWithActions(t, s, teamAdmin, "another key for alpha").Proposals[0]
	var user struct {
		Version int64 `json:"version"`
	}
	for _, u := range listUsers(t, s, admin) {
		if u["id"] == userID {
			user.Version = int64(u["version"].(float64))
		}
	}
	moved := adminProviderRequest(s, "PUT", "/api/admin/users/"+userID, admin, csrf, `{"version":`+jsonNumber(user.Version)+`,"name":"team_admin user","role":"team_admin","team_ids":["`+beta+`"]}`)
	if moved.Code != 200 {
		t.Fatal(moved.Code, moved.Body.String())
	}
	got, body := decideProposal(s, teamAdmin, taCSRF, second.ID, "confirm")
	if got.Code != 403 || body["proposal"].(map[string]any)["state"] != "failed" {
		t.Fatalf("stale membership confirm %d %s", got.Code, got.Body.String())
	}
	var n int
	db.QueryRow(context.Background(), `SELECT count(*) FROM gateway_managed_keys WHERE alias='alpha bot 2'`).Scan(&n)
	if n != 0 {
		t.Fatal("key created outside the user's live membership")
	}
}

// Budgets and memberships carry the version read at proposal time: a
// change made in between refuses the confirmation instead of overwriting it.
func TestAskAIActionsBudgetAndMembershipPostgres(t *testing.T) {
	script := &askScript{}
	s, _, admin, alpha, beta := askFixture(t, script)
	csrf := cookieCSRF(admin)
	c := s.config.Load()
	for _, f := range []string{"ask_ai_actions", "quota_management", "budget_limits", "durable_usage"} {
		c.Features[f] = true
	}
	script.push(toolReply([2]string{"propose_set_budget", `{"subject":"team","subject_id":"` + alpha + `","budget_usd":250}`}), answerReply("card"))
	p := askWithActions(t, s, admin, "set alpha budget to 250").Proposals[0]
	if p.Card.Changes[0].Before != nil || p.Card.Changes[0].After != "250" || p.Card.Changes[1].After != "month" {
		t.Fatalf("budget card %+v", p.Card)
	}
	if got, _ := decideProposal(s, admin, csrf, p.ID, "confirm"); got.Code != 200 {
		t.Fatalf("budget confirm %d %s", got.Code, got.Body.String())
	}
	policies := adminGet(s, "/api/admin/quota-policies", admin).Body.String()
	if !strings.Contains(policies, `"budget-team-`+alpha+`"`) || !strings.Contains(policies, `"budget_usd":"250"`) {
		t.Fatalf("budget not saved: %s", policies)
	}

	// The update shows the current value, and a concurrent change wins.
	script.push(toolReply([2]string{"propose_set_budget", `{"subject":"team","subject_id":"` + alpha + `","budget_usd":"300","budget_period":"day"}`}), answerReply("card"))
	update := askWithActions(t, s, admin, "raise it").Proposals[0]
	if update.Card.Changes[0].Before != "250" || update.Card.Changes[0].After != "300" || update.Card.Changes[1].Before != "month" {
		t.Fatalf("update card %+v", update.Card)
	}
	script.push(toolReply([2]string{"propose_set_budget", `{"subject":"team","subject_id":"` + beta + `","budget_usd":"10"}`}), answerReply("card"))
	other := askWithActions(t, s, admin, "beta budget").Proposals[0]
	if got, _ := decideProposal(s, admin, csrf, other.ID, "confirm"); got.Code != 200 {
		t.Fatalf("other budget %d %s", got.Code, got.Body.String())
	}
	if got, body := decideProposal(s, admin, csrf, update.ID, "confirm"); got.Code != 409 || body["proposal"].(map[string]any)["state"] != "failed" {
		t.Fatalf("stale budget confirm %d %s", got.Code, got.Body.String())
	}

	// Membership: add a team viewer of Alpha to Beta, shown as a diff.
	userID, _ := namedConsoleUser(t, s, admin, csrf, "team_viewer", alpha)
	script.push(toolReply([2]string{"propose_add_team_member", `{"user":"` + userID + `","team":"` + beta + `"}`}), answerReply("card"))
	m := askWithActions(t, s, admin, "add to beta").Proposals[0]
	if before, _ := json.Marshal(m.Card.Changes[0].Before); string(before) != `["`+alpha+`"]` {
		t.Fatalf("membership card %+v", m.Card)
	}
	if got, _ := decideProposal(s, admin, csrf, m.ID, "confirm"); got.Code != 200 {
		t.Fatalf("membership confirm %d %s", got.Code, got.Body.String())
	}
	for _, u := range listUsers(t, s, admin) {
		if u["id"] == userID && len(u["team_ids"].([]any)) != 2 {
			t.Fatalf("member not added: %v", u)
		}
	}
	// A team administrator's new membership is shown with the role it gets.
	adminID, _ := namedConsoleUser(t, s, admin, csrf, "team_admin", alpha)
	script.push(toolReply([2]string{"propose_add_team_member", `{"user":"` + adminID + `","team":"` + beta + `"}`}), answerReply("card"))
	ta := askWithActions(t, s, admin, "add the team admin to beta").Proposals[0]
	if last := ta.Card.Changes[len(ta.Card.Changes)-1]; last.Field != "membership_role" || last.After != "admin" {
		t.Fatalf("team admin membership card %+v", ta.Card)
	}

	// Remove it again; removing the last team is refused at proposal time.
	script.push(toolReply([2]string{"propose_remove_team_member", `{"user":"team_viewer user","team":"` + beta + `"}`}), answerReply("card"))
	r := askWithActions(t, s, admin, "remove from beta").Proposals[0]
	if !r.Card.Destructive {
		t.Fatal("removal not marked destructive")
	}
	if got, _ := decideProposal(s, admin, csrf, r.ID, "confirm"); got.Code != 200 {
		t.Fatalf("removal confirm %d %s", got.Code, got.Body.String())
	}
	script.push(toolReply([2]string{"propose_remove_team_member", `{"user":"` + userID + `","team":"` + alpha + `"}`}), answerReply("no"))
	if out := askWithActions(t, s, admin, "remove from alpha"); len(out.Proposals) != 0 || out.Steps[0].Error != "last_team" {
		t.Fatalf("last team removal %+v", out)
	}
}

func listUsers(t *testing.T, s *Server, admin string) []map[string]any {
	t.Helper()
	var users struct {
		Data []map[string]any `json:"data"`
	}
	if json.Unmarshal(adminGet(s, "/api/admin/users", admin).Body.Bytes(), &users) != nil {
		t.Fatal("users unreadable")
	}
	return users.Data
}
