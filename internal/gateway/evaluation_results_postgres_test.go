package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// resultsLab is the two-organization lab with evals and
// evaluation_results on, keys allowed to write scores, and a request per
// organization in the shared W3C trace.
type resultsLab struct {
	*tenantLab
}

func newResultsLab(t *testing.T, analyticsStore bool) *resultsLab {
	t.Helper()
	up := &recordingUpstream{}
	return newResultsLabWith(t, analyticsStore, up.serve(t))
}

// newResultsLabWith is newResultsLab answered by the given upstream, which
// must answer the two seed chat requests.
func newResultsLabWith(t *testing.T, analyticsStore bool, upstream string) *resultsLab {
	t.Helper()
	l := &resultsLab{newTenantLab(t, upstream)}
	t.Setenv("TEST_RESULTS_KEY", strings.Repeat("ef", 32))
	if analyticsStore {
		withClickHouse(t, l.s, clickhouseTestConfig(t))
		l.s.base.Spans.Engine = config.SpanEngineAnalyticsStore
	}
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"evals", evaltypes.EvaluationResultsFlag, "session_tracking", "request_journey", "span_store"} {
			c.Features[f] = true
		}
		c.Storage.ProviderEncryptionKeyEnv = "TEST_RESULTS_KEY"
		for i := range c.Keys {
			c.Keys[i].Scopes = append(c.Keys[i].Scopes, "scores:write")
		}
	})
	l.s.spans = newSpanWriter(l.s, l.s.newSpanSink(l.db), config.SpanStoreWriter{QueueSize: 1024, BatchSize: 100, Flush: 20 * time.Millisecond, MaxConnections: 2})
	l.s.spans.start()
	for token, id := range map[string]string{testToken: "res-acme-1", globexToken: "res-globex-1"} {
		if got := l.send(token, "POST", "/v1/chat/completions", id, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
	}
	l.waitFor("both requests' spans", func() bool {
		for _, id := range []string{"res-acme-1", "res-globex-1"} {
			if _, _, _, err := evalsHost(l.s).TraceOfRequest(t.Context(), id, nil); err != nil {
				return false
			}
		}
		return true
	})
	return l
}

func (l *resultsLab) score(token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/v1/scores", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	l.s.awaitAfterResponse(context.Background())
	return w
}

func decodeView(t *testing.T, got *httptest.ResponseRecorder) evaltypes.EvaluationView {
	t.Helper()
	var v evaltypes.EvaluationView
	if err := json.Unmarshal(got.Body.Bytes(), &v); err != nil {
		t.Fatal(err, got.Body.String())
	}
	return v
}

type resultPage struct {
	Data       []evaltypes.EvaluationView `json:"data"`
	NextCursor string                     `json:"next_cursor"`
}

