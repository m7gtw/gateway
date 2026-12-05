package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// What a team recorded in an organization stays readable by that
// organization's administrators after the team moves away, through the
// organization on the row and nothing else: comment threads, durable
// receipts, the team's detail, alerts and the list of teams that left. The
// same reads made for the team give what it recorded since, and the
// counters of a live rule and the team's alert list no longer count what
// belongs to the former organization.

func TestMovedTeamFormerAdminPostgres(t *testing.T)           { runMovedTeamFormerAdmin(t, false) }
func TestMovedTeamFormerAdminPostgresClickHouse(t *testing.T) { runMovedTeamFormerAdmin(t, true) }

func runMovedTeamFormerAdmin(t *testing.T, analyticsStore bool) {
	l := newLadderLab(t, analyticsStore)
	ctx := context.Background()
	team := l.team("Movable", l.acme)
	keyID, token := l.managedKey(team, "public")
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"alert_rules", "usage_analytics", "identity_inventory", "identity_management", "identity_details", "request_logs"} {
			c.Features[f] = true
		}
		evaluatorsLive(c)
	})
	var evaluator struct {
		ID string `json:"id"`
	}
	if got := l.asAdmin("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+team+`","name":"moved-judge","judge_model":"judge","prompt":"Repeat {{input}} and {{output}}","output":{"data_type":"boolean"}}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &evaluator) != nil {
		t.Fatal("evaluator", got.Code, got.Body.String())
	}
	// record makes one request with the team's key, a comment on it, a
	// finished job of the live rule for it and an alert of the team, all
	// in the organization the team is in at that moment.
	record := func(when string) {
		t.Helper()
		request := "fa-" + when
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(l.chatBody("a question", nil, "", false)))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", request)
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(when, w.Code, w.Body.String())
		}
		l.waitFor("the usage event of "+when, func() bool {
			return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id=$1`, request) == 1
		})
		l.waitFor("the receipt of "+when, func() bool {
			return l.count(`SELECT count(*) FROM gateway_durable_usage WHERE request_id=$1`, request) == 1
		})
		if got := l.asAdmin("POST", "/api/v1/admin/evals/comments", `{"team_id":"`+team+`","target_type":"request","target_id":"`+request+`","content":"note-`+when+`"}`); got.Code != 201 {
			t.Fatal("comment of "+when, got.Code, got.Body.String())
		}
		recorded, err := l.s.recordedOrganization(ctx, team)
		if err != nil {
			t.Fatal(err)
		}
		l.exec(`INSERT INTO gateway_eval_jobs(evaluator_id,evaluator_version,team_id,organization_id,scope,target,request_id,kind,status) VALUES($1,1,$2,NULLIF($3,''),'span',$4,$4,'live','done')`, evaluator.ID, team, recorded, request)
		if _, err := l.db.RaiseAlert(ctx, store.AlertRaise{RuleID: "moved-" + when, RuleName: "moved", Scope: config.AlertScopeTeam, Team: team, Group: when, Severity: "info", Title: "alert-of-" + when, Detail: map[string]any{}, RecordedOrganization: recorded}); err != nil {
			t.Fatal(err)
		}
	}
	record("before")
	if got := l.asAdmin("PUT", "/api/admin/teams/"+team+"/organization", `{"organization_id":"`+l.globex+`","version":`+l.teamVersion(team)+`}`); got.Code != 200 {
		t.Fatal("move", got.Code, got.Body.String())
	}
	record("after")
	_, secret := l.user(`{"name":"Globex reader","role":"team_admin","organization_id":"` + l.globex + `","team_ids":["` + team + `"]}`)
	reader, _ := l.login(secret)

	get := func(cookie, path string) (int, string) {
		got := adminGet(l.s, path, cookie)
		return got.Code, got.Body.String()
	}
	// Each read: what the team's reader in the new organization gets, and
	// what the former organization's administrator gets. A team role of
	// the former organization gets neither.
	for _, c := range []struct{ name, path string }{
		{"durable receipts", "/api/v1/admin/durable-usage?team=" + team},
		{"alerts", "/api/v1/admin/alerts"},
	} {
		code, body := get(reader, c.path)
		if code != 200 || !strings.Contains(body, "-after") || strings.Contains(body, "-before") {
			t.Errorf("%s, the team's reader: wants what the team recorded since the move and nothing of before: %d %s", c.name, code, body)
		}
		code, body = get(l.orgAdmin, c.path)
		if code != 200 || !strings.Contains(body, "-before") || strings.Contains(body, "-after") {
			t.Errorf("%s, the former organization's administrator: wants what the team recorded there and nothing since: %d %s", c.name, code, body)
		}
		if code, body := get(l.acmeUser, c.path); code == 200 && (strings.Contains(body, "-before") || strings.Contains(body, "-after")) {
			t.Errorf("%s: a team role of the former organization reads the moved team: %s", c.name, body)
		}
	}
	// A comment thread, by its target.
	thread := func(when string) string {
		return "/api/v1/admin/evals/comments?team_id=" + team + "&target_type=request&target_id=fa-" + when
	}
	if code, body := get(l.orgAdmin, thread("before")); code != 200 || !strings.Contains(body, "note-before") {
		t.Errorf("the former organization's administrator does not read the thread written there: %d %s", code, body)
	}
	if code, body := get(l.orgAdmin, thread("after")); code == 200 && strings.Contains(body, "note-after") {
		t.Errorf("the former organization's administrator reads a thread written after the team left: %s", body)
	}
	if code, body := get(reader, thread("after")); code != 200 || !strings.Contains(body, "note-after") {
		t.Errorf("the team's reader does not read its thread: %d %s", code, body)
	}
	if code, body := get(reader, thread("before")); code == 200 && strings.Contains(body, "note-before") {
		t.Errorf("the team's reader reads a thread of the former organization: %s", body)
	}
	for _, when := range []string{"before", "after"} {
		if code, body := get(l.acmeUser, thread(when)); code == 200 && strings.Contains(body, "note-") {
			t.Errorf("a team role of the former organization reads the moved team's thread: %s", body)
		}
	}

	// The team's detail: one request on each side.
	detail := func(cookie string) (int, string, int64, string) {
		code, body := get(cookie, "/api/v1/admin/teams/"+team+"/detail")
		var v struct {
			Team struct {
				Status string `json:"status"`
				LeftAt string `json:"left_at"`
			} `json:"team"`
			Usage struct {
				Summary struct {
					Requests int64 `json:"requests"`
				} `json:"summary"`
			} `json:"usage"`
		}
		_ = json.Unmarshal([]byte(body), &v)
		return code, v.Team.Status, v.Usage.Summary.Requests, body
	}
	if code, status, requests, body := detail(reader); code != 200 || status != "active" || requests != 1 || strings.Contains(body, "fa-before") {
		t.Errorf("team detail for the team's reader: %d, status %q, %d requests (want active, 1): %s", code, status, requests, body)
	}
	if code, status, requests, body := detail(l.orgAdmin); code != 200 || status != "left" || requests != 1 || !strings.Contains(body, "fa-before") || strings.Contains(body, "fa-after") || !strings.Contains(body, `"left_at"`) {
		t.Errorf("team detail for the former organization's administrator: %d, status %q, %d requests (want left, 1, the earlier request only): %s", code, status, requests, body)
	}
	if code, _, _, body := detail(l.acmeUser); code == 200 {
		t.Errorf("a team role of the former organization opens the moved team's detail: %s", body)
	}
	if code, _, _, body := detail(l.globexUser); code == 200 {
		t.Errorf("a team role of another team opens the moved team's detail: %s", body)
	}

	// Nothing of the team's configuration, the declared policy included,
	// is shown with the detail of a team that left.
	if _, _, _, body := detail(l.orgAdmin); strings.Contains(body, `"state":"configured"`) {
		t.Errorf("the detail of a team that left shows its policy: %s", body)
	}
	// A key of the team: the one that served requests recorded in the
	// former organization is read as what the request log names of it;
	// one the team got after it left is another organization's and reads
	// as missing, like an unknown key.
	laterKey, laterToken := l.managedKey(team, "public")
	// The later key serves a request in the new organization: only the
	// organization on its request log row keeps it from the former one.
	if got := l.send(laterToken, "POST", "/v1/chat/completions", "fa-later", l.chatBody("a question", nil, "", false)); got.Code != 200 {
		t.Fatal("later key", got.Code, got.Body.String())
	}
	l.waitFor("the usage event of the later key", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='fa-later'`) == 1
	})
	// The request log row is stamped by the gateway's clock and the
	// departure by the database's. Put the earlier request a millisecond
	// after the departure, as a gateway clock slightly ahead of the
	// database's does: the key still served the former organization,
	// because the row says so.
	l.exec(`UPDATE gateway_usage_events SET occurred_at=(SELECT max(left_at) FROM gateway_team_departures WHERE team_id=$1)+interval '1 millisecond' WHERE request_id='fa-before'`, team)
	if code, body := get(l.orgAdmin, "/api/v1/admin/keys/"+keyID+"/detail"); code != 200 || !strings.Contains(body, "fa-before") || strings.Contains(body, "fa-after") || strings.Contains(body, `"allowed_models":["public"]`) {
		t.Errorf("the former organization's administrator, a key that served it: %d %s", code, body)
	}
	unknown, _ := get(l.orgAdmin, "/api/v1/admin/keys/sa_000000000000000000000000/detail")
	if code, body := get(l.orgAdmin, "/api/v1/admin/keys/"+laterKey+"/detail"); code != unknown || code == 200 {
		t.Errorf("the former organization's administrator reads a key the team got after it left: %d (an unknown key: %d) %s", code, unknown, body)
	}

	// The teams that left, for the console's team selectors: the former
	// organization's administrator only.
	var view struct {
		Former []store.FormerTeam `json:"former_teams"`
	}
	if code, body := get(l.orgAdmin, "/api/v1/admin/config"); code != 200 || json.Unmarshal([]byte(body), &view) != nil || len(view.Former) != 1 || view.Former[0].ID != team || view.Former[0].Name != "Movable" || view.Former[0].LeftAt.IsZero() {
		t.Errorf("the former organization's administrator is not told which team left: %d %+v", code, view.Former)
	}
	for name, cookie := range map[string]string{"the team's reader": reader, "a team role of the former organization": l.acmeUser} {
		if _, body := get(cookie, "/api/v1/admin/config"); strings.Contains(body, `"former_teams"`) {
			t.Errorf("%s is told of teams that left an organization", name)
		}
	}

	// The evaluator's jobs are those of the team's current organization:
	// one done, not two.
	var jobs struct {
		Data []store.EvaluatorJob `json:"data"`
	}
	code, body := get(reader, "/api/v1/admin/evals/evaluators/"+evaluator.ID+"/jobs")
	_ = json.Unmarshal([]byte(body), &jobs)
	if code != 200 || len(jobs.Data) != 1 {
		t.Errorf("the evaluator lists %d jobs for the team's reader (want 1, the one of its current organization): %d %s", len(jobs.Data), code, body)
	}
}
