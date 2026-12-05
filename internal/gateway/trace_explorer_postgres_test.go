package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// The trace explorer on both span engines, with two
// organizations: the lists, the query, the facets, the Logs tab, the
// permission ladder on the content previews and the flag.

type explorerPage struct {
	Scope  string `json:"scope"`
	Engine string `json:"engine"`
	Data   []struct {
		TeamID        string `json:"team_id"`
		TraceID       string `json:"trace_id"`
		SpanID        string `json:"span_id"`
		Kind          string `json:"kind"`
		RootRequestID string `json:"root_request_id"`
		RequestID     string `json:"request_id"`
		Errors        int    `json:"errors"`
		Spans         int    `json:"spans"`
		Status        string `json:"status"`
		CostUSD       string `json:"cost_usd"`
		Evaluations   *struct {
			Failed  int `json:"failed"`
			Passed  int `json:"passed"`
			Results []struct {
				Name       string `json:"name"`
				Assessment string `json:"assessment"`
			} `json:"results"`
		} `json:"evaluations"`
		Content *rowContent `json:"content"`
	} `json:"data"`
	HasMore      bool                     `json:"has_more"`
	NextCursor   string                   `json:"next_cursor"`
	Cards        []store.EvaluationFigure `json:"cards"`
	ContentShown bool                     `json:"content_shown"`
}

func (l *ladderLab) explore(cookie, query string) (int, explorerPage, string) {
	l.t.Helper()
	got := adminGet(l.s, "/api/v1/admin/traces?"+query, cookie)
	var p explorerPage
	_ = json.Unmarshal(got.Body.Bytes(), &p)
	return got.Code, p, got.Body.String()
}

func q(scope, query string) string {
	return "scope=" + scope + "&q=" + url.QueryEscape(query)
}

func TestTraceExplorerPostgres(t *testing.T)           { runTraceExplorer(t, false) }
func TestTraceExplorerPostgresClickHouse(t *testing.T) { runTraceExplorer(t, true) }

