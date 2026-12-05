package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Over real requests, on both span engines and with two
// organizations: full text for content readers, the query on the request
// log (and its older parameters), evaluation terms inside OR and NOT, the
// language's own endpoints, saved views with their permissions and
// isolation, and the query of an evaluator rule and of an alert rule.

func TestTraceQueryPostgres(t *testing.T)           { runTraceQuery(t, false) }
func TestTraceQueryPostgresClickHouse(t *testing.T) { runTraceQuery(t, true) }

type savedViewOut struct {
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	Owner         string          `json:"owner"`
	Own           bool            `json:"own"`
	Visibility    string          `json:"visibility"`
	Team          string          `json:"team"`
	Organization  string          `json:"organization"`
	Surface       string          `json:"surface"`
	Definition    json.RawMessage `json:"definition"`
	Version       int64           `json:"version"`
	Default       bool            `json:"default"`
	SharedDefault bool            `json:"shared_default"`
	CanEdit       bool            `json:"can_edit"`
	CanDelete     bool            `json:"can_delete"`
}

type savedViewList struct {
	Items  []savedViewOut `json:"items"`
	Access struct {
		Save              bool     `json:"save"`
		ShareAll          bool     `json:"share_all"`
		ShareTeams        []string `json:"share_teams"`
		ShareOrganization string   `json:"share_organization"`
	} `json:"access"`
	OwnCount int `json:"own_count"`
	OwnLimit int `json:"own_limit"`
}

