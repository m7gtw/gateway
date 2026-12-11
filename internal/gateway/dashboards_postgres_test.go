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
)

// Custom dashboards against a real database, and with the analytics
// store answering evaluation metrics and spans: the definition's schema,
// versions and restore, who sees and shares what across two organizations,
// and that a widget's figure is the usage query's own number for the
// reader who asks.

type dashboardOut struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Visibility   string          `json:"visibility"`
	Team         string          `json:"team"`
	Organization string          `json:"organization"`
	Definition   json.RawMessage `json:"definition"`
	Widgets      int             `json:"widgets"`
	Version      int64           `json:"version"`
	CanEdit      bool            `json:"can_edit"`
	CanDelete    bool            `json:"can_delete"`
	Own          bool            `json:"own"`
}

type widgetOut struct {
	Value       any    `json:"value"`
	Unit        string `json:"unit"`
	Bucket      string `json:"bucket"`
	GroupsTotal any    `json:"groups_total"`
	Query       string `json:"query"`
	Series      []struct {
		Key    string `json:"key"`
		Total  any    `json:"total"`
		Points []struct {
			At    string `json:"at"`
			Value any    `json:"value"`
		} `json:"points"`
	} `json:"series"`
	Reads []string `json:"reads"`
	Scope struct {
		Visibility string `json:"visibility"`
	} `json:"scope"`
}

const dashboardWidgets = `[
 {"id":"w_requests","type":"single_metric","title":"Requests","source":"usage","metric":"requests"},
 {"id":"w_bymodel","type":"time_series","title":"Requests by team","description":"Per hour","source":"usage","metric":"requests","group_by":"team","bucket":"hour","chart":"bar"},
 {"id":"w_note","type":"markdown","title":"Read me","text":"# On call\nAsk **ops**."},
 {"id":"w_quality","type":"single_metric","title":"Helpful","source":"usage","metric":"evaluations","filters":{"evaluation":["helpful"]}},
 {"id":"w_traces","type":"single_metric","title":"Traces","source":"traces","metric":"count","scope":"traces","query":""},
 {"id":"w_spans","type":"time_series","title":"Spans by status","source":"traces","metric":"count","scope":"spans","query":"status:ok OR status:error","group_by":"status"}
]`

func dashboardBodyJSON(name, placement, widgets string) string {
	return `{"name":"` + name + `",` + placement + `"definition":{"schema":1,"range":"24h","widgets":` + widgets + `}}`
}

func decodeDashboard(t *testing.T, got *httptest.ResponseRecorder, status int) dashboardOut {
	t.Helper()
	var d dashboardOut
	if got.Code != status || json.Unmarshal(got.Body.Bytes(), &d) != nil {
		t.Fatalf("dashboard: status %d, want %d: %s", got.Code, status, got.Body.String())
	}
	return d
}

func (l *qualityLab) widget(cookie, dashboard, widget string) widgetOut {
	l.t.Helper()
	got := adminGet(l.s, "/api/v1/admin/dashboards/"+dashboard+"/widgets/"+widget+"/data", cookie)
	var out widgetOut
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
		l.t.Fatalf("widget %s: %d %s", widget, got.Code, got.Body.String())
	}
	return out
}

