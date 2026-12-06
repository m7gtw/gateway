package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// A request, a capture, a span, a score, a comment and an experiment run
// belong to the organization they were recorded in. A team keeps its ID
// when it moves, so every team-scoped read must leave out what the team
// recorded under its former organization: its new organization's readers
// see only what it records from the move on, and the former organization's
// readers never see that.
func TestMovedTeamReadsPostgres(t *testing.T)           { runMovedTeamReads(t, false) }
func TestMovedTeamReadsPostgresClickHouse(t *testing.T) { runMovedTeamReads(t, true) }

func runMovedTeamReads(t *testing.T, analyticsStore bool) {
	l := newLadderLab(t, analyticsStore)
	// A team of its own: one with members of its organization cannot move.
	team, token := l.team("Movable", l.acme), "gw_movable_token_with_enough_entropy_"+corekit.RandomHex(8)
	hash := sha256.Sum256([]byte(token))
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"evals_public_api", traceExplorerFlag, corekit.TraceQueryFlag, "alert_rules", "usage_analytics", "usage_query"} {
			c.Features[f] = true
		}
		c.Keys = append(c.Keys, config.Key{ID: "movable", Principal: "movable-app", Kind: "service_account", Team: team, SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*", "evals:read", "evals:write", "scores:write"}})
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
	if got := l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+team, `{"purposes":["audit","evaluation"],"max_bytes":4096}`); got.Code != 200 {
		t.Fatal("capture policy", got.Code, got.Body.String())
	}
	if got := l.asAdmin("POST", "/api/v1/admin/evals/score-configs", `{"team_id":"`+team+`","name":"tone","data_type":"numeric"}`); got.Code != 201 {
		t.Fatal("score config", got.Code, got.Body.String())
	}
	var queue struct {
		ID string `json:"id"`
	}
	if got := l.asAdmin("POST", "/api/v1/admin/evals/queues", `{"team_id":"`+team+`","name":"review","score_names":["tone"]}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &queue) != nil {
		t.Fatal("queue", got.Code, got.Body.String())
	}
	keyCall := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		l.s.awaitAfterResponse(context.Background())
		return w
	}
	// record makes, with the team's key, one request in its own session
	// and trace, an API result and a human score on it, a comment, and one
	// experiment run with one item. Everything is named after when.
	type recorded struct{ request, session, trace, span, capture, run, result string }
	record := func(when, trace string) recorded {
		t.Helper()
		rec := recorded{request: "move-" + when, session: "sess-" + when, trace: trace}
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(l.chatBody("a question", nil, "", false)))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", rec.request)
		r.Header.Set(corekit.SessionHeader, rec.session)
		r.Header.Set("traceparent", "00-"+trace+"-00f067aa0ba902b7-01")
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		l.s.awaitAfterResponse(context.Background())
		if w.Code != 200 {
			t.Fatal(when, w.Code, w.Body.String())
		}
		l.waitFor("the usage event of "+when, func() bool {
			return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id=$1 AND session_id=$2 AND trace_id=$3`, rec.request, rec.session, trace) == 1
		})
		rec.capture = l.captureID(team, rec.request)
		l.waitFor("the spans of "+when, func() bool {
			var err error
			_, rec.span, _, err = l.s.traceOfRequest(t.Context(), rec.request, nil)
			return err == nil
		})
		var result struct {
			ID string `json:"id"`
		}
		if got := keyCall("POST", "/v1/scores", `{"name":"quality","metric_type":"score","value":0.5,"assessment":"pass","request_id":"`+rec.request+`"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &result) != nil || result.ID == "" {
			t.Fatal("API result of "+when, got.Code, got.Body.String())
		}
		rec.result = result.ID
		// One edit, so the result has a revision history, and one alert of
		// the team about this request.
		if got := l.asAdmin("PATCH", "/api/v1/admin/evaluations/"+rec.result, `{"value":0.6,"assessment":"pass","reason":"edit-`+when+`","revision":0}`); got.Code != 200 {
			t.Fatal("edit of the result of "+when, got.Code, got.Body.String())
		}
		organization, err := l.s.recordedOrganization(t.Context(), team)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := l.db.RaiseAlert(t.Context(), store.AlertRaise{RuleID: "moved-" + when, RuleName: "moved", Scope: config.AlertScopeTeam, Team: team, Group: when, Severity: "info", Title: "alert-of-" + when, Detail: map[string]any{"request_id": rec.request}, RecordedOrganization: organization}); err != nil {
			t.Fatal(err)
		}
		if got := l.asAdmin("POST", "/api/v1/admin/evals/scores", `{"team_id":"`+team+`","name":"tone","data_type":"numeric","value":1,"target":{"type":"request","id":"`+rec.request+`"}}`); got.Code != 201 {
			t.Fatal("score of "+when, got.Code, got.Body.String())
		}
		if got := l.asAdmin("POST", "/api/v1/admin/evals/comments", `{"team_id":"`+team+`","target_type":"request","target_id":"`+rec.request+`","content":"note-`+when+`"}`); got.Code != 201 {
			t.Fatal("comment of "+when, got.Code, got.Body.String())
		}
		got := keyCall("POST", "/v1/dataset-run-items", `{"dataset_name":"moved-set","run_name":"run-`+when+`","item_id":"it1","output":"an answer"}`)
		var linked struct {
			Run struct {
				ID string `json:"id"`
			} `json:"run"`
		}
		if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &linked) != nil || linked.Run.ID == "" {
			t.Fatal("run of "+when, got.Code, got.Body.String())
		}
		rec.run = linked.Run.ID
		if got := l.asAdmin("POST", "/api/v1/admin/evals/queues/"+queue.ID+"/items", `{"targets":[{"type":"request","id":"`+rec.request+`"}]}`); got.Code != 200 {
			t.Fatal("queue item of "+when, got.Code, got.Body.String())
		}
		return rec
	}
	before := record("before", "4bf92f3577b34da6a3ce929d0e0e4801")
	if got := l.asAdmin("PUT", "/api/admin/teams/"+team+"/organization", `{"organization_id":"`+l.globex+`","version":`+l.teamVersion(team)+`}`); got.Code != 200 {
		t.Fatal("move", got.Code, got.Body.String())
	}
	// The team's reader in its new organization: a team administrator
	// added after the move.
	readerID, secret := l.user(`{"name":"Globex reader","role":"team_admin","organization_id":"` + l.globex + `","team_ids":["` + team + `"]}`)
	reader, _ := l.login(secret)
	after := record("after", "4bf92f3577b34da6a3ce929d0e0e4802")
	// The reader is mentioned in a comment of each side (written as the
	// table holds it: the reader did not exist before the move).
	for _, when := range []string{"before", "after"} {
		l.exec(`INSERT INTO gateway_eval_mentions(comment_id,user_id,team_id) SELECT id,$1,team_id FROM gateway_eval_comments WHERE team_id=$2 AND content=$3`, readerID, team, "note-"+when)
	}
	if n := l.count(`SELECT count(*) FROM gateway_eval_mentions WHERE user_id=$1`, readerID); n != 2 {
		t.Fatal("mentions planted", n)
	}

	get := func(path string) func(cookie string) (int, string) {
		return func(cookie string) (int, string) {
			got := adminGet(l.s, path, cookie)
			return got.Code, got.Body.String()
		}
	}
	teamQ := "team=" + team
	// --- Lists: the reader sees the later rows and none of the earlier
	// ones. The former organization's administrator reads through the
	// organization recorded on the row: it keeps the earlier rows and
	// never sees the later ones. Its own mentions inbox is a person's, not
	// an organization's, and holds neither. ---
	lists := []struct {
		name          string
		read          func(cookie string) (int, string)
		before, after string
		// byOrganization: the former organization's administrator still
		// reads what the team recorded there.
		byOrganization bool
	}{
		{"evaluation captures", get("/api/v1/admin/evals/captures"), before.request, after.request, true},
		{"content captures", get("/api/v1/admin/content-captures?" + teamQ), before.request, after.request, true},
		{"explorer traces", get("/api/v1/admin/traces?" + q("traces", "request_id:move-*")), before.request, after.request, true},
		{"explorer spans", get("/api/v1/admin/traces?" + q("spans", "span.kind:request request_id:move-*")), before.request, after.request, true},
		{"scores", get("/api/v1/admin/evals/scores?limit=200"), before.request, after.request, true},
		{"evaluation results", get("/api/v1/admin/evaluations?limit=200"), before.request, after.request, true},
		{"runs", get("/api/v1/admin/evals/runs"), before.run, after.run, true},
		{"request log", get("/api/v1/admin/logs?" + teamQ), before.request, after.request, true},
		{"mentions", get("/api/v1/admin/evals/mentions"), "note-before", "note-after", false},
		{"usage query", get("/api/admin/analytics/query?metrics=calls&group_by=session_id"), before.session, after.session, true},
	}
	for _, c := range lists {
		code, body := c.read(reader)
		if code != 200 || !strings.Contains(body, c.after) {
			t.Errorf("%s: the reader does not see what the team recorded after the move: %d %s", c.name, code, body)
		}
		if strings.Contains(body, c.before) {
			t.Errorf("%s: the reader sees what the team recorded under its former organization: %s", c.name, body)
		}
		if _, body := c.read(l.orgAdmin); strings.Contains(body, c.after) || strings.Contains(body, c.before) != c.byOrganization {
			t.Errorf("%s: the former organization's administrator reads what the team recorded after it left, or (reading by organization: %t) does not read exactly what it recorded before: %s", c.name, c.byOrganization, body)
		}
		if _, body := c.read(l.acmeUser); strings.Contains(body, c.after) || strings.Contains(body, c.before) {
			t.Errorf("%s: a team of the former organization reads the moved team: %s", c.name, body)
		}
	}
	// --- The same lists narrowed to the team, and the request log by a
	// query. A team that left is named by the former organization's
	// administrator like a team of its own: it gets that team's rows of
	// its organization. The request log is read for the team its form
	// names; the query never widens what the list holds, and its
	// evaluation term is resolved under the same scope. ---
	lq := func(query string) string { return "q=" + url.QueryEscape(query) }
	for _, c := range []struct {
		name          string
		read          func(cookie string) (int, string)
		before, after string
	}{
		{"runs of the team", get("/api/v1/admin/evals/runs?team_id=" + team), before.run, after.run},
		{"scores of the team", get("/api/v1/admin/evals/scores?limit=200&team_id=" + team), before.request, after.request},
		{"evaluation captures of the team", get("/api/v1/admin/evals/captures?team_id=" + team), before.request, after.request},
		{"request log, a team term", get("/api/v1/admin/logs?" + teamQ + "&" + lq("team:"+team)), before.request, after.request},
		{"request log, an evaluation term", get("/api/v1/admin/logs?" + teamQ + "&" + lq("request_id:move-* evaluation.quality.assessment:pass")), before.request, after.request},
		{"request log, a negated evaluation term", get("/api/v1/admin/logs?" + teamQ + "&" + lq("request_id:move-* -evaluation.quality.assessment:fail")), before.request, after.request},
		{"request log, a span term", get("/api/v1/admin/logs?" + teamQ + "&" + lq("request_id:move-* -guardrail.flagged:true")), before.request, after.request},
	} {
		if code, body := c.read(reader); code != 200 || !strings.Contains(body, c.after) || strings.Contains(body, c.before) {
			t.Errorf("%s, the team's reader: wants what the team recorded since the move and nothing of before: %d %s", c.name, code, body)
		}
		if code, body := c.read(l.orgAdmin); code != 200 || !strings.Contains(body, c.before) || strings.Contains(body, c.after) {
			t.Errorf("%s, the former organization's administrator: wants what the team recorded there and nothing since: %d %s", c.name, code, body)
		}
		if code, body := c.read(l.acmeUser); code == 200 && (strings.Contains(body, c.before) || strings.Contains(body, c.after)) {
			t.Errorf("%s: a team role of the former organization reads the moved team: %d %s", c.name, code, body)
		}
		if code, body := c.read(l.globexUser); code == 200 && (strings.Contains(body, c.before) || strings.Contains(body, c.after)) {
			t.Errorf("%s: a team role of another team reads the moved team: %d %s", c.name, code, body)
		}
	}
	// The statistics of one score of one team, and the agreement of two:
	// each side has one "quality" and one "tone" result on its request.
	for _, path := range []string{"/api/v1/admin/evals/score-analytics?name=quality&team_id=" + team, "/api/v1/admin/evals/agreement?a=quality&b=tone&team_id=" + team} {
		var figures struct {
			Count int64 `json:"count"`
			N     int64 `json:"pairs"`
		}
		for name, cookie := range map[string]string{"the team's reader": reader, "the former organization's administrator": l.orgAdmin} {
			got := adminGet(l.s, path, cookie)
			figures.Count, figures.N = 0, 0
			if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &figures) != nil || figures.Count+figures.N != 1 {
				t.Errorf("%s for %s counts %d results, want the one of its side: %d %s", path, name, figures.Count+figures.N, got.Code, got.Body.String())
			}
		}
		for name, cookie := range map[string]string{"a team role of the former organization": l.acmeUser, "a team role of another team": l.globexUser} {
			if got := adminGet(l.s, path, cookie); got.Code != 404 {
				t.Errorf("%s answered %d to %s: %s", path, got.Code, name, got.Body.String())
			}
		}
	}
	// A list narrowed to a team the session may not name is refused, not
	// answered empty.
	for _, path := range []string{"/api/v1/admin/evals/runs", "/api/v1/admin/evals/scores", "/api/v1/admin/evals/captures"} {
		if got := adminGet(l.s, path+"?team_id="+team, l.acmeUser); got.Code != 403 {
			t.Errorf("%s narrowed to a team outside the session answered %d: %s", path, got.Code, got.Body.String())
		}
	}
	// The facets of the request log count the rows the log lists: one
	// request of the team on each side.
	var logFacet struct {
		Values []struct {
			Value string `json:"value"`
			Count int64  `json:"count"`
		} `json:"values"`
	}
	// The organization read whole, by its administrator: a term names the
	// team that left, and an evaluation term reaches its results there.
	whole := "/api/v1/admin/logs?organization=" + l.acme + "&"
	for name, query := range map[string]string{"a team term": "team:" + team, "an evaluation term": "request_id:move-* evaluation.quality.assessment:pass"} {
		if code, body := get(whole + lq(query))(l.orgAdmin); code != 200 || !strings.Contains(body, before.request) || strings.Contains(body, after.request) {
			t.Errorf("the organization's request log, %s: wants what the team recorded there and nothing since: %d %s", name, code, body)
		}
	}
	// A gateway-wide role reading one organization gets the same rows: an
	// evaluation term reaches what the team recorded in that organization.
	for organization, r := range map[string][2]recorded{l.acme: {before, after}, l.globex: {after, before}} {
		code, body := get("/api/v1/admin/logs?organization=" + organization + "&" + lq("request_id:move-* evaluation.quality.assessment:pass"))(l.admin)
		if code != 200 || !strings.Contains(body, r[0].request) || strings.Contains(body, r[1].request) {
			t.Errorf("a gateway-wide role, the request log of one organization by an evaluation term: wants %s alone: %d %s", r[0].request, code, body)
		}
	}
	for name, cookie := range map[string]string{"the team's reader": reader, "the former organization's administrator": l.orgAdmin} {
		got := adminGet(l.s, "/api/v1/admin/logs/facets?field=team&"+teamQ+"&"+lq("request_id:move-*"), cookie)
		logFacet.Values = nil
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &logFacet) != nil || len(logFacet.Values) != 1 || logFacet.Values[0].Value != team || logFacet.Values[0].Count != 1 {
			t.Errorf("the team facet of the request log for %s (want the moved team, once): %d %s", name, got.Code, got.Body.String())
		}
	}
	for name, cookie := range map[string]string{"a team role of the former organization": l.acmeUser, "a team role of another team": l.globexUser} {
		if got := adminGet(l.s, "/api/v1/admin/logs/facets?field=team&"+teamQ+"&"+lq("request_id:move-*"), cookie); got.Code == 200 && strings.Contains(got.Body.String(), team) {
			t.Errorf("the team facet of the request log names the moved team to %s: %s", name, got.Body.String())
		}
	}
	// A saved view keeps a query; who may read its rows is decided when it
	// runs. The former organization's administrator saves one on the team
	// that left and gets the same rows from it as from the query, over
	// its organization.
	var view struct {
		ID         string `json:"id"`
		Definition struct {
			Query string `json:"query"`
		} `json:"definition"`
	}
	if got := l.do(l.orgAdmin, l.orgAdminCSRF, "POST", "/api/v1/admin/views", `{"name":"Departed","definition":{"schema":1,"scope":"logs","query":"team:`+team+`","range":"24h"}}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &view) != nil || view.ID == "" {
		t.Fatal("a saved view on the team that left", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, "/api/v1/admin/views/"+view.ID, l.orgAdmin); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &view) != nil || view.Definition.Query != "team:"+team {
		t.Fatal("the saved view read back", got.Code, got.Body.String())
	}
	if code, body := get(whole + lq(view.Definition.Query))(l.orgAdmin); code != 200 || !strings.Contains(body, before.request) || strings.Contains(body, after.request) {
		t.Errorf("the saved view's query for the former organization's administrator: %d %s", code, body)
	}
	// The history of a result is read with the result: the former
	// organization's administrator reads the edits of the one recorded
	// there, the team's reader those of the later one.
	revisions := func(r recorded) string { return "/api/v1/admin/evaluations/" + r.result + "/revisions" }
	for _, c := range []struct {
		name         string
		cookie       string
		reads, never recorded
	}{
		{"the former organization's administrator", l.orgAdmin, before, after},
		{"the team's reader", reader, after, before},
	} {
		if code, body := get(revisions(c.reads))(c.cookie); code != 200 || !strings.Contains(body, "edit-") {
			t.Errorf("the revision history for %s: %d %s", c.name, code, body)
		}
		if code, body := get(revisions(c.never))(c.cookie); code == 200 && strings.Contains(body, "edit-") {
			t.Errorf("%s reads the history of a result of the other organization: %s", c.name, body)
		}
	}
	for _, r := range []recorded{before, after} {
		if code, body := get(revisions(r))(l.acmeUser); code == 200 && strings.Contains(body, "edit-") {
			t.Errorf("a team role of the former organization reads a result's history: %s", body)
		}
	}
	// The alerts about a request, among the records of its trace.
	records := func(r recorded) string { return "/api/v1/admin/traces/" + r.trace + "/records" }
	if code, body := get(records(before))(l.orgAdmin); code != 200 || !strings.Contains(body, "alert-of-before") || strings.Contains(body, "alert-of-after") {
		t.Errorf("the former organization's administrator, the alerts on the trace recorded there: %d %s", code, body)
	}
	if code, body := get(records(after))(reader); code != 200 || !strings.Contains(body, "alert-of-after") || strings.Contains(body, "alert-of-before") {
		t.Errorf("the team's reader, the alerts on its trace: %d %s", code, body)
	}
	for _, r := range []recorded{before, after} {
		for name, cookie := range map[string]string{"a team role of the former organization": l.acmeUser, "a team role of another team": l.globexUser} {
			if code, body := get(records(r))(cookie); code == 200 && strings.Contains(body, "alert-of-") {
				t.Errorf("%s reads an alert on the moved team's trace: %s", name, body)
			}
		}
	}

	// A scheduled alert rule's query counts the rows of the rule's scope:
	// an organization's rule what was recorded in it (the team that left
	// included, up to the move), a team's rule what the team records in
	// its organization of now. An evaluation term is resolved under that
	// same scope. (A preview's window ends at the current second, cut
	// down: wait past the second of the last result.)
	time.Sleep(1100 * time.Millisecond)
	preview := func(cookie, csrf, scope, query string) (int, int64, string) {
		got := l.do(cookie, csrf, "POST", "/api/v1/admin/alert-rules/preview", `{"name":"Moved query",`+scope+`,"mode":"scheduled","signal":"requests","metric":"count","operator":"gte","threshold":1,"window":"1h","query":`+strconv.Quote(query)+`}`)
		var p struct {
			Matches int64 `json:"matches"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &p)
		return got.Code, p.Matches, got.Body.String()
	}
	for _, query := range []string{"request_id:move-*", "request_id:move-* evaluation.quality.assessment:pass", "request_id:" + before.request + " evaluation.quality.assessment:pass"} {
		if code, n, body := preview(l.orgAdmin, l.orgAdminCSRF, `"scope":"organization","organization_id":"`+l.acme+`"`, query); code != 200 || n != 1 {
			t.Errorf("the former organization's rule, %q: %d, %d matches, want the one request recorded there: %s", query, code, n, body)
		}
	}
	for name, scope := range map[string]string{"the new organization's rule": `"scope":"organization","organization_id":"` + l.globex + `"`, "the team's rule": `"scope":"team","team_id":"` + team + `"`} {
		for query, want := range map[string]int64{"request_id:move-* evaluation.quality.assessment:pass": 1, "request_id:" + before.request + " evaluation.quality.assessment:pass": 0, "request_id:" + after.request + " evaluation.quality.assessment:pass": 1} {
			if code, n, body := preview(l.admin, l.csrf, scope, query); code != 200 || n != want {
				t.Errorf("%s, %q: %d, %d matches, want %d: %s", name, query, code, n, want, body)
			}
		}
	}

	// The public API, with the team's own key: the runs of its dataset.
	if got := keyCall("GET", "/v1/datasets/moved-set/runs", ""); got.Code != 200 || !strings.Contains(got.Body.String(), after.run) || strings.Contains(got.Body.String(), before.run) {
		t.Errorf("public runs: %d %s", got.Code, got.Body.String())
	}
	if got := keyCall("GET", "/v1/datasets/moved-set/runs/run-before", ""); got.Code == 200 {
		t.Errorf("public run of the former organization: %s", got.Body.String())
	}
	if got := keyCall("GET", "/v1/datasets/moved-set/runs/run-after", ""); got.Code != 200 {
		t.Errorf("public run recorded after the move: %d %s", got.Code, got.Body.String())
	}

	// --- Single records: the later one is read, the earlier one is not
	// found. ---
	points := []struct {
		name string
		path func(recorded) string
	}{
		{"evaluation capture", func(r recorded) string { return "/api/v1/admin/evals/captures/" + r.request + "?" + teamQ }},
		{"trace", func(r recorded) string { return "/api/v1/admin/traces/" + r.trace }},
		{"span", func(r recorded) string { return "/api/v1/admin/traces/" + r.trace + "/spans/" + r.span }},
		{"request trace", func(r recorded) string { return "/api/v1/admin/requests/" + r.request + "/trace" }},
		{"trace records", func(r recorded) string { return "/api/v1/admin/traces/" + r.trace + "/records" }},
		{"request", func(r recorded) string { return "/api/v1/admin/requests/" + r.request }},
		{"request journey", func(r recorded) string { return "/api/v1/admin/requests/" + r.request + "/journey" }},
		{"run", func(r recorded) string { return "/api/v1/admin/evals/runs/" + r.run }},
	}
	for _, c := range points {
		if code, body := get(c.path(after))(reader); code != 200 {
			t.Errorf("%s: the reader does not read the one recorded after the move: %d %s", c.name, code, body)
		}
		if code, body := get(c.path(before))(reader); code == 200 && (strings.Contains(body, before.request) || strings.Contains(body, before.run)) {
			t.Errorf("%s: the reader reads the one recorded under the former organization: %s", c.name, body)
		}
		// The former organization's administrator: the one recorded there,
		// never the one recorded since.
		if code, body := get(c.path(before))(l.orgAdmin); code != 200 || !strings.Contains(body, before.request) && !strings.Contains(body, before.run) {
			t.Errorf("%s: the former organization's administrator does not read the one recorded in its organization: %d %s", c.name, code, body)
		}
		if code, body := get(c.path(after))(l.orgAdmin); code == 200 && (strings.Contains(body, after.request) || strings.Contains(body, after.run)) {
			t.Errorf("%s: the former organization's administrator reads the one recorded after the team left: %s", c.name, body)
		}
		// A team role of the former organization reads neither.
		for _, r := range []recorded{before, after} {
			if code, body := get(c.path(r))(l.acmeUser); code == 200 && (strings.Contains(body, r.request) || strings.Contains(body, r.run)) {
				t.Errorf("%s: a team role of the former organization reads the moved team: %s", c.name, body)
			}
		}
	}
	// A reveal reads the content itself.
	if code, _, raw := l.reveal(reader, after.capture); code != 200 {
		t.Errorf("reveal of the later capture: %d %s", code, raw)
	}
	if code, _, raw := l.reveal(reader, before.capture); code == 200 {
		t.Errorf("reveal of a capture of the former organization: %s", raw)
	}
	// The former organization's administrator opens the content recorded
	// there, with the content permissions of its role, and none recorded
	// since; a team role of that organization opens neither.
	if code, _, raw := l.reveal(l.orgAdmin, before.capture); code != 200 {
		t.Errorf("the former organization's administrator does not open the capture recorded in its organization: %d %s", code, raw)
	}
	if code, _, raw := l.reveal(l.orgAdmin, after.capture); code == 200 {
		t.Errorf("the former organization's administrator opens a capture recorded after the team left: %s", raw)
	}
	for _, capture := range []string{before.capture, after.capture} {
		if code, _, raw := l.reveal(l.acmeUser, capture); code == 200 {
			t.Errorf("a team role of the former organization opens the moved team's capture: %s", raw)
		}
	}

	// --- Counts: one trace, one request, one session of the team. ---
	var facets struct {
		Total      int64                    `json:"total"`
		Evaluators []store.EvaluationFigure `json:"evaluators"`
	}
	for _, scope := range []string{"traces", "spans"} {
		got := adminGet(l.s, "/api/v1/admin/traces/facets?"+q(scope, "request_id:move-* name:\"POST /v1/chat/completions\""), reader)
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &facets) != nil || facets.Total != 1 {
			t.Errorf("facets of %s count the former organization's rows: %d %s", scope, got.Code, got.Body.String())
		}
		// The evaluator figures count the results of the later request only.
		for _, e := range facets.Evaluators {
			if e.Name == "quality" && e.Pass != 1 {
				t.Errorf("the evaluator figures of %s count the former organization's results: %s", scope, got.Body.String())
			}
		}
	}
	var chart struct {
		Series []store.ChartSeries `json:"series"`
	}
	got := adminGet(l.s, "/api/v1/admin/traces/chart?metric=count&by=model&"+q("spans", "span.kind:request request_id:move-*"), reader)
	total := 0.0
	_ = json.Unmarshal(got.Body.Bytes(), &chart)
	for _, s := range chart.Series {
		total += s.Total
	}
	if got.Code != 200 || total != 1 {
		t.Errorf("the chart counts the former organization's spans: %d %s", got.Code, got.Body.String())
	}
	var summary struct {
		Requests int64 `json:"requests"`
	}
	for when, want := range map[string]int64{"before": 0, "after": 1} {
		got := adminGet(l.s, "/api/v1/admin/sessions/sess-"+when+"?"+teamQ, reader)
		summary.Requests = -1
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &summary) != nil || summary.Requests != want {
			t.Errorf("session summary of %s: %d %s", when, got.Code, got.Body.String())
		}
	}
	// The facts a new result copies from its request.
	if _, err := l.db.RequestFactsOf(t.Context(), team, before.request); !errors.Is(err, store.ErrIdentityNotFound) {
		t.Error("the facts of a request of the former organization", err)
	}
	if facts, err := l.db.RequestFactsOf(t.Context(), team, after.request); err != nil || facts.OrganizationID != l.globex || facts.TraceID != after.trace {
		t.Error("the facts of a request recorded after the move", facts, err)
	}

	// --- Writes that read first. ---
	// A span that is not a request's own is a target by its trace and
	// span IDs: the span read decides, so a span of the former
	// organization is refused and a later one accepted.
	innerSpan := func(r recorded) string {
		t.Helper()
		var tr struct {
			Spans []struct {
				SpanID string `json:"span_id"`
				Kind   string `json:"kind"`
			} `json:"spans"`
		}
		got := adminGet(l.s, "/api/v1/admin/traces/"+r.trace, l.admin)
		_ = json.Unmarshal(got.Body.Bytes(), &tr)
		for _, sp := range tr.Spans {
			if sp.Kind != "request" {
				return sp.SpanID
			}
		}
		t.Fatal("no inner span in", got.Body.String())
		return ""
	}
	for when, want := range map[string]int{"before": 400, "after": 201} {
		r := map[string]recorded{"before": before, "after": after}[when]
		body := `{"team_id":"` + team + `","name":"tone","data_type":"numeric","value":1,"trace_id":"` + r.trace + `","span_id":"` + innerSpan(r) + `"}`
		if got := l.asAdmin("POST", "/api/v1/admin/evaluations", body); got.Code != want {
			t.Errorf("a result on an inner span recorded %s the move answered %d, want %d: %s", when, got.Code, want, got.Body.String())
		}
	}
	// A run name the former organization's run holds is not reused: the
	// team would add items to a run it can no longer read.
	if got := keyCall("POST", "/v1/dataset-run-items", `{"dataset_name":"moved-set","run_name":"run-before","item_id":"it1","output":"another answer"}`); got.Code != 409 {
		t.Errorf("a run item under the former organization's run name answered %d: %s", got.Code, got.Body.String())
	}
	// The review queue holds one item of each side, the earlier one first:
	// a reviewer is handed the later one, never the one of the former
	// organization (which nobody could read or complete).
	var next struct {
		Item *struct {
			TargetID string `json:"target_id"`
		} `json:"item"`
	}
	if got := l.asAdmin("POST", "/api/v1/admin/evals/queues/"+queue.ID+"/next", ""); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &next) != nil || next.Item == nil || next.Item.TargetID != after.request {
		t.Errorf("the review queue's next item: %d %s", got.Code, got.Body.String())
	}

	// The global administrator stands above organizations and still reads
	// both sides.
	for _, path := range []string{"/api/v1/admin/traces?" + q("traces", "request_id:move-*"), "/api/v1/admin/evals/runs", "/api/v1/admin/evals/captures", "/api/v1/admin/evals/scores?limit=200"} {
		body := adminGet(l.s, path, l.admin).Body.String()
		for _, r := range []recorded{before, after} {
			if !strings.Contains(body, r.request) && !strings.Contains(body, r.run) {
				t.Errorf("the global administrator no longer reads %s on %s: %s", r.request, path, body)
			}
		}
	}

	// --- A request ID used again after the move. --- The client chooses
	// request IDs, so the team may send the earlier one again from its new
	// organization. The new request is the team's; what the former
	// organization recorded under the same ID does not come back with it.
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(l.chatBody("a question", nil, "", false)))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Request-Id", before.request)
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	l.s.awaitAfterResponse(context.Background())
	if w.Code != 200 {
		t.Fatal("the reused request ID", w.Code, w.Body.String())
	}
	l.waitFor("the second request under the earlier ID", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id=$1 AND organization_id=$2`, before.request, l.globex) == 1 &&
			l.count(`SELECT count(*) FROM gateway_content_captures WHERE request_id=$1 AND team_id=$2`, before.request, team) == 2
	})
	again := l.captureID(team, before.request)
	if code, _, raw := l.reveal(reader, again); code != 200 {
		t.Errorf("reveal of the capture recorded after the move under the earlier ID: %d %s", code, raw)
	}
	if code, _, raw := l.reveal(reader, before.capture); code == 200 {
		t.Errorf("the earlier capture came back with the reused request ID: %s", raw)
	}
	if _, body := get("/api/v1/admin/content-captures?" + teamQ)(reader); !strings.Contains(body, again) || strings.Contains(body, before.capture) {
		t.Errorf("content captures after the request ID was reused: %s", body)
	}
	if code, body := get("/api/v1/admin/evals/comments?team_id=" + team + "&target_type=request&target_id=" + before.request)(reader); code != 200 || strings.Contains(body, "note-before") {
		t.Errorf("the thread of the reused request ID serves the former organization's comments: %d %s", code, body)
	}
	if _, body := get("/api/v1/admin/evals/mentions")(reader); strings.Contains(body, "note-before") {
		t.Errorf("the mention of the former organization came back with the reused request ID: %s", body)
	}
}

