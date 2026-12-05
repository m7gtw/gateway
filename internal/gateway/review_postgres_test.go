package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Over real requests, on both span engines and with two
// organizations: several reviewers on one item under their own locks, the
// final value and the disagreement, traces and spans as items, item
// assignment, skip, drafts, a reviewer's own list, export, calibration
// equal to the agreement endpoint on the same data, automations that fill
// a queue and a dataset within their caps and only forward, the review
// permissions, and what another organization never sees.

func TestReviewV2Postgres(t *testing.T) { runReviewV2(t, false) }

func TestReviewV2PostgresClickHouse(t *testing.T) { runReviewV2(t, true) }

type reviewItemOut struct {
	Item         *store.QueueItem `json:"item"`
	Content      map[string]any   `json:"content"`
	Trace        map[string]any   `json:"trace"`
	Draft        []store.ReviewAnswer
	Progress     *store.QueueProgress `json:"progress"`
	ScoreConfigs []map[string]any     `json:"score_configs"`
}

func runReviewV2(t *testing.T, analyticsStore bool) {
	l := newLadderLab(t, analyticsStore)
	editLiveConfig(l.s, func(c *config.Config) {
		for i := range c.Keys {
			c.Keys[i].Scopes = append(c.Keys[i].Scopes, "scores:write")
		}
		for _, f := range []string{traceExplorerFlag, corekit.TraceQueryFlag, evaltypes.ReviewMultiFlag, evaltypes.ReviewAutomationsFlag} {
			c.Features[f] = true
		}
	})
	l.flags(true)
	for _, team := range []string{l.acmeTeam, l.globTeam} {
		if got := l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+team, `{"purposes":["audit","evaluation"],"max_bytes":4096}`); got.Code != 200 {
			t.Fatal("policy", got.Code, got.Body.String())
		}
	}
	csrfOf := func(cookie string) string {
		if cookie == l.admin {
			return l.csrf
		}
		return strings.Split(cookie, ".")[2]
	}
	call := func(cookie, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		if method == "GET" {
			return adminGet(l.s, path, cookie)
		}
		return adminProviderRequest(l.s, method, path, cookie, csrfOf(cookie), body)
	}
	must := func(got *httptest.ResponseRecorder, code int, what string) *httptest.ResponseRecorder {
		t.Helper()
		if got.Code != code {
			t.Fatalf("%s: %d %s", what, got.Code, got.Body.String())
		}
		return got
	}
	chat := func(token, id string) {
		t.Helper()
		// Each request is its own trace (the lab's sender shares one).
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"question `+id+`"}]}`))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", id)
		got := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(got, r)
		if got.Code != 200 {
			t.Fatal(id, got.Code, got.Body.String())
		}
	}
	traceOf := func(id string) (string, string) {
		t.Helper()
		var trace, span string
		l.waitFor("the spans of "+id, func() bool {
			var err error
			trace, span, _, err = evalsHost(l.s).TraceOfRequest(t.Context(), id, nil)
			return err == nil
		})
		return trace, span
	}
	score := func(token, body string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/scores", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		if w.Code != 201 {
			t.Fatal("score", w.Code, w.Body.String())
		}
	}
	for _, id := range []string{"rv-a1", "rv-a2", "rv-a3", "rv-a4"} {
		chat(testToken, id)
	}
	chat(globexToken, "rv-g1")
	for _, id := range []string{"rv-a1", "rv-a2", "rv-a3", "rv-a4"} {
		traceOf(id)
		l.captureID(l.acmeTeam, id)
	}
	traceG, _ := traceOf("rv-g1")
	l.captureID(l.globTeam, "rv-g1")
	trace2, _ := traceOf("rv-a2")
	trace3, span3 := traceOf("rv-a3")

	for _, body := range []string{
		`{"team_id":"` + l.acmeTeam + `","name":"helpful","data_type":"boolean"}`,
		`{"team_id":"` + l.acmeTeam + `","name":"grade","data_type":"numeric","min":1,"max":5}`,
		`{"team_id":"` + l.acmeTeam + `","name":"tone","data_type":"categorical","categories":["bad","good"]}`,
		`{"team_id":"` + l.acmeTeam + `","name":"rating","data_type":"numeric","min":0,"max":1}`,
		`{"team_id":"` + l.globTeam + `","name":"helpful","data_type":"boolean"}`,
	} {
		must(l.asAdmin("POST", "/api/v1/admin/evals/score-configs", body), 201, "score config")
	}
	alice, aliceC := namedConsoleUser(t, l.s, l.admin, l.csrf, "team_admin", l.acmeTeam)
	bob, bobC := namedConsoleUser(t, l.s, l.admin, l.csrf, "team_admin", l.acmeTeam)
	_, carolC := namedConsoleUser(t, l.s, l.admin, l.csrf, "team_admin", l.acmeTeam)
	dave, daveC := namedConsoleUser(t, l.s, l.admin, l.csrf, "user", l.acmeTeam)
	erin, erinC := namedConsoleUser(t, l.s, l.admin, l.csrf, "user", l.acmeTeam)
	_, viewerC := namedConsoleUser(t, l.s, l.admin, l.csrf, "team_viewer", l.acmeTeam)
	gina := l.globexUser

	// The console of a team role is told the review flags are on.
	for _, cookie := range []string{aliceC, daveC} {
		if body := call(cookie, "GET", "/api/v1/admin/config", "").Body.String(); !strings.Contains(body, `"review_multi_annotator":true`) || !strings.Contains(body, `"review_automations":true`) {
			t.Fatal("a team role's console does not see the review flags")
		}
	}

	// --- queue settings ---
	if g := call(aliceC, "POST", "/api/v1/admin/evals/queues", `{"team_id":"`+l.acmeTeam+`","name":"bad","score_names":["helpful"],"annotators_per_item":11}`); g.Code != 400 {
		t.Fatal("11 annotators accepted", g.Code)
	}
	if g := call(aliceC, "POST", "/api/v1/admin/evals/queues", `{"team_id":"`+l.acmeTeam+`","name":"bad","score_names":["helpful"],"required_names":["grade"]}`); g.Code != 400 {
		t.Fatal("a required field outside the form accepted", g.Code)
	}
	if g := call(daveC, "POST", "/api/v1/admin/evals/queues", `{"team_id":"`+l.acmeTeam+`","name":"member","score_names":["helpful"]}`); g.Code != 403 {
		t.Fatal("a member created a queue", g.Code, g.Body.String())
	}
	var q store.AnnotationQueue
	created := must(call(aliceC, "POST", "/api/v1/admin/evals/queues", `{"team_id":"`+l.acmeTeam+`","name":"pairs","instructions":"Read the whole trace.","score_names":["helpful","grade","tone"],"required_names":["helpful"],"annotators_per_item":2,"lock_timeout_seconds":120}`), 201, "queue")
	json.Unmarshal(created.Body.Bytes(), &q)
	if q.AnnotatorsPerItem != 2 || q.LockTimeoutSeconds != 120 || q.Scope != "any" || !q.CommentsEnabled || q.Instructions == "" || len(q.RequiredNames) != 1 {
		t.Fatal("queue settings", created.Body.String())
	}
	items := "/api/v1/admin/evals/queues/" + q.ID
	must(call(aliceC, "POST", items+"/items", `{"targets":[{"type":"request","id":"rv-a1"},{"type":"trace","id":"`+trace2+`"},{"type":"span","id":"`+trace3+`/`+span3+`"}]}`), 200, "add items")
	// Another team's trace, a span that is not one, and another
	// organization's reader.
	if g := call(aliceC, "POST", items+"/items", `{"targets":[{"type":"trace","id":"`+traceG+`"}]}`); g.Code != 400 {
		t.Fatal("another organization's trace queued", g.Code, g.Body.String())
	}
	if g := call(aliceC, "POST", items+"/items", `{"targets":[{"type":"span","id":"`+trace3+`"}]}`); g.Code != 400 {
		t.Fatal("a span without its span ID queued", g.Code)
	}
	for _, path := range []string{items + "/items", items + "/export"} {
		if g := call(gina, "GET", path, ""); g.Code != 404 {
			t.Fatal("another organization read "+path, g.Code, g.Body.String())
		}
	}
	for _, path := range []string{"/next", "/open", "/skip", "/draft", "/complete", "/assign", "/final"} {
		if g := call(gina, "POST", items+path, `{"target_type":"request","target_id":"rv-a1"}`); g.Code != 404 {
			t.Fatal("another organization reached "+path, g.Code, g.Body.String())
		}
	}
	var ginaQueues struct {
		Data []store.AnnotationQueue `json:"data"`
	}
	json.Unmarshal(call(gina, "GET", "/api/v1/admin/evals/queues", "").Body.Bytes(), &ginaQueues)
	if len(ginaQueues.Data) != 0 {
		t.Fatal("another organization lists the queue", ginaQueues.Data)
	}

	// --- two reviewers, each under their own lock ---
	next := func(cookie string) reviewItemOut {
		t.Helper()
		var out reviewItemOut
		got := must(call(cookie, "POST", items+"/next", ``), 200, "next")
		if err := json.Unmarshal(got.Body.Bytes(), &out); err != nil {
			t.Fatal(err, got.Body.String())
		}
		return out
	}
	a1 := next(aliceC)
	if a1.Item == nil || a1.Item.TargetID != "rv-a1" || a1.Trace["trace_id"] == "" || a1.Trace["trace_id"] == nil || a1.Progress == nil || a1.Progress.Remaining != 3 {
		t.Fatalf("alice's first item %+v", a1)
	}
	if out, _ := a1.Content["output"].(string); out == "" {
		t.Fatal("a team administrator reads the captured answer", a1.Content)
	}
	b1 := next(bobC)
	if b1.Item == nil || b1.Item.TargetID != "rv-a1" {
		t.Fatalf("the second seat of the item goes to bob: %+v", b1.Item)
	}
	c1 := next(carolC)
	if c1.Item == nil || c1.Item.TargetType != "trace" || c1.Trace["trace_id"] != trace2 {
		t.Fatalf("carol passes over the item whose seats are taken: %+v", c1)
	}
	if g := call(carolC, "POST", items+"/open", `{"target_type":"request","target_id":"rv-a1"}`); g.Code != 409 || !strings.Contains(g.Body.String(), "item_locked") {
		t.Fatal("a third reviewer took a full item", g.Code, g.Body.String())
	}
	// A required field, a field outside the form, then two reviews.
	if g := call(aliceC, "POST", items+"/complete", `{"target_type":"request","target_id":"rv-a1","scores":[{"name":"grade","value":4}]}`); g.Code != 400 || !strings.Contains(g.Body.String(), "required_field") {
		t.Fatal("a review without its required field", g.Code, g.Body.String())
	}
	must(call(aliceC, "POST", items+"/draft", `{"target_type":"request","target_id":"rv-a1","answers":[{"name":"grade","value":4}]}`), 204, "draft")
	// A draft is its reviewer's alone: another reader of every reviewer's
	// values, and the export, see that alice is reviewing, not what.
	var drafted struct {
		Data []store.QueueItem `json:"data"`
	}
	json.Unmarshal(must(call(bobC, "GET", items+"/items?status=pending", ""), 200, "items").Body.Bytes(), &drafted)
	for _, it := range drafted.Data {
		for _, rv := range it.Reviews {
			if rv.Reviewer == alice && len(rv.Answers) != 0 {
				t.Fatalf("another reviewer read alice's draft: %+v", rv)
			}
		}
	}
	if export := must(call(bobC, "GET", items+"/export?format=csv", ""), 200, "export").Body.String(); strings.Contains(export, ","+alice+",in_progress,,grade,") {
		t.Fatal("the export holds a draft", export)
	}
	if again := next(aliceC); again.Item == nil || again.Item.TargetID != "rv-a1" || len(again.Draft) != 1 || again.Draft[0].Value == nil || *again.Draft[0].Value != 4 {
		t.Fatalf("the draft comes back with the held item: %+v", again)
	}
	done := must(call(aliceC, "POST", items+"/complete", `{"target_type":"request","target_id":"rv-a1","scores":[{"name":"helpful","value":1},{"name":"grade","value":4,"comment":"clear"},{"name":"tone","string_value":"good"}]}`), 200, "alice completes")
	if !strings.Contains(done.Body.String(), `"item_status":"pending"`) {
		t.Fatal("one review of two completed the item", done.Body.String())
	}
	if g := call(aliceC, "POST", items+"/complete", `{"target_type":"request","target_id":"rv-a1","scores":[{"name":"helpful","value":0}]}`); g.Code != 409 {
		t.Fatal("a reviewer reviewed the item twice", g.Code, g.Body.String())
	}
	done = must(call(bobC, "POST", items+"/complete", `{"target_type":"request","target_id":"rv-a1","scores":[{"name":"helpful","value":0},{"name":"grade","value":2},{"name":"tone","string_value":"bad"}]}`), 200, "bob completes")
	if !strings.Contains(done.Body.String(), `"item_status":"completed"`) || !strings.Contains(done.Body.String(), `"disagreement":true`) || !strings.Contains(done.Body.String(), `"unresolved":true`) {
		t.Fatal("the second review", done.Body.String())
	}
	var listed struct {
		Data []store.QueueItem `json:"data"`
	}
	json.Unmarshal(must(call(aliceC, "GET", items+"/items?disagreement=true", ""), 200, "items").Body.Bytes(), &listed)
	if len(listed.Data) != 1 || len(listed.Data[0].Reviews) != 2 || len(listed.Data[0].Reviews[0].Answers) != 3 {
		t.Fatalf("the item with both reviews: %+v", listed.Data)
	}
	finals := listed.Data[0].Finals
	if finals["helpful"].State != "tie" || finals["helpful"].Value != nil || finals["tone"].State != "tie" || finals["grade"].State != "mean" || finals["grade"].Value == nil || *finals["grade"].Value != 3 || !finals["grade"].Disagreement {
		t.Fatalf("finals: %+v", finals)
	}
	// A member and a read-only member see who reviewed, never the values.
	for _, cookie := range []string{daveC, viewerC} {
		// A fresh value: decoding into the last one would keep its fields.
		listed.Data = nil
		json.Unmarshal(must(call(cookie, "GET", items+"/items?status=completed", ""), 200, "items").Body.Bytes(), &listed)
		if len(listed.Data) != 1 || len(listed.Data[0].Reviews) != 2 || len(listed.Data[0].Reviews[0].Answers) != 0 || listed.Data[0].Finals != nil {
			t.Fatalf("a member read the reviewers' values: %+v", listed.Data)
		}
	}
	// Every reviewer's value is a human result with its author; the mean
	// is the item's final result.
	results := call(l.admin, "GET", "/api/v1/admin/evals/scores?target_id=rv-a1&limit=50", "").Body.String()
	for _, want := range []string{`"created_by":"` + alice + `"`, `"created_by":"` + bob + `"`, `"role":"annotator"`, `"role":"final"`, `"id":"fin_`, `"queue_id":"` + q.ID + `"`} {
		if !strings.Contains(results, want) {
			t.Fatal("results of the item lack "+want, results)
		}
	}
	// Settling a tie takes reviews:calibrate.
	if g := call(daveC, "POST", items+"/final", `{"target_type":"request","target_id":"rv-a1","name":"helpful","value":1}`); g.Code != 403 {
		t.Fatal("a member settled a final value", g.Code, g.Body.String())
	}
	if g := call(aliceC, "POST", items+"/final", `{"target_type":"request","target_id":"rv-a1","name":"missing","value":1}`); g.Code != 400 {
		t.Fatal("a final value for a field outside the form", g.Code)
	}
	// The gateway-wide read-only role holds reviews:calibrate to read; it
	// settles nothing, here or in another team.
	_, readerSecret := l.user(`{"name":"Reader","role":"viewer"}`)
	reader, _ := l.login(readerSecret)
	if g := call(reader, "POST", items+"/final", `{"target_type":"request","target_id":"rv-a1","name":"helpful","value":0}`); g.Code != 403 && g.Code != 404 {
		t.Fatal("the read-only role settled a final value", g.Code, g.Body.String())
	}
	if g := call(reader, "GET", "/api/v1/admin/evals/calibration?team_id="+l.acmeTeam+"&label=helpful", ""); g.Code != 200 {
		t.Fatal("the read-only role reads the calibration", g.Code, g.Body.String())
	}
	must(call(aliceC, "POST", items+"/final", `{"target_type":"request","target_id":"rv-a1","name":"helpful","value":1}`), 200, "final helpful")
	settled := must(call(aliceC, "POST", items+"/final", `{"target_type":"request","target_id":"rv-a1","name":"tone","string_value":"good"}`), 200, "final tone")
	var after store.QueueItem
	json.Unmarshal(settled.Body.Bytes(), &after)
	if after.Unresolved || after.Finals["helpful"].State != "resolved" || after.Finals["helpful"].DecidedBy != alice || !after.Finals["helpful"].Disagreement {
		t.Fatalf("after settling: %+v", after)
	}
	var queues struct {
		Data []store.AnnotationQueue `json:"data"`
	}
	json.Unmarshal(call(aliceC, "GET", "/api/v1/admin/evals/queues", "").Body.Bytes(), &queues)
	if len(queues.Data) != 1 || queues.Data[0].Disagreements != 1 || queues.Data[0].Unresolved != 0 || queues.Data[0].Completed != 1 || queues.Data[0].Pending != 2 {
		t.Fatalf("queue counts: %+v", queues.Data)
	}

	// --- a trace and a span as items ---
	must(call(carolC, "POST", items+"/complete", `{"target_type":"trace","target_id":"`+trace2+`","scores":[{"name":"helpful","value":1},{"name":"grade","value":5}]}`), 200, "carol on the trace")
	opened := must(call(aliceC, "POST", items+"/open", `{"target_type":"trace","target_id":"`+trace2+`"}`), 200, "open")
	var o reviewItemOut
	json.Unmarshal(opened.Body.Bytes(), &o)
	if o.Item == nil || o.Trace["trace_id"] != trace2 || o.Content["trace_id"] != trace2 {
		t.Fatalf("an opened trace item: %s", opened.Body.String())
	}
	done = must(call(aliceC, "POST", items+"/complete", `{"target_type":"trace","target_id":"`+trace2+`","scores":[{"name":"helpful","value":1},{"name":"grade","value":5}]}`), 200, "alice on the trace")
	if !strings.Contains(done.Body.String(), `"disagreement":false`) || !strings.Contains(done.Body.String(), `"item_status":"completed"`) {
		t.Fatal("two equal reviews", done.Body.String())
	}
	spanTarget := trace3 + "/" + span3
	for _, cookie := range []string{aliceC, bobC} {
		must(call(cookie, "POST", items+"/complete", `{"target_type":"span","target_id":"`+spanTarget+`","scores":[{"name":"helpful","value":0}]}`), 200, "span review")
	}
	var onTrace struct {
		Data []store.EvalScore `json:"data"`
	}
	l.waitFor("the results on the trace", func() bool {
		json.Unmarshal(call(l.admin, "GET", "/api/v1/admin/evaluations?trace_id="+trace2+"&limit=50", "").Body.Bytes(), &onTrace)
		return len(onTrace.Data) >= 5
	})
	for _, sc := range onTrace.Data {
		if sc.Source != "human" || sc.Scope != "trace" || sc.TraceID != trace2 || sc.CreatedBy == "" {
			t.Fatalf("a review result on a trace: %+v", sc)
		}
	}

	// --- assignment: the queue's reviewers, then one item's ---
	must(call(aliceC, "POST", items+"/items", `{"targets":[{"type":"request","id":"rv-a4"}]}`), 200, "add")
	if g := call(daveC, "POST", items+"/next", ``); g.Code != 403 {
		t.Fatal("a member took an item of an open queue", g.Code, g.Body.String())
	}
	base := `"name":"pairs","score_names":["helpful","grade","tone"],"required_names":["helpful"]`
	if g := call(aliceC, "PUT", items, `{`+base+`,"assignees":["`+l.userID(gina)+`"]}`); g.Code != 400 {
		t.Fatal("a reviewer of another organization assigned", g.Code, g.Body.String())
	}
	frank, frankC := namedConsoleUser(t, l.s, l.admin, l.csrf, "user", l.acmeTeam)
	must(call(aliceC, "PUT", items, `{`+base+`,"assignees":["`+dave+`","`+erin+`","`+frank+`"]}`), 200, "assign the queue")
	if g := call(bobC, "POST", items+"/next", ``); g.Code != 403 || !strings.Contains(g.Body.String(), "not_assigned") {
		t.Fatal("a team administrator outside the assignees took an item", g.Code, g.Body.String())
	}
	if g := call(daveC, "POST", items+"/assign", `{"targets":[{"type":"request","id":"rv-a4"}],"assignees":["`+erin+`"]}`); g.Code != 403 {
		t.Fatal("a member assigned an item", g.Code)
	}
	// An item's reviewers are some of the queue's, and enough of them.
	if g := call(aliceC, "POST", items+"/assign", `{"targets":[{"type":"request","id":"rv-a4"}],"assignees":["`+erin+`"]}`); g.Code != 400 || !strings.Contains(g.Body.String(), "2 reviewers per item") {
		t.Fatal("one assignee for an item that asks for two", g.Code, g.Body.String())
	}
	if g := call(aliceC, "POST", items+"/assign", `{"targets":[{"type":"request","id":"rv-a4"}],"assignees":["`+erin+`","`+bob+`"]}`); g.Code != 400 || !strings.Contains(g.Body.String(), "not one of this queue's reviewers") {
		t.Fatal("an assignee outside the queue's reviewers", g.Code, g.Body.String())
	}
	must(call(aliceC, "POST", items+"/assign", `{"targets":[{"type":"request","id":"rv-a4"}],"assignees":["`+erin+`","`+dave+`"]}`), 200, "assign the item")
	if d := next(frankC); d.Item != nil {
		t.Fatalf("frank took an item assigned to erin and dave: %+v", d.Item)
	}
	if g := call(frankC, "POST", items+"/open", `{"target_type":"request","target_id":"rv-a4"}`); g.Code != 403 {
		t.Fatal("frank opened an item of other people", g.Code, g.Body.String())
	}
	var work struct {
		Pending int                `json:"pending"`
		Data    []store.ReviewWork `json:"data"`
	}
	json.Unmarshal(must(call(erinC, "GET", "/api/v1/admin/evals/review/my-items", ""), 200, "my items").Body.Bytes(), &work)
	if work.Pending != 1 || len(work.Data) != 1 || work.Data[0].Assigned != 1 || work.Data[0].Items[0].TargetID != "rv-a4" {
		t.Fatalf("erin's own list: %+v", work)
	}
	work.Pending, work.Data = 0, nil
	json.Unmarshal(call(frankC, "GET", "/api/v1/admin/evals/review/my-items", "").Body.Bytes(), &work)
	if work.Pending != 0 {
		t.Fatalf("frank's own list holds an item of other people: %+v", work)
	}
	work.Pending, work.Data = 0, nil
	json.Unmarshal(call(gina, "GET", "/api/v1/admin/evals/review/my-items", "").Body.Bytes(), &work)
	if work.Pending != 0 {
		t.Fatalf("another organization's list: %+v", work)
	}
	// A member reads what the content permissions give them: no captured
	// text without content_sent:read.
	e1 := next(erinC)
	if e1.Item == nil || e1.Item.TargetID != "rv-a4" {
		t.Fatalf("erin's item: %+v", e1)
	}
	if msg, _ := e1.Content["error"].(string); !strings.Contains(msg, "content_sent:read") || e1.Content["output"] != nil {
		t.Fatal("a member without the content permission read the capture", e1.Content)
	}
	must(call(erinC, "POST", items+"/skip", `{"target_type":"request","target_id":"rv-a4"}`), 204, "skip")
	if e2 := next(erinC); e2.Item != nil || e2.Progress == nil || e2.Progress.Skipped != 1 {
		t.Fatalf("a skipped item came back: %+v", e2)
	}
	if g := call(erinC, "POST", items+"/open", `{"target_type":"request","target_id":"rv-a4"}`); g.Code != 409 {
		t.Fatal("a skip is the reviewer's last word on the item", g.Code, g.Body.String())
	}
	// The export holds every reviewer's value and the finals.
	export := must(call(aliceC, "GET", items+"/export?format=csv", ""), 200, "export").Body.String()
	for _, want := range []string{"queue_id,target_type", ",review," + alice + ",completed,", ",final,", "resolved,true", "skipped"} {
		if !strings.Contains(export, want) {
			t.Fatal("export lacks "+want, export)
		}
	}
	if g := call(daveC, "GET", items+"/export", ""); g.Code != 403 {
		t.Fatal("a member exported the queue", g.Code)
	}

	// --- calibration equals agreement on the same data ---
	var solo store.AnnotationQueue
	json.Unmarshal(must(call(aliceC, "POST", "/api/v1/admin/evals/queues", `{"team_id":"`+l.acmeTeam+`","name":"solo","score_names":["rating"]}`), 201, "solo queue").Body.Bytes(), &solo)
	if solo.AnnotatorsPerItem != 1 {
		t.Fatal("the default number of reviewers", solo.AnnotatorsPerItem)
	}
	soloPath := "/api/v1/admin/evals/queues/" + solo.ID
	must(call(aliceC, "POST", soloPath+"/items", `{"targets":[{"type":"request","id":"rv-a1"},{"type":"request","id":"rv-a2"},{"type":"request","id":"rv-a3"},{"type":"request","id":"rv-a4"}]}`), 200, "solo items")
	human := map[string]float64{"rv-a1": 0.2, "rv-a2": 0.9, "rv-a3": 0.5, "rv-a4": 0.7}
	judge := map[string]float64{"rv-a1": 0.3, "rv-a2": 0.8, "rv-a3": 0.9, "rv-a4": 0.6}
	for id, v := range human {
		must(call(aliceC, "POST", soloPath+"/complete", `{"target_type":"request","target_id":"`+id+`","scores":[{"name":"rating","value":`+strconv.FormatFloat(v, 'g', -1, 64)+`}]}`), 200, "rating")
		pass := "pass"
		if judge[id] < 0.5 {
			pass = "fail"
		}
		score(testToken, `{"name":"auto_rating","metric_type":"score","value":`+strconv.FormatFloat(judge[id], 'g', -1, 64)+`,"assessment":"`+pass+`","request_id":"`+id+`"}`)
	}
	// One reviewer's answer is its own final value: nothing to settle.
	if g := call(aliceC, "POST", soloPath+"/final", `{"target_type":"request","target_id":"rv-a1","name":"rating","value":0.5}`); g.Code != 409 || !strings.Contains(g.Body.String(), "nothing_to_settle") {
		t.Fatal("a final value settled on one reviewer's item", g.Code, g.Body.String())
	}
	var agreement map[string]any
	var calibration struct {
		HumanResults int              `json:"human_results"`
		Judges       []map[string]any `json:"judges"`
		Reviewers    map[string]any   `json:"reviewers"`
	}
	l.waitFor("the pairs", func() bool {
		json.Unmarshal(call(aliceC, "GET", "/api/v1/admin/evals/agreement?team_id="+l.acmeTeam+"&a=rating&b=auto_rating", "").Body.Bytes(), &agreement)
		n, _ := agreement["pairs"].(float64)
		return n == 4
	})
	// Calibration reads a period and the agreement endpoint reads every
	// result. The results are stamped by the database's clock and the
	// period's default end is the gateway's now: on a host whose database
	// clock runs ahead, the judge's last result fell past that end and
	// calibration counted 3 pairs to agreement's 4. The comparison
	// names an end a minute ahead; the default period is checked below.
	ahead := time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)
	json.Unmarshal(must(call(aliceC, "GET", "/api/v1/admin/evals/calibration?team_id="+l.acmeTeam+"&label=rating&judge=auto_rating&to="+url.QueryEscape(ahead), ""), 200, "calibration").Body.Bytes(), &calibration)
	if len(calibration.Judges) != 1 || calibration.HumanResults != 4 {
		t.Fatalf("calibration: %+v", calibration)
	}
	for _, k := range []string{"pairs", "pearson", "spearman", "mae", "rmse", "accuracy", "kappa"} {
		a, _ := json.Marshal(agreement[k])
		c, _ := json.Marshal(calibration.Judges[0][k])
		if string(a) != string(c) {
			t.Fatalf("calibration %s = %s, agreement says %s", k, c, a)
		}
	}
	if calibration.Judges[0]["unmatched_human"] != float64(0) || len(calibration.Judges[0]["disagreements"].([]any)) != 4 {
		t.Fatalf("calibration extras: %+v", calibration.Judges[0])
	}
	// The period read: the last 30 days by default, named in the answer;
	// a period past 400 days, reversed or unreadable is refused; a period
	// before the reviews holds none of them.
	windowed := must(call(aliceC, "GET", "/api/v1/admin/evals/calibration?team_id="+l.acmeTeam+"&label=rating&judge=auto_rating", ""), 200, "calibration").Body.String()
	if !strings.Contains(windowed, `"from":"`) || !strings.Contains(windowed, `"to":"`) {
		t.Fatal("calibration does not name its period", windowed)
	}
	for _, q := range []string{"&from=2000-01-01T00:00:00Z", "&from=2030-01-02T00:00:00Z&to=2030-01-01T00:00:00Z", "&from=yesterday"} {
		if g := call(aliceC, "GET", "/api/v1/admin/evals/calibration?team_id="+l.acmeTeam+"&label=rating&judge=auto_rating"+q, ""); g.Code != 400 {
			t.Fatal("calibration period "+q, g.Code, g.Body.String())
		}
	}
	var before struct {
		HumanResults int `json:"human_results"`
	}
	json.Unmarshal(must(call(aliceC, "GET", "/api/v1/admin/evals/calibration?team_id="+l.acmeTeam+"&label=rating&judge=auto_rating&from=2020-01-01T00:00:00Z&to=2020-06-01T00:00:00Z", ""), 200, "an old period").Body.Bytes(), &before)
	if before.HumanResults != 0 {
		t.Fatal("a period before the reviews holds them", before.HumanResults)
	}
	// On an item two people reviewed, the final value is the default
	// basis and every reviewer's value the other; between the reviewers,
	// the item with the tie is not unanimous.
	json.Unmarshal(must(call(aliceC, "GET", "/api/v1/admin/evals/calibration?team_id="+l.acmeTeam+"&label=helpful&judge=auto_rating&pair_by=trace", ""), 200, "calibration by trace").Body.Bytes(), &calibration)
	finalBasis := calibration.HumanResults
	if items, _ := calibration.Reviewers["items"].(float64); items != 3 || calibration.Reviewers["unanimous"] != float64(2) {
		t.Fatalf("between reviewers: %+v", calibration.Reviewers)
	}
	if len(calibration.Judges) != 1 || calibration.Judges[0]["pairs"] == float64(0) {
		t.Fatalf("a verdict on the trace pairs with the judge of its request: %+v", calibration.Judges)
	}
	json.Unmarshal(must(call(aliceC, "GET", "/api/v1/admin/evals/calibration?team_id="+l.acmeTeam+"&label=helpful&judge=auto_rating&basis=annotators", ""), 200, "calibration of annotators").Body.Bytes(), &calibration)
	if finalBasis != 3 || calibration.HumanResults != 6 {
		t.Fatalf("basis final %d, annotators %d", finalBasis, calibration.HumanResults)
	}
	for _, cookie := range []string{daveC, gina} {
		if g := call(cookie, "GET", "/api/v1/admin/evals/calibration?team_id="+l.acmeTeam+"&label=rating", ""); g.Code != 403 && g.Code != 404 {
			t.Fatal("calibration read without the right", g.Code, g.Body.String())
		}
	}

	// --- automations ---
	var traces store.AnnotationQueue
	json.Unmarshal(must(call(aliceC, "POST", "/api/v1/admin/evals/queues", `{"team_id":"`+l.acmeTeam+`","name":"failures","scope":"trace","score_names":["helpful"]}`), 201, "trace queue").Body.Bytes(), &traces)
	autos := "/api/v1/admin/automations"
	for what, body := range map[string]string{
		"a text search":            `{"team_id":"` + l.acmeTeam + `","name":"t","query":"refund","destination":"queue","destination_id":"` + traces.ID + `"}`,
		"an unknown field":         `{"team_id":"` + l.acmeTeam + `","name":"t","query":"nope:1","destination":"queue","destination_id":"` + traces.ID + `"}`,
		"a sample rate of zero":    `{"team_id":"` + l.acmeTeam + `","name":"t","query":"status:error","sample_rate":0,"destination":"queue","destination_id":"` + traces.ID + `"}`,
		"spans into a trace queue": `{"team_id":"` + l.acmeTeam + `","name":"t","scope":"spans","query":"status:error","destination":"queue","destination_id":"` + traces.ID + `"}`,
		"another team's queue":     `{"team_id":"` + l.acmeTeam + `","name":"t","query":"status:error","destination":"queue","destination_id":"queue_missing"}`,
	} {
		if g := call(aliceC, "POST", autos, body); g.Code != 400 {
			t.Fatal(what+" accepted", g.Code, g.Body.String())
		}
	}
	if g := call(daveC, "POST", autos, `{"team_id":"`+l.acmeTeam+`","name":"t","query":"status:error","destination":"queue","destination_id":"`+traces.ID+`"}`); g.Code != 403 {
		t.Fatal("a member created an automation", g.Code)
	}
	if g := call(gina, "POST", autos, `{"team_id":"`+l.acmeTeam+`","name":"t","query":"status:error","destination":"queue","destination_id":"`+traces.ID+`"}`); g.Code != 403 {
		t.Fatal("another organization created an automation for this team", g.Code, g.Body.String())
	}
	var auto store.Automation
	json.Unmarshal(must(call(aliceC, "POST", autos, `{"team_id":"`+l.acmeTeam+`","name":"failed ratings","query":"evaluation.auto_rating.assessment:fail","destination":"queue","destination_id":"`+traces.ID+`","max_items":2}`), 201, "automation").Body.Bytes(), &auto)
	if auto.Status != "active" || auto.SampleRate != 1 || auto.MaxItems != 2 || auto.DailyCap != 0 || auto.Scope != "traces" || auto.Owner != alice {
		t.Fatalf("automation defaults: %+v", auto)
	}
	child := must(call(aliceC, "POST", autos, `{"team_id":"`+l.acmeTeam+`","name":"child errors","query":"child.status:error","destination":"queue","destination_id":"`+traces.ID+`","status":"paused"}`), 201, "an automation over child spans")
	var childAuto store.Automation
	json.Unmarshal(child.Body.Bytes(), &childAuto)
	must(call(aliceC, "DELETE", autos+"/"+childAuto.ID, ""), 204, "delete")
	if g := call(gina, "GET", autos+"/"+auto.ID, ""); g.Code != 404 {
		t.Fatal("another organization read the automation", g.Code)
	}
	var autoList struct {
		Data []store.Automation `json:"data"`
	}
	json.Unmarshal(call(gina, "GET", autos, "").Body.Bytes(), &autoList)
	if len(autoList.Data) != 0 {
		t.Fatal("another organization lists the automation", autoList.Data)
	}
	// sweep runs every active automation of the team now, as its
	// administrator does, instead of waiting for the worker's interval.
	sweep := func() {
		t.Helper()
		var list struct {
			Data []store.Automation `json:"data"`
		}
		json.Unmarshal(must(call(aliceC, "GET", autos, ""), 200, "automations").Body.Bytes(), &list)
		for _, a := range list.Data {
			if a.Status == "active" {
				must(call(aliceC, "POST", autos+"/"+a.ID+"/run", ""), 200, "run "+a.Name)
			}
		}
	}
	queued := func(queue string) []store.QueueItem {
		t.Helper()
		var out struct {
			Data []store.QueueItem `json:"data"`
		}
		json.Unmarshal(must(call(aliceC, "GET", "/api/v1/admin/evals/queues/"+queue+"/items", ""), 200, "items").Body.Bytes(), &out)
		return out.Data
	}
	// Forward only: rv-a1 failed before the automation existed.
	sweep()
	if got := queued(traces.ID); len(got) != 0 {
		t.Fatalf("the automation added what was recorded before it: %+v", got)
	}
	fresh := func(token string, ids []string, value float64) {
		t.Helper()
		for _, id := range ids {
			chat(token, id)
		}
		for _, id := range ids {
			traceOf(id)
			pass := "fail"
			if value >= 0.5 {
				pass = "pass"
			}
			score(token, `{"name":"auto_rating","metric_type":"score","value":`+strconv.FormatFloat(value, 'g', -1, 64)+`,"assessment":"`+pass+`","request_id":"`+id+`"}`)
		}
	}
	fresh(testToken, []string{"rv-n1", "rv-n2", "rv-n3"}, 0.1)
	fresh(testToken, []string{"rv-n4"}, 0.9)
	fresh(globexToken, []string{"rv-gn1"}, 0.1)
	read := func() store.Automation {
		t.Helper()
		var a store.Automation
		json.Unmarshal(must(call(aliceC, "GET", autos+"/"+auto.ID, ""), 200, "automation").Body.Bytes(), &a)
		return a
	}
	l.waitFor("the automation's two items", func() bool {
		sweep()
		return len(queued(traces.ID)) >= 2
	})
	sweep()
	added := queued(traces.ID)
	passed, _ := traceOf("rv-n4")
	other, _ := traceOf("rv-gn1")
	if len(added) != 2 {
		t.Fatalf("the automation passed its cap of 2: %+v", added)
	}
	for _, it := range added {
		if it.Source != "automation" || it.AutomationID != auto.ID || it.TargetType != "trace" || it.TargetID == passed || it.TargetID == other {
			t.Fatalf("an item of the automation: %+v", it)
		}
	}
	if a := read(); a.Status != "paused" || a.PausedReason != "cap_reached" || a.Added != 2 {
		t.Fatalf("at its cap the automation pauses with the reason: %+v", a)
	}
	// Adding by hand is not capped, and resuming needs a higher cap.
	must(call(aliceC, "POST", "/api/v1/admin/evals/queues/"+traces.ID+"/items", `{"targets":[{"type":"trace","id":"`+passed+`"}]}`), 200, "add by hand")
	if g := call(aliceC, "POST", autos+"/"+auto.ID+"/resume", ""); g.Code != 409 {
		t.Fatal("resumed at its cap", g.Code, g.Body.String())
	}
	must(call(aliceC, "PUT", autos+"/"+auto.ID, `{"name":"failed ratings","query":"evaluation.auto_rating.assessment:fail","max_items":10,"daily_cap":3,"status":"active"}`), 200, "raise the cap")
	// It looks forward from the resume: what failed before is not added.
	fresh(testToken, []string{"rv-n5", "rv-n6"}, 0.2)
	l.waitFor("the day's last item", func() bool {
		sweep()
		return len(queued(traces.ID)) >= 4
	})
	sweep()
	// The one of the three the cap left out before the pause.
	skipped := ""
	for _, id := range []string{"rv-n1", "rv-n2", "rv-n3"} {
		trace, _ := traceOf(id)
		if added[0].TargetID != trace && added[1].TargetID != trace {
			skipped = trace
		}
	}
	late := queued(traces.ID)
	if len(late) != 4 {
		t.Fatalf("the daily cap of 3 holds one more item today, 4 with the one added by hand: %d", len(late))
	}
	for _, it := range late {
		if it.TargetID == skipped {
			t.Fatal("the automation added what was recorded while it was paused")
		}
	}
	if a := read(); a.Status != "active" || a.Added != 3 || a.AddedToday != 3 {
		t.Fatalf("at its daily cap the automation waits for tomorrow: %+v", a)
	}

	// A dataset automation copies content as its owner.
	var dataset struct {
		ID string `json:"id"`
	}
	json.Unmarshal(must(call(aliceC, "POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+l.acmeTeam+`","name":"failures"}`), 201, "dataset").Body.Bytes(), &dataset)
	if g := call(l.admin, "POST", autos, `{"team_id":"`+l.acmeTeam+`","name":"to dataset","query":"evaluation.auto_rating.assessment:fail","destination":"dataset","destination_id":"`+dataset.ID+`"}`); g.Code != 403 {
		t.Fatal("a shared token owns a dataset automation", g.Code, g.Body.String())
	}
	var toDataset store.Automation
	json.Unmarshal(must(call(aliceC, "POST", autos, `{"team_id":"`+l.acmeTeam+`","name":"to dataset","query":"evaluation.auto_rating.assessment:fail","destination":"dataset","destination_id":"`+dataset.ID+`"}`), 201, "dataset automation").Body.Bytes(), &toDataset)
	chat(testToken, "rv-d1")
	traceOf("rv-d1")
	l.captureID(l.acmeTeam, "rv-d1")
	score(testToken, `{"name":"auto_rating","metric_type":"score","value":0.1,"assessment":"fail","request_id":"rv-d1"}`)
	l.waitFor("the dataset item", func() bool {
		sweep()
		return strings.Contains(call(aliceC, "GET", "/api/v1/admin/evals/datasets/"+dataset.ID, "").Body.String(), "req-rv-d1")
	})

	// A trace in a queue is reviewed as an evaluation result: without
	// evaluation results for the team an automation into a trace queue is
	// refused, and a live one pauses with the reason.
	var noResults store.Automation
	json.Unmarshal(must(call(aliceC, "POST", autos, `{"team_id":"`+l.acmeTeam+`","name":"errors","query":"status:error","destination":"queue","destination_id":"`+traces.ID+`"}`), 201, "an automation before results go off").Body.Bytes(), &noResults)
	editLiveConfig(l.s, func(c *config.Config) { c.Features["evaluation_results"] = false })
	if g := call(aliceC, "POST", autos, `{"team_id":"`+l.acmeTeam+`","name":"errors 2","query":"status:error","destination":"queue","destination_id":"`+traces.ID+`"}`); g.Code != 400 || !strings.Contains(g.Body.String(), "evaluation_results") {
		t.Fatal("a trace automation without evaluation results", g.Code, g.Body.String())
	}
	sweep()
	var paused store.Automation
	json.Unmarshal(must(call(aliceC, "GET", autos+"/"+noResults.ID, ""), 200, "read").Body.Bytes(), &paused)
	if paused.Status != "paused" || paused.PausedReason != "evaluation_results_off" {
		t.Fatalf("an automation into a trace queue without evaluation results: %+v", paused)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["evaluation_results"] = true })
	must(call(aliceC, "DELETE", autos+"/"+noResults.ID, ""), 204, "delete")

	// --- the flags ---
	editLiveConfig(l.s, func(c *config.Config) { c.Features[evaltypes.ReviewAutomationsFlag] = false })
	if g := call(aliceC, "GET", autos, ""); g.Code != 404 {
		t.Fatal("automations listed with the flag off", g.Code)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[evaltypes.ReviewMultiFlag] = false })
	for what, got := range map[string]*httptest.ResponseRecorder{
		"two reviewers":  call(aliceC, "POST", "/api/v1/admin/evals/queues", `{"team_id":"`+l.acmeTeam+`","name":"off","score_names":["helpful"],"annotators_per_item":2}`),
		"calibration":    call(aliceC, "GET", "/api/v1/admin/evals/calibration?team_id="+l.acmeTeam+"&label=rating", ""),
		"skip":           call(aliceC, "POST", soloPath+"/skip", `{"target_type":"request","target_id":"rv-a1"}`),
		"export":         call(aliceC, "GET", items+"/export", ""),
		"assign an item": call(aliceC, "POST", items+"/assign", `{"targets":[{"type":"request","id":"rv-a4"}],"assignees":[]}`),
		"settle a final": call(aliceC, "POST", items+"/final", `{"target_type":"request","target_id":"rv-a1","name":"helpful","value":1}`),
	} {
		if got.Code != 404 || !strings.Contains(got.Body.String(), "feature_disabled") {
			t.Fatal(what+" with the flag off", got.Code, got.Body.String())
		}
	}
	if g := call(aliceC, "POST", soloPath+"/items", `{"targets":[{"type":"trace","id":"`+trace2+`"}]}`); g.Code != 400 {
		t.Fatal("a trace queued with the flag off", g.Code, g.Body.String())
	}
	// With the flag off one review completes an item that asked for two.
	must(call(aliceC, "PUT", items, `{`+base+`,"assignees":[]}`), 200, "open the queue")
	done = must(call(bobC, "POST", items+"/complete", `{"target_type":"request","target_id":"rv-a4","scores":[{"name":"helpful","value":1}]}`), 200, "one review")
	if !strings.Contains(done.Body.String(), `"item_status":"completed"`) {
		t.Fatal("flag off: the item waits for a second review", done.Body.String())
	}
}

// Who may take the items of a queue, from effective permissions.
func TestReviewAnnotatePermission(t *testing.T) {
	// The four permissions by built-in role, and what a ceiling may keep.
	for role, want := range map[string][]bool{
		"admin":       {true, true, true, true},
		"team_admin":  {true, true, true, true},
		"user":        {true, false, false, false},
		"team_viewer": {false, false, false, false},
		"viewer":      {false, false, false, true},
		"operator":    {false, false, false, false},
	} {
		perms := consolePermissions(role)
		for i, p := range []string{evaltypes.PermReviewAnnotate, evaltypes.PermReviewAssign, evaltypes.PermReviewQueuesManage, evaltypes.PermReviewCalibrate} {
			if perms[p] != want[i] {
				t.Fatalf("%s holds %s: %v", role, p, perms[p])
			}
			// A ceiling keeps what its base role holds, except queue
			// management: no :manage permission is in a ceiling.
			keep := want[i] && p != evaltypes.PermReviewQueuesManage
			if role != "admin" && config.CustomRolePermissionAllowed(role, p) != keep {
				t.Fatalf("a ceiling over %s may keep %s: %v", role, p, !keep)
			}
		}
	}
}
