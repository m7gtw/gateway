package gateway

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// The follow-up of custom dashboards against a real database, and
// with the analytics store answering spans and evaluation results: the
// organization field of the query language, organization dashboards read
// by it for a reader of more than 32 teams, table widgets, the experiments
// source with its run dimension, the widget library and its links, the
// built-in dashboards and the copy of a dashboard, each across two
// organizations.

type tableOut struct {
	Columns     []string          `json:"columns"`
	Rows        [][]any           `json:"rows"`
	Units       map[string]string `json:"units"`
	GroupsTotal any               `json:"groups_total"`
	Query       string            `json:"query"`
	Value       any               `json:"value"`
}

func (l *qualityLab) preview(cookie, csrf, body string) (tableOut, string) {
	l.t.Helper()
	got := l.do(cookie, csrf, "POST", "/api/v1/admin/dashboards/preview", body)
	var out tableOut
	if got.Code == 200 {
		if err := json.Unmarshal(got.Body.Bytes(), &out); err != nil {
			l.t.Fatal(err)
		}
	}
	return out, statusCode(got) + " " + got.Body.String()
}

func TestDashboardFollowUpPostgres(t *testing.T)           { runDashboardFollowUp(t, false) }
func TestDashboardFollowUpPostgresClickHouse(t *testing.T) { runDashboardFollowUp(t, true) }