// With organizations off a row records no organization, whatever writes it:
// a request log row, an experiment run and an evaluation result say the
// same thing, so turning the flag on later and moving the team treats them
// alike (all of them stay with the team).
func TestRecordedOrganizationFollowsTheFlagPostgres(t *testing.T) {
	l := newLadderLab(t, false)
	team, token := l.team("Flagless", l.acme), "gw_flagless_token_with_enough_entropy_"+corekit.RandomHex(8)
	hash := sha256.Sum256([]byte(token))
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["evals_public_api"] = true
		c.Keys = append(c.Keys, config.Key{ID: "flagless", Principal: "flagless-app", Kind: "service_account", Team: team, SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*", "evals:read", "evals:write", "scores:write"}})
	})
	var dataset struct {
		ID string `json:"id"`
	}
	if got := l.asAdmin("POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+team+`","name":"flag-set"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &dataset) != nil {
		t.Fatal("dataset", got.Code, got.Body.String())
	}
	if got := l.asAdmin("PUT", "/api/v1/admin/evals/datasets/"+dataset.ID+"/items/it1", `{"input":"a question"}`); got.Code != 200 {
		t.Fatal("dataset item", got.Code, got.Body.String())
	}
	keyCall := func(path, id, body string) {
		t.Helper()
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		if id != "" {
			r.Header.Set("X-Request-Id", id)
		}
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		l.s.awaitAfterResponse(context.Background())
		if w.Code != 200 && w.Code != 201 {
			t.Fatal(path, w.Code, w.Body.String())
		}
	}
	record := func(when string) {
		t.Helper()
		keyCall("/v1/chat/completions", "flag-"+when, l.chatBody("a question", nil, "", false))
		l.waitFor("the usage event of "+when, func() bool {
			return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id=$1`, "flag-"+when) == 1
		})
		keyCall("/v1/scores", "", `{"name":"quality","metric_type":"score","value":0.5,"request_id":"flag-`+when+`"}`)
		keyCall("/v1/dataset-run-items", "", `{"dataset_name":"flag-set","run_name":"run-`+when+`","item_id":"it1","output":"an answer"}`)
	}
	// stamped counts the request, the result and the run of when that
	// record organization (NULL when none).
	stamped := func(when string, organization any) int {
		return l.count(`SELECT (SELECT count(*) FROM gateway_usage_events WHERE request_id=$1 AND organization_id IS NOT DISTINCT FROM $2)
 + (SELECT count(*) FROM gateway_eval_scores WHERE request_id=$1 AND organization_id IS NOT DISTINCT FROM $2)
 + (SELECT count(*) FROM gateway_eval_runs WHERE name=$3 AND organization_id IS NOT DISTINCT FROM $2)`, "flag-"+when, organization, "run-"+when)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["organizations"] = false })
	record("off")
	if n := stamped("off", nil); n != 3 {
		t.Fatal("with organizations off, the request, the result and the run record no organization", n, stamped("off", l.acme), stamped("off", "org_default"))
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["organizations"] = true })
	record("on")
	if n := stamped("on", l.acme); n != 3 {
		t.Fatal("with organizations on, the request, the result and the run record the team's organization", n)
	}
	// After a move, what was recorded with the flag off stays with the
	// team, the request and the run alike; what named Acme does not.
	if got := l.asAdmin("PUT", "/api/admin/teams/"+team+"/organization", `{"organization_id":"`+l.globex+`","version":`+l.teamVersion(team)+`}`); got.Code != 200 {
		t.Fatal("move", got.Code, got.Body.String())
	}
	for when, want := range map[string]bool{"off": true, "on": false} {
		request, err := l.db.RequestBelongsTo(t.Context(), team, "flag-"+when)
		if err != nil || request != want {
			t.Error("request of "+when, request, err)
		}
		var runID string
		if err := l.sql.QueryRow(t.Context(), `SELECT id FROM gateway_eval_runs WHERE name=$1`, "run-"+when).Scan(&runID); err != nil {
			t.Fatal(err)
		}
		if run, err := l.db.RunBelongsTo(t.Context(), team, runID); err != nil || run != want {
			t.Error("run of "+when, run, err)
		}
	}
}
