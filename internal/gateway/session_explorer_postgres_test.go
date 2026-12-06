package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
)

// The session and end user pages on both span engines, with two
// organizations that use the same session ID and the same end user name:
// lists, the sessions and users query scopes, totals, the session page
// (child session, session results, rolled-up trace results), the
// transcript with and without content, the end user page, erasure, a team
// that moves organization, the close API and the flags.

type sessionListPage struct {
	Data []struct {
		TeamID      string   `json:"team_id"`
		SessionID   string   `json:"session_id"`
		EndUser     string   `json:"end_user"`
		Traces      int      `json:"traces"`
		Requests    int      `json:"requests"`
		CostUSD     *string  `json:"cost_usd"`
		Parent      string   `json:"parent_session_id"`
		Agents      []string `json:"agents"`
		Evaluations *struct {
			Failed int `json:"failed"`
			Passed int `json:"passed"`
		} `json:"evaluations"`
		Scores  []sessionScore `json:"scores"`
		Content *rowContent    `json:"content"`
	} `json:"data"`
	SessionEvaluators []string `json:"session_evaluators"`
	Totals            *struct {
		Rows   int64 `json:"rows"`
		Traces int64 `json:"traces"`
	} `json:"totals"`
	HasMore    bool   `json:"has_more"`
	NextCursor string `json:"next_cursor"`
}

type endUserListPage struct {
	Data []struct {
		TeamID      string `json:"team_id"`
		EndUser     string `json:"end_user"`
		Declared    bool   `json:"declared"`
		Traces      int64  `json:"traces"`
		Sessions    int64  `json:"sessions"`
		Requests    int64  `json:"requests"`
		Errors      int64  `json:"errors"`
		Evaluations *struct {
			Failed int `json:"failed"`
		} `json:"evaluations"`
	} `json:"data"`
	Totals *struct {
		Rows   int64 `json:"rows"`
		Traces int64 `json:"traces"`
	} `json:"totals"`
}

func TestSessionExplorerPostgres(t *testing.T)           { runSessionExplorer(t, false) }
func TestSessionExplorerPostgresClickHouse(t *testing.T) { runSessionExplorer(t, true) }

