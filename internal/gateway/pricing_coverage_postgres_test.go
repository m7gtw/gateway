package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// Pricing coverage, the tool
// calls view, the average-latency monitor, KPI cards with the previous
// period, the query fields tools.available, tools.called and review.queue,
// and the evaluators an alias judges for.

// toolUpstream answers chat completions: with tool calls when the request
// offers tools and its last message asks "please call", streamed when the
// request streams, and a plain answer otherwise.
func toolUpstream(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var in struct {
			Stream   bool              `json:"stream"`
			Tools    []json.RawMessage `json:"tools"`
			Messages []map[string]any  `json:"messages"`
		}
		_ = json.Unmarshal(raw, &in)
		last := ""
		if len(in.Messages) > 0 {
			last = textOf(in.Messages[len(in.Messages)-1]["content"])
		}
		call := len(in.Tools) > 0 && strings.Contains(last, "please call")
		if in.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			if call {
				fmt.Fprint(w, `data: {"id":"s1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"lookup","arguments":""}}]}}]}`+"\n\n")
				fmt.Fprint(w, `data: {"id":"s1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"q\":1}"}}]}}]}`+"\n\n")
				fmt.Fprint(w, `data: {"id":"s1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"fetch","arguments":"{}"}}]}}]}`+"\n\n")
				fmt.Fprint(w, `data: {"id":"s1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}`+"\n\n")
			} else {
				fmt.Fprint(w, `data: {"id":"s1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"}}]}`+"\n\n")
				fmt.Fprint(w, `data: {"id":"s1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}`+"\n\n")
			}
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		message := map[string]any{"role": "assistant", "content": "answer"}
		reason := "stop"
		if call {
			message = map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{"id": "call_1", "type": "function", "function": map[string]any{"name": "lookup", "arguments": "{}"}}}}
			reason = "tool_calls"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "c1", "object": "chat.completion", "model": "upstream-model", "choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": reason}}, "usage": map[string]int{"prompt_tokens": 5, "completion_tokens": 3, "total_tokens": 8}})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// sendTraced makes one inference call in a trace of its own.
func (l *tenantLab) sendTraced(token, requestID, trace, body string) {
	l.t.Helper()
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("traceparent", "00-"+trace+"-00f067aa0ba902b7-01")
	r.Header.Set("X-Request-Id", requestID)
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		l.t.Fatal(requestID, w.Code, w.Body.String())
	}
}

type explorerAnswer struct {
	Data []struct {
		TeamID    string `json:"team_id"`
		TraceID   string `json:"trace_id"`
		RequestID string `json:"request_id"`
	} `json:"data"`
	Truncated bool `json:"truncated"`
}

func (l *tenantLab) explore(cookie, scope, q string) (explorerAnswer, int, string) {
	l.t.Helper()
	from := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	got := adminGet(l.s, "/api/admin/traces?scope="+scope+"&from="+from+"&q="+urlQuery(q), cookie)
	var a explorerAnswer
	if got.Code == 200 {
		if err := json.Unmarshal(got.Body.Bytes(), &a); err != nil {
			l.t.Fatal(err)
		}
	}
	return a, got.Code, got.Body.String()
}

func requestIDs(a explorerAnswer) []string {
	out := []string{}
	for _, d := range a.Data {
		out = append(out, d.RequestID)
	}
	return out
}