func runTraceQuery(t *testing.T, analyticsStore bool) {
	l := newLadderLab(t, analyticsStore)
	editLiveConfig(l.s, func(c *config.Config) {
		for i := range c.Keys {
			c.Keys[i].Scopes = append(c.Keys[i].Scopes, "scores:write")
		}
		for _, f := range []string{traceExplorerFlag, corekit.TraceQueryFlag, "usage_tags", "end_user_tracking", "request_log_status_code", "alert_rules"} {
			c.Features[f] = true
		}
		c.UsageTags = config.UsageTagPolicy{AllowedValues: map[string][]string{"env": {"prod", "dev"}}}
	})
	l.flags(true)
	for _, team := range []string{l.acmeTeam, l.globTeam} {
		if got := l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+team, `{"purposes":["audit","evaluation"],"max_bytes":4096}`); got.Code != 200 {
			t.Fatal("policy", got.Code, got.Body.String())
		}
	}
	// Readers: a member and a gateway-wide viewer hold no content
	// permission; a team administrator under a ceiling keeps reading views
	// and loses saving them.
	_, member := namedConsoleUser(t, l.s, l.admin, l.csrf, "user", l.acmeTeam)
	_, viewerSecret := l.user(`{"name":"Reader","role":"viewer"}`)
	viewer, viewerCSRF := l.login(viewerSecret)
	ceilingID, ceiling := namedConsoleUser(t, l.s, l.admin, l.csrf, "team_admin", l.acmeTeam)
	l.s.SetIdentityRepository(&ceilingRepository{Repository: l.s.identityRepository(), ceilings: map[string][]string{
		ceilingID: {"session:read", "config:read", "logs:read", permContentStructure, permSavedViewsRead},
	}}, 4)
	csrfOf := func(cookie string) string {
		if cookie == l.admin {
			return l.csrf
		}
		return strings.Split(cookie, ".")[2]
	}

	send := func(token, id, text string, want int) {
		t.Helper()
		body := `{"model":"public","messages":[{"role":"user","content":` + strconv.Quote(text) + `}]}`
		if want != 200 {
			body = `{"model":"not-a-model","messages":[{"role":"user","content":"x"}]}`
		}
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", id)
		if id == "q-acme-refund" {
			r.Header.Set("X-Gateway-Tags", `{"env":"prod"}`)
		}
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		if want == 200 && w.Code != 200 || want != 200 && w.Code < 400 {
			t.Fatal(id, w.Code, w.Body.String())
		}
	}
	send(testToken, "q-acme-refund", "Please refund my order, it was Charged Twice", 200)
	send(testToken, "q-acme-mail", "Write to jane@example.com about the invoice", 200)
	send(globexToken, "q-globex-refund", "A refund for the globex account", 200)
	send(testToken, "q-acme-bad", "", 400)
	ids := []string{"q-acme-refund", "q-acme-mail", "q-globex-refund", "q-acme-bad"}
	for _, id := range ids {
		l.waitFor("the spans of "+id, func() bool {
			_, _, _, err := l.s.traceOfRequest(t.Context(), id, nil)
			return err == nil
		})
	}
	for _, id := range []string{"q-acme-refund", "q-acme-mail"} {
		l.captureID(l.acmeTeam, id)
	}
	l.captureID(l.globTeam, "q-globex-refund")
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
	if got := l.asAdmin("POST", "/api/admin/evals/score-configs", `{"team_id":"`+l.acmeTeam+`","name":"tone","data_type":"categorical","categories":["bad","good"],"category_values":[-1,1]}`); got.Code >= 300 {
		t.Fatal("score config", got.Code, got.Body.String())
	}
	score(testToken, `{"name":"quality","metric_type":"score","value":0.1,"assessment":"fail","request_id":"q-acme-refund"}`)
	score(testToken, `{"name":"quality","metric_type":"score","value":0.9,"assessment":"pass","request_id":"q-acme-mail"}`)
	score(testToken, `{"name":"tone","string_value":"good","request_id":"q-acme-mail"}`)
	score(globexToken, `{"name":"quality","metric_type":"score","value":0.2,"assessment":"fail","request_id":"q-globex-refund"}`)
	score(testToken, `{"name":"thumbs","metric_type":"boolean","value":1,"assessment":"pass","request_id":"q-acme-refund","source":"feedback","submitter":"user-1"}`)

	// Only the chat requests: the score calls are requests with traces of
	// their own.
	const chat = `name:"POST /v1/chat/completions" `
	roots := func(cookie, scope, query string) (int, string, string) {
		t.Helper()
		code, p, body := l.explore(cookie, q(scope, query)+"&limit=200")
		out := []string{}
		seen := map[string]bool{}
		for _, row := range p.Data {
			id := row.RootRequestID
			if scope == "spans" {
				id = row.RequestID
			}
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
		sort.Strings(out)
		return code, strings.Join(out, ","), body
	}
	want := func(cookie, scope, query, ids string) {
		t.Helper()
		if code, got, body := roots(cookie, scope, query); code != 200 || got != ids {
			t.Fatalf("%s [%s]: %d %q, want %q\n%s", query, scope, code, got, ids, body)
		}
	}
	l.waitFor("the results on their traces", func() bool {
		_, got, _ := roots(l.admin, "traces", chat+"evaluation.quality:*")
		return got == "q-acme-mail,q-acme-refund,q-globex-refund"
	})

	// --- evaluation terms inside the whole language ---
	want(l.admin, "traces", chat+"evaluation.quality.assessment:fail", "q-acme-refund,q-globex-refund")
	want(l.admin, "traces", chat+"(evaluation.quality.assessment:fail OR status:error)", "q-acme-bad,q-acme-refund,q-globex-refund")
	want(l.admin, "traces", chat+"NOT (evaluation.quality.assessment:fail OR status:error)", "q-acme-mail")
	want(l.admin, "traces", chat+"-evaluation.quality:* -status:error", "")
	want(l.admin, "traces", chat+"evaluation.quality.value>=0.5 OR evaluation.quality.value<0.15", "q-acme-mail,q-acme-refund")
	want(l.admin, "traces", chat+"evaluation.tone.value:good", "q-acme-mail")
	want(l.admin, "traces", chat+"evaluation.tone.value:bad", "")
	want(l.admin, "traces", chat+"trace.failed_evaluations>=1 team:"+l.acmeTeam, "q-acme-refund")
	want(l.admin, "traces", chat+"trace.failed_evaluations:0", "q-acme-bad,q-acme-mail")
	want(l.acmeUser, "traces", chat+"(evaluation.quality.assessment:fail OR status:error)", "q-acme-bad,q-acme-refund")
	want(l.globexUser, "traces", chat+"(evaluation.quality.assessment:fail OR status:error)", "q-globex-refund")
	want(l.admin, "spans", "span.kind:request evaluation.quality.assessment:pass", "q-acme-mail")
	// Who made a result, and a result on any span of the trace.
	want(l.admin, "traces", chat+"feedback.thumbs.submitter:user-1", "q-acme-refund")
	want(l.admin, "traces", chat+"feedback.thumbs.submitter:someone-else", "")
	want(l.admin, "traces", chat+"evaluation.thumbs.source:feedback OR evaluation.tone.value:good", "q-acme-mail,q-acme-refund")
	want(l.admin, "traces", chat+"evaluation.quality.source:feedback", "")
	// A feedback term stays within the feedback sources.
	want(l.admin, "traces", chat+"feedback.any.source:api", "")
	want(l.admin, "traces", chat+"feedback.any.source:feedback", "q-acme-refund")
	want(l.admin, "traces", chat+"evaluation.quality.version:1", "")
	want(l.admin, "traces", chat+"child.evaluation.quality.assessment:fail", "q-acme-refund,q-globex-refund")
	// A tag of the request, on the trace through its span, and the tokens.
	want(l.admin, "traces", chat+"tag.env:prod", "q-acme-refund")
	want(l.admin, "traces", chat+"tokens.total>=8", "q-acme-mail,q-acme-refund,q-globex-refund")
	// fields chooses what a row carries; a lighter page skips the read.
	light := adminGet(l.s, "/api/v1/admin/traces?fields=core&"+q("traces", chat+"evaluation.quality:*"), l.admin)
	if light.Code != 200 || strings.Contains(light.Body.String(), `"evaluations":{`) || strings.Contains(light.Body.String(), `"cost_usd"`) || !strings.Contains(light.Body.String(), `"evaluations_shown":false`) {
		t.Fatal("fields=core", light.Code, light.Body.String())
	}
	if full := adminGet(l.s, "/api/v1/admin/traces?fields=core,evaluations&"+q("traces", chat+"evaluation.quality:*"), l.admin); full.Code != 200 || !strings.Contains(full.Body.String(), `"evaluations":{`) {
		t.Fatal("fields=core,evaluations", full.Code, full.Body.String())
	}
	if bad := adminGet(l.s, "/api/v1/admin/traces?fields=core,sql", l.admin); bad.Code != 400 || !strings.Contains(bad.Body.String(), "core, cost, evaluations, content") {
		t.Fatal("fields=sql", bad.Code, bad.Body.String())
	}
	// The masking guardrail is a fact of the gateway on the trace.
	want(l.admin, "traces", chat+"guardrail.flagged:true", "q-acme-mail")
	want(l.admin, "traces", chat+"guardrail.pii-in.outcome:masked OR status:error", "q-acme-bad,q-acme-mail")
	want(l.admin, "traces", chat+"capture:evaluation -guardrail.flagged:true", "q-acme-refund,q-globex-refund")

	// --- full text, for content readers only ---
	audits := func() int {
		return l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.search'`)
	}
	before := audits()
	want(l.admin, "traces", "refund", "q-acme-refund,q-globex-refund")
	if audits() != before+1 {
		t.Fatal("a text search writes one audit row", audits()-before)
	}
	want(l.admin, "traces", `"charged twice"`, "q-acme-refund") // a phrase, any case
	// The reads of one question (the list, its facets) search once: one
	// audit row for the same reader, phrases and time range.
	before = audits()
	fixed := "&from=" + url.QueryEscape(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)) + "&to=" + url.QueryEscape(time.Now().Add(time.Minute).UTC().Format(time.RFC3339))
	for _, path := range []string{"/api/v1/admin/traces?", "/api/v1/admin/traces/facets?", "/api/v1/admin/traces/facets?field=status&", "/api/v1/admin/traces?"} {
		if got := adminGet(l.s, path+q("traces", `invoice OR "red square"`)+fixed, l.acmeUser); got.Code != 200 {
			t.Fatal(path, got.Code, got.Body.String())
		}
	}
	if audits() != before+1 {
		t.Fatal("one question, several reads:", audits()-before, "audit rows")
	}
	// Another reader of the same question searches for themselves.
	if got := adminGet(l.s, "/api/v1/admin/traces?"+q("traces", `invoice OR "red square"`)+fixed, l.globexUser); got.Code != 200 || strings.Contains(got.Body.String(), "q-acme") || audits() != before+2 {
		t.Fatal("another reader", got.Code, audits()-before, got.Body.String())
	}
	if code, _, body := roots(l.admin, "traces", "aa OR bb OR cc OR dd OR ee OR ff OR gg OR hh OR ii"); code != 400 || !strings.Contains(body, "at most 8 words or phrases") {
		t.Fatal("too many phrases", code, body)
	}
	want(l.admin, "traces", `"small red square" status:ok`, "q-acme-mail,q-acme-refund,q-globex-refund")
	want(l.admin, "traces", chat+"refund OR status:error", "q-acme-bad,q-acme-refund,q-globex-refund")
	want(l.admin, "traces", chat+"-refund", "q-acme-bad,q-acme-mail")
	want(l.admin, "traces", "refund invoice", "")
	want(l.admin, "spans", "refund span.kind:request", "q-acme-refund,q-globex-refund")
	// The guardrail masked the address before it was sent: the sent view
	// does not hold it, so a search does not find it.
	want(l.admin, "traces", "jane@example.com", "")
	want(l.admin, "traces", chat+"invoice", "q-acme-mail")
	// A team administrator reads its own teams' content, each organization
	// its own.
	want(l.acmeUser, "traces", "refund", "q-acme-refund")
	want(l.orgAdmin, "traces", "refund", "q-acme-refund")
	want(l.globexUser, "traces", "refund", "q-globex-refund")
	// A reader without content_sent:read is refused; nothing is read and no
	// audit row is written.
	before = audits()
	for name, cookie := range map[string]string{"member": member, "viewer": viewer, "ceiling": ceiling} {
		for _, scope := range []string{"traces", "spans"} {
			if code, _, body := roots(cookie, scope, "refund"); code != 400 || !strings.Contains(body, "captured content") {
				t.Fatal("text search by", name, code, body)
			}
		}
		if got := adminGet(l.s, "/api/v1/admin/logs?q=refund", cookie); got.Code != 400 || !strings.Contains(got.Body.String(), "captured content") {
			t.Fatal("log text search by", name, got.Code, got.Body.String())
		}
	}
	if audits() != before {
		t.Fatal("a refused text search wrote an audit row")
	}
	if n := l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.search' AND (target_id ILIKE '%refund%' OR target_id ILIKE '%charged%')`); n != 0 {
		t.Fatal("the audit row holds the phrase")
	}
	// The bound: the newest records only, and the answer says so; zero
	// turns text search off.
	one := 1
	editLiveConfig(l.s, func(c *config.Config) { c.TraceQuery.TextSearchMaxRecords = &one })
	facets := adminGet(l.s, "/api/v1/admin/traces/facets?scope=traces&q=refund", l.admin)
	if facets.Code != 200 || !strings.Contains(facets.Body.String(), `"text_search":{"scanned":1,"limit":1,"truncated":true`) {
		t.Fatal("bounded text search", facets.Code, facets.Body.String())
	}
	zero := 0
	editLiveConfig(l.s, func(c *config.Config) { c.TraceQuery.TextSearchMaxRecords = &zero })
	if code, _, body := roots(l.admin, "traces", "refund"); code != 400 || !strings.Contains(body, "captured content") {
		t.Fatal("text search off", code, body)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.TraceQuery.TextSearchMaxRecords = nil })

	// --- the request log ---
	logs := func(cookie, query string) (int, string, string) {
		t.Helper()
		got := adminGet(l.s, "/api/v1/admin/logs?limit=100&"+query, cookie)
		var p struct {
			Items []struct {
				RequestID string `json:"request_id"`
				Operation string `json:"operation"`
			} `json:"items"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &p)
		out := []string{}
		for _, row := range p.Items {
			if strings.HasPrefix(row.RequestID, "q-") {
				out = append(out, row.RequestID)
			}
		}
		sort.Strings(out)
		return got.Code, strings.Join(out, ","), got.Body.String()
	}
	l.waitFor("the request log rows", func() bool {
		_, got, _ := logs(l.admin, "")
		return got == "q-acme-bad,q-acme-mail,q-acme-refund,q-globex-refund"
	})
	lq := func(query string) string { return "q=" + url.QueryEscape(query) }
	// Each older parameter and its query select the same rows.
	for parameter, query := range map[string]string{
		"model=public":             "model:public",
		"status=error":             "status:error",
		"status=success":           "status:ok",
		"request_id=q-acme-refund": "request_id:q-acme-refund",
		"key_id=globex":            "key:globex",
		"principal=globex-app":     "principal:globex-app",
		"operation=chat":           "operation:chat",
		"provider=a":               "provider:a",
		"status_code=200":          "http_status:200",
		"team=" + l.globTeam:       "team:" + l.globTeam,
	} {
		c1, old, b1 := logs(l.admin, parameter)
		c2, new, b2 := logs(l.admin, lq(query))
		if c1 != 200 || c2 != 200 || old != new || old == "" && parameter != "status=nothing" {
			t.Fatalf("%s is %q and q=%s is %q\n%s\n%s", parameter, old, query, new, b1, b2)
		}
	}
	wantLogs := func(cookie, query, ids string) {
		t.Helper()
		if code, got, body := logs(cookie, lq(query)); code != 200 || got != ids {
			t.Fatalf("logs %s: %d %q, want %q\n%s", query, code, got, ids, body)
		}
	}
	wantLogs(l.admin, "status:error OR key:globex", "q-acme-bad,q-globex-refund")
	wantLogs(l.admin, "NOT (status:error OR key:globex)", "q-acme-mail,q-acme-refund")
	wantLogs(l.admin, "request_id:(q-acme-mail OR q-acme-bad) -http_status>=400", "q-acme-mail")
	wantLogs(l.admin, "http_status:[400 TO 499]", "q-acme-bad")
	wantLogs(l.admin, "request_id:q-* duration:[0 TO 1h]", "q-acme-bad,q-acme-mail,q-acme-refund,q-globex-refund")
	wantLogs(l.admin, "request_id:q-* -provider:*", "q-acme-bad") // refused before any provider
	// A span field asks the span engine which requests have such a span;
	// an evaluation term, which requests' traces have such a result; text,
	// which requests' captured content holds the phrase.
	wantLogs(l.admin, "guardrail.flagged:true", "q-acme-mail")
	wantLogs(l.admin, "request_id:q-* -guardrail.flagged:true -status:error", "q-acme-refund,q-globex-refund")
	wantLogs(l.admin, "request_id:q-* (guardrail.pii-in.outcome:masked OR status:error)", "q-acme-bad,q-acme-mail")
	wantLogs(l.admin, "evaluation.quality.assessment:fail", "q-acme-refund,q-globex-refund")
	wantLogs(l.admin, "request_id:q-* refund", "q-acme-refund,q-globex-refund")
	wantLogs(l.admin, "refund OR status:error", "q-acme-bad,q-acme-refund,q-globex-refund")
	// A team role reads one team's log; the query never widens it.
	wantLogs(l.acmeUser, "request_id:q-* (refund OR status:error OR key:globex)", "q-acme-bad,q-acme-refund")
	wantLogs(l.globexUser, "request_id:q-* (refund OR status:error OR guardrail.flagged:true)", "q-globex-refund")
	// The query and the parameters narrow the same rows together.
	if _, got, _ := logs(l.admin, "status=error&"+lq("request_id:q-*")); got != "q-acme-bad" {
		t.Fatal("status and q", got)
	}
	// Refusals name the field; a column behind a feature that is off is
	// not a filter.
	for query, part := range map[string]string{"nope:1": "unknown field", "owner:user:u1": "unknown field", "origin:app": "unknown field", "shadow:true": "unknown field", "child.status:error": "traces and spans scope", "ttfb>1s": "unknown field", "cost>1": "unknown field"} {
		if code, _, body := logs(l.admin, lq(query)); code != 400 || !strings.Contains(body, part) {
			t.Fatalf("logs %s: %d %s", query, code, body)
		}
	}
	// The export takes the same query.
	editLiveConfig(l.s, func(c *config.Config) { c.Features["request_log_export"] = true })
	if got := adminGet(l.s, "/api/v1/admin/logs/export?"+lq("request_id:q-* status:error"), l.admin); got.Code != 200 || !strings.Contains(got.Body.String(), "q-acme-bad") || strings.Contains(got.Body.String(), "q-acme-mail") {
		t.Fatal("export", got.Code, got.Body.String())
	}
	// Facets of the request log.
	var facet struct {
		Values []store.FacetCount `json:"values"`
	}
	wantLogs(l.admin, "request_id:q-* tag.env:prod", "q-acme-refund")
	for field, wantValues := range map[string]string{"key": "globex=1,test=3", "status": "error=1,ok=3", "http_status": "", "tag": "env=1", "tag.env": "prod=1"} {
		got := adminGet(l.s, "/api/v1/admin/logs/facets?field="+field+"&"+lq("request_id:q-*"), l.admin)
		if wantValues == "" {
			if got.Code != 400 {
				t.Fatal("a number has no facet", got.Code)
			}
			continue
		}
		facet.Values = nil
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &facet) != nil {
			t.Fatal("log facet", field, got.Code, got.Body.String())
		}
		parts := []string{}
		for _, v := range facet.Values {
			parts = append(parts, v.Value+"="+strconv.FormatInt(v.Count, 10))
		}
		sort.Strings(parts)
		if strings.Join(parts, ",") != wantValues {
			t.Fatal("log facet", field, parts)
		}
	}
	if got := adminGet(l.s, "/api/v1/admin/logs/facets?field=key&"+lq("request_id:q-*"), l.globexUser); got.Code != 200 || strings.Contains(got.Body.String(), `"test"`) || !strings.Contains(got.Body.String(), `"globex"`) {
		t.Fatal("log facet of the other organization", got.Code, got.Body.String())
	}

	// --- the language's own endpoints ---
	for scope, has := range map[string]string{"traces": `"name":"trace.spans"`, "spans": `"name":"span.kind"`, "logs": `"name":"http_status"`, "rules": `"name":"key"`} {
		got := adminGet(l.s, "/api/v1/admin/query/fields?scope="+scope, l.admin)
		if got.Code != 200 || !strings.Contains(got.Body.String(), has) || !strings.Contains(got.Body.String(), `"language":"full"`) {
			t.Fatal("fields", scope, got.Code, got.Body.String())
		}
		if (scope == "rules") == strings.Contains(got.Body.String(), "evaluation.\\u003cname\\u003e.assessment") {
			t.Fatal("evaluation fields of", scope)
		}
	}
	// What a reader may not filter on is not listed for them.
	if got := adminGet(l.s, "/api/v1/admin/query/fields?scope=traces", member); got.Code != 200 || !strings.Contains(got.Body.String(), `"text_search":{"available":false`) {
		t.Fatal("fields for a member", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, "/api/v1/admin/query/fields?scope=traces", l.acmeUser); !strings.Contains(got.Body.String(), `"text_search":{"available":true`) {
		t.Fatal("fields for a content reader", got.Body.String())
	}
	if got := adminGet(l.s, "/api/v1/admin/query/fields?scope=widgets", l.admin); got.Code != 400 {
		t.Fatal("unknown scope", got.Code)
	}
	// Sessions and users are scopes of their own, with their own
	// count of failed results and no text search.
	if got := adminGet(l.s, "/api/v1/admin/query/fields?scope=sessions", l.admin); got.Code != 200 || !strings.Contains(got.Body.String(), "session.failed_evaluations") || !strings.Contains(got.Body.String(), "session.traces") {
		t.Fatal("sessions scope", got.Code, got.Body.String())
	}
	// The evaluations read refuses a filter value outside its set, naming it;
	// a quoted prefix reads a value that holds a space.
	for param, part := range map[string]string{"source=bogus": "source must be one of: llm, code, human, api, feedback, eval, annotation", "assessment=maybe": "assessment must be one of: pass, fail, none", "metric_type=x": "metric_type must be one of", "scope=request": "scope must be one of", "status=done": "status must be one of"} {
		if got := adminGet(l.s, "/api/v1/admin/evaluations?"+param, l.admin); got.Code != 400 || !strings.Contains(got.Body.String(), part) {
			t.Fatal("evaluations", param, got.Code, got.Body.String())
		}
	}
	if got := adminGet(l.s, "/api/v1/admin/evaluations?source=human&assessment=fail&status=ok", l.admin); got.Code != 200 {
		t.Fatal("evaluations with good filters", got.Code, got.Body.String())
	}
	if code, a, body := roots(l.admin, "traces", `name:"POST /v1/chat"*`); code != 200 || a == "" {
		t.Fatal("quoted prefix", code, a, body)
	} else if _, b, _ := roots(l.admin, "traces", `name:"POST /v1/chat/completions"`); a != b {
		t.Fatal("quoted prefix against the exact name", a, b)
	} else if _, c, _ := roots(l.admin, "traces", `name:"POST /v1/chat*"`); c != "" {
		t.Fatal("a star inside quotes is part of the value", c)
	}
	validate := func(cookie, scope, query string) string {
		body, _ := json.Marshal(map[string]string{"scope": scope, "q": query})
		got := l.do(cookie, csrfOf(cookie), "POST", "/api/v1/admin/query/validate", string(body))
		if got.Code != 200 {
			t.Fatal("validate", got.Code, got.Body.String())
		}
		return got.Body.String()
	}
	if got := validate(l.admin, "traces", `status:error   AND (model:a or model:"b c") refund`); !strings.Contains(got, `"valid":true`) || !strings.Contains(got, `"query":"status:error model:(a OR \"b c\") \"refund\""`) || !strings.Contains(got, `"text":true`) {
		t.Fatal("validate", got)
	}
	if got := validate(l.admin, "logs", "nope:1"); !strings.Contains(got, `"valid":false`) || !strings.Contains(got, "unknown field") {
		t.Fatal("validate a refusal", got)
	}
	if got := validate(member, "traces", "refund"); !strings.Contains(got, `"valid":false`) {
		t.Fatal("validate text for a member", got)
	}

	// --- saved views ---
	definition := func(scope, query string) string {
		return `{"schema":1,"scope":"` + scope + `","query":` + strconv.Quote(query) + `,"range":"24h","columns":["model","duration"],"sort":{"field":"at","order":"desc"}}`
	}
	create := func(cookie, body string) (int, savedViewOut, string) {
		t.Helper()
		got := l.do(cookie, csrfOf(cookie), "POST", "/api/v1/admin/views", body)
		var v savedViewOut
		_ = json.Unmarshal(got.Body.Bytes(), &v)
		return got.Code, v, got.Body.String()
	}
	list := func(cookie string) (savedViewList, map[string]savedViewOut) {
		t.Helper()
		got := adminGet(l.s, "/api/v1/admin/views", cookie)
		var p savedViewList
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &p) != nil {
			t.Fatal("views", got.Code, got.Body.String())
		}
		byName := map[string]savedViewOut{}
		for _, v := range p.Items {
			byName[v.Name] = v
		}
		return p, byName
	}
	names := func(cookie string) string {
		_, byName := list(cookie)
		out := []string{}
		for name := range byName {
			out = append(out, name)
		}
		sort.Strings(out)
		return strings.Join(out, ",")
	}
	code, private, body := create(l.acmeUser, `{"name":"Mine","definition":`+definition("traces", "status:error OR fell_back:true")+`}`)
	if code != 201 || private.Visibility != "private" || !private.Own || !private.CanEdit || private.Surface != "traces" || private.Version != 1 {
		t.Fatal("private view", code, body)
	}
	code, teamView, body := create(l.acmeUser, `{"name":"Team errors","visibility":"team","team":"`+l.acmeTeam+`","definition":`+definition("logs", "status:error")+`}`)
	if code != 201 || teamView.Team != l.acmeTeam || teamView.Organization != l.acme || teamView.Surface != "logs" {
		t.Fatal("team view", code, body)
	}
	// Sharing reaches the teams one administers, and an organization only
	// for its administrator.
	for name, tc := range map[string]struct{ cookie, body string }{
		"another organization's team":           {l.acmeUser, `{"name":"x","visibility":"team","team":"` + l.globTeam + `","definition":` + definition("traces", "") + `}`},
		"an organization by a team admin":       {l.acmeUser, `{"name":"x","visibility":"organization","organization":"` + l.acme + `","definition":` + definition("traces", "") + `}`},
		"another organization by its admin":     {l.orgAdmin, `{"name":"x","visibility":"organization","organization":"` + l.globex + `","definition":` + definition("traces", "") + `}`},
		"a team by a member":                    {member, `{"name":"x","visibility":"team","team":"` + l.acmeTeam + `","definition":` + definition("traces", "") + `}`},
		"a team by a gateway-wide viewer":       {viewer, `{"name":"x","visibility":"team","team":"` + l.acmeTeam + `","definition":` + definition("traces", "") + `}`},
		"a private view under a narrow ceiling": {ceiling, `{"name":"x","definition":` + definition("traces", "") + `}`},
	} {
		if code, _, body := create(tc.cookie, tc.body); code != 403 {
			t.Fatal("share with", name, code, body)
		}
	}
	code, orgView, body := create(l.orgAdmin, `{"name":"Acme slow","visibility":"organization","organization":"`+l.acme+`","definition":`+definition("spans", "duration>2s span.kind:provider_attempt")+`}`)
	if code != 201 || orgView.Organization != l.acme || orgView.Team != "" {
		t.Fatal("organization view", code, body)
	}
	if code, _, body := create(member, `{"name":"Member's","definition":`+definition("traces", "model:public")+`}`); code != 201 {
		t.Fatal("a member keeps its own views", code, body)
	}
	if code, _, body := create(l.globexUser, `{"name":"Globex only","visibility":"team","team":"`+l.globTeam+`","definition":`+definition("traces", "customer.org:secret-customer")+`}`); code != 201 {
		t.Fatal("globex view", code, body)
	}
	if code, _, body := create(viewer, `{"name":"Viewer's","definition":`+definition("logs", "")+`}`); code != 201 {
		t.Fatal("a viewer keeps its own views", code, body)
	}
	_ = viewerCSRF
	// Who sees what: one's own, the team's, the organization's; never the
	// other organization's, and never another person's private view.
	for name, tc := range map[string]struct{ cookie, want string }{
		"the author":             {l.acmeUser, "Acme slow,Mine,Team errors"},
		"the organization admin": {l.orgAdmin, "Acme slow,Team errors"},
		"a member":               {member, "Acme slow,Member's,Team errors"},
		"under a ceiling":        {ceiling, "Acme slow,Team errors"},
		"the other organization": {l.globexUser, "Globex only"},
		"a gateway-wide viewer":  {viewer, "Acme slow,Globex only,Team errors,Viewer's"},
		"the administrator":      {l.admin, "Acme slow,Globex only,Team errors"},
	} {
		if got := names(tc.cookie); got != tc.want {
			t.Errorf("views of %s: %q, want %q", name, got, tc.want)
		}
	}
	for name, id := range map[string]string{"a private view": private.ID, "a team's view": teamView.ID, "an organization's view": orgView.ID} {
		if got := adminGet(l.s, "/api/v1/admin/views/"+id, l.globexUser); got.Code != 404 {
			t.Fatal("the other organization reads", name, got.Code)
		}
	}
	if got := adminGet(l.s, "/api/v1/admin/views/"+private.ID, l.admin); got.Code != 404 {
		t.Fatal("the administrator reads a private view", got.Code)
	}
	// A shared view is the team's: its administrators edit it, a member
	// does not; the version guards the write.
	update := func(cookie, id string, version int64, rest string) (int, string) {
		got := l.do(cookie, csrfOf(cookie), "PUT", "/api/v1/admin/views/"+id, `{"version":`+strconv.FormatInt(version, 10)+`,`+rest+`}`)
		return got.Code, got.Body.String()
	}
	teamBody := `"name":"Team errors","visibility":"team","team":"` + l.acmeTeam + `","definition":` + definition("logs", "status:error http_status>=500")
	if code, body := update(member, teamView.ID, 1, teamBody); code != 403 {
		t.Fatal("a member edits a team view", code, body)
	}
	if code, body := update(l.globexUser, teamView.ID, 1, teamBody); code != 404 {
		t.Fatal("the other organization edits a team view", code, body)
	}
	if code, body := update(l.orgAdmin, teamView.ID, 1, teamBody); code != 200 || !strings.Contains(body, `"version":2`) || !strings.Contains(body, "http_status") {
		t.Fatal("the organization admin edits a team view", code, body)
	}
	if code, body := update(l.acmeUser, teamView.ID, 1, teamBody); code != 409 {
		t.Fatal("a stale version", code, body)
	}
	if code, body := update(l.acmeUser, teamView.ID, 2, `"name":"Team errors","visibility":"team","team":"`+l.globTeam+`","definition":`+definition("logs", "")); code != 403 {
		t.Fatal("moving a view to another organization's team", code, body)
	}
	if code, body := update(l.orgAdmin, teamView.ID, 2, `"name":"Team errors","visibility":"private","definition":`+definition("logs", "")); code != 403 {
		t.Fatal("a manager takes another author's team view for themselves", code, body)
	}
	if code, body := update(l.acmeUser, teamView.ID, 2, `"name":"Team errors","visibility":"team","team":"`+l.acmeTeam+`","definition":`+definition("traces", "")); code != 403 {
		t.Fatal("a view changes screen", code, body)
	}
	// The definition is validated: the query must be one the language
	// reads, in its scope.
	for name, tc := range map[string]struct{ def, part string }{
		"an unknown field":     {definition("traces", "nope:1"), "unknown field"},
		"a log field in spans": {definition("spans", "owner:user:u1"), "unknown field"},
		"an unknown scope":     {`{"schema":1,"scope":"sessions","query":"","range":"24h"}`, "scope must be"},
		"an unknown member":    {`{"schema":1,"scope":"traces","query":"","range":"24h","sql":"select 1"}`, "definition fields"},
		"a range":              {`{"schema":1,"scope":"traces","query":"","range":"1y"}`, "range must be"},
		"a lens on the log":    {`{"schema":1,"scope":"logs","query":"","range":"24h","lens":"feedback"}`, "lens belongs"},
	} {
		if code, _, body := create(l.acmeUser, `{"name":"bad","definition":`+tc.def+`}`); code != 422 || !strings.Contains(body, tc.part) {
			t.Fatal("definition with", name, code, body)
		}
	}
	// A team has one default view per screen, set by whoever manages its
	// views; a private view has none.
	if code, body := update(l.orgAdmin, teamView.ID, 2, teamBody+`,"shared_default":true`); code != 200 || !strings.Contains(body, `"shared_default":true`) {
		t.Fatal("team default", code, body)
	}
	if code, body := update(member, teamView.ID, 3, teamBody+`,"shared_default":false`); code != 403 {
		t.Fatal("a member clears the team default", code, body)
	}
	code, second, body := create(l.acmeUser, `{"name":"Team slow","visibility":"team","team":"`+l.acmeTeam+`","shared_default":true,"definition":`+definition("logs", "duration>2s")+`}`)
	if code != 201 {
		t.Fatal("a second team default", code, body)
	}
	if _, byName := list(member); byName["Team errors"].Version != 3 || !byName["Team slow"].SharedDefault || byName["Team errors"].SharedDefault {
		t.Fatal("one default per team and screen", byName["Team errors"], byName["Team slow"])
	}
	if code, _, body := create(l.acmeUser, `{"name":"Mine too","shared_default":true,"definition":`+definition("logs", "")+`}`); code != 422 {
		t.Fatal("a private shared default", code, body)
	}
	if got := l.do(l.acmeUser, csrfOf(l.acmeUser), "DELETE", "/api/v1/admin/views/"+second.ID+"?version=1", ""); got.Code != 204 {
		t.Fatal("remove the second team view", got.Code)
	}
	// A default is each person's own choice among what they see.
	setDefault := func(cookie, body string) int {
		return l.do(cookie, csrfOf(cookie), "PUT", "/api/v1/admin/views/default", body).Code
	}
	if code := setDefault(member, `{"surface":"logs","id":"`+teamView.ID+`"}`); code != 200 {
		t.Fatal("default", code)
	}
	if _, byName := list(member); !byName["Team errors"].Default {
		t.Fatal("the member's default")
	}
	if _, byName := list(l.acmeUser); byName["Team errors"].Default {
		t.Fatal("a default is not shared")
	}
	if code := setDefault(l.globexUser, `{"surface":"logs","id":"`+teamView.ID+`"}`); code != 404 {
		t.Fatal("a default of a view one cannot see", code)
	}
	if code := setDefault(member, `{"surface":"traces","id":"`+teamView.ID+`"}`); code != 403 {
		t.Fatal("a default of another screen", code)
	}
	if code := setDefault(ceiling, `{"surface":"logs","id":"`+teamView.ID+`"}`); code != 403 {
		t.Fatal("a default under a ceiling without saved_views:save", code)
	}
	if code := setDefault(member, `{"surface":"logs","id":null}`); code != 200 {
		t.Fatal("clear default", code)
	}
	// The team moves to the other organization: the view it was given in
	// the former one is no longer its to read, and comes back with it.
	l.exec(`UPDATE gateway_teams SET organization_id=$1 WHERE id=$2`, l.globex, l.acmeTeam)
	if got := names(member); got != "Member's" {
		t.Fatal("views after the team moved:", got)
	}
	if got := adminGet(l.s, "/api/v1/admin/views/"+teamView.ID, member); got.Code != 404 {
		t.Fatal("the team's former view after the move", got.Code)
	}
	l.exec(`UPDATE gateway_teams SET organization_id=$1 WHERE id=$2`, l.acme, l.acmeTeam)
	if got := names(member); got != "Acme slow,Member's,Team errors" {
		t.Fatal("views after the team came back:", got)
	}
	// The bound per person.
	two := 2
	editLiveConfig(l.s, func(c *config.Config) { c.TraceQuery.SavedViewsPerOwner = two })
	if code, _, body := create(l.acmeUser, `{"name":"Third","definition":`+definition("traces", "")+`}`); code != 409 || !strings.Contains(body, "view_capacity") {
		t.Fatal("capacity", code, body)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.TraceQuery.SavedViewsPerOwner = 0 })
	// Removing: the author removes what they shared, a member does not;
	// every write is audited.
	remove := func(cookie, id string, version int64) int {
		return l.do(cookie, csrfOf(cookie), "DELETE", "/api/v1/admin/views/"+id+"?version="+strconv.FormatInt(version, 10), "").Code
	}
	if code := remove(member, teamView.ID, 3); code != 403 {
		t.Fatal("a member removes a team view", code)
	}
	if code := remove(l.acmeUser, teamView.ID, 3); code != 204 {
		t.Fatal("the author removes a team view", code)
	}
	if code := remove(l.admin, orgView.ID, 1); code != 204 {
		t.Fatal("the administrator removes an organization's view", code)
	}
	if n := l.count(`SELECT count(*) FROM gateway_control_audit WHERE action LIKE 'saved_view.%' AND target_id IN ($1,$2)`, "saved_view:"+teamView.ID, "saved_view:"+orgView.ID); n != 6 {
		t.Fatal("audit rows of two views (create, two updates, delete; create, delete):", n)
	}

	// --- an alert rule's query ---
	// A preview's window ends at the current second, cut down: a result
	// written in that same second is after it. Seen once when the whole test
	// reached this point within a second of its last score.
	time.Sleep(1100 * time.Millisecond)
	preview := func(body string) (int, alertPreview, string) {
		got := l.asAdmin("POST", "/api/v1/admin/alert-rules/preview", body)
		var p alertPreview
		_ = json.Unmarshal(got.Body.Bytes(), &p)
		return got.Code, p, got.Body.String()
	}
	alert := func(signal, query string) string {
		return `{"name":"Query rule","scope":"global","mode":"scheduled","signal":"` + signal + `","metric":"count","operator":"gte","threshold":1,"window":"1h","query":` + strconv.Quote(query) + `}`
	}
	for query, matches := range map[string]int64{
		"request_id:q-* status:error":                        1,
		"request_id:q-* (status:error OR key:globex)":        2,
		"request_id:q-* NOT (status:error OR key:globex)":    2,
		"request_id:q-* guardrail.flagged:true":              1, // a span field, through the span engine
		"request_id:q-* evaluation.quality.assessment:fail":  2,
		"request_id:q-* -evaluation.quality:* -status:error": 0,
	} {
		if code, p, body := preview(alert("requests", query)); code != 200 || p.Matches != matches {
			t.Fatalf("alert preview %q: %d, %d matches, want %d\n%s", query, code, p.Matches, matches, body)
		}
	}
	if code, p, body := preview(alert("spans", "span.kind:guardrail guardrail.pii-in.outcome:masked")); code != 200 || p.Matches != 1 {
		t.Fatal("span alert preview", code, p.Matches, body)
	}
	for body, part := range map[string]string{
		alert("requests", "refund"):          "captured content",
		alert("requests", "nope:1"):          "unknown field",
		alert("spans", "child.status:error"): "counts spans by their own fields",
		alert("spans", "owner:user:u1"):      "unknown field",
		`{"name":"Realtime","scope":"global","mode":"realtime","signal":"requests","filters":[{"field":"status_class","values":["5xx"]}],"query":"status:error"}`: "query is for scheduled rules",
	} {
		if code, _, text := preview(body); code != 422 || !strings.Contains(text, part) {
			t.Fatalf("alert rule %s: %d %s", body, code, text)
		}
	}
	// A stored rule runs its query on schedule and says which query fired.
	created := l.asAdmin("POST", "/api/v1/admin/alert-rules", alert("requests", "request_id:q-* status:error"))
	var stored alertRuleOut
	if created.Code != 201 || json.Unmarshal(created.Body.Bytes(), &stored) != nil || !strings.Contains(created.Body.String(), `"query":"request_id:q-* status:error"`) {
		t.Fatal("alert rule", created.Code, created.Body.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	l.s.runAlertRules(ctx, l.s.config.Load())
	if n := l.count(`SELECT count(*) FROM gateway_alerts WHERE rule_id=$1 AND detail->>'query'='request_id:q-* status:error' AND (detail->>'value')::numeric=1`, stored.ID); n != 1 {
		t.Fatal("the rule's alert", n)
	}
	// With the feature off the rule is not run without its query.
	editLiveConfig(l.s, func(c *config.Config) { c.Features[corekit.TraceQueryFlag] = false })
	l.exec(`UPDATE gateway_alert_rule_state SET next_due_at=now()-interval '1 minute' WHERE rule_id=$1`, stored.ID)
	l.s.runAlertRules(ctx, l.s.config.Load())
	var class string
	if err := l.sql.QueryRow(ctx, `SELECT coalesce(error_class,'') FROM gateway_alert_rule_state WHERE rule_id=$1`, stored.ID).Scan(&class); err != nil || class != "query_disabled" {
		t.Fatal("the rule with the feature off", class, err)
	}
	if got := adminGet(l.s, "/api/v1/admin/logs?"+lq("status:error"), l.admin); got.Code != 404 || !strings.Contains(got.Body.String(), "trace_query") {
		t.Fatal("the log's q with the feature off", got.Code, got.Body.String())
	}
}