func runSessionExplorer(t *testing.T, analyticsStore bool) {
	l := newLadderLab(t, analyticsStore)
	// The lab switches the engine after the store was set: the erasure
	// log must know spans live in the analytics store.
	l.s.store.SetSpanEngineAnalyticsStore(analyticsStore)
	editLiveConfig(l.s, func(c *config.Config) {
		for i := range c.Keys {
			c.Keys[i].Scopes = append(c.Keys[i].Scopes, "scores:write")
		}
		for _, f := range []string{traceExplorerFlag, "end_user_tracking", corekit.TraceQueryFlag, "agent_sessions", "end_user_deletion"} {
			c.Features[f] = true
		}
	})
	if got := l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+l.acmeTeam, `{"purposes":["audit","evaluation"],"max_bytes":4096}`); got.Code != 200 {
		t.Fatal("policy", got.Code, got.Body.String())
	}
	paths := []string{"/api/v1/admin/sessions", "/api/v1/admin/sessions/sess-bob/overview", "/api/v1/admin/sessions/sess-bob/transcript", "/api/v1/admin/end-users", "/api/v1/admin/end-users/bob"}
	for _, path := range paths {
		if got := adminGet(l.s, path, l.admin); got.Code != 404 || !strings.Contains(got.Body.String(), "feature_disabled") {
			t.Fatal("flag off", path, got.Code, got.Body.String())
		}
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features[sessionExplorerFlag], c.Features[corekit.EndUserPagesFlag] = true, true
	})

	send := func(token, id, sessionID, parent, endUser, text string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"system","content":"Be brief"},{"role":"user","content":"`+text+`"}]}`))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", id)
		if sessionID != "" {
			r.Header.Set(corekit.SessionHeader, sessionID)
		}
		if parent != "" {
			r.Header.Set("X-Gateway-Parent-Session-Id", parent)
			r.Header.Set(agentIDHeader, "researcher")
		}
		if endUser != "" {
			r.Header.Set(endUserHeader, endUser)
		}
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		l.s.awaitAfterResponse(context.Background())
		if w.Code != 200 {
			t.Fatal(id, w.Code, w.Body.String())
		}
	}
	send(testToken, "explorer-acme-1", "sess-bob", "", "bob", "first question of bob")
	send(testToken, "explorer-acme-2", "sess-bob", "", "bob", "second question of bob")
	send(testToken, "explorer-acme-3", "sess-bob", "", "bob", "third question of bob")
	send(testToken, "explorer-acme-child", "run-42-child", "sess-bob", "bob", "a subagent step")
	send(testToken, "explorer-acme-ann", "sess-ann", "", "ann", "a question of ann")
	send(testToken, "explorer-acme-nosession", "", "", "ann", "no session")
	send(globexToken, "explorer-globex-1", "sess-bob", "", "bob", "globex bob one")
	send(globexToken, "explorer-globex-2", "sess-bob", "", "bob", "globex bob two")
	// The other organization's session that happens to share the child's
	// ID: it is nobody's child.
	send(globexToken, "explorer-globex-child", "run-42-child", "", "", "unrelated")
	traces := map[string]string{}
	for _, id := range []string{"explorer-acme-1", "explorer-acme-2", "explorer-acme-3", "explorer-acme-child", "explorer-acme-ann", "explorer-acme-nosession", "explorer-globex-1", "explorer-globex-2", "explorer-globex-child"} {
		l.waitFor("the spans of "+id, func() bool {
			var err error
			traces[id], _, _, err = l.s.traceOfRequest(t.Context(), id, nil)
			return err == nil
		})
	}
	score := func(token, body string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/scores", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		l.s.awaitAfterResponse(context.Background())
		if w.Code != 201 {
			t.Fatal("score", w.Code, w.Body.String())
		}
	}
	// One result on the session itself and one failed result on a trace
	// of it; the other organization's session of the same ID gets a pass.
	score(testToken, `{"name":"helpfulness","metric_type":"score","value":4,"session_id":"sess-bob"}`)
	score(testToken, `{"name":"quality","metric_type":"score","value":0.1,"assessment":"fail","request_id":"explorer-acme-2"}`)
	score(globexToken, `{"name":"helpfulness","metric_type":"score","value":5,"session_id":"sess-bob"}`)
	score(globexToken, `{"name":"quality","metric_type":"score","value":0.9,"assessment":"pass","request_id":"explorer-globex-1"}`)

	list := func(cookie, path string) (int, sessionListPage, string) {
		t.Helper()
		got := adminGet(l.s, path, cookie)
		var p sessionListPage
		_ = json.Unmarshal(got.Body.Bytes(), &p)
		return got.Code, p, got.Body.String()
	}
	sessionsQ := func(query string) string {
		return "/api/v1/admin/sessions?totals=true&q=" + url.QueryEscape(query)
	}
	// The global admin: both organizations' sess-bob, each its own row.
	l.waitFor("the sessions", func() bool {
		_, p, _ := list(l.admin, sessionsQ(""))
		return len(p.Data) == 5
	})
	_, all, raw := list(l.admin, sessionsQ(""))
	if all.Totals == nil || all.Totals.Rows != 5 || all.Totals.Traces != 8 {
		t.Fatal("admin totals", raw)
	}
	byTeam := map[string]int{}
	for _, d := range all.Data {
		if d.SessionID == "sess-bob" {
			byTeam[d.TeamID] = d.Traces
		}
		if d.SessionID == "run-42-child" && d.TeamID == l.acmeTeam && (d.Parent != "sess-bob" || len(d.Agents) != 1 || d.Agents[0] != "researcher") {
			t.Fatal("the child session's parent", raw)
		}
	}
	if byTeam[l.acmeTeam] != 3 || byTeam[l.globTeam] != 2 {
		t.Fatal("sess-bob per team", byTeam, raw)
	}

	// --- Two organizations: each reader lists only its own, on every read. ---
	for _, tc := range []struct {
		name, cookie, team, other string
		want                      int
	}{
		{"acme team admin", l.acmeUser, l.acmeTeam, l.globTeam, 3},
		{"acme organization admin", l.orgAdmin, l.acmeTeam, l.globTeam, 3},
		{"globex team admin", l.globexUser, l.globTeam, l.acmeTeam, 2},
	} {
		code, p, raw := list(tc.cookie, sessionsQ(""))
		if code != 200 || len(p.Data) != tc.want || p.Totals == nil || p.Totals.Rows != int64(tc.want) || strings.Contains(raw, tc.other) {
			t.Fatal(tc.name, "sessions", code, raw)
		}
		if _, p, raw := list(tc.cookie, sessionsQ("team:"+tc.other)); len(p.Data) != 0 {
			t.Fatal(tc.name, "reads the other organization's team", raw)
		}
		// The page of sess-bob is the reader's own team's.
		got := adminGet(l.s, "/api/v1/admin/sessions/sess-bob/overview", tc.cookie)
		var ov struct {
			Sessions []struct {
				TeamID string `json:"team_id"`
				Traces int    `json:"traces"`
			} `json:"sessions"`
			Children []struct {
				SessionID string `json:"session_id"`
			} `json:"children"`
			Evaluations []struct {
				Name  string   `json:"name"`
				Value *float64 `json:"value"`
			} `json:"evaluations"`
			TraceEvaluations rowEvaluations `json:"trace_evaluations"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &ov)
		if got.Code != 200 || len(ov.Sessions) != 1 || ov.Sessions[0].TeamID != tc.team || strings.Contains(got.Body.String(), tc.other) {
			t.Fatal(tc.name, "overview", got.Code, got.Body.String())
		}
		if tc.team == l.acmeTeam {
			if len(ov.Children) != 1 || ov.Children[0].SessionID != "run-42-child" || len(ov.Evaluations) != 1 || *ov.Evaluations[0].Value != 4 || ov.TraceEvaluations.Failed != 1 {
				t.Fatal(tc.name, "overview figures", got.Body.String())
			}
		} else if len(ov.Children) != 0 || len(ov.Evaluations) != 1 || *ov.Evaluations[0].Value != 5 || ov.TraceEvaluations.Failed != 0 {
			t.Fatal(tc.name, "overview figures", got.Body.String())
		}
		// Naming the other team reads nothing.
		if got := adminGet(l.s, "/api/v1/admin/sessions/sess-bob/overview?team="+tc.other, tc.cookie); got.Code != 404 {
			t.Fatal(tc.name, "overview of the other team", got.Code, got.Body.String())
		}
		if got := adminGet(l.s, "/api/v1/admin/sessions/sess-bob/transcript?team="+tc.other, tc.cookie); got.Code != 404 {
			t.Fatal(tc.name, "transcript of the other team", got.Code, got.Body.String())
		}
	}

	// The gateway administrator reads both teams: the children are still
	// the sessions started from this one in its own team.
	got := adminGet(l.s, "/api/v1/admin/sessions/sess-bob/overview", l.admin)
	var adminView struct {
		Sessions []struct{ TeamID string } `json:"sessions"`
		Children []struct {
			TeamID    string `json:"team_id"`
			SessionID string `json:"session_id"`
		} `json:"children"`
	}
	_ = json.Unmarshal(got.Body.Bytes(), &adminView)
	if got.Code != 200 || len(adminView.Sessions) != 2 || len(adminView.Children) != 1 || adminView.Children[0].TeamID != l.acmeTeam {
		t.Fatal("admin overview", got.Code, got.Body.String())
	}

	// --- The sessions scope of the query language. ---
	if _, p, raw := list(l.admin, sessionsQ("session.traces>=3 session.failed_evaluations>=1")); len(p.Data) != 1 || p.Data[0].TeamID != l.acmeTeam || p.Data[0].SessionID != "sess-bob" {
		t.Fatal("sessions query", raw)
	}
	if _, p, raw := list(l.admin, sessionsQ("evaluation.helpfulness.value>=5")); len(p.Data) != 1 || p.Data[0].TeamID != l.globTeam {
		t.Fatal("sessions evaluation term", raw)
	}
	if _, p, raw := list(l.admin, sessionsQ("parent_session:sess-bob")); len(p.Data) != 1 || p.Data[0].SessionID != "run-42-child" || p.Data[0].TeamID != l.acmeTeam {
		t.Fatal("parent_session term", raw)
	}
	if _, p, raw := list(l.admin, sessionsQ("agent:researcher")); len(p.Data) != 1 || p.Data[0].SessionID != "run-42-child" || p.Data[0].TeamID != l.acmeTeam {
		t.Fatal("agent term", raw)
	}
	if _, p, raw := list(l.admin, sessionsQ("end_user:ann")); len(p.Data) != 1 || p.Data[0].SessionID != "sess-ann" {
		t.Fatal("end_user term", raw)
	}
	if code, _, raw := list(l.admin, sessionsQ(`"free text"`)); code != 400 {
		t.Fatal("text search in the sessions scope", code, raw)
	}
	// The list rows: the session's own results as columns, the badge.
	_, acme, raw := list(l.acmeUser, sessionsQ("session:sess-bob"))
	if len(acme.Data) != 1 || len(acme.SessionEvaluators) != 1 || acme.SessionEvaluators[0] != "helpfulness" || len(acme.Data[0].Scores) != 1 || *acme.Data[0].Scores[0].Mean != 4 || acme.Data[0].Evaluations == nil || acme.Data[0].Evaluations.Failed != 1 || acme.Data[0].Requests != 3 || acme.Data[0].EndUser != "bob" {
		t.Fatal("acme sess-bob row", raw)
	}
	// Cursor pages.
	_, first, raw := list(l.admin, "/api/v1/admin/sessions?limit=2")
	if !first.HasMore || len(first.Data) != 2 {
		t.Fatal("first page", raw)
	}
	_, second, raw := list(l.admin, "/api/v1/admin/sessions?limit=2&cursor="+url.QueryEscape(first.NextCursor))
	if len(second.Data) != 2 || second.Data[0].SessionID+second.Data[0].TeamID == first.Data[1].SessionID+first.Data[1].TeamID {
		t.Fatal("second page", raw)
	}

	// --- The transcript: one turn per trace, the user's message and the
	// answer for a reader of the sent view, the order they happened. ---
	got = adminGet(l.s, "/api/v1/admin/sessions/sess-bob/transcript?team="+l.acmeTeam, l.admin)
	var tr struct {
		Traces       int  `json:"traces"`
		ContentShown bool `json:"content_shown"`
		Turns        []struct {
			RootRequestID string          `json:"root_request_id"`
			Evaluations   *rowEvaluations `json:"evaluations"`
			Content       *rowContent     `json:"content"`
		} `json:"turns"`
	}
	_ = json.Unmarshal(got.Body.Bytes(), &tr)
	if got.Code != 200 || tr.Traces != 3 || len(tr.Turns) != 3 || !tr.ContentShown {
		t.Fatal("transcript", got.Code, got.Body.String())
	}
	for i, want := range []string{"first question of bob", "second question of bob", "third question of bob"} {
		turn := tr.Turns[i]
		if turn.RootRequestID != "explorer-acme-"+string(rune('1'+i)) || turn.Content == nil || turn.Content.State != "shown" || turn.Content.Input != want || turn.Content.Output == "" {
			t.Fatal("turn", i, got.Body.String())
		}
	}
	if tr.Turns[1].Evaluations == nil || tr.Turns[1].Evaluations.Failed != 1 {
		t.Fatal("the failed badge on turn 2", got.Body.String())
	}
	// Several teams hold the ID: the transcript asks which.
	if got := adminGet(l.s, "/api/v1/admin/sessions/sess-bob/transcript", l.admin); got.Code != 409 {
		t.Fatal("transcript without a team", got.Code)
	}
	// The globex session was not captured: its turns say so.
	got = adminGet(l.s, "/api/v1/admin/sessions/sess-bob/transcript?team="+l.globTeam, l.globexUser)
	if got.Code != 200 || strings.Contains(got.Body.String(), `"state":"shown"`) || strings.Contains(got.Body.String(), "globex bob") {
		t.Fatal("globex transcript", got.Code, got.Body.String())
	}
	// Pages of turns: the newest first, the earlier ones by cursor.
	got = adminGet(l.s, "/api/v1/admin/sessions/sess-bob/transcript?team="+l.acmeTeam+"&limit=2&content=false", l.admin)
	var page struct {
		HasMore    bool   `json:"has_more"`
		NextCursor string `json:"next_cursor"`
		Turns      []struct {
			RootRequestID string `json:"root_request_id"`
		} `json:"turns"`
	}
	_ = json.Unmarshal(got.Body.Bytes(), &page)
	if !page.HasMore || len(page.Turns) != 2 || page.Turns[0].RootRequestID != "explorer-acme-2" || page.Turns[1].RootRequestID != "explorer-acme-3" || strings.Contains(got.Body.String(), `"content"`) {
		t.Fatal("transcript page", got.Body.String())
	}
	got = adminGet(l.s, "/api/v1/admin/sessions/sess-bob/transcript?team="+l.acmeTeam+"&limit=2&content=false&cursor="+url.QueryEscape(page.NextCursor), l.admin)
	if !strings.Contains(got.Body.String(), "explorer-acme-1") || strings.Contains(got.Body.String(), "explorer-acme-3") {
		t.Fatal("earlier turns", got.Body.String())
	}

	// --- End users: per team, summed from the traces of the range. ---
	users := func(cookie, path string) (int, endUserListPage, string) {
		t.Helper()
		got := adminGet(l.s, path, cookie)
		var p endUserListPage
		_ = json.Unmarshal(got.Body.Bytes(), &p)
		return got.Code, p, got.Body.String()
	}
	_, everyone, raw := users(l.admin, "/api/v1/admin/end-users?totals=true")
	if len(everyone.Data) != 3 || everyone.Totals == nil || everyone.Totals.Rows != 3 || everyone.Totals.Traces != 8 {
		t.Fatal("admin end users", raw)
	}
	for _, tc := range []struct {
		name, cookie, other string
		want                int
	}{
		{"acme team admin", l.acmeUser, l.globTeam, 2},
		{"acme organization admin", l.orgAdmin, l.globTeam, 2},
		{"globex team admin", l.globexUser, l.acmeTeam, 1},
	} {
		code, p, raw := users(tc.cookie, "/api/v1/admin/end-users")
		if code != 200 || len(p.Data) != tc.want || strings.Contains(raw, tc.other) {
			t.Fatal(tc.name, "end users", code, raw)
		}
		code, p, raw = users(tc.cookie, "/api/v1/admin/end-users/bob?team="+tc.other)
		if code != 200 || len(p.Data) != 0 {
			t.Fatal(tc.name, "bob of the other team", code, raw)
		}
	}
	code, bob, raw := users(l.acmeUser, "/api/v1/admin/end-users/bob")
	if code != 200 || len(bob.Data) != 1 || !bob.Data[0].Declared || bob.Data[0].Traces != 4 || bob.Data[0].Sessions != 2 || bob.Data[0].Requests != 4 || bob.Data[0].Evaluations == nil || bob.Data[0].Evaluations.Failed != 1 || bob.Totals == nil || bob.Totals.Traces != 4 {
		t.Fatal("acme bob", code, raw)
	}
	if _, p, raw := users(l.admin, "/api/v1/admin/end-users?q="+url.QueryEscape("user.sessions>=2")); len(p.Data) != 1 || p.Data[0].EndUser != "bob" || p.Data[0].TeamID != l.acmeTeam {
		t.Fatal("users query", raw)
	}
	if _, p, raw := users(l.admin, "/api/v1/admin/end-users?q="+url.QueryEscape("user.failed_evaluations>=1")); len(p.Data) != 1 || p.Data[0].EndUser != "bob" || p.Data[0].TeamID != l.acmeTeam {
		t.Fatal("users evaluation term", raw)
	}
	// The end user's results, for the page's Evaluations tab.
	// With the results recorded on the end user's sessions, each
	// organization's own.
	score(testToken, `{"name":"helpfulness","metric_type":"score","value":3,"session_id":"sess-ann"}`)
	for _, tc := range []struct {
		cookie, user string
		want, not    []string
	}{
		{l.globexUser, "bob", []string{`"value":0.9`, `"value":5`}, []string{`"value":0.1`, `"value":4`, `"value":3`}},
		{l.acmeUser, "bob", []string{`"value":0.1`, `"value":4`}, []string{`"value":0.9`, `"value":5`, `"value":3`}},
		{l.acmeUser, "ann", []string{`"value":3`}, []string{`"value":4`, `"value":5`, `"value":0.1`}},
		{l.orgAdmin, "bob", []string{`"value":4`}, []string{`"value":5`}},
	} {
		got := adminGet(l.s, "/api/v1/admin/evaluations?end_user="+tc.user, tc.cookie)
		for _, w := range tc.want {
			if got.Code != 200 || !strings.Contains(got.Body.String(), w) {
				t.Fatal(tc.user, "results lack", w, got.Code, got.Body.String())
			}
		}
		for _, n := range tc.not {
			if strings.Contains(got.Body.String(), n) {
				t.Fatal(tc.user, "results hold", n, got.Body.String())
			}
		}
	}

	// --- Erasure: an erased end user is in no list and on no session. ---
	// A second end user joins ann's session afterwards: when ann is erased
	// the session keeps no end user on both engines and its result does
	// not pass to zed.
	send(testToken, "explorer-acme-zed", "sess-ann", "", "zed", "zed joins")
	l.waitFor("zed's trace", func() bool {
		_, _, _, err := l.s.traceOfRequest(t.Context(), "explorer-acme-zed", nil)
		return err == nil
	})
	l.waitFor("zed listed", func() bool { _, p, _ := users(l.acmeUser, "/api/v1/admin/end-users"); return len(p.Data) == 3 })
	// An end user's sessions are the sessions they own on both engines:
	// zed wrote to ann's session, which stays ann's.
	if _, p, raw := users(l.acmeUser, "/api/v1/admin/end-users/zed"); len(p.Data) != 1 || p.Data[0].Sessions != 0 {
		t.Fatal("zed's sessions", raw)
	}
	code, job := 0, map[string]any{}
	resp := adminProviderRequest(l.s, "POST", "/api/v1/admin/end-user-deletions", l.admin, l.csrf, `{"team":"`+l.acmeTeam+`","end_user":"ann","confirm":true}`)
	code = resp.Code
	_ = json.Unmarshal(resp.Body.Bytes(), &job)
	if code != 201 {
		t.Fatal("erase ann", code, resp.Body.String())
	}
	l.waitFor("the erasure of ann", func() bool {
		out, _, err := l.s.store.ProcessEndUserDeletion(context.Background(), job["id"].(string), 1000, 0)
		if err == nil && (out.State == "settling" || out.State == "waiting_receipts") {
			// The settling period, passed (and the test's open receipts
			// left behind): every event is already erased.
			_, err = l.sql.Exec(context.Background(), `UPDATE gateway_end_user_deletions SET cutoff=cutoff-interval '1 hour' WHERE id=$1`, out.ID)
		}
		return err == nil && out.State == "completed"
	})
	if analyticsStore {
		l.s.applyEngineErasures(context.Background())
	}
	l.waitFor("ann gone from the end users", func() bool {
		_, p, raw := users(l.acmeUser, "/api/v1/admin/end-users")
		return len(p.Data) == 2 && !strings.Contains(raw, `"ann"`)
	})
	if _, p, raw := list(l.acmeUser, sessionsQ("session:sess-ann")); len(p.Data) != 1 || p.Data[0].EndUser != "" {
		t.Fatal("the erased end user on a session", raw)
	}
	if got := adminGet(l.s, "/api/v1/admin/evaluations?end_user=ann", l.acmeUser); got.Code != 200 || strings.Contains(got.Body.String(), `"value":3`) {
		t.Fatal("the erased end user still owns the session's result", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, "/api/v1/admin/evaluations?end_user=zed", l.acmeUser); got.Code != 200 || strings.Contains(got.Body.String(), `"value":3`) {
		t.Fatal("the erased end user's session passed to the next end user", got.Code, got.Body.String())
	}

	// --- Close: a client ends the idle wait of its own session's runs. ---
	closeAs := func(token, id string) (int, string) {
		r := httptest.NewRequest("POST", "/v1/sessions/"+id+"/close", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		l.s.awaitAfterResponse(context.Background())
		return w.Code, w.Body.String()
	}
	if code, body := closeAs(testToken, "sess-bob"); code != 404 {
		t.Fatal("close without evaluators", code, body)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[evaltypes.EvaluatorsFlag] = true })
	var evaluator string
	if err := l.sql.QueryRow(context.Background(), `INSERT INTO gateway_eval_jobs(evaluator_id,evaluator_version,team_id,scope,target,session_id,request_id,kind,next_at,idle_seconds,status)
SELECT 'ev-session',1,$1,'session','sess-bob','sess-bob','','live',now()+interval '1 hour',3600,'pending' RETURNING evaluator_id`, l.acmeTeam).Scan(&evaluator); err != nil {
		t.Skip("no evaluator job table to seed:", err)
	}
	if code, body := closeAs(globexToken, "sess-bob"); code != 200 || !strings.Contains(body, `"runs_due":0`) {
		t.Fatal("another team's key moves nothing", code, body)
	}
	if code, body := closeAs(testToken, "sess-bob"); code != 200 || !strings.Contains(body, `"runs_due":1`) {
		t.Fatal("close", code, body)
	}
	var due bool
	if err := l.sql.QueryRow(context.Background(), `SELECT next_at<=now() FROM gateway_eval_jobs WHERE evaluator_id='ev-session'`).Scan(&due); err != nil || !due {
		t.Fatal("the run is due", due, err)
	}

	// --- A team that moves keeps its former organization's sessions apart. ---
	movable, movableToken := l.team("Movable", l.globex), "gw_movable_token_with_enough_entropy_"+corekit.RandomHex(8)
	hash := sha256.Sum256([]byte(movableToken))
	editLiveConfig(l.s, func(c *config.Config) {
		c.Keys = append(c.Keys, config.Key{ID: "movable", Principal: "movable-app", Kind: "service_account", Team: movable, SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}})
	})
	send(movableToken, "explorer-move-1", "sess-move", "", "", "before the move")
	l.waitFor("the movable team's session", func() bool {
		_, p, _ := list(l.admin, sessionsQ("session:sess-move"))
		return len(p.Data) == 1
	})
	if got := l.asAdmin("PUT", "/api/admin/teams/"+movable+"/organization", `{"organization_id":"`+l.acme+`","version":`+l.teamVersion(movable)+`}`); got.Code != 200 {
		t.Fatal("move", got.Code, got.Body.String())
	}
	if _, p, raw := list(l.orgAdmin, sessionsQ("session:sess-move")); len(p.Data) != 0 {
		t.Fatal("the new organization reads the session the team recorded under the former one", raw)
	}
	send(movableToken, "explorer-move-2", "sess-move", "", "", "after the move")
	l.waitFor("the moved team's session", func() bool {
		_, p, _ := list(l.orgAdmin, sessionsQ("session:sess-move"))
		return len(p.Data) == 1
	})
	if _, p, raw := list(l.orgAdmin, sessionsQ("session:sess-move")); p.Data[0].Traces != 1 {
		t.Fatal("the new organization reads only what the team recorded under it", raw)
	}
	// One session per team, organization and ID on both engines:
	// the gateway administrator reads both parts, each with
	// its own trace, and the former organization's administrator keeps its
	// own part.
	if _, p, raw := list(l.admin, sessionsQ("session:sess-move")); len(p.Data) != 2 || p.Data[0].Traces != 1 || p.Data[1].Traces != 1 {
		t.Fatal("the gateway administrator's view of the moved session", raw)
	}
	_, formerSecret := l.user(`{"name":"Globex admin","role":"org_admin","organization_id":"` + l.globex + `"}`)
	former, _ := l.login(formerSecret)
	if _, p, raw := list(former, sessionsQ("session:sess-move")); len(p.Data) != 1 || p.Data[0].Traces != 1 {
		t.Fatal("the former organization keeps its part of the session", raw)
	}
	// The transcript of a session two organizations hold asks which, and
	// each part holds only its own turn.
	if got := adminGet(l.s, "/api/v1/admin/sessions/sess-move/transcript?team="+movable, l.admin); got.Code != 409 || !strings.Contains(got.Body.String(), "organization_required") {
		t.Fatal("transcript of both parts", got.Code, got.Body.String())
	}
	for org, want := range map[string]string{l.acme: "explorer-move-2", l.globex: "explorer-move-1"} {
		got := adminGet(l.s, "/api/v1/admin/sessions/sess-move/transcript?team="+movable+"&organization="+org, l.admin)
		if got.Code != 200 || !strings.Contains(got.Body.String(), want) || strings.Count(got.Body.String(), `"root_request_id"`) != 1 {
			t.Fatal("transcript of one part", org, got.Code, got.Body.String())
		}
	}
	if got := adminGet(l.s, "/api/v1/admin/sessions/sess-move/transcript?team="+movable, former); got.Code != 200 || !strings.Contains(got.Body.String(), "explorer-move-1") || strings.Contains(got.Body.String(), "explorer-move-2") {
		t.Fatal("the former organization's transcript", got.Code, got.Body.String())
	}

	// --- Thumbs are offered only where the session may record a result
	// on the turn's team (third part). ---
	annotate := func(cookie string) []bool {
		t.Helper()
		got := adminGet(l.s, "/api/v1/admin/sessions/sess-bob/transcript?team="+l.acmeTeam+"&content=false", cookie)
		var tr struct {
			Turns []struct {
				CanAnnotate bool `json:"can_annotate"`
			} `json:"turns"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &tr)
		if got.Code != 200 || len(tr.Turns) == 0 {
			t.Fatal("transcript for can_annotate", got.Code, got.Body.String())
		}
		out := []bool{}
		for _, turn := range tr.Turns {
			out = append(out, turn.CanAnnotate)
		}
		return out
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[evaltypes.EvaluationResultsFlag] = true })
	for _, v := range annotate(l.admin) {
		if !v {
			t.Fatal("the administrator may annotate every turn")
		}
	}
	_, readerSecret := l.user(`{"name":"Acme reader","role":"team_viewer","team_ids":["` + l.acmeTeam + `"],"organization_id":"` + l.acme + `"}`)
	reader, _ := l.login(readerSecret)
	for _, v := range annotate(reader) {
		if v {
			t.Fatal("a reader without evals:manage is offered thumbs")
		}
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[evaltypes.EvaluationResultsFlag] = false })
	for _, v := range annotate(l.admin) {
		if v {
			t.Fatal("thumbs offered with evaluation_results off")
		}
	}

	// --- A turn whose answer only calls tools shows the calls (final
	// pass), not an empty answer. ---
	send(testToken, "explorer-acme-tools", "sess-tools", "", "", "please call the order tool")
	l.waitFor("the tool turn", func() bool {
		_, _, _, err := l.s.traceOfRequest(t.Context(), "explorer-acme-tools", nil)
		return err == nil
	})
	got = adminGet(l.s, "/api/v1/admin/sessions/sess-tools/transcript?team="+l.acmeTeam, l.admin)
	var tools struct {
		Turns []struct {
			Content *rowContent `json:"content"`
		} `json:"turns"`
	}
	_ = json.Unmarshal(got.Body.Bytes(), &tools)
	if got.Code != 200 || len(tools.Turns) != 1 || tools.Turns[0].Content == nil || tools.Turns[0].Content.Output != `tool call: lookup_order({"id":"42"})` {
		t.Fatal("tool-call turn", got.Code, got.Body.String())
	}
}