// chartTotal is the trace explorer's own count of traces for a reader.
func (l *qualityLab) chartTotal(cookie, query string) any {
	l.t.Helper()
	got := adminGet(l.s, "/api/v1/admin/traces/chart?by=none&internal=false&metric=count&scope=traces&q="+url.QueryEscape(query), cookie)
	var out struct {
		Series []struct {
			Total any `json:"total"`
		} `json:"series"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
		l.t.Fatal("chart", got.Code, got.Body.String())
	}
	if len(out.Series) == 0 {
		return float64(0)
	}
	return out.Series[0].Total
}

// manyFilterValues writes filters JSON members: n values on each of the
// first dimensions of a fixed list.
func manyFilterValues(dimensions, n int) string {
	names := []string{"model", "provider", "key_id", "principal", "operation", "error_code"}
	members := []string{}
	for _, name := range names[:dimensions] {
		values := []string{}
		for i := range n {
			values = append(values, strconv.Quote(name+strconv.Itoa(i)))
		}
		members = append(members, strconv.Quote(name)+":["+strings.Join(values, ",")+"]")
	}
	return strings.Join(members, ",")
}

func statusCode(got *httptest.ResponseRecorder) string {
	var p struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(got.Body.Bytes(), &p)
	return strconv.Itoa(got.Code) + " " + p.Error.Code
}

func TestCustomDashboardsPostgres(t *testing.T)           { runCustomDashboards(t, false) }
func TestCustomDashboardsPostgresClickHouse(t *testing.T) { runCustomDashboards(t, true) }

func runCustomDashboards(t *testing.T, analyticsStore bool) {
	l := newQualityLab(t, analyticsStore)
	const base = "/api/v1/admin/dashboards"

	// Off by default: every route answers that the feature is disabled.
	if got := adminGet(l.s, base, l.admin); statusCode(got) != "404 feature_disabled" {
		t.Fatal("flag off:", statusCode(got))
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", base, dashboardBodyJSON("Off", "", "[]")); statusCode(got) != "404 feature_disabled" {
		t.Fatal("flag off, create:", statusCode(got))
	}
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{config.CustomDashboardsFlag, traceExplorerFlag, corekit.TraceQueryFlag} {
			c.Features[f] = true
		}
		c.Dashboards.VersionsKept = 3
	})

	// A second Acme request and results, so the two tenants differ.
	if got := l.send(testToken, "POST", "/v1/chat/completions", "res-acme-2", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	l.scoreOK(testToken, `{"request_id":"res-acme-1","name":"helpful","data_type":"boolean","value":1}`)
	l.scoreOK(testToken, `{"request_id":"res-acme-2","name":"helpful","data_type":"boolean","value":0}`)
	l.scoreOK(globexToken, `{"request_id":"res-globex-1","name":"helpful","data_type":"boolean","value":1}`)
	// The three score calls are requests too (a control request writes a
	// usage row): acme made 2 chat + 2 score requests, globex 1 + 1.
	l.waitFor("the requests and results", func() bool {
		a := l.query(l.admin, "metrics=requests")
		b := l.query(l.admin, "group_by=evaluation&metrics=evaluations")
		return len(a.Rows) == 1 && a.Rows[0][0] == float64(6) && len(b.Rows) == 1 && b.Rows[0][1] == float64(3)
	})
	l.waitFor("the third request's span", func() bool {
		_, _, _, err := l.s.traceOfRequest(t.Context(), "res-acme-2", nil)
		return err == nil
	})

	// The definition's schema.
	for name, widgets := range map[string]string{
		"unknown metric":       `[{"type":"single_metric","title":"x","source":"usage","metric":"nope"}]`,
		"markdown with metric": `[{"type":"markdown","title":"x","text":"a","metric":"requests"}]`,
		"markdown empty":       `[{"type":"markdown","title":"x","text":" "}]`,
		"single with group":    `[{"type":"single_metric","title":"x","source":"usage","metric":"requests","group_by":"model"}]`,
		"unknown dimension":    `[{"type":"time_series","title":"x","source":"usage","metric":"requests","group_by":"nope"}]`,
		"unknown filter":       `[{"type":"time_series","title":"x","source":"usage","metric":"requests","filters":{"nope":["a"]}}]`,
		"empty filter":         `[{"type":"time_series","title":"x","source":"usage","metric":"requests","filters":{"model":[]}}]`,
		"bad chart":            `[{"type":"time_series","title":"x","source":"usage","metric":"requests","chart":"pie"}]`,
		"bad query":            `[{"type":"single_metric","title":"x","source":"traces","metric":"count","query":"status:("}]`,
		"traces with filters":  `[{"type":"single_metric","title":"x","source":"traces","metric":"count","filters":{"model":["a"]}}]`,
		"traces metric":        `[{"type":"single_metric","title":"x","source":"traces","metric":"requests"}]`,
		"no title":             `[{"type":"markdown","title":" ","text":"a"}]`,
		"duplicate ids":        `[{"id":"w_same","type":"markdown","title":"a","text":"a"},{"id":"w_same","type":"markdown","title":"b","text":"b"}]`,
		"bad id":               `[{"id":"x","type":"markdown","title":"a","text":"a"}]`,
		"unknown field":        `[{"type":"markdown","title":"a","text":"a","color":"red"}]`,
		"result dimension":     `[{"type":"single_metric","title":"x","source":"usage","metric":"requests","filters":{"evaluation":["helpful"]}}]`,
		"result grouping":      `[{"type":"time_series","title":"x","source":"usage","metric":"requests","group_by":"assessment"}]`,
		"valuation of results": `[{"type":"time_series","title":"x","source":"usage","metric":"pass_rate","group_by":"pricing_status"}]`,
		"too many values":      `[{"type":"single_metric","title":"x","source":"usage","metric":"requests","filters":{` + manyFilterValues(5, 20) + `}}]`,
		"query at the bounds":  `[{"type":"single_metric","title":"x","source":"traces","metric":"count","query":"((((((((status:error))))))))"}]`,
	} {
		if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", base, dashboardBodyJSON("Bad", "", widgets)); statusCode(got) != "422 invalid_dashboard_definition" {
			t.Fatalf("%s: %s %s", name, statusCode(got), got.Body.String())
		}
	}
	future := `{"name":"Later","definition":{"schema":1,"range":"custom","from":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `","to":"` + time.Now().Add(2*time.Hour).UTC().Format(time.RFC3339) + `","widgets":[]}}`
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", base, future); statusCode(got) != "422 invalid_dashboard_definition" {
		t.Fatal("a range in the future:", statusCode(got))
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Dashboards.WidgetsPerDashboard = 1 })
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", base, dashboardBodyJSON("Too many", "", dashboardWidgets)); statusCode(got) != "422 invalid_dashboard_definition" || !strings.Contains(got.Body.String(), "widgets_per_dashboard") {
		t.Fatal("widget bound:", statusCode(got), got.Body.String())
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Dashboards.WidgetsPerDashboard = 0 })

	// A private dashboard is its owner's alone.
	private := decodeDashboard(t, l.do(l.acmeUser, l.acmeUserCSRF, "POST", base, dashboardBodyJSON("Acme private", "", dashboardWidgets)), 201)
	if private.Version != 1 || private.Widgets != 6 || private.Visibility != "private" || !private.Own || !private.CanEdit || !private.CanDelete {
		t.Fatalf("created = %+v", private)
	}
	for who, cookie := range map[string]string{"global admin": l.admin, "organization admin": l.orgAdmin, "other tenant": l.globexUser} {
		if got := adminGet(l.s, base+"/"+private.ID, cookie); statusCode(got) != "404 dashboard_not_found" {
			t.Fatal(who, "reads a private dashboard:", statusCode(got))
		}
		if got := adminGet(l.s, base+"/"+private.ID+"/widgets/w_requests/data", cookie); statusCode(got) != "404 dashboard_not_found" {
			t.Fatal(who, "reads a private dashboard's widget:", statusCode(got))
		}
	}

	// A widget's figure is the usage query's own, for the reader who asks.
	acmeRequests := l.query(l.acmeUser, "metrics=requests").Rows[0][0]
	if acmeRequests != float64(4) {
		t.Fatal("acme requests", acmeRequests)
	}
	w := l.widget(l.acmeUser, private.ID, "w_requests")
	if w.Value != acmeRequests || w.Unit != "count" || len(w.Reads) != 1 || !strings.HasPrefix(w.Reads[0], "/api/v1/admin/analytics/query?") {
		t.Fatalf("single metric = %+v", w)
	}
	// The read it names answers the same number.
	if again := adminGet(l.s, w.Reads[0], l.acmeUser); again.Code != 200 || !strings.Contains(again.Body.String(), `"rows":[[4`) {
		t.Fatal("named read:", again.Code, again.Body.String())
	}
	w = l.widget(l.acmeUser, private.ID, "w_bymodel")
	if w.Bucket != "hour" || len(w.Series) != 1 || w.Series[0].Key != l.acmeTeam || w.Series[0].Total != float64(4) || len(w.Reads) != 2 {
		t.Fatalf("time series = %+v", w)
	}
	sum, points := 0.0, len(w.Series[0].Points)
	for _, p := range w.Series[0].Points {
		v, _ := p.Value.(float64)
		sum += v
	}
	// Every hour of the day is there, the quiet ones as zero.
	if sum != 4 || points < 24 || points > 26 {
		t.Fatalf("series sum %v over %d points", sum, points)
	}
	if w = l.widget(l.acmeUser, private.ID, "w_quality"); w.Value != float64(2) {
		t.Fatalf("evaluation metric = %+v", w)
	}
	acmeTraces, allTraces := l.chartTotal(l.acmeUser, ""), l.chartTotal(l.admin, "")
	if acmeTraces == float64(0) || acmeTraces == allTraces {
		t.Fatal("the tenants' traces do not differ:", acmeTraces, allTraces)
	}
	if w = l.widget(l.acmeUser, private.ID, "w_traces"); w.Value != acmeTraces {
		t.Fatalf("traces = %+v", w)
	}
	if w = l.widget(l.acmeUser, private.ID, "w_spans"); len(w.Series) == 0 || w.Query != "status:ok OR status:error" {
		t.Fatalf("spans by status = %+v", w)
	}
	if got := adminGet(l.s, base+"/"+private.ID+"/widgets/w_note/data", l.acmeUser); statusCode(got) != "422 widget_has_no_data" {
		t.Fatal("markdown data:", statusCode(got))
	}
	if got := adminGet(l.s, base+"/"+private.ID+"/widgets/w_gone/data", l.acmeUser); statusCode(got) != "404 widget_not_found" {
		t.Fatal("missing widget:", statusCode(got))
	}
	// A range of the reader's own, and a refused one.
	from := url.QueryEscape(time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339))
	to := url.QueryEscape(time.Now().Add(time.Second).UTC().Format(time.RFC3339))
	if got := adminGet(l.s, base+"/"+private.ID+"/widgets/w_requests/data?from="+from+"&to="+to, l.acmeUser); got.Code != 200 || !strings.Contains(got.Body.String(), `"value":4`) {
		t.Fatal("own range:", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, base+"/"+private.ID+"/widgets/w_requests/data?range=1y", l.acmeUser); statusCode(got) != "400 invalid_range" {
		t.Fatal("bad range:", statusCode(got))
	}

	// The builder's preview stores nothing and reads as the reader.
	preview := `{"widget":{"type":"single_metric","title":"Preview","source":"usage","metric":"requests"},"range":"24h"`
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", base+"/preview", preview+`}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"value":4`) {
		t.Fatal("preview:", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", base+"/preview", preview+`,"visibility":"team","team":"`+l.globTeam+`"}`); statusCode(got) != "403 team_forbidden" {
		t.Fatal("preview of another tenant's team:", statusCode(got), got.Body.String())
	}
	// A latency of no requests is no value, never a zero.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", base+"/preview", `{"widget":{"type":"single_metric","title":"p95","source":"usage","metric":"p95_latency_ms","filters":{"model":["no-such-model"]}}}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"value":null`) {
		t.Fatal("latency of nothing:", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", base+"/preview", `{"widget":{"type":"single_metric","title":"p95","source":"usage","metric":"p95_latency_ms"}}`); got.Code != 200 || strings.Contains(got.Body.String(), `"value":null`) {
		t.Fatal("latency of the team's requests:", got.Code, got.Body.String())
	}
	// A widget's own team filter narrows within a team's dashboard: one
	// that names another team matches nothing, for a reader of both too.
	if got := l.asAdmin("POST", base+"/preview", `{"widget":{"type":"single_metric","title":"Other","source":"usage","metric":"requests","filters":{"team":["`+l.globTeam+`"]}},"visibility":"team","team":"`+l.acmeTeam+`"}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"value":0`) {
		t.Fatal("another team inside a team's dashboard:", got.Code, got.Body.String())
	}
	if got := l.asAdmin("POST", base+"/preview", `{"widget":{"type":"single_metric","title":"Same","source":"usage","metric":"requests","filters":{"team":["`+l.acmeTeam+`"]}},"visibility":"team","team":"`+l.acmeTeam+`"}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"value":4`) {
		t.Fatal("the team inside its own dashboard:", got.Code, got.Body.String())
	}
	// A metric whose feature is off names the source, not the query.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", base+"/preview", `{"widget":{"type":"single_metric","title":"Spend","source":"usage","metric":"cost_usd"}}`); statusCode(got) != "409 widget_source_disabled" {
		t.Fatal("a metric that is off:", statusCode(got), got.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_dashboards`); n != 1 {
		t.Fatal("dashboards stored:", n)
	}

	// Sharing: a team's dashboard, by the team's administrator.
	shared := decodeDashboard(t, l.do(l.acmeUser, l.acmeUserCSRF, "PUT", base+"/"+private.ID, `{"version":1,`+strings.TrimPrefix(dashboardBodyJSON("Acme team", `"visibility":"team","team":"`+l.acmeTeam+`",`, dashboardWidgets), "{")), 200)
	if shared.Version != 2 || shared.Visibility != "team" || shared.Team != l.acmeTeam {
		t.Fatalf("shared = %+v", shared)
	}
	if n := l.count(`SELECT count(*) FROM gateway_dashboards WHERE id=$1 AND organization_id=$2`, shared.ID, l.acme); n != 1 {
		t.Fatal("the team's organization is not recorded")
	}
	// What was saved while it was private is not handed to the team: the
	// versions start again where the dashboard is shared.
	for who, cookie := range map[string]string{"its author": l.acmeUser, "organization admin": l.orgAdmin} {
		if got := adminGet(l.s, base+"/"+shared.ID+"/versions/1", cookie); statusCode(got) != "404 dashboard_not_found" {
			t.Fatal(who, "reads the private version of a shared dashboard:", statusCode(got))
		}
	}
	// The other tenant never sees it, by any route.
	for _, path := range []string{"", "/versions", "/versions/2", "/widgets/w_requests/data"} {
		if got := adminGet(l.s, base+"/"+shared.ID+path, l.globexUser); statusCode(got) != "404 dashboard_not_found" {
			t.Fatal("other tenant reads", path, statusCode(got))
		}
	}
	if got := adminGet(l.s, base, l.globexUser); got.Code != 200 || strings.Contains(got.Body.String(), shared.ID) {
		t.Fatal("other tenant lists it:", got.Body.String())
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "PUT", base+"/"+shared.ID, `{"version":2,`+strings.TrimPrefix(dashboardBodyJSON("Taken", "", "[]"), "{")); statusCode(got) != "404 dashboard_not_found" {
		t.Fatal("other tenant edits:", statusCode(got))
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "DELETE", base+"/"+shared.ID+"?version=2", ""); statusCode(got) != "404 dashboard_not_found" {
		t.Fatal("other tenant deletes:", statusCode(got))
	}
	// Nor may it place a dashboard of its own in this tenant.
	if got := l.do(l.globexUser, l.globexUserCSRF, "POST", base, dashboardBodyJSON("Planted", `"visibility":"team","team":"`+l.acmeTeam+`",`, "[]")); statusCode(got) != "403 role_forbidden" {
		t.Fatal("other tenant shares with the team:", statusCode(got))
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "POST", base, dashboardBodyJSON("Planted", `"visibility":"organization","organization":"`+l.acme+`",`, "[]")); statusCode(got) != "403 role_forbidden" {
		t.Fatal("other tenant shares with the organization:", statusCode(got))
	}
	// The organization admin and the global admin read the team's
	// dashboard, and its widgets read that team alone.
	for who, cookie := range map[string]string{"organization admin": l.orgAdmin, "global admin": l.admin} {
		if w := l.widget(cookie, shared.ID, "w_requests"); w.Value != float64(4) || w.Scope.Visibility != "team" {
			t.Fatalf("%s, team dashboard = %+v", who, w)
		}
		if w := l.widget(cookie, shared.ID, "w_traces"); w.Value != acmeTraces || !strings.HasPrefix(w.Query, `team:"`+l.acmeTeam+`"`) {
			t.Fatalf("%s, team dashboard traces = %+v", who, w)
		}
		if w := l.widget(cookie, shared.ID, "w_spans"); w.Query != `team:"`+l.acmeTeam+`" (status:ok OR status:error)` {
			t.Fatalf("%s, scoped query = %q", who, w.Query)
		}
		if w := l.widget(cookie, shared.ID, "w_quality"); w.Value != float64(2) {
			t.Fatalf("%s, team dashboard results = %+v", who, w)
		}
	}

	// An organization's dashboard, by the organization admin.
	org := decodeDashboard(t, l.do(l.orgAdmin, l.orgAdminCSRF, "POST", base, dashboardBodyJSON("Acme overview", `"visibility":"organization","organization":"`+l.acme+`",`, dashboardWidgets)), 201)
	if org.Organization != l.acme || org.Visibility != "organization" {
		t.Fatalf("organization dashboard = %+v", org)
	}
	if got := l.do(l.orgAdmin, l.orgAdminCSRF, "POST", base, dashboardBodyJSON("Other", `"visibility":"organization","organization":"`+l.globex+`",`, "[]")); statusCode(got) != "403 role_forbidden" {
		t.Fatal("organization admin shares with another organization:", statusCode(got))
	}
	if got := adminGet(l.s, base+"/"+org.ID, l.globexUser); statusCode(got) != "404 dashboard_not_found" {
		t.Fatal("other tenant reads the organization dashboard:", statusCode(got))
	}
	// A member reads it and may not edit it; the global admin reads the
	// organization's teams, never the other tenant's.
	if d := decodeDashboard(t, adminGet(l.s, base+"/"+org.ID, l.acmeUser), 200); d.CanEdit || d.CanDelete || d.Own {
		t.Fatalf("a member manages the organization's dashboard: %+v", d)
	}
	for who, cookie := range map[string]string{"member": l.acmeUser, "organization admin": l.orgAdmin, "global admin": l.admin} {
		if w := l.widget(cookie, org.ID, "w_requests"); w.Value != float64(4) {
			t.Fatalf("%s, organization dashboard = %+v", who, w)
		}
		if w := l.widget(cookie, org.ID, "w_traces"); w.Value != acmeTraces {
			t.Fatalf("%s, organization dashboard traces = %+v", who, w)
		}
	}
	// The global admin's own private dashboard reads every team.
	all := decodeDashboard(t, l.asAdmin("POST", base, dashboardBodyJSON("Everything", "", dashboardWidgets)), 201)
	if w := l.widget(l.admin, all.ID, "w_requests"); w.Value != float64(6) {
		t.Fatalf("global private dashboard = %+v", w)
	}
	if w := l.widget(l.admin, all.ID, "w_traces"); w.Value != allTraces {
		t.Fatalf("global private dashboard traces = %+v", w)
	}
	if w := l.widget(l.admin, all.ID, "w_bymodel"); len(w.Series) != 2 {
		t.Fatalf("global series = %+v", w)
	}

	// Versions: every save is one, a stale save is refused, a restore is
	// a new save, and the oldest go past versions_kept.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", base+"/"+shared.ID, `{"version":1,`+strings.TrimPrefix(dashboardBodyJSON("Stale", `"visibility":"team","team":"`+l.acmeTeam+`",`, "[]"), "{")); statusCode(got) != "409 version_conflict" {
		t.Fatal("stale save:", statusCode(got))
	}
	third := decodeDashboard(t, l.do(l.acmeUser, l.acmeUserCSRF, "PUT", base+"/"+shared.ID, `{"version":2,`+strings.TrimPrefix(dashboardBodyJSON("Acme team, slim", `"visibility":"team","team":"`+l.acmeTeam+`",`, `[{"id":"w_note","type":"markdown","title":"Only a note","text":"x"}]`), "{")), 200)
	if third.Version != 3 || third.Widgets != 1 {
		t.Fatalf("third = %+v", third)
	}
	var versions struct {
		Items []struct {
			Version      int64  `json:"version"`
			Name         string `json:"name"`
			Widgets      int    `json:"widgets"`
			Current      bool   `json:"current"`
			RestoredFrom int64  `json:"restored_from"`
		} `json:"items"`
		Kept int `json:"kept"`
	}
	readVersions := func() {
		t.Helper()
		got := adminGet(l.s, base+"/"+shared.ID+"/versions", l.acmeUser)
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &versions) != nil {
			t.Fatal("versions:", got.Code, got.Body.String())
		}
	}
	if readVersions(); len(versions.Items) != 2 || versions.Kept != 3 || !versions.Items[0].Current || versions.Items[0].Version != 3 || versions.Items[1].Version != 2 || versions.Items[1].Widgets != 6 {
		t.Fatalf("versions = %+v", versions)
	}
	if got := adminGet(l.s, base+"/"+shared.ID+"/versions/2", l.acmeUser); got.Code != 200 || !strings.Contains(got.Body.String(), `"w_bymodel"`) {
		t.Fatal("version 2:", got.Code, got.Body.String())
	}
	// A kept version's widget is read as that version had it.
	if got := adminGet(l.s, base+"/"+shared.ID+"/widgets/w_requests/data?version=2", l.acmeUser); got.Code != 200 || !strings.Contains(got.Body.String(), `"value":4`) || !strings.Contains(got.Body.String(), `"version":2`) {
		t.Fatal("widget of version 2:", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, base+"/"+shared.ID+"/widgets/w_requests/data", l.acmeUser); statusCode(got) != "404 widget_not_found" {
		t.Fatal("a widget the current version dropped:", statusCode(got))
	}
	if got := adminGet(l.s, base+"/"+shared.ID+"/widgets/w_requests/data?version=2", l.globexUser); statusCode(got) != "404 dashboard_not_found" {
		t.Fatal("other tenant reads a version's widget:", statusCode(got))
	}
	restore := base + "/" + shared.ID + "/versions/2/restore"
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", restore, `{"version":2}`); statusCode(got) != "409 version_conflict" {
		t.Fatal("stale restore:", statusCode(got))
	}
	restored := decodeDashboard(t, l.do(l.acmeUser, l.acmeUserCSRF, "POST", restore, `{"version":3}`), 200)
	if restored.Version != 4 || restored.Widgets != 6 || restored.Name != "Acme team" || restored.Visibility != "team" {
		t.Fatalf("restored = %+v", restored)
	}
	if readVersions(); len(versions.Items) != 3 || versions.Items[0].Version != 4 || versions.Items[0].RestoredFrom != 2 || versions.Items[2].Version != 2 {
		t.Fatalf("versions after the restore = %+v", versions)
	}
	// A fifth save: the oldest goes past versions_kept.
	fifth := decodeDashboard(t, l.do(l.acmeUser, l.acmeUserCSRF, "PUT", base+"/"+shared.ID, `{"version":4,`+strings.TrimPrefix(dashboardBodyJSON("Acme team", `"visibility":"team","team":"`+l.acmeTeam+`",`, dashboardWidgets), "{")), 200)
	if readVersions(); fifth.Version != 5 || len(versions.Items) != 3 || versions.Items[0].Version != 5 || versions.Items[2].Version != 3 {
		t.Fatalf("versions after the fifth save = %+v", versions)
	}
	if got := adminGet(l.s, base+"/"+shared.ID+"/versions/2", l.acmeUser); statusCode(got) != "404 dashboard_not_found" {
		t.Fatal("a dropped version:", statusCode(got))
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", base+"/"+shared.ID+"/versions/2/restore", `{"version":5}`); statusCode(got) != "404 dashboard_not_found" {
		t.Fatal("restore of a dropped version:", statusCode(got))
	}
	// A member who does not administer the team reads and cannot change.
	_, secret := l.user(`{"name":"Acme reader","role":"team_viewer","organization_id":"` + l.acme + `","team_ids":["` + l.acmeTeam + `"]}`)
	reader, readerCSRF := l.login(secret)
	if d := decodeDashboard(t, adminGet(l.s, base+"/"+shared.ID, reader), 200); d.CanEdit || d.CanDelete {
		t.Fatalf("a reader manages the team's dashboard: %+v", d)
	}
	if got := l.do(reader, readerCSRF, "PUT", base+"/"+shared.ID, `{"version":5,`+strings.TrimPrefix(dashboardBodyJSON("Mine now", "", "[]"), "{")); statusCode(got) != "403 role_forbidden" {
		t.Fatal("a reader edits:", statusCode(got))
	}
	if got := l.do(reader, readerCSRF, "POST", base+"/"+shared.ID+"/versions/3/restore", `{"version":5}`); statusCode(got) != "403 role_forbidden" {
		t.Fatal("a reader restores:", statusCode(got))
	}
	if got := l.do(reader, readerCSRF, "POST", base, dashboardBodyJSON("Reader's team board", `"visibility":"team","team":"`+l.acmeTeam+`",`, "[]")); statusCode(got) != "403 role_forbidden" {
		t.Fatal("a reader shares:", statusCode(got))
	}
	if w := l.widget(reader, shared.ID, "w_requests"); w.Value != float64(4) {
		t.Fatalf("reader's widget = %+v", w)
	}

	// The team moves to the other organization: its dashboard stays with
	// the organization it was shared in, and nobody of the new one sees it.
	l.exec(`UPDATE gateway_teams SET organization_id=$2 WHERE id=$1`, l.acmeTeam, l.globex)
	for who, cookie := range map[string]string{"new tenant": l.globexUser, "global admin": l.admin} {
		if got := adminGet(l.s, base+"/"+shared.ID, cookie); statusCode(got) != "404 dashboard_not_found" {
			t.Fatal(who, "reads the moved team's dashboard:", statusCode(got))
		}
	}
	l.exec(`UPDATE gateway_teams SET organization_id=$2 WHERE id=$1`, l.acmeTeam, l.acme)

	// Bounds and removal.
	editLiveConfig(l.s, func(c *config.Config) { c.Dashboards.PerOwner = 1 })
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", base, dashboardBodyJSON("One too many", "", "[]")); statusCode(got) != "409 dashboard_capacity" {
		t.Fatal("capacity:", statusCode(got))
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "DELETE", base+"/"+shared.ID+"?version=5", ""); got.Code != 204 {
		t.Fatal("delete:", got.Code, got.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_dashboard_versions WHERE dashboard_id=$1`, shared.ID); n != 0 {
		t.Fatal("versions left after the delete:", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_control_audit WHERE target_id=$1`, "dashboard:"+shared.ID); n != 6 {
		t.Fatal("audit rows:", n)
	}

	// The settings in effect.
	got := adminGet(l.s, base+"/settings", l.acmeUser)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"per_owner":1`) || !strings.Contains(got.Body.String(), `"versions_kept":3`) || !strings.Contains(got.Body.String(), `"pass_rate"`) {
		t.Fatal("settings:", got.Code, got.Body.String())
	}
}

// A role without dashboards:read is refused at the route, and a custom
// role keeps only what its ceiling names.
func TestCustomDashboardPermissionsPostgres(t *testing.T) {
	l := newTenantLab(t, costUpstream(t))
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features[config.CustomDashboardsFlag] = true
	})
	const base = "/api/v1/admin/dashboards"
	_, secret := l.user(`{"name":"Operator","role":"operator"}`)
	operator, operatorCSRF := l.login(secret)
	if got := adminGet(l.s, base, operator); statusCode(got) != "403 role_forbidden" {
		t.Fatal("operator lists:", statusCode(got))
	}
	if got := l.do(operator, operatorCSRF, "POST", base, dashboardBodyJSON("x", "", "[]")); statusCode(got) != "403 role_forbidden" {
		t.Fatal("operator creates:", statusCode(got))
	}
	// A member keeps its own; a viewer of every team keeps its own and
	// shares with nobody.
	_, secret = l.user(`{"name":"Viewer","role":"viewer"}`)
	viewer, viewerCSRF := l.login(secret)
	own := decodeDashboard(t, l.do(viewer, viewerCSRF, "POST", base, dashboardBodyJSON("Viewer's", "", "[]")), 201)
	if !own.CanEdit {
		t.Fatalf("viewer's own = %+v", own)
	}
	if got := l.do(viewer, viewerCSRF, "POST", base, dashboardBodyJSON("Shared", `"visibility":"team","team":"`+l.acmeTeam+`",`, "[]")); statusCode(got) != "403 role_forbidden" {
		t.Fatal("viewer shares:", statusCode(got))
	}
	for _, p := range []string{permDashboardsRead, permDashboardsSave, permDashboardsShare} {
		if !consolePermissions("admin")[p] || !consolePermissions("team_admin")[p] {
			t.Fatal("administrators lack", p)
		}
	}
	if consolePermissions("team_viewer")[permDashboardsShare] || consolePermissions("user")[permDashboardsShare] || consolePermissions("viewer")[permDashboardsShare] || consolePermissions("operator")[permDashboardsRead] {
		t.Fatal("a role shares or reads dashboards beyond its bundle")
	}
	if !config.CustomRolePermissionAllowed("team_admin", permDashboardsShare) || config.CustomRolePermissionAllowed("user", permDashboardsShare) || !config.CustomRolePermissionAllowed("user", permDashboardsSave) || !config.CustomRolePermissionAllowed("team_viewer", permDashboardsRead) || config.CustomRolePermissionAllowed("operator", permDashboardsRead) {
		t.Fatal("custom role ceilings for dashboards are wrong")
	}
}