// Every answered call is counted by its pricing coverage on the
// metrics and readable by pricing_status in analytics, within the reader's
// teams; the reported cost does not change.
func TestPricingCoveragePostgres(t *testing.T) {
	l := newCostLab(t)
	editLiveConfig(l.s, func(c *config.Config) { c.Features["pricing_coverage"] = true })
	for i := 1; i <= 3; i++ {
		l.chat(testToken, fmt.Sprintf("cov-acme-%d", i), 100)
	}
	l.chat(globexToken, "cov-globex-1", 100)
	l.waitFor("the valued usage rows", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id`) == 4
	})
	q := &qualityLab{resultsLab: &resultsLab{l}}
	text := q.metricsText()
	if n := seriesSum(text, "gateway_pricing_coverage_total", `status="complete"`); n != 4 {
		t.Fatalf("complete calls = %v\n%s", n, text)
	}
	if seriesSum(text, "gateway_pricing_coverage_total", `status="unavailable"`) != 0 {
		t.Fatal("an unavailable call")
	}
	// Stored valuations of each status: one partial, one unknown without a
	// rate, one with counters that do not add up.
	ctx := context.Background()
	for _, row := range []struct{ request, state, reason string }{{"cov-acme-1", "partial", "partial_counters"}, {"cov-acme-2", "unknown", "rate_unavailable"}, {"cov-acme-3", "unknown", "invalid_counters"}} {
		if _, err := l.sql.Exec(ctx, `UPDATE gateway_usage_valuations v SET state=$2,reason=$3,amount_usd=NULL FROM gateway_usage_events e WHERE e.id=v.usage_id AND e.request_id=$1`, row.request, row.state, row.reason); err != nil {
			t.Fatal(err)
		}
	}
	a := q.query(l.admin, "group_by=pricing_status&metrics=calls&non_empty=pricing_status")
	if a.cell(t, "calls", "complete") != float64(1) || a.cell(t, "calls", "partial") != float64(1) || a.cell(t, "calls", "unavailable") != float64(1) || a.cell(t, "calls", "inconsistent") != float64(1) {
		t.Fatalf("pricing coverage = %+v", a.Rows)
	}
	// Organization isolation: Globex sees its own call only.
	a = q.query(l.globexUser, "group_by=pricing_status&metrics=calls")
	if len(a.Rows) != 1 || a.Rows[0][0] != "complete" || a.Rows[0][1] != float64(1) {
		t.Fatalf("scoped coverage = %+v", a.Rows)
	}
	a = q.query(l.acmeUser, "group_by=pricing_status&metrics=calls")
	for _, row := range a.Rows {
		if row[0] == "complete" {
			t.Fatalf("Acme's reader sees Globex's call: %+v", a.Rows)
		}
	}
	// Not a dimension of evaluation results.
	if got := adminGet(l.s, "/api/v1/admin/analytics/query?group_by=pricing_status&metrics=evaluations", l.admin); got.Code != 400 {
		t.Fatal("pricing_status over evaluation results", got.Code, got.Body.String())
	}
	// Flag off: no series and no dimension.
	editLiveConfig(l.s, func(c *config.Config) { c.Features["pricing_coverage"] = false })
	l.chat(testToken, "cov-acme-off", 100)
	if n := seriesSum(q.metricsText(), "gateway_pricing_coverage_total"); n != 4 {
		t.Fatal("counted with the flag off", n)
	}
	if got := adminGet(l.s, "/api/v1/admin/analytics/query?group_by=pricing_status&metrics=calls", l.admin); got.Code != 400 || !strings.Contains(got.Body.String(), "pricing_coverage") {
		t.Fatal("dimension without the flag", got.Code, got.Body.String())
	}
}

// Compare=previous answers the same query over the period of
// equal length just before the range, as a separate query over that period
// would.
func TestAnalyticsComparePreviousPostgres(t *testing.T) {
	l := newCostLab(t)
	for i := 1; i <= 4; i++ {
		l.chat(testToken, fmt.Sprintf("kpi-acme-%d", i), 100*i)
	}
	l.chat(globexToken, "kpi-globex-1", 100)
	l.waitFor("the usage rows", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id`) == 5
	})
	// Two of Acme's requests move to the previous day.
	if _, err := l.sql.Exec(context.Background(), `UPDATE gateway_usage_events SET occurred_at=occurred_at-interval '1 day' WHERE request_id IN('kpi-acme-1','kpi-acme-2')`); err != nil {
		t.Fatal(err)
	}
	q := &qualityLab{resultsLab: &resultsLab{l}}
	now := time.Now().UTC().Add(time.Minute)
	window := func(from, to time.Time) string {
		return "from=" + from.Format(time.RFC3339) + "&to=" + to.Format(time.RFC3339)
	}
	metrics := "&metrics=requests,avg_latency_ms,error_rate,cost_usd"
	if got := adminGet(l.s, "/api/v1/admin/analytics/query?compare=previous&"+window(now.Add(-24*time.Hour), now)+metrics, l.admin); got.Code != 400 || !strings.Contains(got.Body.String(), "quality_kpi_cards") {
		t.Fatal("compare without the flag", got.Code, got.Body.String())
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["quality_kpi_cards"], c.Features["evaluation_metrics"], c.Features["evaluation_results"], c.Features["evals"] = true, true, true, true
	})
	read := func(cookie, query string) (analyticsAnswer, analyticsAnswer) {
		t.Helper()
		got := adminGet(l.s, "/api/v1/admin/analytics/query?"+query, cookie)
		if got.Code != 200 {
			t.Fatal(query, got.Code, got.Body.String())
		}
		var body struct {
			analyticsAnswer
			Previous analyticsAnswer `json:"previous"`
		}
		if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body.analyticsAnswer, body.Previous
	}
	current, previous := read(l.acmeUser, "compare=previous&"+window(now.Add(-24*time.Hour), now)+metrics)
	separate := q.query(l.acmeUser, window(now.Add(-48*time.Hour), now.Add(-24*time.Hour))+metrics)
	if current.Rows[0][0] != float64(2) || previous.Rows[0][0] != float64(2) {
		t.Fatalf("requests now %v, before %v", current.Rows, previous.Rows)
	}
	for i := range previous.Columns {
		if fmt.Sprint(previous.Rows[0][i]) != fmt.Sprint(separate.Rows[0][i]) {
			t.Fatalf("previous %s = %v, a query of that period says %v", previous.Columns[i], previous.Rows[0][i], separate.Rows[0][i])
		}
	}
	// Globex's request is not Acme's, in either period.
	current, previous = read(l.globexUser, "compare=previous&"+window(now.Add(-24*time.Hour), now)+metrics)
	if current.Rows[0][0] != float64(1) || previous.Rows[0][0] != float64(0) {
		t.Fatalf("Globex now %v, before %v", current.Rows, previous.Rows)
	}
	if got := adminGet(l.s, "/api/v1/admin/analytics/query?compare=next&"+window(now.Add(-time.Hour), now), l.admin); got.Code != 400 {
		t.Fatal("compare=next", got.Code)
	}
	if got := adminGet(l.s, "/api/v1/admin/analytics/query?compare=previous&metrics=evaluations&"+window(now.Add(-time.Hour), now), l.admin); got.Code != 400 {
		t.Fatal("compare over evaluation results", got.Code)
	}
}

