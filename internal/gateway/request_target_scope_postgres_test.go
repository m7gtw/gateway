package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// A request ID is unique per team, not across the gateway: two
// organizations may each hold a request under the same ID. A comment or a
// score on that ID belongs to the team that names it, so each team reaches
// its own request and neither sees the other's thread.
func TestSharedRequestIDTargetPostgres(t *testing.T) {
	l := newLadderLab(t, false)
	if got := l.send(testToken, "POST", "/v1/chat/completions", "only-acme", l.chatBody("an acme question", nil, "", false)); got.Code != 200 {
		t.Fatal("only-acme", got.Code, got.Body.String())
	}
	// Globex last: its row is the newest under the shared ID, which is the
	// one a lookup by ID alone returns.
	for _, token := range []string{testToken, globexToken} {
		if got := l.send(token, "POST", "/v1/chat/completions", "shared-1", l.chatBody("a question", nil, "", false)); got.Code != 200 {
			t.Fatal("shared-1", got.Code, got.Body.String())
		}
	}
	l.waitFor("the usage events", func() bool {
		return l.count(`SELECT count(DISTINCT team) FROM gateway_usage_events WHERE request_id='shared-1'`) == 2 &&
			l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='only-acme'`) == 1
	})
	comment := func(team, id, content string) string {
		return `{"team_id":"` + team + `","target_type":"request","target_id":"` + id + `","content":"` + content + `"}`
	}
	const path = "/api/v1/admin/evals/comments"
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", path, comment(l.acmeTeam, "shared-1", "acme note")); got.Code != 201 {
		t.Fatal("acme comments on its request under the shared ID", got.Code, got.Body.String())
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "POST", path, comment(l.globTeam, "shared-1", "globex note")); got.Code != 201 {
		t.Fatal("globex comments on its request under the shared ID", got.Code, got.Body.String())
	}
	// The global administrator names the team, so the ID is not ambiguous.
	if got := l.asAdmin("POST", path, comment(l.acmeTeam, "shared-1", "operator note")); got.Code != 201 {
		t.Fatal("administrator comments for acme", got.Code, got.Body.String())
	}
	thread := func(cookie, team, id string) (int, []string) {
		got := adminGet(l.s, path+"?team_id="+team+"&target_type=request&target_id="+id, cookie)
		var body struct {
			Data []struct {
				TeamID  string `json:"team_id"`
				Content string `json:"content"`
			} `json:"data"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &body)
		out := []string{}
		for _, c := range body.Data {
			if c.TeamID != team {
				t.Fatal("a thread returned another team's comment", got.Body.String())
			}
			out = append(out, c.Content)
		}
		return got.Code, out
	}
	if code, got := thread(l.acmeUser, l.acmeTeam, "shared-1"); code != 200 || len(got) != 2 || strings.Contains(strings.Join(got, "|"), "globex") {
		t.Fatal("acme thread", code, got)
	}
	if code, got := thread(l.globexUser, l.globTeam, "shared-1"); code != 200 || len(got) != 1 || got[0] != "globex note" {
		t.Fatal("globex thread", code, got)
	}

	// Nothing crosses organizations: a team never reaches the other's
	// thread, and holds no request under an ID only the other team used.
	if code, _ := thread(l.globexUser, l.acmeTeam, "shared-1"); code != 404 {
		t.Fatal("globex read acme's thread", code)
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "POST", path, comment(l.acmeTeam, "shared-1", "x")); got.Code == 201 {
		t.Fatal("globex wrote to acme's thread", got.Body.String())
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "POST", path, comment(l.globTeam, "only-acme", "x")); got.Code != 400 || !strings.Contains(got.Body.String(), "not found for this team") {
		t.Fatal("globex commented on a request only acme made", got.Code, got.Body.String())
	}
	if code, _ := thread(l.globexUser, l.globTeam, "only-acme"); code != 404 {
		t.Fatal("globex opened a thread on a request only acme made", code)
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", path, comment(l.acmeTeam, "never-made", "x")); got.Code != 400 {
		t.Fatal("comment on a request nobody made", got.Code, got.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_eval_comments WHERE target_id IN ('shared-1','only-acme','never-made')`); n != 3 {
		t.Fatal("stored comments", n)
	}

	// A score takes the same target check.
	score := func(team string) string {
		return `{"team_id":"` + team + `","name":"tone","data_type":"numeric","value":1,"target":{"type":"request","id":"shared-1"}}`
	}
	for _, team := range []string{l.acmeTeam, l.globTeam} {
		if got := l.asAdmin("POST", "/api/v1/admin/evals/scores", score(team)); got.Code != 201 {
			t.Fatal("score on the shared ID for "+team, got.Code, got.Body.String())
		}
	}
}

// A request, a session, a trace and an experiment run belong to the
// organization they ran in. After its team moves to another organization,
// the team no longer targets what it recorded under the former one; what
// it records after the move is its own.
func TestMovedTeamTargetsPostgres(t *testing.T) {
	l := newLadderLab(t, false)
	// A team of its own: one with members of its organization cannot move.
	team, token := l.team("Movable", l.acme), "gw_movable_token_with_enough_entropy_"+corekit.RandomHex(8)
	hash := sha256.Sum256([]byte(token))
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["evals_public_api"] = true
		c.Keys = append(c.Keys, config.Key{ID: "movable", Principal: "movable-app", Kind: "service_account", Team: team, SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*", "evals:read", "evals:write"}})
	})
	var dataset struct {
		ID string `json:"id"`
	}
	if got := l.asAdmin("POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+team+`","name":"moved-set"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &dataset) != nil {
		t.Fatal("dataset", got.Code, got.Body.String())
	}
	if got := l.asAdmin("PUT", "/api/v1/admin/evals/datasets/"+dataset.ID+"/items/it1", `{"input":"a question"}`); got.Code != 200 {
		t.Fatal("dataset item", got.Code, got.Body.String())
	}
	var queue struct {
		ID string `json:"id"`
	}
	if got := l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+team, `{"purposes":["audit","evaluation"],"max_bytes":4096}`); got.Code != 200 {
		t.Fatal("capture policy", got.Code, got.Body.String())
	}
	if got := l.asAdmin("POST", "/api/v1/admin/evals/score-configs", `{"team_id":"`+team+`","name":"tone","data_type":"numeric"}`); got.Code != 201 {
		t.Fatal("score config", got.Code, got.Body.String())
	}
	if got := l.asAdmin("POST", "/api/v1/admin/evals/queues", `{"team_id":"`+team+`","name":"review","score_names":["tone"]}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &queue) != nil {
		t.Fatal("queue", got.Code, got.Body.String())
	}
	// record makes, with the team's key, one request in its own session
	// and trace, and one experiment run with one item. It returns the
	// targets by type.
	record := func(when, trace string) map[string]string {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(l.chatBody("a question", nil, "", false)))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", when+"-move")
		r.Header.Set(corekit.SessionHeader, when+"-session")
		r.Header.Set("traceparent", "00-"+trace+"-00f067aa0ba902b7-01")
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(when, w.Code, w.Body.String())
		}
		l.waitFor("the usage event of "+when, func() bool {
			return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id=$1 AND session_id=$2 AND trace_id=$3`, when+"-move", when+"-session", trace) == 1
		})
		l.captureID(team, when+"-move")
		got := call(l.s, "POST", "/v1/dataset-run-items", token, `{"dataset_name":"moved-set","run_name":"`+when+`","item_id":"it1","output":"an answer"}`)
		var linked struct {
			Run struct {
				ID string `json:"id"`
			} `json:"run"`
		}
		if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &linked) != nil || linked.Run.ID == "" {
			t.Fatal("run of "+when, got.Code, got.Body.String())
		}
		return map[string]string{"request": when + "-move", "session": when + "-session", "trace": trace, "run": linked.Run.ID, "run_item": linked.Run.ID + "/it1"}
	}
	const comments, scores = "/api/v1/admin/evals/comments", "/api/v1/admin/evals/scores"
	// answers is what the team gets for each target: a score on every
	// type (a trace through the evaluations API), and a comment, the
	// thread and a place in a review queue where the type has one.
	answers := func(targets map[string]string) map[string]int {
		out := map[string]int{}
		for _, kind := range []string{"request", "session", "run", "run_item"} {
			out[kind+" score"] = l.asAdmin("POST", scores, `{"team_id":"`+team+`","name":"tone","data_type":"numeric","value":1,"target":{"type":"`+kind+`","id":"`+targets[kind]+`"}}`).Code
		}
		out["trace score"] = l.asAdmin("POST", "/api/v1/admin/evaluations", `{"team_id":"`+team+`","name":"tone","data_type":"numeric","value":1,"trace_id":"`+targets["trace"]+`"}`).Code
		for _, kind := range []string{"request", "session", "run_item"} {
			out[kind+" comment"] = l.asAdmin("POST", comments, `{"team_id":"`+team+`","target_type":"`+kind+`","target_id":"`+targets[kind]+`","content":"a note"}`).Code
			out[kind+" queue"] = l.asAdmin("POST", "/api/v1/admin/evals/queues/"+queue.ID+"/items", `{"targets":[{"type":"`+kind+`","id":"`+targets[kind]+`"}]}`).Code
			out[kind+" thread"] = adminGet(l.s, comments+"?team_id="+team+"&target_type="+kind+"&target_id="+url.QueryEscape(targets[kind]), l.admin).Code
		}
		return out
	}
	expect := func(what string, got map[string]int, allowed bool) {
		t.Helper()
		if len(got) != 14 {
			t.Fatal(what, got)
		}
		for name, code := range got {
			// Created, or for a thread and a queue addition, answered.
			want := map[bool]int{true: 201, false: 400}[allowed]
			if strings.HasSuffix(name, " thread") {
				want = map[bool]int{true: 200, false: 404}[allowed]
			} else if allowed && strings.HasSuffix(name, " queue") {
				want = 200
			}
			if code != want {
				t.Errorf("%s: %s answered %d, want %d", what, name, code, want)
			}
		}
	}
	before := record("before", "4bf92f3577b34da6a3ce929d0e0e4701")
	expect("the team's own targets before the move", answers(before), true)
	if got := l.asAdmin("PUT", "/api/admin/teams/"+team+"/organization", `{"organization_id":"`+l.globex+`","version":`+l.teamVersion(team)+`}`); got.Code != 200 {
		t.Fatal("move", got.Code, got.Body.String())
	}
	after := record("after", "4bf92f3577b34da6a3ce929d0e0e4702")
	if n := l.count(`SELECT (SELECT count(*) FROM gateway_usage_events WHERE (request_id='before-move' AND organization_id=$1) OR (request_id='after-move' AND organization_id=$2))
 + (SELECT count(*) FROM gateway_eval_runs WHERE (id=$3 AND organization_id=$1) OR (id=$4 AND organization_id=$2))`, l.acme, l.globex, before["run"], after["run"]); n != 4 {
		t.Fatal("each request and run is recorded under the organization it ran in", n)
	}
	expect("targets of the former organization", answers(before), false)
	expect("targets recorded after the move", answers(after), true)
	// A run from before runs recorded their organization stays with its team.
	if _, err := l.sql.Exec(t.Context(), `UPDATE gateway_eval_runs SET organization_id=NULL WHERE id=$1`, before["run"]); err != nil {
		t.Fatal(err)
	}
	if got := answers(before); got["run score"] != 201 || got["run_item score"] != 201 || got["request score"] != 400 {
		t.Fatal("a run with no organization recorded", got)
	}
}