func runDashboardFollowUp(t *testing.T, analyticsStore bool) {
	l := newQualityLab(t, analyticsStore)
	const base = "/api/v1/admin/dashboards"
	const library = "/api/v1/admin/dashboard-widgets"
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{config.CustomDashboardsFlag, traceExplorerFlag, corekit.TraceQueryFlag} {
			c.Features[f] = true
		}
	})
	if got := l.send(testToken, "POST", "/v1/chat/completions", "res-acme-2", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	l.scoreOK(testToken, `{"request_id":"res-acme-1","name":"helpful","data_type":"boolean","value":1}`)
	l.scoreOK(globexToken, `{"request_id":"res-globex-1","name":"helpful","data_type":"boolean","value":1}`)
	// Each tenant ends with two traces: the shared chat trace and the trace
	// of its own POST /v1/scores call. The span writer stores the score
	// calls' traces asynchronously, so the counts below are read only once
	// both are written; reading earlier counted one trace for a tenant
	// and two a moment later.
	// The score calls are requests too (a control request writes a usage
	// row): acme has 2 chat + 1 score requests, globex 1 + 1, together 5.
	l.waitFor("the requests, results and spans", func() bool {
		a := l.query(l.admin, "metrics=requests")
		b := l.query(l.admin, "group_by=evaluation&metrics=evaluations")
		_, _, _, err := l.s.traceOfRequest(t.Context(), "res-acme-2", nil)
		return err == nil && len(a.Rows) == 1 && a.Rows[0][0] == float64(5) && len(b.Rows) == 1 && b.Rows[0][1] == float64(2) &&
			l.chartTotal(l.acmeUser, "") == float64(2) && l.chartTotal(l.globexUser, "") == float64(2)
	})

	// --- the organization field of the query language ---
	acmeTraces, allTraces := l.chartTotal(l.acmeUser, ""), l.chartTotal(l.admin, "")
	if acmeTraces == float64(0) || acmeTraces == allTraces {
		t.Fatal("the tenants' traces do not differ:", acmeTraces, allTraces)
	}
	if got := l.chartTotal(l.admin, `organization:"`+l.acme+`"`); got != acmeTraces {
		t.Fatalf("organization term = %v, want %v", got, acmeTraces)
	}
	if got := l.chartTotal(l.admin, `-organization:`+l.acme+` organization:`+l.globex); got != l.chartTotal(l.globexUser, "") {
		t.Fatalf("negated organization term = %v", got)
	}
	// A reader of one organization names the other and reads nothing.
	if got := l.chartTotal(l.acmeUser, `organization:`+l.globex); got != float64(0) {
		t.Fatalf("another tenant's organization = %v", got)
	}
	spans := func(cookie, q string) float64 {
		t.Helper()
		got := adminGet(l.s, "/api/v1/admin/traces/chart?by=none&metric=count&scope=spans&q="+url.QueryEscape(q), cookie)
		var out struct {
			Series []struct {
				Total float64 `json:"total"`
			} `json:"series"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
			t.Fatal("span chart", got.Code, got.Body.String())
		}
		if len(out.Series) == 0 {
			return 0
		}
		return out.Series[0].Total
	}
	if a, b := spans(l.admin, "organization:"+l.acme), spans(l.acmeUser, ""); a == 0 || a != b {
		t.Fatalf("spans of the organization = %v, the member's = %v", a, b)
	}
	logs := func(cookie, q string) int {
		t.Helper()
		got := adminGet(l.s, "/api/v1/admin/logs?q="+url.QueryEscape(q), cookie)
		var out struct {
			Events []json.RawMessage `json:"items"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
			t.Fatal("logs", got.Code, got.Body.String())
		}
		return len(out.Events)
	}
	// Acme's score call is a logged request too: 2 chat + 1 score.
	if n := logs(l.admin, "organization:"+l.acme); n != 3 {
		t.Fatal("request log rows of the organization:", n)
	}
	for _, q := range []string{"organization:*", "organization:acme*"} {
		if got := adminGet(l.s, "/api/v1/admin/traces/chart?q="+url.QueryEscape(q), l.admin); statusCode(got) != "400 invalid_query" {
			t.Fatal(q, statusCode(got), got.Body.String())
		}
	}
	if !analyticsStore {
		// A row that records no organization counts for the organization
		// its team is in now: the rule of the usage query.
		l.exec(`UPDATE gateway_trace_summaries SET organization_id=NULL WHERE team_id=$1`, l.acmeTeam)
		if got := l.chartTotal(l.admin, "organization:"+l.acme); got != acmeTraces {
			t.Fatalf("unrecorded rows of the organization = %v, want %v", got, acmeTraces)
		}
		if got := l.chartTotal(l.admin, "organization:"+l.globex); got != l.chartTotal(l.globexUser, "") {
			t.Fatalf("unrecorded rows counted for another organization: %v", got)
		}
	}

	// --- an organization's dashboard for a reader of more than 32 teams ---
	// A console user belongs to at most 20 teams, so the reader of more
	// than 32 is the organization admin (and the global admin): the
	// organization has 40 teams here.
	for i := range 39 {
		l.team("Acme extra "+strconv.Itoa(i), l.acme)
	}
	if n := l.count(`SELECT count(*) FROM gateway_teams WHERE organization_id=$1 AND deleted_at IS NULL`, l.acme); n != 40 {
		t.Fatal("teams of the organization:", n)
	}
	_, secret := l.user(`{"name":"Acme reader","role":"team_viewer","organization_id":"` + l.acme + `","team_ids":["` + l.acmeTeam + `"]}`)
	wide, _ := l.login(secret)
	const orgWidgets = `[
 {"id":"w_requests","type":"single_metric","title":"Requests","source":"usage","metric":"requests"},
 {"id":"w_traces","type":"single_metric","title":"Traces","source":"traces","metric":"count","scope":"traces","query":"status:ok OR status:error"},
 {"id":"w_table","type":"table","title":"Teams","source":"usage","metrics":["requests","errors","p95_latency_ms"],"group_by":"team","limit":5},
 {"id":"w_models","type":"table","title":"Models","source":"traces","metric":"count","scope":"traces","group_by":"team"}
]`
	org := decodeDashboard(t, l.do(l.orgAdmin, l.orgAdminCSRF, "POST", base, dashboardBodyJSON("Acme overview", `"visibility":"organization","organization":"`+l.acme+`",`, orgWidgets)), 201)
	for who, cookie := range map[string]string{"a team reader": wide, "organization admin of 40 teams": l.orgAdmin, "global admin": l.admin, "member": l.acmeUser} {
		// Both sources read the same organization by the same rule.
		if w := l.widget(cookie, org.ID, "w_requests"); w.Value != float64(3) {
			t.Fatalf("%s, usage widget = %+v", who, w)
		}
		w := l.widget(cookie, org.ID, "w_traces")
		if w.Value != acmeTraces || w.Query != `organization:"`+l.acme+`" (status:ok OR status:error)` {
			t.Fatalf("%s, traces widget = %+v", who, w)
		}
	}
	if got := adminGet(l.s, base+"/"+org.ID+"/widgets/w_traces/data", l.globexUser); statusCode(got) != "404 dashboard_not_found" {
		t.Fatal("other tenant reads the organization's widget:", statusCode(got))
	}

	// --- table widgets ---
	var table tableOut
	got := adminGet(l.s, base+"/"+org.ID+"/widgets/w_table/data", l.admin)
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &table) != nil {
		t.Fatal("table", got.Code, got.Body.String())
	}
	if strings.Join(table.Columns, ",") != "team,requests,errors,p95_latency_ms" || len(table.Rows) != 1 || table.Rows[0][0] != l.acmeTeam || table.Rows[0][1] != float64(3) || table.Units["p95_latency_ms"] != "ms" {
		t.Fatalf("usage table = %+v", table)
	}
	table = tableOut{}
	got = adminGet(l.s, base+"/"+org.ID+"/widgets/w_models/data", l.admin)
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &table) != nil || len(table.Rows) != 1 || table.Rows[0][0] != l.acmeTeam || table.Rows[0][1] != acmeTraces {
		t.Fatalf("traces table = %d %s", got.Code, got.Body.String())
	}
	// The global admin's private table reads both tenants.
	if out, raw := l.preview(l.admin, l.csrf, `{"widget":{"type":"table","title":"Teams","source":"usage","metric":"requests","group_by":"team"}}`); len(out.Rows) != 2 {
		t.Fatal("private table:", raw)
	}
	for name, widget := range map[string]string{
		"table without rows":      `{"type":"table","title":"x","source":"usage","metric":"requests"}`,
		"table of mixed metrics":  `{"type":"table","title":"x","source":"usage","metrics":["requests","pass_rate"],"group_by":"model"}`,
		"table too long":          `{"type":"table","title":"x","source":"usage","metric":"requests","group_by":"model","limit":51}`,
		"metrics off a table":     `{"type":"single_metric","title":"x","source":"usage","metrics":["requests"]}`,
		"experiments of requests": `{"type":"single_metric","title":"x","source":"experiments","metric":"requests"}`,
		"experiments by origin":   `{"type":"table","title":"x","source":"experiments","metric":"evaluations","group_by":"origin"}`,
		"run of requests":         `{"type":"table","title":"x","source":"usage","metric":"requests","group_by":"experiment_run"}`,
		"link with content":       `{"library":"lw_0123456789abcdef01234567","title":"x"}`,
	} {
		if _, raw := l.preview(l.admin, l.csrf, `{"widget":`+widget+`}`); !strings.HasPrefix(raw, "422 invalid_dashboard_definition") {
			t.Fatalf("%s: %s", name, raw)
		}
	}

	// --- the experiments source and its run dimension ---
	// Live results are not experiment results.
	if out, raw := l.preview(l.admin, l.csrf, `{"widget":{"type":"single_metric","title":"x","source":"experiments","metric":"evaluations"}}`); out.Value != float64(0) {
		t.Fatal("experiments of live traffic:", raw)
	}
	// A result of live traffic has no run: the dimension is empty for it.
	if a := l.query(l.admin, "group_by=experiment_run&metrics=evaluations"); len(a.Rows) != 1 || a.Rows[0][0] != "" || a.Rows[0][1] != float64(2) {
		t.Fatalf("runs of live traffic = %+v", a.Rows)
	}
	if a := l.query(l.admin, "non_empty=experiment_run&group_by=experiment_run&metrics=evaluations"); len(a.Rows) != 0 {
		t.Fatalf("runs among live traffic = %+v", a.Rows)
	}
	if !analyticsStore {
		l.exec(`UPDATE gateway_eval_scores SET run_id='run_acme_1' WHERE name='helpful' AND team_id=$1`, l.acmeTeam)
		l.exec(`UPDATE gateway_eval_scores SET run_id='run_globex_1' WHERE name='helpful' AND team_id=$1`, l.globTeam)
		out, raw := l.preview(l.admin, l.csrf, `{"widget":{"type":"table","title":"Runs","source":"experiments","metrics":["evaluations","pass_rate","judge_cost_usd"],"group_by":"experiment_run"}}`)
		if len(out.Rows) != 2 || strings.Join(out.Columns, ",") != "experiment_run,evaluations,pass_rate,judge_cost_usd" {
			t.Fatal("runs:", raw)
		}
		// Each tenant reads its own runs.
		out, raw = l.preview(l.acmeUser, l.acmeUserCSRF, `{"widget":{"type":"table","title":"Runs","source":"experiments","metrics":["evaluations","pass_rate"],"group_by":"experiment_run"}}`)
		if len(out.Rows) != 1 || out.Rows[0][0] != "run_acme_1" || out.Rows[0][1] != float64(1) {
			t.Fatal("a tenant's runs:", raw)
		}
		// And production figures still leave them out.
		if a := l.query(l.admin, "group_by=evaluation&metrics=evaluations"); len(a.Rows) != 0 {
			t.Fatalf("experiment results in production figures: %+v", a.Rows)
		}
	}

	// --- the widget library ---
	entry := func(cookie, csrf, placement, title string, status int) (id string, version int64) {
		t.Helper()
		got := l.do(cookie, csrf, "POST", library, `{`+placement+`"widget":{"type":"single_metric","title":"`+title+`","source":"usage","metric":"requests"}}`)
		var out struct {
			ID      string `json:"id"`
			Version int64  `json:"version"`
		}
		if got.Code != status || status == 201 && json.Unmarshal(got.Body.Bytes(), &out) != nil {
			t.Fatalf("library widget %q: %s", title, statusCode(got)+" "+got.Body.String())
		}
		return out.ID, out.Version
	}
	own, _ := entry(l.acmeUser, l.acmeUserCSRF, "", "Mine", 201)
	team, teamVersion := entry(l.acmeUser, l.acmeUserCSRF, `"visibility":"team","team":"`+l.acmeTeam+`",`, "Acme requests", 201)
	orgEntry, _ := entry(l.orgAdmin, l.orgAdminCSRF, `"visibility":"organization","organization":"`+l.acme+`",`, "Acme organization requests", 201)
	entry(l.globexUser, l.globexUserCSRF, `"visibility":"team","team":"`+l.acmeTeam+`",`, "Planted", 403)
	foreign, _ := entry(l.globexUser, l.globexUserCSRF, `"visibility":"team","team":"`+l.globTeam+`",`, "Globex requests", 201)
	// The other tenant reads, changes and removes none of them.
	for _, id := range []string{own, team, orgEntry} {
		if got := adminGet(l.s, library+"/"+id, l.globexUser); statusCode(got) != "404 library_widget_not_found" {
			t.Fatal("other tenant reads a library widget:", statusCode(got))
		}
		if got := l.do(l.globexUser, l.globexUserCSRF, "DELETE", library+"/"+id+"?version=1", ""); statusCode(got) != "404 library_widget_not_found" {
			t.Fatal("other tenant removes a library widget:", statusCode(got))
		}
	}
	if got := adminGet(l.s, library, l.globexUser); got.Code != 200 || strings.Contains(got.Body.String(), "Acme") || !strings.Contains(got.Body.String(), "Globex requests") {
		t.Fatal("other tenant's library:", got.Body.String())
	}
	link := func(ids ...string) string {
		parts := []string{}
		for i, id := range ids {
			parts = append(parts, `{"id":"w_link`+strconv.Itoa(i)+`","library":"`+id+`","size":"large"}`)
		}
		return "[" + strings.Join(parts, ",") + "]"
	}
	// A team's dashboard links the team's and its organization's widgets;
	// never a private one, nor another tenant's.
	for name, id := range map[string]string{"a private widget": own, "another tenant's widget": foreign, "a missing widget": "lw_0123456789abcdef01234567"} {
		if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", base, dashboardBodyJSON("Linked", `"visibility":"team","team":"`+l.acmeTeam+`",`, link(id))); statusCode(got) != "422 invalid_dashboard_definition" {
			t.Fatal("a team dashboard links", name, statusCode(got))
		}
	}
	first := decodeDashboard(t, l.do(l.acmeUser, l.acmeUserCSRF, "POST", base, dashboardBodyJSON("Linked one", `"visibility":"team","team":"`+l.acmeTeam+`",`, link(team, orgEntry))), 201)
	second := decodeDashboard(t, l.do(l.acmeUser, l.acmeUserCSRF, "POST", base, dashboardBodyJSON("Linked two", "", link(team, own))), 201)
	if got := adminGet(l.s, base+"/"+first.ID, wide); got.Code != 200 || !strings.Contains(got.Body.String(), `"Acme requests"`) || !strings.Contains(got.Body.String(), `"Acme organization requests"`) {
		t.Fatal("a member's view of the links:", got.Code, got.Body.String())
	}
	for _, d := range []string{first.ID, second.ID} {
		if w := l.widget(l.acmeUser, d, "w_link0"); w.Value != float64(3) || w.Unit != "count" {
			t.Fatalf("linked widget = %+v", w)
		}
	}
	// One change to the library widget reaches both dashboards.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", library+"/"+team, `{"version":`+strconv.FormatInt(teamVersion, 10)+`,"visibility":"team","team":"`+l.acmeTeam+`","widget":{"type":"single_metric","title":"Acme errors","source":"usage","metric":"errors"}}`); got.Code != 200 {
		t.Fatal("update library widget:", got.Code, got.Body.String())
	}
	for _, d := range []string{first.ID, second.ID} {
		got := adminGet(l.s, base+"/"+d+"/widgets/w_link0/data", l.acmeUser)
		if got.Code != 200 || !strings.Contains(got.Body.String(), `"metric":"errors"`) || !strings.Contains(got.Body.String(), `"value":0`) {
			t.Fatal("the change did not reach", d, got.Body.String())
		}
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", library+"/"+team, `{"version":1,"widget":{"type":"single_metric","title":"Stale","source":"usage","metric":"errors"}}`); statusCode(got) != "409 version_conflict" {
		t.Fatal("stale library save:", statusCode(got))
	}
	// A link whose widget is gone says so; the rest of the dashboard reads.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "DELETE", library+"/"+team+"?version=2", ""); got.Code != 204 {
		t.Fatal("remove library widget:", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, base+"/"+first.ID+"/widgets/w_link0/data", l.acmeUser); statusCode(got) != "404 library_widget_not_found" {
		t.Fatal("a link to a removed widget:", statusCode(got))
	}
	if w := l.widget(l.acmeUser, first.ID, "w_link1"); w.Value != float64(3) {
		t.Fatalf("the other link = %+v", w)
	}

	// --- built-in dashboards and the copy ---
	got = adminGet(l.s, base, l.acmeUser)
	var listed struct {
		Builtin []dashboardOut `json:"builtin"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &listed) != nil {
		t.Fatal(got.Code, got.Body.String())
	}
	names := []string{}
	for _, b := range listed.Builtin {
		names = append(names, b.ID)
		if b.CanEdit || b.CanDelete {
			t.Fatalf("a built-in dashboard can be changed: %+v", b)
		}
	}
	// Cost needs usage_valuation, which this gateway has off.
	if strings.Join(names, ",") != "dbb_traffic,dbb_latency,dbb_quality,dbb_traces" {
		t.Fatal("built-in dashboards:", names)
	}
	if got := adminGet(l.s, base+"/dbb_cost", l.acmeUser); statusCode(got) != "404 dashboard_not_found" {
		t.Fatal("a built-in dashboard whose feature is off:", statusCode(got))
	}
	for _, b := range builtinDashboards {
		c := l.s.config.Load()
		restore := map[string]bool{}
		for _, f := range b.needs {
			restore[f] = c.Features[f]
		}
		editLiveConfig(l.s, func(c *config.Config) {
			for _, f := range b.needs {
				c.Features[f] = true
			}
		})
		if got := adminGet(l.s, base+"/"+b.id, l.acmeUser); got.Code != 200 || !strings.Contains(got.Body.String(), `"builtin":true`) {
			t.Fatal(b.id, got.Code, got.Body.String())
		}
		editLiveConfig(l.s, func(c *config.Config) {
			for f, on := range restore {
				c.Features[f] = on
			}
		})
	}
	// It reads with the reader's own permissions: each tenant its own.
	// The score calls are requests too: acme made 2 chat + 1 score, globex 1 + 1.
	for cookie, want := range map[string]float64{l.acmeUser: 3, l.globexUser: 2, l.admin: 5} {
		if w := l.widget(cookie, "dbb_traffic", "w_requests"); w.Value != want {
			t.Fatalf("built-in widget = %+v, want %v", w, want)
		}
	}
	// It is read-only, and a team makes it its own by copying it.
	for _, attempt := range [][2]string{{"PUT", base + "/dbb_traffic"}, {"DELETE", base + "/dbb_traffic?version=1"}, {"POST", base + "/dbb_traffic/versions/1/restore"}} {
		if got := l.do(l.admin, l.csrf, attempt[0], attempt[1], `{"version":1,"name":"x","definition":{"schema":1,"range":"24h","widgets":[]}}`); got.Code != 400 {
			t.Fatal("a built-in dashboard takes", attempt[0], statusCode(got))
		}
	}
	copied := decodeDashboard(t, l.do(l.acmeUser, l.acmeUserCSRF, "POST", base+"/dbb_traffic/copy", `{"name":"Acme traffic","visibility":"team","team":"`+l.acmeTeam+`"}`), 201)
	if copied.Visibility != "team" || copied.Team != l.acmeTeam || copied.Widgets != 6 || copied.Version != 1 || !copied.CanEdit {
		t.Fatalf("copy = %+v", copied)
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "POST", base+"/dbb_traffic/copy", `{"name":"Planted","visibility":"team","team":"`+l.acmeTeam+`"}`); statusCode(got) != "403 role_forbidden" {
		t.Fatal("other tenant copies into the team:", statusCode(got))
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "POST", base+"/"+copied.ID+"/copy", `{"name":"Taken"}`); statusCode(got) != "404 dashboard_not_found" {
		t.Fatal("other tenant copies the team's dashboard:", statusCode(got))
	}
	// A copy keeps a link where its audience reads the library widget,
	// takes the widget itself where only the source's audience does (a
	// private widget in a copy shared with the team), and leaves out a link
	// that no longer holds (the widget removed above).
	wider := l.do(l.acmeUser, l.acmeUserCSRF, "POST", base+"/"+second.ID+"/copy", `{"name":"Wider","visibility":"team","team":"`+l.acmeTeam+`"}`)
	if d := decodeDashboard(t, wider, 201); d.Widgets != 1 || strings.Contains(wider.Body.String(), `"library"`) || !strings.Contains(wider.Body.String(), `"title":"Mine"`) {
		t.Fatal("a copy with links:", wider.Body.String())
	}
	kept := l.do(l.acmeUser, l.acmeUserCSRF, "POST", base+"/"+first.ID+"/copy", `{"name":"Same audience","visibility":"team","team":"`+l.acmeTeam+`"}`)
	if d := decodeDashboard(t, kept, 201); d.Widgets != 1 || !strings.Contains(kept.Body.String(), `"library":"`+orgEntry+`"`) {
		t.Fatal("a copy for the same audience:", kept.Body.String())
	}
	// What a reader may do to a linked widget comes with the dashboard.
	if got := adminGet(l.s, base+"/"+first.ID, l.orgAdmin); got.Code != 200 || !strings.Contains(got.Body.String(), `"can_edit":true`) {
		t.Fatal("the organization admin's own library widget on a team dashboard:", got.Body.String())
	}
	// The author of a team's dashboard who leaves the organization keeps
	// the dashboard's row, and reads none of the library it linked there.
	l.exec(`UPDATE gateway_teams SET organization_id=$2 WHERE id=$1`, l.acmeTeam, l.globex)
	if got := adminGet(l.s, base+"/"+first.ID, l.acmeUser); got.Code == 200 && strings.Contains(got.Body.String(), "Acme organization requests") {
		t.Fatal("a library widget of the former organization is read through an old link:", got.Body.String())
	}
	if got := adminGet(l.s, base+"/"+first.ID+"/widgets/w_link1/data", l.acmeUser); got.Code == 200 {
		t.Fatal("a linked widget of the former organization is answered:", got.Body.String())
	}
	l.exec(`UPDATE gateway_teams SET organization_id=$2 WHERE id=$1`, l.acmeTeam, l.acme)
}

// The built-in dashboards are valid definitions, each within the default
// widget bound, and none names a product other than this one.
func TestBuiltinDashboardsAreValid(t *testing.T) {
	c := &config.Config{Features: map[string]bool{}}
	for _, b := range builtinDashboards {
		for _, f := range b.needs {
			c.Features[f] = true
		}
	}
	seen := map[string]bool{}
	for _, b := range builtinDashboards {
		d, ok := builtinDashboardOf(c, b.id, true)
		if !ok || !dashboardBuiltinIDPattern.MatchString(b.id) || seen[b.id] || d.Widgets == 0 || d.Widgets > config.DashboardsDefaultWidgets {
			t.Fatalf("built-in dashboard %s is not valid", b.id)
		}
		seen[b.id] = true
	}
	if _, ok := builtinDashboardOf(&config.Config{Features: map[string]bool{}}, "dbb_cost", false); ok {
		t.Fatal("a built-in dashboard is offered without its feature")
	}
}