func TestToolCallsViewPostgres(t *testing.T)           { runToolCallsView(t, false) }
func TestToolCallsViewPostgresClickHouse(t *testing.T) { runToolCallsView(t, true) }

// Per tool, the calls, errors, rates and mean latency from the
// tool spans, over time, within the reader's teams, on either span engine.
func runToolCallsView(t *testing.T, analyticsStore bool) {
	l := newResultsLab(t, analyticsStore)
	editLiveConfig(l.s, func(c *config.Config) { c.Features[traceExplorerFlag] = true })
	if got := adminGet(l.s, "/api/admin/traces/tools", l.admin); got.Code != 404 {
		t.Fatal("tools view without its flag", got.Code)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[toolCallAnalyticsFlag] = true })
	now := time.Now().UTC().Add(-10 * time.Minute)
	ok := 200
	bad := 502
	tool := func(team, org, trace, span, name, server, status string, http *int, durationUS int64, subkind string) store.SpanRow {
		return store.SpanRow{TeamID: team, OrganizationID: org, TraceID: trace, SpanID: span, TraceSource: "gateway", Kind: store.SpanKindTool, Subkind: subkind, Name: name, Origin: "app", StartedAt: now, DurationUS: durationUS, Status: status, HTTPStatus: http, CostState: "none",
			Attributes: json.RawMessage(`{"server":"` + server + `"}`)}
	}
	rows := []store.SpanRow{
		tool(l.acmeTeam, l.acme, "a1000000000000000000000000000001", "a100000000000001", "execute_tool get_order_status", "orders", "ok", &ok, 30000, ""),
		tool(l.acmeTeam, l.acme, "a1000000000000000000000000000001", "a100000000000002", "execute_tool get_order_status", "orders", "ok", &ok, 40000, ""),
		tool(l.acmeTeam, l.acme, "a1000000000000000000000000000001", "a100000000000003", "execute_tool get_order_status", "orders", "error", &bad, 39000, ""),
		tool(l.acmeTeam, l.acme, "a1000000000000000000000000000002", "a100000000000004", "execute_tool search_web", "web", "ok", &ok, 252000, ""),
		tool(l.acmeTeam, l.acme, "a1000000000000000000000000000002", "a100000000000005", "client tool", "", "ok", nil, 0, spanSubkindClientTool),
		// An MCP listing is a tool span and not a tool call.
		tool(l.acmeTeam, l.acme, "a1000000000000000000000000000002", "a100000000000006", "MCP operation", "orders", "ok", &ok, 5000, ""),
		tool(l.globTeam, l.globex, "b1000000000000000000000000000001", "b100000000000001", "execute_tool secret_tool", "vault", "ok", &ok, 1000, ""),
	}
	sink := l.s.newSpanSink(l.db)
	ctx := context.Background()
	if err := sink.EnsureSpanPartitions(ctx, []time.Time{now}, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := sink.WriteSpans(ctx, rows, 100, 1); err != nil {
		t.Fatal(err)
	}
	type view struct {
		Totals struct {
			Calls, Errors int64
			SuccessRate   *float64 `json:"success_rate"`
			AvgLatencyMS  *float64 `json:"avg_latency_ms"`
			Tools         int
		} `json:"totals"`
		Tools     []toolRow    `json:"tools"`
		Series    []toolSeries `json:"series"`
		ReadStore string       `json:"read_store"`
	}
	read := func(cookie, query string) view {
		t.Helper()
		from := now.Add(-time.Hour).Format(time.RFC3339)
		got := adminGet(l.s, "/api/admin/traces/tools?from="+from+query, cookie)
		if got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
		var v view
		if err := json.Unmarshal(got.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	var v view
	l.waitFor("the tool spans", func() bool {
		v = read(l.acmeUser, "")
		return v.Totals.Calls == 5
	})
	if (v.ReadStore == "analytics_store") != analyticsStore {
		t.Fatal("read store", v.ReadStore)
	}
	if v.Totals.Errors != 1 || v.Totals.Tools != 3 || v.Totals.SuccessRate == nil || *v.Totals.SuccessRate != 0.8 {
		t.Fatalf("totals = %+v", v.Totals)
	}
	// The mean of the four timed calls: (30+40+39+252)/4 ms.
	if v.Totals.AvgLatencyMS == nil || math.Abs(*v.Totals.AvgLatencyMS-90.3) > 0.06 {
		t.Fatalf("mean latency = %v", v.Totals.AvgLatencyMS)
	}
	first := v.Tools[0]
	if first.Tool != "get_order_status" || first.Server != "orders" || first.Calls != 3 || first.Errors != 1 || first.SuccessRate != 0.6667 || first.ErrorRate != 0.3333 || first.AvgLatencyMS == nil || *first.AvgLatencyMS != 36.3 {
		t.Fatalf("get_order_status = %+v", first)
	}
	for _, r := range v.Tools {
		if r.Name == "client tool" && r.AvgLatencyMS != nil {
			t.Fatal("a reported tool has no duration", *r.AvgLatencyMS)
		}
		if strings.Contains(r.Name, "secret_tool") {
			t.Fatal("Globex's tool in Acme's view")
		}
	}
	if len(v.Series) != 3 || v.Series[0].Key != "orders · get_order_status" || v.Series[0].Points[0].Calls != 3 || v.Series[0].Points[0].Errors != 1 {
		t.Fatalf("series = %+v", v.Series)
	}
	// A query narrows the spans; the administrator sees both teams.
	if n := read(l.acmeUser, "&q=status:error").Totals.Calls; n != 1 {
		t.Fatal("error tool calls", n)
	}
	if n := read(l.admin, "").Totals.Calls; n != 6 {
		t.Fatal("every team", n)
	}
	if n := read(l.globexUser, "").Totals.Calls; n != 1 {
		t.Fatal("Globex", n)
	}
	if got := adminGet(l.s, "/api/admin/traces/tools?scope=traces", l.admin); got.Code != 400 {
		t.Fatal("scope traces", got.Code)
	}
}

func TestTraceLatencyMonitorPostgres(t *testing.T)           { runTraceLatencyMonitor(t, false) }
func TestTraceLatencyMonitorPostgresClickHouse(t *testing.T) { runTraceLatencyMonitor(t, true) }

// A monitor on the average latency of matching traces over a
// window, beside the match count, with its backtest; it reads its own
// team's traces only.
func runTraceLatencyMonitor(t *testing.T, analyticsStore bool) {
	l := newQualityLab(t, analyticsStore)
	editLiveConfig(l.s, func(c *config.Config) { c.Features[corekit.TraceQueryFlag] = true })
	m := config.Monitor{ID: "slow-traces", Name: "Slow traces", TeamID: l.acmeTeam, Type: config.MonitorTraceLatency, Threshold: 1, Window: "1h", Every: "5m"}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []config.Monitor{
		{ID: "x", Name: "x", TeamID: l.acmeTeam, Type: config.MonitorTraceLatency, Evaluation: "helpful", Threshold: 1},
		{ID: "x", Name: "x", TeamID: l.acmeTeam, Type: config.MonitorTraceLatency, Counts: "traces", Threshold: 1},
		{ID: "x", Name: "x", TeamID: l.acmeTeam, Type: config.MonitorTraceLatency, Query: "trace.spans>=", Threshold: 1},
	} {
		if err := bad.Validate(); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	now := time.Now().UTC()
	to := now.Truncate(5 * time.Minute).Add(5 * time.Minute)
	from := to.Add(-2 * time.Hour)
	if _, _, err := l.s.monitorSteps(context.Background(), l.s.config.Load(), m.Applied(), from, to); err == nil || monitorErrorClass(err) != "latency_disabled" {
		t.Fatal("read with the flag off", err)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[traceLatencyMonitorsFlag] = true })
	steps, readStore, err := l.s.monitorSteps(context.Background(), l.s.config.Load(), m.Applied(), from, to)
	if err != nil {
		t.Fatal(err)
	}
	if (readStore == "analytics_store") != analyticsStore {
		t.Fatal("read store", readStore)
	}
	var w monitorCounts
	for _, c := range steps {
		w.add(c)
	}
	// Acme's one trace (res-acme-1), at the duration the explorer's stats
	// give it.
	stats, err := l.s.explorerStats(context.Background(), store.TraceQuery{Scope: store.TraceScopeTraces, Teams: []string{l.acmeTeam}, From: from, To: to})
	if err != nil {
		t.Fatal(err)
	}
	if w.n != 1 || stats.Rows != 1 || math.Abs(float64(w.durationUS)-float64(stats.DurationAvgUS)) > 1 {
		t.Fatalf("latency steps = %+v (stats %+v)", w, stats)
	}
	value, count := monitorValue(m.Applied(), w)
	if count != 1 || value == nil || math.Abs(*value-float64(stats.DurationAvgUS)/1000) > 0.002 {
		t.Fatalf("value = %v over %d", value, count)
	}
	empty, _ := monitorValue(m.Applied(), monitorCounts{})
	if empty != nil {
		t.Fatal("a window without a trace has a value")
	}
	// min_count: a window with fewer traces is not judged.
	gated := m
	gated.MinCount = 2
	if j := monitorJudge(gated.Applied(), "ok", value, count); !j.NoData {
		t.Fatal("judged below min_count", j)
	}
	// Through the API: backtested as a draft, created, and the notice
	// reads in ms.
	draft := m
	draft.ID = ""
	body, _ := json.Marshal(draft)
	got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/admin/monitors/backtest", string(body))
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"points"`) {
		t.Fatal("backtest", got.Code, got.Body.String())
	}
	m.ID = ""
	body, _ = json.Marshal(m)
	if got = l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/admin/monitors", string(body)); got.Code != 201 {
		t.Fatal("create", got.Code, got.Body.String())
	}
	list := adminGet(l.s, "/api/admin/monitors", l.acmeUser)
	if !strings.Contains(list.Body.String(), `"trace_latency"`) {
		t.Fatal("types", list.Body.String())
	}
	n := monitorNotice{Type: config.MonitorTraceLatency, Name: "Slow traces", TeamID: l.acmeTeam, Kind: "alert", State: "alert", Comparison: "gt", Threshold: 1, Value: value, Count: 1, WindowSeconds: 3600}
	if text := monitorText("Gateway", n); !strings.Contains(text, "average trace latency") || !strings.Contains(text, " ms") {
		t.Fatal(text)
	}
	// A Globex monitor reads Globex's trace only, and Acme cannot create
	// one for Globex.
	other := config.Monitor{Name: "Globex slow", TeamID: l.globTeam, Type: config.MonitorTraceLatency, Threshold: 1, Window: "1h", Every: "5m"}
	body, _ = json.Marshal(other)
	if got = l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/admin/monitors", string(body)); got.Code != 403 {
		t.Fatal("Acme created a Globex monitor", got.Code, got.Body.String())
	}
	// The flag off: the type is not offered and a new one is refused.
	editLiveConfig(l.s, func(c *config.Config) { c.Features[traceLatencyMonitorsFlag] = false })
	if strings.Contains(adminGet(l.s, "/api/admin/monitors", l.acmeUser).Body.String(), `"types":["evaluation_pass_rate","evaluation_count","evaluation_judge_cost","span_query","trace_latency"`) {
		t.Fatal("offered with the flag off")
	}
	m.Name = "Slow again"
	body, _ = json.Marshal(m)
	if got = l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/admin/monitors", string(body)); got.Code != 403 {
		t.Fatal("created with the flag off", got.Code, got.Body.String())
	}
}

func TestToolQueryFieldsPostgres(t *testing.T)           { runToolQueryFields(t, false) }
func TestToolQueryFieldsPostgresClickHouse(t *testing.T) { runToolQueryFields(t, true) }

// A request that offered tools and called none can be asked, on
// either span engine, streamed or not.
func runToolQueryFields(t *testing.T, analyticsStore bool) {
	l := newResultsLabWith(t, analyticsStore, toolUpstream(t))
	editLiveConfig(l.s, func(c *config.Config) {
		// A streamed answer is read by the stream observer of stream_usage.
		c.Features[traceExplorerFlag], c.Features[corekit.TraceQueryFlag], c.Features[queryToolFieldsFlag], c.Features["stream_usage"] = true, true, true, true
	})
	tools := `"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}},{"type":"function","function":{"name":"fetch","parameters":{"type":"object"}}}]`
	for _, r := range []struct{ token, id, trace, body string }{
		{testToken, "tf-missed", "c1000000000000000000000000000001", `{"model":"public",` + tools + `,"messages":[{"role":"user","content":"hello"}]}`},
		{testToken, "tf-called", "c1000000000000000000000000000002", `{"model":"public",` + tools + `,"messages":[{"role":"user","content":"please call"}]}`},
		{testToken, "tf-stream-called", "c1000000000000000000000000000003", `{"model":"public","stream":true,` + tools + `,"messages":[{"role":"user","content":"please call"}]}`},
		{testToken, "tf-stream-missed", "c1000000000000000000000000000004", `{"model":"public","stream":true,` + tools + `,"messages":[{"role":"user","content":"hello"}]}`},
		{testToken, "tf-none", "c1000000000000000000000000000005", `{"model":"public","messages":[{"role":"user","content":"please call"}]}`},
		{globexToken, "tf-globex-missed", "c1000000000000000000000000000006", `{"model":"public",` + tools + `,"messages":[{"role":"user","content":"hello"}]}`},
	} {
		l.sendTraced(r.token, r.id, r.trace, r.body)
	}
	var a explorerAnswer
	l.waitFor("the request spans", func() bool {
		a, _, _ = l.explore(l.admin, "spans", "span.kind:request tools.available>=0")
		return len(a.Data) == 6
	})
	missed, code, body := l.explore(l.acmeUser, "spans", "tools.available>0 tools.called:0")
	if code != 200 {
		t.Fatal(code, body)
	}
	if got := strings.Join(sortedStrings(requestIDs(missed)), ","); got != "tf-missed,tf-stream-missed" {
		t.Fatalf("offered tools and called none = %s", got)
	}
	called, _, _ := l.explore(l.acmeUser, "spans", "tools.called>=2")
	if got := strings.Join(requestIDs(called), ","); got != "tf-stream-called" {
		t.Fatalf("two tool calls = %s", got)
	}
	none, _, _ := l.explore(l.acmeUser, "spans", "tools.available:0")
	if got := strings.Join(requestIDs(none), ","); got != "tf-none" {
		t.Fatalf("no tools offered = %s", got)
	}
	// As traces: the trace of a request that missed.
	traces, code, body := l.explore(l.acmeUser, "traces", "tools.available>0 tools.called:0")
	if code != 200 || len(traces.Data) != 2 {
		t.Fatalf("traces = %d %s", code, body)
	}
	// Globex's missed request is Globex's.
	globex, _, _ := l.explore(l.globexUser, "spans", "tools.available>0 tools.called:0")
	if got := strings.Join(requestIDs(globex), ","); got != "tf-globex-missed" {
		t.Fatalf("Globex = %s", got)
	}
	// The flag off hides the fields and records nothing more.
	editLiveConfig(l.s, func(c *config.Config) { c.Features[queryToolFieldsFlag] = false })
	if _, code, _ := l.explore(l.acmeUser, "spans", "tools.available>0"); code != 400 {
		t.Fatal("field with the flag off", code)
	}
}

func sortedStrings(in []string) []string {
	out := append([]string{}, in...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func TestReviewQueueFieldPostgres(t *testing.T)           { runReviewQueueField(t, false) }
func TestReviewQueueFieldPostgresClickHouse(t *testing.T) { runReviewQueueField(t, true) }

// Review.queue keeps the traces that are items of a queue, of the
// reader's teams only.
func runReviewQueueField(t *testing.T, analyticsStore bool) {
	l := newResultsLabWith(t, analyticsStore, toolUpstream(t))
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features[traceExplorerFlag], c.Features[corekit.TraceQueryFlag] = true, true
	})
	traces := map[string]string{"rq-trace": "d1000000000000000000000000000001", "rq-request": "d1000000000000000000000000000002", "rq-other": "d1000000000000000000000000000003", "rq-globex": "d1000000000000000000000000000004"}
	for _, id := range []string{"rq-trace", "rq-request", "rq-other"} {
		l.sendTraced(testToken, id, traces[id], `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	}
	l.sendTraced(globexToken, "rq-globex", traces["rq-globex"], `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	l.waitFor("the traces", func() bool {
		a, _, _ := l.explore(l.admin, "traces", "")
		return len(a.Data) >= 5
	})
	ctx := context.Background()
	for _, sql := range []string{
		`INSERT INTO gateway_eval_queues(id,team_id,name,score_names) VALUES('qa','` + l.acmeTeam + `','Acme review','{helpful}'),('qg','` + l.globTeam + `','Globex review','{helpful}')`,
		`INSERT INTO gateway_eval_queue_items(queue_id,target_type,target_id,status) VALUES('qa','trace','` + traces["rq-trace"] + `','pending'),('qa','request','rq-request','pending'),('qg','trace','` + traces["rq-globex"] + `','pending'),('qg','trace','` + traces["rq-other"] + `','pending')`,
	} {
		if _, err := l.sql.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if _, code, _ := l.explore(l.acmeUser, "traces", "review.queue:qa"); code != 400 {
		t.Fatal("field without its flag", code)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[queryReviewQueueFlag] = true })
	ids := func(a explorerAnswer) string {
		out := []string{}
		for _, d := range a.Data {
			out = append(out, d.TraceID)
		}
		return strings.Join(sortedStrings(out), ",")
	}
	a, code, body := l.explore(l.acmeUser, "traces", "review.queue:qa")
	if code != 200 || ids(a) != traces["rq-trace"]+","+traces["rq-request"] {
		t.Fatalf("Acme queue = %d %s %s", code, ids(a), body)
	}
	// Any queue of Acme's: Globex's queue names an Acme trace, but it is
	// not Acme's queue.
	if a, _, _ = l.explore(l.acmeUser, "traces", "review.queue:*"); ids(a) != traces["rq-trace"]+","+traces["rq-request"] {
		t.Fatalf("Acme any queue = %s", ids(a))
	}
	if a, _, _ = l.explore(l.acmeUser, "traces", "review.queue:qg"); len(a.Data) != 0 {
		t.Fatalf("Acme reads Globex's queue: %s", ids(a))
	}
	if a, _, _ = l.explore(l.acmeUser, "traces", "NOT review.queue:qa model:public"); strings.Contains(ids(a), traces["rq-trace"]) || !strings.Contains(ids(a), traces["rq-other"]) {
		t.Fatalf("negated = %s", ids(a))
	}
	// A monitor resolves the term with its team alone (no session).
	set, _, err := l.s.resolveReviewQueueTerm(ctx, querylang.Term{Field: querylang.FieldReviewQueue, Op: querylang.TermExists}, queryReader{teams: []string{l.acmeTeam}}, time.Now().Add(-2*time.Hour), time.Now().Add(time.Minute))
	if err != nil || len(set.IDs) != 2 {
		t.Fatalf("monitor resolution = %+v %v", set, err)
	}
	// A scope of the organization alone (an organization administrator's
	// read through the organization) reads the queues of the teams now in
	// it, and a team of another organization named as a pair reads nothing.
	ids2, _, err := l.db.QueueTraceIDs(ctx, "", []string{store.OrganizationScope(l.acme)}, time.Now().Add(-2*time.Hour), time.Now().Add(time.Minute), 10)
	if err != nil || strings.Join(sortedStrings(ids2), ",") != traces["rq-trace"]+","+traces["rq-request"] {
		t.Fatalf("organization scope = %v %v", ids2, err)
	}
	if ids2, _, _ = l.db.QueueTraceIDs(ctx, "", []string{store.OrganizationTeamScope(l.acme, l.globTeam)}, time.Now().Add(-2*time.Hour), time.Now().Add(time.Minute), 10); len(ids2) != 0 {
		t.Fatalf("a Globex team named under Acme = %v", ids2)
	}
	// With feature plans, a monitor's team whose plan lacks evals reads no
	// queue.
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["plan_entitlements"], c.Features["feature_plan_entitlements"] = true, true
		bare := []string{}
		for _, r := range config.EntitlementRights() {
			if r != "evals" {
				bare = append(bare, r)
			}
		}
		c.PlanEntitlements = config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "no-evals", Name: "No evals", Rights: bare}}, TeamBindings: []config.TeamPlanBinding{{TeamID: l.acmeTeam, PlanID: "no-evals"}}}
	})
	if err := l.s.RefreshControl(t.Context()); err != nil {
		t.Fatal(err)
	}
	if set, _, err = l.s.resolveReviewQueueTerm(ctx, querylang.Term{Field: querylang.FieldReviewQueue, Op: querylang.TermExists}, queryReader{teams: []string{l.acmeTeam}}, time.Now().Add(-2*time.Hour), time.Now().Add(time.Minute)); err != nil || len(set.IDs) != 0 {
		t.Fatalf("a team without evals in its plan = %+v %v", set, err)
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["plan_entitlements"], c.Features["feature_plan_entitlements"] = false, false
		c.PlanEntitlements = config.PlanEntitlementsConfig{}
	})
	if err := l.s.RefreshControl(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Acme's organization administrator reads Acme's queue, not Globex's.
	if a, _, _ = l.explore(l.orgAdmin, "traces", "review.queue:*"); ids(a) != traces["rq-trace"]+","+traces["rq-request"] {
		t.Fatalf("organization administrator = %s", ids(a))
	}
	// Globex's own queue holds an Acme trace: Globex reads only its rows.
	if a, _, _ = l.explore(l.globexUser, "traces", "review.queue:qg"); ids(a) != traces["rq-globex"] {
		t.Fatalf("Globex queue = %s", ids(a))
	}
	// Spans and the request log take it too.
	if a, code, body = l.explore(l.acmeUser, "spans", "review.queue:qa span.kind:request"); code != 200 || len(a.Data) != 2 {
		t.Fatalf("spans = %d %s", code, body)
	}
	if got := adminGet(l.s, "/api/admin/logs?q="+urlQuery("review.queue:qa"), l.acmeUser); got.Code != 200 || !strings.Contains(got.Body.String(), "rq-request") || strings.Contains(got.Body.String(), "rq-other") {
		t.Fatal("request log", got.Code, got.Body.String())
	}
	if _, code, _ = l.explore(l.acmeUser, "traces", "review.queue:qa*"); code != 400 {
		t.Fatal("a prefix", code)
	}
}