func listPage(t *testing.T, s *Server, cookie, query string) resultPage {
	t.Helper()
	got := adminGet(s, "/api/v1/admin/evaluations?"+query, cookie)
	if got.Code != 200 {
		t.Fatal(query, got.Code, got.Body.String())
	}
	var p resultPage
	if err := json.Unmarshal(got.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// On both engines: results written by keys (every metric type,
// span/trace/session/request targets, feedback, errors, batches) and by
// reviewers (edits with revisions), read back typed and filtered, shown on
// the trace's spans, the journey and the session, with each organization
// seeing only its own.
func TestEvaluationResultsPostgres(t *testing.T)           { runEvaluationResults(t, false) }
func TestEvaluationResultsPostgresClickHouse(t *testing.T) { runEvaluationResults(t, true) }

func runEvaluationResults(t *testing.T, analyticsStore bool) {
	l := newResultsLab(t, analyticsStore)
	acmeTrace, acmeSpan, _, err := evalsHost(l.s).TraceOfRequest(t.Context(), "res-acme-1", nil)
	if err != nil || acmeTrace != sharedTrace {
		t.Fatal(acmeTrace, err)
	}
	read, _, err := l.s.readStoredTrace(t.Context(), sharedTrace, []string{l.acmeTeam})
	if err != nil {
		t.Fatal(err)
	}
	attempt := ""
	for _, sp := range read.Spans {
		if sp.Kind == store.SpanKindProviderAttempt {
			attempt = sp.SpanID
		}
	}
	if attempt == "" {
		t.Fatal("no attempt span", read.Spans)
	}
	l.asAdmin("POST", "/api/admin/evals/score-configs", `{"team_id":"`+l.acmeTeam+`","name":"tone","data_type":"categorical","categories":["bad","good"],"category_values":[-1,1]}`)
	l.asAdmin("POST", "/api/admin/evals/score-configs", `{"team_id":"`+l.acmeTeam+`","name":"quality","data_type":"numeric","min":0,"max":1}`)
	// Every metric type on the request's own span, in the span IDs the
	// gateway returned (W3C hex, no conversion).
	created := map[string]evaltypes.EvaluationView{}
	for name, body := range map[string]string{
		"thumbs":  `{"name":"thumbs","metric_type":"boolean","value":0,"assessment":"fail","span_id":"` + acmeSpan + `","trace_id":"` + acmeTrace + `","source":"feedback","submitter":"user-123"}`,
		"quality": `{"name":"quality","value":0.9,"assessment":"pass","request_id":"res-acme-1"}`,
		"tone":    `{"name":"tone","string_value":"good","request_id":"res-acme-1"}`,
		"comment": `{"name":"user_comment","metric_type":"text","string_value":"too long","session_id":"sess-x","source":"feedback","submitter":"user-123"}`,
		"checks":  `{"name":"checks","metric_type":"json","value_json":{"verdict":"ok","confidence":0.8},"trace_id":"` + acmeTrace + `","reasoning":"secret reasoning text"}`,
		"attempt": `{"name":"latency_ok","metric_type":"boolean","value":1,"span_id":"` + attempt + `","trace_id":"` + acmeTrace + `"}`,
		"failed":  `{"name":"judge_x","metric_type":"score","status":"error","error":{"type":"JudgeTimeout","message":"judge model timed out after 30s"},"request_id":"res-acme-1"}`,
	} {
		if name == "comment" {
			// The session needs a request of the team.
			l.exec(`UPDATE gateway_usage_events SET session_id='sess-x' WHERE request_id='res-acme-1'`)
		}
		got := l.score(testToken, body)
		if got.Code != 201 {
			t.Fatal(name, got.Code, got.Body.String())
		}
		created[name] = decodeView(t, got)
	}
	if v := created["thumbs"]; v.Scope != "span" || v.TargetType != "request" || v.RequestID != "res-acme-1" || v.SpanID != acmeSpan || v.TraceID != acmeTrace || v.Source != "feedback" || v.Submitter != "user-123" || v.Assessment != "fail" || v.MetricType != "boolean" ||
		v.KeyID == "" || v.OrganizationID != l.acme || v.Principal == "" {
		t.Fatalf("span feedback %+v", v)
	}
	if v := created["tone"]; v.StringVal != "good" || v.Value == nil || *v.Value != 1 || v.MetricType != "categorical" {
		t.Fatalf("categorical label and number %+v", v.EvalScore)
	}
	if v := created["checks"]; v.Scope != "trace" || v.MetricType != "json" || !strings.Contains(string(v.ValueJSON), `"verdict":"ok"`) || v.Reasoning != "" || v.ReasoningState != "stored" {
		t.Fatalf("json result %+v", v)
	}
	if v := created["attempt"]; v.Scope != "span" || v.SpanID != attempt || v.TargetType != "span" {
		t.Fatalf("attempt span result %+v", v.EvalScore)
	}
	if v := created["failed"]; v.Status != "error" || v.StatusReason != "reported" || !strings.Contains(string(v.Error), "JudgeTimeout") || v.Value != nil {
		t.Fatalf("error result %+v", v.EvalScore)
	}
	if v := created["comment"]; v.Scope != "session" || v.SessionID != "sess-x" {
		t.Fatalf("session feedback %+v", v.EvalScore)
	}
	// Refusals: feedback without submitter, two targets, json too large,
	// another organization's request, an unknown trace, a stale config.
	for why, body := range map[string]string{
		"feedback without submitter":      `{"name":"t","metric_type":"boolean","value":1,"request_id":"res-acme-1","source":"feedback"}`,
		"two targets":                     `{"name":"t","metric_type":"boolean","value":1,"request_id":"res-acme-1","session_id":"sess-x"}`,
		"json over 8 KiB":                 `{"name":"t","metric_type":"json","value_json":"` + strings.Repeat("x", 9000) + `","request_id":"res-acme-1"}`,
		"other organization request":      `{"name":"t","metric_type":"boolean","value":1,"request_id":"res-globex-1"}`,
		"unknown trace":                   `{"name":"t","metric_type":"boolean","value":1,"trace_id":"` + strings.Repeat("9", 32) + `"}`,
		"label range":                     `{"name":"quality","value":3,"request_id":"res-acme-1"}`,
		"error without error object":      `{"name":"t","metric_type":"score","status":"error","request_id":"res-acme-1"}`,
		"pending from the API":            `{"name":"t","metric_type":"score","status":"pending","request_id":"res-acme-1"}`,
		"decimal span id (convert)":       `{"name":"t","metric_type":"boolean","value":1,"span_id":"1234","trace_id":"` + acmeTrace + `"}`,
		"other organization span":         `{"name":"t","metric_type":"boolean","value":1,"target":{"type":"session","id":"no-such-session"}}`,
		"submitter on a non-feedback":     `{"name":"t","metric_type":"boolean","value":1,"request_id":"res-acme-1","submitter":"x"}`,
		"assessment outside the words":    `{"name":"t","metric_type":"boolean","value":1,"request_id":"res-acme-1","assessment":"ok"}`,
		"error on another team's request": `{"name":"quality","status":"error","error":{"type":"x","message":"m"},"request_id":"res-globex-1"}`,
		"error on another team's target":  `{"name":"quality","status":"error","error":{"type":"x","message":"m"},"target":{"type":"request","id":"res-globex-1"}}`,
	} {
		if got := l.score(testToken, body); got.Code != 400 {
			t.Fatalf("%s: %d %s", why, got.Code, got.Body.String())
		}
	}
	// A join key names the request carrying that feedback_key tag (the
	// compatibility path for keys in the usage tag taxonomy).
	l.exec(`UPDATE gateway_usage_events SET tags='{"feedback_key":"ticket-1"}' WHERE request_id='res-acme-1'`)
	if got := l.score(testToken, `{"name":"csat","metric_type":"score","value":4,"join_key":"ticket-1","source":"feedback","submitter":"agent-007"}`); got.Code != 201 || decodeView(t, got).RequestID != "res-acme-1" {
		t.Fatal("join key", got.Code, got.Body.String())
	}
	if got := l.score(globexToken, `{"name":"csat","metric_type":"score","value":4,"join_key":"ticket-1","source":"feedback","submitter":"x"}`); got.Code != 400 {
		t.Fatal("another organization's join key", got.Code, got.Body.String())
	}
	// Batches: all or nothing, at most 1000.
	items := []string{}
	for i := 0; i < 3; i++ {
		items = append(items, `{"name":"batch","metric_type":"score","value":`+strconv.Itoa(i)+`,"request_id":"res-acme-1","id":"batch-`+strconv.Itoa(i)+`"}`)
	}
	if got := l.score(testToken, `{"scores":[`+strings.Join(items, ",")+`]}`); got.Code != 201 || strings.Count(got.Body.String(), `"id":"batch-`) != 3 {
		t.Fatal("batch", got.Code, got.Body.String())
	}
	big := strings.TrimSuffix(strings.Repeat(`{"name":"b","metric_type":"score","value":1,"request_id":"res-acme-1"},`, 1001), ",")
	if got := l.score(testToken, `{"scores":[`+big+`]}`); got.Code != 400 || !strings.Contains(got.Body.String(), "batch_too_large") {
		t.Fatal("batch over 1000", got.Code)
	}
	if got := l.score(testToken, `{"scores":[`+items[0]+`,{"name":"bad","metric_type":"score","value":1,"request_id":"res-globex-1"}]}`); got.Code != 400 || !strings.Contains(got.Body.String(), "scores[1]") {
		t.Fatal("bad batch item", got.Code, got.Body.String())
	}
	// Globex writes one result on its own request in the shared trace.
	if got := l.score(globexToken, `{"name":"quality","metric_type":"score","value":0.1,"request_id":"res-globex-1"}`); got.Code != 201 {
		t.Fatal(got.Code, got.Body.String())
	}

	// Reads: scope filter, cursor pages with no duplicates, the feedback
	// lens, isolation by organization, Deprecation on the old list.
	p := listPage(t, l.s, l.orgAdmin, "scope=span&name=latency_ok")
	if len(p.Data) != 1 || p.Data[0].SpanID != attempt {
		t.Fatal("scope span", p.Data)
	}
	seen := map[string]bool{}
	cursor := ""
	for pages := 0; ; pages++ {
		q := "limit=2"
		if cursor != "" {
			q += "&cursor=" + cursor
		}
		p := listPage(t, l.s, l.orgAdmin, q)
		for _, v := range p.Data {
			if seen[v.ID] {
				t.Fatal("duplicate across pages", v.ID)
			}
			if v.TeamID != l.acmeTeam {
				t.Fatal("an organization admin sees another organization's result", v.ID, v.TeamID)
			}
			seen[v.ID] = true
		}
		if p.NextCursor == "" {
			break
		}
		cursor = p.NextCursor
		if pages > 20 {
			t.Fatal("cursor never ends")
		}
	}
	if len(seen) != 11 {
		t.Fatal("results seen by Acme", len(seen), seen)
	}
	if fb := listPage(t, l.s, l.orgAdmin, "lens=feedback"); len(fb.Data) != 3 {
		t.Fatal("feedback lens", len(fb.Data))
	}
	globex := listPage(t, l.s, l.globexUser, "")
	if len(globex.Data) != 1 || globex.Data[0].TeamID != l.globTeam {
		t.Fatal("Globex reads", globex.Data)
	}
	for _, path := range []string{"/api/v1/admin/evaluations/" + created["quality"].ID, "/api/v1/admin/evaluations/" + created["quality"].ID + "/revisions"} {
		if got := adminGet(l.s, path, l.globexUser); got.Code != 404 {
			t.Fatal("Globex reads Acme's result", path, got.Code)
		}
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/scores?limit=5", l.orgAdmin); got.Code != 200 || got.Header().Get("Deprecation") != "true" || !strings.Contains(got.Body.String(), `"total":11`) {
		t.Fatal("deprecated alias", got.Code, got.Header(), got.Body.String())
	}

	// Edits: two PATCHes keep both earlier values; a stale revision is
	// refused; another organization cannot edit; the edit is audited.
	id := created["quality"].ID
	patch := func(cookie, csrf, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(l.s, "PATCH", "/api/v1/admin/evaluations/"+id, cookie, csrf, body)
	}
	if got := patch(l.orgAdmin, l.orgAdminCSRF, `{"value":0.5,"assessment":"fail","reason":"too generous","revision":0}`); got.Code != 200 || !decodeView(t, got).Edited {
		t.Fatal("patch 1", got.Code, got.Body.String())
	}
	if got := patch(l.orgAdmin, l.orgAdminCSRF, `{"value":0.4,"revision":0}`); got.Code != 409 {
		t.Fatal("stale revision", got.Code, got.Body.String())
	}
	if got := patch(l.orgAdmin, l.orgAdminCSRF, `{"value":2}`); got.Code != 400 {
		t.Fatal("edit outside the label", got.Code)
	}
	if got := patch(l.globexUser, l.globexUserCSRF, `{"value":0}`); got.Code != 404 {
		t.Fatal("Globex edits Acme's result", got.Code)
	}
	if got := patch(l.orgAdmin, l.orgAdminCSRF, `{"value":0.3,"comment":"second look","revision":1}`); got.Code != 200 {
		t.Fatal("patch 2", got.Code, got.Body.String())
	}
	got := adminGet(l.s, "/api/v1/admin/evaluations/"+id+"/revisions", l.orgAdmin)
	var revs struct {
		Revision int                        `json:"revision"`
		Data     []store.EvaluationRevision `json:"data"`
	}
	if json.Unmarshal(got.Body.Bytes(), &revs) != nil || revs.Revision != 2 || len(revs.Data) != 2 || *revs.Data[0].Value != 0.9 || *revs.Data[1].Value != 0.5 || revs.Data[1].Assessment != "fail" || revs.Data[0].Reason != "too generous" || revs.Data[0].EditedBy == "" {
		t.Fatal("revisions", got.Code, got.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_identity_audit WHERE action='eval.result_edit' AND target_id LIKE $1`, id+"@%"); n != 2 {
		t.Fatal("edit audit", n)
	}
	// A reviewer's own result (source human), and the invalidation.
	got = adminProviderRequest(l.s, "POST", "/api/v1/admin/evaluations", l.acmeUser, l.acmeUserCSRF, `{"team_id":"`+l.acmeTeam+`","name":"tone","string_value":"bad","request_id":"res-acme-1","comment":"rude"}`)
	if got.Code != 201 || decodeView(t, got).Source != "human" {
		t.Fatal("human result", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(l.s, "POST", "/api/v1/admin/evaluations", l.globexUser, l.globexUserCSRF, `{"team_id":"`+l.acmeTeam+`","name":"tone","string_value":"bad","request_id":"res-acme-1"}`); got.Code != 403 {
		t.Fatal("Globex writes into Acme", got.Code)
	}
	// Thumbs on a session turn: a reviewer's boolean
	// result on the turn's trace, audited at creation, read in the
	// Feedback lens and edited as any result; the other organization can
	// neither write it nor read it.
	thumbs := adminProviderRequest(l.s, "POST", "/api/v1/admin/evaluations", l.acmeUser, l.acmeUserCSRF, `{"team_id":"`+l.acmeTeam+`","name":"thumbs","metric_type":"boolean","value":0,"assessment":"fail","trace_id":"`+acmeTrace+`"}`)
	tv := decodeView(t, thumbs)
	if thumbs.Code != 201 || tv.Source != "human" || tv.Scope != "trace" {
		t.Fatal("thumbs", thumbs.Code, thumbs.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_identity_audit WHERE action='eval.result_create' AND target_id=$1 AND organization_id=$2`, tv.ID, l.acme); n != 1 {
		t.Fatal("thumbs creation audit in Acme's organization", n)
	}
	// The reviewer reads back its own thumbs on the session (mine=true);
	// another reviewer of the organization reads none of them as its own.
	if p := listPage(t, l.s, l.acmeUser, "mine=true&source=human&name=thumbs&session_id=sess-x"); len(p.Data) != 1 || p.Data[0].ID != tv.ID {
		t.Fatal("mine", p.Data)
	}
	if p := listPage(t, l.s, l.orgAdmin, "mine=true&source=human&name=thumbs"); len(p.Data) != 0 {
		t.Fatal("another reviewer's mine", p.Data)
	}
	// A human result is a Feedback lens source of the trace explorer
	// (feedbackSource); here it is read back by its source.
	if !feedbackSource(tv.Source) {
		t.Fatal("thumbs is not a Feedback lens source", tv.Source)
	}
	if p := listPage(t, l.s, l.acmeUser, "source=human&name=thumbs&trace_id="+acmeTrace); len(p.Data) != 1 || p.Data[0].ID != tv.ID {
		t.Fatal("thumbs read back", p.Data)
	}
	if p := listPage(t, l.s, l.globexUser, "source=human&name=thumbs"); len(p.Data) != 0 {
		t.Fatal("Globex reads Acme's thumbs", p.Data)
	}
	if got := adminProviderRequest(l.s, "PATCH", "/api/v1/admin/evaluations/"+tv.ID, l.acmeUser, l.acmeUserCSRF, `{"value":1,"assessment":"pass","comment":"clear","reason":"changed on the session page"}`); got.Code != 200 {
		t.Fatal("change the thumbs", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(l.s, "PATCH", "/api/v1/admin/evaluations/"+tv.ID, l.globexUser, l.globexUserCSRF, `{"value":0,"assessment":"fail","reason":"x"}`); got.Code == 200 {
		t.Fatal("Globex edits Acme's thumbs", got.Code)
	}
	// One vote per reviewer, trace and name, kept by the server: a
	// second POST, whatever the client knew,
	// updates the same result and is audited as an edit.
	again := adminProviderRequest(l.s, "POST", "/api/v1/admin/evaluations", l.acmeUser, l.acmeUserCSRF, `{"team_id":"`+l.acmeTeam+`","name":"thumbs","metric_type":"boolean","value":0,"assessment":"fail","comment":"second thought","trace_id":"`+acmeTrace+`"}`)
	if av := decodeView(t, again); again.Code != 201 || av.ID != tv.ID || av.Assessment != "fail" || av.Comment != "second thought" {
		t.Fatal("a second vote is the first one updated", again.Code, again.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_eval_scores WHERE name='thumbs' AND trace_id=$1 AND source='human'`, acmeTrace); n != 1 {
		t.Fatal("thumbs rows for one reviewer and trace", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_identity_audit WHERE action='eval.result_edit' AND target_id LIKE $1`, tv.ID+"@%"); n < 2 {
		t.Fatal("the second vote is audited as an edit", n)
	}
	// A vote recorded before this rule (a random ID) stays the one that is
	// updated, and a vote without a comment keeps the comment it had.
	l.exec(`INSERT INTO gateway_eval_scores(id,team_id,name,data_type,value,comment,source,target_type,target_id,metadata,created_by,scope,trace_id,session_id,assessment,metric_type,status,organization_id)
SELECT 'score_legacy_vote',team_id,'legacy_mark',data_type,0,'kept',source,target_type,target_id,metadata,created_by,scope,trace_id,session_id,'fail',metric_type,status,organization_id FROM gateway_eval_scores WHERE id=$1`, tv.ID)
	legacy := adminProviderRequest(l.s, "POST", "/api/v1/admin/evaluations", l.acmeUser, l.acmeUserCSRF, `{"team_id":"`+l.acmeTeam+`","name":"legacy_mark","metric_type":"boolean","value":1,"assessment":"pass","trace_id":"`+acmeTrace+`"}`)
	if lv := decodeView(t, legacy); legacy.Code != 201 || lv.ID != "score_legacy_vote" || lv.Assessment != "pass" || lv.Comment != "kept" {
		t.Fatal("the earlier vote updated, its comment kept", legacy.Code, legacy.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_eval_scores WHERE name='legacy_mark' AND trace_id=$1 AND team_id=$2`, acmeTrace, l.acmeTeam); n != 1 {
		t.Fatal("rows after a legacy vote", n)
	}
	// Another reviewer of the team keeps a vote of its own.
	other := adminProviderRequest(l.s, "POST", "/api/v1/admin/evaluations", l.orgAdmin, l.orgAdminCSRF, `{"team_id":"`+l.acmeTeam+`","name":"thumbs","metric_type":"boolean","value":1,"assessment":"pass","trace_id":"`+acmeTrace+`"}`)
	if ov := decodeView(t, other); other.Code != 201 || ov.ID == tv.ID {
		t.Fatal("another reviewer's vote", other.Code, other.Body.String())
	}
	// Two clicks at once on a turn not yet voted: one result, both 201.
	globexTrace, _, _, err := evalsHost(l.s).TraceOfRequest(t.Context(), "res-globex-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	codes := make(chan int, 2)
	var wg sync.WaitGroup
	for _, v := range []string{"0", "1"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := adminProviderRequest(l.s, "POST", "/api/v1/admin/evaluations", l.globexUser, l.globexUserCSRF, `{"team_id":"`+l.globTeam+`","name":"thumbs","metric_type":"boolean","value":`+v+`,"trace_id":"`+globexTrace+`"}`)
			codes <- got.Code
		}()
	}
	wg.Wait()
	close(codes)
	for c := range codes {
		if c != 201 {
			t.Fatal("a concurrent vote", c)
		}
	}
	if n := l.count(`SELECT count(*) FROM gateway_eval_scores WHERE name='thumbs' AND trace_id=$1 AND source='human' AND team_id=$2`, globexTrace, l.globTeam); n != 1 {
		t.Fatal("two concurrent votes left", n, "results")
	}
	if got := patch(l.orgAdmin, l.orgAdminCSRF, `{"valid":false,"reason":"wrong target"}`); got.Code != 200 {
		t.Fatal("invalidate", got.Code)
	}
	if p := listPage(t, l.s, l.orgAdmin, "name=quality"); len(p.Data) != 0 {
		t.Fatal("an invalid result is listed by default", p.Data)
	}
	if p := listPage(t, l.s, l.orgAdmin, "name=quality&include_invalid=true"); len(p.Data) != 1 || p.Data[0].Valid {
		t.Fatal("include_invalid", p.Data)
	}
	// A replay of the same result never brings back a withdrawal.
	if got := l.score(testToken, `{"id":"`+id+`","name":"quality","value":0.3,"request_id":"res-acme-1"}`); got.Code != 201 {
		t.Fatal("replay", got.Code, got.Body.String())
	}
	if p := listPage(t, l.s, l.orgAdmin, "name=quality"); len(p.Data) != 0 {
		t.Fatal("a replay revived a withdrawn result", p.Data)
	}

	// External evaluators: API names with no evaluator, pass rate from the
	// assessments of ok results (errors left out).
	got = adminGet(l.s, "/api/v1/admin/evals/evaluators", l.orgAdmin)
	var evs struct {
		External []store.ExternalEvaluator `json:"external"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &evs) != nil {
		t.Fatal(got.Code, got.Body.String())
	}
	byName := map[string]store.ExternalEvaluator{}
	for _, e := range evs.External {
		if e.TeamID != l.acmeTeam {
			t.Fatal("external evaluator of another organization", e)
		}
		byName[e.Name] = e
	}
	if e := byName["thumbs"]; e.Fail != 1 || e.PassRate == nil || *e.PassRate != 0 || !corekit.ContainsString(e.Sources, "feedback") {
		t.Fatalf("thumbs external %+v", e)
	}
	if e := byName["judge_x"]; e.Errors != 1 || e.Results != 0 || e.PassRate != nil {
		t.Fatalf("error results out of the pass rate %+v", e)
	}

	// On the trace: each organization sees its results as events on the
	// spans they judged, never the other's.
	for name, v := range map[string]struct{ cookie, team string }{"organization admin": {l.orgAdmin, l.acmeTeam}, "Globex": {l.globexUser, l.globTeam}} {
		got := adminGet(l.s, "/api/v1/admin/traces/"+sharedTrace, v.cookie)
		var trace struct {
			Spans       []store.SpanRow            `json:"spans"`
			Evaluations []evaltypes.EvaluationView `json:"evaluations"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &trace) != nil || len(trace.Evaluations) == 0 {
			t.Fatal(name, got.Code, got.Body.String())
		}
		for _, e := range trace.Evaluations {
			if e.TeamID != v.team {
				t.Fatal(name, "sees another organization's result on the trace", e.ID)
			}
		}
		events := 0
		for _, sp := range trace.Spans {
			events += strings.Count(string(sp.Events), "gen_ai.evaluation.result")
			if sp.SpanID == attempt && name == "organization admin" && !strings.Contains(string(sp.Events), `"gen_ai.evaluation.name":"latency_ok"`) {
				t.Fatal("attempt span lacks its result event", string(sp.Events))
			}
		}
		if events == 0 || strings.Contains(got.Body.String(), "customer text") {
			t.Fatal(name, "events", events)
		}
	}
	if got := adminGet(l.s, "/api/v1/admin/requests/res-acme-1/journey", l.orgAdmin); got.Code != 200 || !strings.Contains(got.Body.String(), `"evaluations":[`) {
		t.Fatal("journey evaluations", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, "/api/v1/admin/sessions/sess-x?team="+l.acmeTeam, l.acmeUser); got.Code != 200 || !strings.Contains(got.Body.String(), "user_comment") {
		t.Fatal("session evaluations", got.Code, got.Body.String())
	}
	if analyticsStore {
		// Automated results went to the analytics store, human ones stayed.
		if n := l.count(`SELECT count(*) FROM gateway_eval_scores WHERE source IN ('api','feedback')`); n != 0 {
			t.Fatal("automated results written to the database with the analytics store engine", n)
		}
		// The reviewer's tone, three session-turn thumbs (two reviewers
		// on one trace, one on the other organization's) and the earlier
		// vote kept under its own ID.
		if n := l.count(`SELECT count(*) FROM gateway_eval_scores WHERE source='human'`); n != 5 {
			t.Fatal("human results", n)
		}
	}
}

// otlpCollector records OTLP/HTTP JSON trace payloads.
type otlpCollector struct {
	mu     sync.Mutex
	bodies []string
}

func (c *otlpCollector) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.bodies = append(c.bodies, string(raw))
		c.mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (c *otlpCollector) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.bodies, "\n")
}

// A stored result reaches OTLP as a child span of the span it judged with
// the gen_ai.evaluation.result event and a bounded attribute set; a text
// value (possibly content) and reasoning never leave.
func TestEvaluationResultOTLPExportPostgres(t *testing.T) {
	l := newResultsLab(t, false)
	collector := &otlpCollector{}
	tracer, err := telemetry.NewTracer(collector.serve(t)+"/v1/traces", telemetry.ProtocolJSON)
	if err != nil {
		t.Fatal(err)
	}
	l.s.SetTelemetry(nil, tracer)
	trace, span, _, _ := evalsHost(l.s).TraceOfRequest(t.Context(), "res-acme-1", nil)
	if got := l.score(testToken, `{"name":"thumbs","metric_type":"boolean","value":0,"assessment":"fail","request_id":"res-acme-1","source":"feedback","submitter":"u","reasoning":"private why"}`); got.Code != 201 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := l.score(testToken, `{"name":"note","metric_type":"text","string_value":"customer text","request_id":"res-acme-1"}`); got.Code != 201 {
		t.Fatal(got.Code, got.Body.String())
	}
	l.waitFor("the exported result spans", func() bool { return strings.Count(collector.text(), "gen_ai.evaluation.result") >= 2 })
	var payload struct {
		ResourceSpans []struct {
			ScopeSpans []struct {
				Spans []struct {
					TraceID      string `json:"traceId"`
					ParentSpanID string `json:"parentSpanId"`
					Name         string `json:"name"`
					Events       []struct {
						Name string `json:"name"`
					} `json:"events"`
				} `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
	found := false
	for _, body := range strings.Split(collector.text(), "\n") {
		if json.NewDecoder(bytes.NewReader([]byte(body))).Decode(&payload) != nil {
			continue
		}
		for _, rs := range payload.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				for _, sp := range ss.Spans {
					if sp.Name == "evaluation thumbs" && sp.TraceID == trace && sp.ParentSpanID == span && len(sp.Events) == 1 && sp.Events[0].Name == "gen_ai.evaluation.result" {
						found = true
					}
				}
			}
		}
	}
	text := collector.text()
	if !found || !strings.Contains(text, `"gateway.evaluation.assessment"`) || !strings.Contains(text, `"gateway.organization.id"`) {
		t.Fatal("result span", text)
	}
	if strings.Contains(text, "customer text") || strings.Contains(text, "private why") {
		t.Fatal("content left over OTLP", text)
	}
}

// sendWithFeedbackKey makes one inference call carrying a feedback key.
func (l *resultsLab) sendWithFeedbackKey(token, requestID, key string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Request-Id", requestID)
	r.Header.Set("X-Gateway-Feedback-Key", key)
	r.Header.Set("traceparent", sharedParent)
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	l.s.awaitAfterResponse(context.Background())
	return w
}

// A dedicated header, X-Gateway-Feedback-Key,
// is stored on the request log row and the request span; feedback with a
// join key attaches to every request of the writer's team that carried
// it, and the same key in another organization never crosses. Both
// engines.
func TestEvaluationFeedbackKeyPostgres(t *testing.T)           { runEvaluationFeedbackKey(t, false) }
func TestEvaluationFeedbackKeyPostgresClickHouse(t *testing.T) { runEvaluationFeedbackKey(t, true) }

func runEvaluationFeedbackKey(t *testing.T, analyticsStore bool) {
	l := newResultsLab(t, analyticsStore)
	key := "INC-2026/42"
	for token, ids := range map[string][]string{testToken: {"fk-acme-1", "fk-acme-2"}, globexToken: {"fk-globex-1"}} {
		for _, id := range ids {
			if got := l.sendWithFeedbackKey(token, id, key); got.Code != 200 {
				t.Fatal(id, got.Code, got.Body.String())
			}
		}
	}
	for name, value := range map[string]string{"space": "has space", "too long": strings.Repeat("k", 201), "control": "a\tb", "non-ascii": "café"} {
		if got := l.sendWithFeedbackKey(testToken, "fk-bad-"+strings.ReplaceAll(name, " ", "-"), value); got.Code != 400 || !strings.Contains(got.Body.String(), "invalid_feedback_key") {
			t.Fatal(name, got.Code, got.Body.String())
		}
	}
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE feedback_key=$1`, key); n != 3 {
		t.Fatal("request log rows with the key", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE tags ? 'feedback_key'`); n != 0 {
		t.Fatal("the feedback key became a usage tag", n)
	}
	l.waitFor("the keyed requests' spans", func() bool {
		for _, id := range []string{"fk-acme-1", "fk-acme-2", "fk-globex-1"} {
			if _, _, _, err := evalsHost(l.s).TraceOfRequest(t.Context(), id, nil); err != nil {
				return false
			}
		}
		return true
	})
	read, _, err := l.s.readStoredTrace(t.Context(), sharedTrace, nil)
	if err != nil {
		t.Fatal(err)
	}
	carried := 0
	for _, sp := range read.Spans {
		var attrs map[string]any
		_ = json.Unmarshal(sp.Attributes, &attrs)
		if sp.Kind == store.SpanKindRequest && strings.HasPrefix(sp.RequestID, "fk-") && attrs["feedback_key"] == key {
			carried++
		}
	}
	if carried != 3 {
		t.Fatal("request spans carrying the key", carried)
	}
	// Acme's feedback lands on Acme's two requests only.
	got := l.score(testToken, `{"id":"fb-inc","name":"csat","metric_type":"score","value":2,"join_key":"INC-2026/42","source":"feedback","submitter":"support-bot"}`)
	var page struct {
		Data []evaltypes.EvaluationView `json:"data"`
	}
	if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &page) != nil || len(page.Data) != 2 {
		t.Fatal("fan-out", got.Code, got.Body.String())
	}
	for _, v := range page.Data {
		if !strings.HasPrefix(v.RequestID, "fk-acme-") || v.JoinKey != key || v.TeamID != l.acmeTeam || !strings.HasPrefix(v.ID, "fb-inc-") {
			t.Fatalf("joined result %+v", v.EvalScore)
		}
	}
	// A replay with the same ID does not duplicate.
	if got := l.score(testToken, `{"id":"fb-inc","name":"csat","metric_type":"score","value":2,"join_key":"INC-2026/42","source":"feedback","submitter":"support-bot"}`); got.Code != 201 {
		t.Fatal("replay", got.Code)
	}
	if p := listPage(t, l.s, l.orgAdmin, "join_key=INC-2026%2F42"); len(p.Data) != 2 {
		t.Fatal("Acme results on the key", len(p.Data))
	}
	if p := listPage(t, l.s, l.globexUser, "join_key=INC-2026%2F42"); len(p.Data) != 0 {
		t.Fatal("Acme's feedback reached Globex", p.Data)
	}
	// Globex's feedback on the same key lands on its own request only.
	globexFeedback := `{"id":"fb-g","name":"csat","metric_type":"score","value":5,"join_key":"INC-2026/42","source":"feedback","submitter":"g"}`
	got = l.score(globexToken, globexFeedback)
	if got.Code != 201 || decodeView(t, got).RequestID != "fk-globex-1" || !strings.HasPrefix(decodeView(t, got).ID, "fb-g-") {
		t.Fatal("Globex join", got.Code, got.Body.String())
	}
	// A replay after a second request carried the key adds the new one and
	// never duplicates the first (the ID is derived even for one match).
	if got := l.sendWithFeedbackKey(globexToken, "fk-globex-2", key); got.Code != 200 {
		t.Fatal(got.Code)
	}
	if got := l.score(globexToken, globexFeedback); got.Code != 201 {
		t.Fatal("replay", got.Code, got.Body.String())
	}
	if p := listPage(t, l.s, l.globexUser, "join_key=INC-2026%2F42"); len(p.Data) != 2 {
		t.Fatal("Globex results after the replay", len(p.Data))
	}
	if p := listPage(t, l.s, l.orgAdmin, "join_key=INC-2026%2F42"); len(p.Data) != 2 {
		t.Fatal("Globex's feedback reached Acme", len(p.Data))
	}
	if got := l.score(testToken, `{"name":"csat","metric_type":"score","value":1,"join_key":"no-such-key","source":"feedback","submitter":"x"}`); got.Code != 400 {
		t.Fatal("unknown key", got.Code)
	}
}