func runTraceExplorer(t *testing.T, analyticsStore bool) {
	l := newLadderLab(t, analyticsStore)
	editLiveConfig(l.s, func(c *config.Config) {
		for i := range c.Keys {
			c.Keys[i].Scopes = append(c.Keys[i].Scopes, "scores:write")
		}
	})
	l.flags(true)
	for _, team := range []string{l.acmeTeam, l.globTeam} {
		if got := l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+team, `{"purposes":["audit","evaluation"],"max_bytes":4096,"media":{"max_items":2}}`); got.Code != 200 {
			t.Fatal("policy", got.Code, got.Body.String())
		}
	}
	// The flag off: every explorer read answers feature_disabled, and the
	// trace reads of the span store keep working.
	for _, path := range []string{"/api/v1/admin/traces", "/api/v1/admin/traces/facets", "/api/v1/admin/traces/fields", "/api/v1/admin/traces/" + strings.Repeat("a", 32) + "/records"} {
		if got := adminGet(l.s, path, l.admin); got.Code != 404 || !strings.Contains(got.Body.String(), "feature_disabled") {
			t.Fatal("flag off", path, got.Code, got.Body.String())
		}
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[traceExplorerFlag] = true })

	// Each request in its own trace (no caller traceparent).
	send := func(token, id, body string, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", id)
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		if want == 200 && w.Code != 200 || want != 200 && w.Code < 400 {
			t.Fatal(id, w.Code, w.Body.String())
		}
	}
	send(testToken, "exp-acme-1", l.chatBody("first acme picture", ladderImage, "image/png", false), 200)
	send(testToken, "exp-acme-2", l.chatBody("second acme question", nil, "", false), 200)
	send(globexToken, "exp-globex-1", l.chatBody(ladderGlobex, ladderImage2, "image/jpeg", false), 200)
	send(testToken, "exp-acme-bad", `{"model":"not-a-model","messages":[{"role":"user","content":"x"}]}`, 400)
	traces := map[string]string{}
	spans := map[string]string{}
	for _, id := range []string{"exp-acme-1", "exp-acme-2", "exp-globex-1", "exp-acme-bad"} {
		l.waitFor("the spans of "+id, func() bool {
			var err error
			traces[id], spans[id], _, err = l.s.traceOfRequest(t.Context(), id, nil)
			return err == nil
		})
	}
	// Results through the public API: each call is itself a request with
	// a trace of its own (POST /v1/scores), which the lists below leave out
	// by name.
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
	score(testToken, `{"name":"quality","metric_type":"score","value":0.1,"assessment":"fail","request_id":"exp-acme-1"}`)
	score(testToken, `{"name":"quality","metric_type":"score","value":0.9,"assessment":"pass","request_id":"exp-acme-2"}`)
	score(testToken, `{"name":"thumbs","metric_type":"boolean","value":1,"assessment":"pass","request_id":"exp-acme-1","source":"feedback","submitter":"user-1"}`)
	score(globexToken, `{"name":"quality","metric_type":"score","value":0.2,"assessment":"fail","request_id":"exp-globex-1"}`)
	l.waitFor("the score requests' own traces", func() bool {
		_, p, _ := l.explore(l.admin, q("traces", `name:"POST /v1/scores"`))
		return len(p.Data) == 4
	})
	const chat = `name:"POST /v1/chat/completions"`
	chatQ := "&q=" + url.QueryEscape(chat)

	wantEngine := "database"
	if analyticsStore {
		wantEngine = "analytics_store"
	}
	ids := func(p explorerPage) string {
		out := []string{}
		for _, d := range p.Data {
			if strings.HasPrefix(d.RootRequestID, "exp-") {
				out = append(out, d.RootRequestID)
			}
		}
		return strings.Join(out, ",")
	}

	// --- Traces, as the global admin: both organizations, newest first. ---
	code, all, raw := l.explore(l.admin, q("traces", ""))
	if code != 200 || all.Engine != wantEngine || ids(all) != "exp-acme-bad,exp-globex-1,exp-acme-2,exp-acme-1" {
		t.Fatal("admin list", code, raw)
	}
	for _, d := range all.Data {
		if d.TeamID == "" || d.Spans == 0 {
			t.Fatal("a row without its team or its span count", raw)
		}
		if d.RootRequestID == "exp-acme-1" && (d.Evaluations == nil || d.Evaluations.Failed != 1 || d.Evaluations.Passed != 1 || len(d.Evaluations.Results) != 2) {
			t.Fatal("the badge of exp-acme-1", raw)
		}
	}
	// --- Two organizations: each reader lists only their own, on every
	// read, and a foreign trace's records answer as a missing one. ---
	for _, tc := range []struct{ name, cookie, want, foreign string }{
		{"acme team admin", l.acmeUser, "exp-acme-bad,exp-acme-2,exp-acme-1", "exp-globex-1"},
		{"acme organization admin", l.orgAdmin, "exp-acme-bad,exp-acme-2,exp-acme-1", "exp-globex-1"},
		{"globex team admin", l.globexUser, "exp-globex-1", "exp-acme-1"},
	} {
		if code, p, raw := l.explore(tc.cookie, q("traces", "")); code != 200 || ids(p) != tc.want {
			t.Fatal(tc.name, "traces", code, ids(p), raw)
		}
		code, p, raw := l.explore(tc.cookie, q("spans", "span.kind:request request_id:exp-*"))
		if code != 200 || len(p.Data) != strings.Count(tc.want, ",")+1 || strings.Contains(raw, tc.foreign) {
			t.Fatal(tc.name, "spans", code, raw)
		}
		// Naming the other organization's team or trace finds nothing.
		other := l.globTeam
		if tc.foreign != "exp-globex-1" {
			other = l.acmeTeam
		}
		for _, query := range []string{"team:" + other, "trace_id:" + traces[tc.foreign], "request_id:" + tc.foreign} {
			if code, p, raw := l.explore(tc.cookie, q("traces", query)); code != 200 || len(p.Data) != 0 {
				t.Fatal(tc.name, "reads the other organization with", query, raw)
			}
		}
		got := adminGet(l.s, "/api/v1/admin/traces/facets?scope=traces"+chatQ, tc.cookie)
		var facets struct {
			Total      int64                         `json:"total"`
			Facets     map[string][]store.FacetCount `json:"facets"`
			Evaluators []store.EvaluationFigure      `json:"evaluators"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &facets)
		if got.Code != 200 || int(facets.Total) != strings.Count(tc.want, ",")+1 || len(facets.Facets["team"]) != 1 || strings.Contains(got.Body.String(), other) {
			t.Fatal(tc.name, "facets", got.Code, got.Body.String())
		}
		for _, f := range facets.Evaluators {
			if f.Name == "quality" && f.Total != int64(1+strings.Count(tc.want, "acme-1")) {
				t.Fatal(tc.name, "evaluator facet counts another organization", got.Body.String())
			}
		}
		if got := adminGet(l.s, "/api/v1/admin/traces/"+traces[tc.foreign]+"/records", tc.cookie); got.Code != 404 {
			t.Fatal(tc.name, "records of a foreign trace", got.Code, got.Body.String())
		}
		if got := adminGet(l.s, "/api/v1/admin/traces/"+traces[strings.Split(tc.want, ",")[len(strings.Split(tc.want, ","))-1]]+"/records", tc.cookie); got.Code != 200 || strings.Contains(got.Body.String(), tc.foreign) {
			t.Fatal(tc.name, "records", got.Code, got.Body.String())
		}
	}

	// A team role's console is told the span store and the explorer are on
	// (the routes above already serve it).
	if got := adminGet(l.s, "/api/v1/admin/config", l.acmeUser); got.Code != 200 || !strings.Contains(got.Body.String(), `"trace_explorer":true`) || !strings.Contains(got.Body.String(), `"span_store":true`) {
		t.Fatal("the team administrator's config lacks the trace flags", got.Code)
	}

	// --- The query. ---
	for query, want := range map[string]string{
		"status:error":                          "exp-acme-bad",
		"status:ok team:" + l.acmeTeam:          "exp-acme-2,exp-acme-1",
		"-status:error -team:" + l.acmeTeam:     "exp-globex-1",
		"trace.errors>=1":                       "exp-acme-bad",
		"trace.errors<1 origin:app":             "exp-globex-1,exp-acme-2,exp-acme-1",
		"request_id:exp-acme-1":                 "exp-acme-1",
		"request_id:exp-glo*":                   "exp-globex-1",
		"trace_id:" + traces["exp-acme-2"]:      "exp-acme-2",
		"model:public status:ok":                "exp-globex-1,exp-acme-2,exp-acme-1",
		"model:pub* -model:public":              "",
		"duration<1h trace.spans>=1":            "exp-acme-bad,exp-globex-1,exp-acme-2,exp-acme-1",
		"duration>1h":                           "",
		"evaluation.quality.assessment:fail":    "exp-globex-1,exp-acme-1",
		"evaluation.any.assessment:pass":        "exp-acme-2,exp-acme-1",
		"-evaluation.quality.assessment:fail":   "exp-acme-bad,exp-acme-2",
		"feedback.thumbs:*":                     "exp-acme-1",
		"feedback.thumbs.value>=1 status:ok":    "exp-acme-1",
		"evaluation.quality.value<0.15":         "exp-acme-1",
		"trace.failed_evaluations>=1":           "exp-globex-1,exp-acme-1",
		"trace.failed_evaluations>=0 " + chat:   "exp-acme-bad,exp-globex-1,exp-acme-2,exp-acme-1",
		"-trace.failed_evaluations>=0":          "",
		"-trace.failed_evaluations>=1 " + chat:  "exp-acme-bad,exp-acme-2",
		"trace.failed_evaluations<=0 status:ok": "exp-acme-2",
		"trace.failed_evaluations:0 status:ok":  "exp-acme-2",
		`name:"POST /v1/chat/completions" AND fell_back:false cache:none guardrail.flagged:false status:error`: "exp-acme-bad",
	} {
		if code, p, raw := l.explore(l.admin, q("traces", query)); code != 200 || ids(p) != want {
			t.Fatalf("query %q: %d %q want %q\n%s", query, code, ids(p), want, raw)
		}
	}
	for query, want := range map[string]int{
		"span.kind:request":                                4,
		"span.kind:request status:error":                   1,
		"span.kind:provider_attempt provider:a":            3,
		"request_id:exp-acme-1 span.kind:request":          1,
		"span.kind:request http_status>=400":               1,
		"span.kind:request tokens.input>=1":                3,
		"span.kind:request key:test":                       3,
		"span.kind:request principal:globex-app":           1,
		"span.kind:request span.subkind:chat":              4,
		"span.kind:request fell_back:true":                 0,
		"span.kind:request agent:planner":                  0,
		"span.kind:request -agent:*":                       4,
		"span.kind:request -fell_back:true":                4,
		"span.kind:request evaluation.any.assessment:fail": 2,
	} {
		if code, p, raw := l.explore(l.admin, q("spans", query+" request_id:exp-*")); code != 200 || len(p.Data) != want {
			t.Fatalf("span query %q: %d rows %d want %d\n%s", query, code, len(p.Data), want, raw)
		}
	}
	// internal=false leaves the gateway's own calls out
	// as a separate filter: a judge's trace drops out of the list, a query
	// naming origin still reaches it, and the reader's query is parsed as
	// written (its own errors and term limit, nothing appended).
	if !analyticsStore {
		l.exec(`UPDATE gateway_trace_summaries SET origin='evaluation' WHERE trace_id=$1`, traces["exp-acme-2"])
		for query, want := range map[string]string{
			"status:ok team:" + l.acmeTeam:                     "exp-acme-1",
			"status:ok team:" + l.acmeTeam + " -origin:helper": "exp-acme-1",
		} {
			if code, p, raw := l.explore(l.admin, q("traces", query)+"&internal=false"); code != 200 || ids(p) != want {
				t.Fatalf("internal=false %q: %d %q want %q\n%s", query, code, ids(p), want, raw)
			}
		}
		// The judge's trace is still found by naming origin (the console
		// sends no internal filter then).
		if _, p, raw := l.explore(l.admin, q("traces", "origin:evaluation")); ids(p) != "exp-acme-2" {
			t.Fatal("origin:evaluation", raw)
		}
		if _, p, _ := l.explore(l.admin, q("traces", "status:ok team:"+l.acmeTeam)+"&internal=true"); ids(p) != "exp-acme-2,exp-acme-1" {
			t.Fatal("internal=true lists the judge's trace", ids(p))
		}
		if code, _, raw := l.explore(l.admin, q("traces", "status:ok")+"&internal=maybe"); code != 400 {
			t.Fatal("internal=maybe", code, raw)
		}
		// The reader's malformed query answers its own error.
		if code, _, raw := l.explore(l.admin, q("traces", `name:"open`)+"&internal=false"); code != 400 || strings.Contains(raw, "origin") {
			t.Fatal("malformed query with internal=false", code, raw)
		}
		// A query at the term limit is not pushed past it.
		full := strings.TrimSpace(strings.Repeat("status:ok ", querylang.MaxTerms))
		if code, _, raw := l.explore(l.admin, q("traces", full)+"&internal=false"); code != 200 {
			t.Fatal("a query at the term limit with internal=false", code, raw)
		}
		l.exec(`UPDATE gateway_trace_summaries SET origin='app' WHERE trace_id=$1`, traces["exp-acme-2"])
	}
	// A span row carries the results of its own span.
	if _, p, raw := l.explore(l.admin, q("spans", "request_id:exp-acme-1 span.kind:request")); p.Data[0].Evaluations == nil || p.Data[0].Evaluations.Failed != 1 || p.Data[0].SpanID != spans["exp-acme-1"] {
		t.Fatal("the span row's results", raw)
	}
	for _, badQuery := range []string{"nope:1", "status:maybe", "duration>fast", "a OR b", "(status:ok)", "free text", `name:"open`, "trace.spans:many", "span.kind:request", "tag.env:prod", "evaluation.x.assessment:great", "trace.failed_evaluations>=x", "status:*"} {
		if code, _, raw := l.explore(l.admin, q("traces", badQuery)); code != 400 || !strings.Contains(raw, "invalid_query") {
			t.Fatal("accepted", badQuery, code, raw)
		}
	}
	for _, badParam := range []string{"scope=sessions", "lens=costs", "from=yesterday", "limit=0", "limit=201", "cursor=abc", "from=2026-01-02T00:00:00Z&to=2026-01-01T00:00:00Z"} {
		if code, _, raw := l.explore(l.admin, badParam); code != 400 {
			t.Fatal("accepted", badParam, code, raw)
		}
	}
	// What a reader cannot see on a row is refused as a filter.
	editLiveConfig(l.s, func(c *config.Config) { c.Features["session_tracking"] = false })
	if code, _, raw := l.explore(l.admin, q("traces", "session:abc")); code != 400 {
		t.Fatal("a hidden field filters", code, raw)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["session_tracking"] = true })
	if code, _, raw := l.explore(l.admin, q("traces", "-session:*")); code != 200 {
		t.Fatal("session filter", code, raw)
	}

	// The largest page is 200 rows, and it is not cut to the default.
	if code, p, raw := l.explore(l.admin, "scope=spans&limit=200"); code != 200 || len(p.Data) < 8 || p.HasMore {
		t.Fatal("limit 200", code, len(p.Data), raw[:200])
	}
	// An evaluation term reads the results of its own range: a range before
	// any result matches nothing, and its negation keeps nothing out.
	if code, p, raw := l.explore(l.admin, q("traces", "evaluation.any.assessment:fail")+"&from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z"); code != 200 || len(p.Data) != 0 {
		t.Fatal("an old range", code, raw)
	}

	// --- Cursor pages: every row once, in order. ---
	seen, cursor := []string{}, ""
	for page := 0; page < 6; page++ {
		code, p, raw := l.explore(l.admin, "scope=traces&limit=1"+chatQ+"&cursor="+cursor)
		if code != 200 || len(p.Data) != 1 {
			t.Fatal("page", page, code, raw)
		}
		seen = append(seen, p.Data[0].RootRequestID)
		if !p.HasMore {
			break
		}
		cursor = p.NextCursor
	}
	if strings.Join(seen, ",") != "exp-acme-bad,exp-globex-1,exp-acme-2,exp-acme-1" {
		t.Fatal("pages", seen)
	}
	spanSeen, cursor := map[string]bool{}, ""
	_, allSpans, _ := l.explore(l.admin, "scope=spans&limit=200")
	for page := 0; page < 40; page++ {
		_, p, raw := l.explore(l.admin, "scope=spans&limit=3&cursor="+cursor)
		for _, d := range p.Data {
			if spanSeen[d.SpanID] {
				t.Fatal("a span twice", raw)
			}
			spanSeen[d.SpanID] = true
		}
		if !p.HasMore {
			break
		}
		cursor = p.NextCursor
	}
	if len(spanSeen) != len(allSpans.Data) || len(spanSeen) < 8 {
		t.Fatal("span pages", len(spanSeen), len(allSpans.Data))
	}

	// --- Lenses and facets. ---
	if code, p, raw := l.explore(l.admin, "scope=traces&lens=evaluations"); code != 200 || len(p.Cards) != 1 || p.Cards[0].Name != "quality" || p.Cards[0].Fail != 2 || p.Cards[0].Pass != 1 {
		t.Fatal("evaluations lens", code, raw)
	}
	if code, p, raw := l.explore(l.admin, "scope=traces&lens=feedback"); code != 200 || len(p.Cards) != 1 || p.Cards[0].Name != "thumbs" || p.Cards[0].Pass != 1 {
		t.Fatal("feedback lens", code, raw)
	}
	got := adminGet(l.s, "/api/v1/admin/traces/facets?scope=traces"+chatQ, l.admin)
	var facets store.TraceFacets
	_ = json.Unmarshal(got.Body.Bytes(), &facets)
	count := func(f store.TraceFacets, name, value string) int64 {
		for _, v := range f.Facets[name] {
			if v.Value == value {
				return v.Count
			}
		}
		return 0
	}
	if got.Code != 200 || facets.Total != 4 || count(facets, "status", "error") != 1 || count(facets, "status", "ok") != 3 || count(facets, "team", l.acmeTeam) != 3 || count(facets, "team", l.globTeam) != 1 ||
		count(facets, "origin", "app") != 4 || count(facets, "fell_back", "false") != 4 || count(facets, "cache", "none") != 4 || count(facets, "model", "public") != 3 || facets.Max["trace.errors"] < 1 {
		t.Fatal("trace facets", got.Code, got.Body.String())
	}
	got = adminGet(l.s, "/api/v1/admin/traces/facets?scope=traces&field=status&q="+url.QueryEscape(chat+" team:"+l.acmeTeam), l.admin)
	facets = store.TraceFacets{}
	_ = json.Unmarshal(got.Body.Bytes(), &facets)
	if got.Code != 200 || facets.Total != 3 || len(facets.Facets) != 1 || count(facets, "status", "ok") != 2 {
		t.Fatal("one facet with a query", got.Code, got.Body.String())
	}
	got = adminGet(l.s, "/api/v1/admin/traces/facets?scope=spans", l.admin)
	facets = store.TraceFacets{}
	_ = json.Unmarshal(got.Body.Bytes(), &facets)
	if got.Code != 200 || int(facets.Total) != len(allSpans.Data) || count(facets, "span.kind", "request") != 8 || count(facets, "status", "error") < 1 || count(facets, "provider", "a") < 3 {
		t.Fatal("span facets", got.Code, got.Body.String())
	}
	// The count over time follows the query and adds up to its total.
	for _, scope := range []string{"traces", "spans"} {
		got = adminGet(l.s, "/api/v1/admin/traces/facets?scope="+scope+"&histogram=true&field=status&q="+url.QueryEscape("team:"+l.acmeTeam), l.admin)
		var h struct {
			Total     int64               `json:"total"`
			Histogram []store.TraceBucket `json:"histogram"`
			Step      int64               `json:"histogram_step_seconds"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &h)
		var sum, failed int64
		for _, b := range h.Histogram {
			sum, failed = sum+b.OK+b.Errors, failed+b.Errors
		}
		if got.Code != 200 || h.Total == 0 || sum != h.Total || failed < 1 || h.Step != 3600 || len(h.Histogram) == 0 {
			t.Fatal("histogram", scope, got.Code, got.Body.String())
		}
	}
	if got := adminGet(l.s, "/api/v1/admin/traces/facets?field=nope", l.admin); got.Code != 400 {
		t.Fatal("an unknown facet", got.Code)
	}
	if got := adminGet(l.s, "/api/v1/admin/traces/fields", l.admin); got.Code != 200 || !strings.Contains(got.Body.String(), `"trace.errors"`) || !strings.Contains(got.Body.String(), `"trace.failed_evaluations"`) {
		t.Fatal("fields", got.Code, got.Body.String())
	}

	// --- The Logs tab: the gateway's records of a span and of the trace. ---
	type recordsView struct {
		Records []store.TraceRecord `json:"records"`
		Counts  map[string]int      `json:"counts"`
	}
	records := func(cookie, path string) (int, recordsView, string) {
		got := adminGet(l.s, "/api/v1/admin/traces/"+path, cookie)
		var v recordsView
		_ = json.Unmarshal(got.Body.Bytes(), &v)
		return got.Code, v, got.Body.String()
	}
	l.waitFor("the request log row of exp-acme-1", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='exp-acme-1'`) == 1
	})
	kinds := func(v recordsView) map[string]int {
		out := map[string]int{}
		for _, r := range v.Records {
			out[r.Kind]++
		}
		return out
	}
	code, whole, raw := records(l.admin, traces["exp-acme-1"]+"/records")
	if k := kinds(whole); code != 200 || k["request_log"] != 1 || k["evaluation"] != 2 || k["content_capture"] != 1 || k["guardrail"] < 1 || whole.Counts["trace"] != len(whole.Records) {
		t.Fatal("trace records", code, raw)
	}
	var attempt string
	read, _, err := l.s.readStoredTrace(t.Context(), traces["exp-acme-1"], nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, sp := range read.Spans {
		if sp.Kind == store.SpanKindProviderAttempt {
			attempt = sp.SpanID
		}
	}
	code, one, raw := records(l.admin, traces["exp-acme-1"]+"/records?span_id="+attempt)
	if code != 200 || one.Counts["span"] != len(one.Records) || one.Counts["span"] >= one.Counts["trace"] || kinds(one)["request_log"] != 0 {
		t.Fatal("span records differ from the trace's", code, raw)
	}
	code, one, raw = records(l.admin, traces["exp-acme-1"]+"/records?scope=span&span_id="+spans["exp-acme-1"])
	if code != 200 || kinds(one)["request_log"] != 1 || kinds(one)["evaluation"] != 2 {
		t.Fatal("request span records", code, raw)
	}
	for _, bad := range []string{"/records?scope=span", "/records?span_id=zz", "/records?scope=all"} {
		if code, _, _ := records(l.admin, traces["exp-acme-1"]+bad); code != 400 {
			t.Fatal("accepted", bad, code)
		}
	}
	if code, _, _ := records(l.admin, traces["exp-acme-1"]+"/records?span_id="+strings.Repeat("0", 16)); code != 404 {
		t.Fatal("a missing span", code)
	}
	// A reader without content_structure:read sees no capture record.
	noneID, none := namedConsoleUser(t, l.s, l.admin, l.csrf, "team_admin", l.acmeTeam)
	textID, text := namedConsoleUser(t, l.s, l.admin, l.csrf, "team_admin", l.acmeTeam)
	structID, structure := namedConsoleUser(t, l.s, l.admin, l.csrf, "team_admin", l.acmeTeam)
	l.s.SetIdentityRepository(&ceilingRepository{Repository: l.s.identityRepository(), ceilings: map[string][]string{
		noneID:   {"session:read", "config:read", "logs:read"},
		textID:   {"session:read", "config:read", "logs:read", "evals:read", permContentStructure, permContentSent},
		structID: {"session:read", "config:read", "logs:read", permContentStructure},
	}}, 4)
	if code, v, raw := records(none, traces["exp-acme-1"]+"/records"); code != 200 || kinds(v)["content_capture"] != 0 || kinds(v)["evaluation"] != 0 || kinds(v)["request_log"] != 1 {
		t.Fatal("records for a reader without content or evaluation permissions", code, raw)
	}

	// --- Content previews follow the ladder (contentAccessFor). ---
	audits := func() int {
		return l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.read'`)
	}
	before := audits()
	if code, p, raw := l.explore(text, q("traces", "request_id:exp-acme-1")); code != 200 || p.ContentShown || p.Data[0].Content != nil {
		t.Fatal("a preview without asking", code, raw)
	}
	if audits() != before {
		t.Fatal("a list without previews wrote a content audit row")
	}
	code, p, raw := l.explore(text, q("traces", "request_id:exp-acme-1")+"&content=true")
	if code != 200 || !p.ContentShown || p.Data[0].Content == nil || p.Data[0].Content.State != "shown" || !strings.Contains(p.Data[0].Content.Input, "first acme picture") || p.Data[0].Content.Output != ladderAnswer {
		t.Fatal("the sent-view reader's preview", code, raw)
	}
	if strings.Contains(raw, ladderReasoning) || strings.Contains(raw, "base64") || strings.Contains(raw, "gateway-media:") {
		t.Fatal("a preview carries reasoning or media", raw)
	}
	if audits() != before+1 {
		t.Fatal("a preview is an audited read", audits()-before)
	}
	if code, p, raw := l.explore(structure, q("traces", "request_id:exp-acme-1")+"&content=true"); code != 200 || p.Data[0].Content == nil || p.Data[0].Content.State != "withheld" || strings.Contains(raw, "first acme picture") {
		t.Fatal("the structure-only reader's preview", code, raw)
	}
	if code, p, raw := l.explore(none, q("traces", "request_id:exp-acme-1")+"&content=true"); code != 200 || p.Data[0].Content != nil || strings.Contains(raw, "first acme picture") {
		t.Fatal("a reader without content permissions", code, raw)
	}
	// The other organization's reader never reaches Acme's content.
	if code, p, raw := l.explore(l.globexUser, q("traces", chat)+"&content=true"); code != 200 || len(p.Data) != 1 || strings.Contains(raw, "acme") {
		t.Fatal("globex previews", code, raw)
	}
	if audits() != before+2 {
		t.Fatal("withheld previews must not be audited as reads", audits()-before)
	}
	// The reveal now also answers the conversation for a raw reader, and
	// only what the ladder gives for a text reader.
	acmeCapture := l.captureID(l.acmeTeam, "exp-acme-1")
	if _, _, raw := l.reveal(l.acmeUser, acmeCapture); !strings.Contains(raw, `"conversation"`) || !strings.Contains(raw, `"answer":"`+ladderAnswer) || !strings.Contains(raw, "gateway-media:") {
		t.Fatal("the raw reader's conversation", raw)
	}
	if _, _, raw := l.reveal(text, acmeCapture); strings.Contains(raw, `"conversation"`) || strings.Contains(raw, "gateway-media:") || strings.Contains(raw, ladderReasoning) {
		t.Fatal("the text reader got the raw reader's fields", raw)
	}
	// Money follows usage_valuation and analytics:read, as on the trace.
	if _, p, raw := l.explore(none, q("traces", "")); len(p.Data) == 0 || strings.Contains(raw, `"cost_usd"`) {
		t.Fatal("cost shown without analytics:read", raw)
	}
	if code, _, raw := l.explore(none, q("traces", "cost>0")); code != 400 {
		t.Fatal("cost filters without analytics:read", code, raw)
	}
	if code, _, raw := l.explore(none, q("traces", "evaluation.any.assessment:fail")); code != 400 {
		t.Fatal("evaluation terms without evals:read", code, raw)
	}
	if _, p, raw := l.explore(none, q("traces", "request_id:exp-acme-1")); len(p.Data) != 1 || p.Data[0].Evaluations != nil {
		t.Fatal("results shown without evals:read", raw)
	}
}