// An alias lists the evaluators that judge through it, within the
// reader's teams.
func TestAliasEvaluatorsPostgres(t *testing.T) {
	l := newResultsLab(t, false)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := l.sql.Exec(context.Background(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO gateway_eval_evaluators(id,team_id,name,judge_model,prompt,output,version) VALUES('ev_a',$1,'acme helpful','public','Rate {{output}}','{"data_type":"boolean"}',1),('ev_b',$1,'acme other','other-judge','Rate {{output}}','{"data_type":"boolean"}',1),('ev_g',$2,'globex helpful','public','Rate {{output}}','{"data_type":"boolean"}',1)`, l.acmeTeam, l.globTeam)
	if got := adminGet(l.s, "/api/admin/models/public/evaluators", l.admin); got.Code != 404 {
		t.Fatal("without the flag", got.Code)
	}
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"evaluators", evaltypes.AliasEvaluatorUsageFlag, "evaluation_tracing", corekit.TraceQueryFlag, "eval_capture"} {
			c.Features[f] = true
		}
	})
	read := func(cookie string) []string {
		t.Helper()
		got := adminGet(l.s, "/api/admin/models/public/evaluators", cookie)
		if got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
		var a struct {
			Evaluators []store.EvaluatorJudge `json:"evaluators"`
			Count      int                    `json:"count"`
		}
		if err := json.Unmarshal(got.Body.Bytes(), &a); err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, e := range a.Evaluators {
			out = append(out, e.ID)
		}
		if a.Count != len(out) {
			t.Fatal("count", a.Count, out)
		}
		return out
	}
	if got := strings.Join(read(l.admin), ","); got != "ev_a,ev_g" {
		t.Fatal("admin", got)
	}
	if got := strings.Join(read(l.acmeUser), ","); got != "ev_a" {
		t.Fatal("Acme", got)
	}
	if got := strings.Join(read(l.globexUser), ","); got != "ev_g" {
		t.Fatal("Globex", got)
	}
	if got := strings.Join(read(l.orgAdmin), ","); got != "ev_a" {
		t.Fatal("Acme organization administrator", got)
	}
	exec(`UPDATE gateway_eval_evaluators SET deleted_at=now() WHERE id='ev_a'`)
	if got := read(l.acmeUser); len(got) != 0 {
		t.Fatal("a deleted evaluator", got)
	}
}
