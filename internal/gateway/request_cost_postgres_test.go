package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// The cost of one request and the most expensive requests, the price
// source label, the inference request series, the customer dimensions,
// custom webhook headers, observe-only rate limits and monitors that count
// traces by their aggregates.

// costUpstream answers chat completions with completion_tokens equal to
// the request's max_tokens, so each request has its own known cost.
func costUpstream(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			MaxTokens int `json:"max_tokens"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"x","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":%d,"total_tokens":%d}}`, body.MaxTokens, body.MaxTokens+10)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func newCostLab(t *testing.T) *tenantLab {
	t.Helper()
	l := newTenantLab(t, costUpstream(t))
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"usage_valuation", "manual_price_catalog", "cost_request_insights", "cost_price_source_label", "inference_request_metrics"} {
			c.Features[f] = true
		}
		c.PriceBook = []config.ManualPrice{{ProviderID: "a", ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
	})
	return l
}

func (l *tenantLab) chat(token, requestID string, outputTokens int) {
	l.t.Helper()
	got := l.send(token, "POST", "/v1/chat/completions", requestID, `{"model":"public","max_tokens":`+strconv.Itoa(outputTokens)+`,"messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 200 {
		l.t.Fatal(requestID, got.Code, got.Body.String())
	}
}

// requestCost is the price book's cost of one request: 10 input tokens at
// 1 USD and the output tokens at 2 USD per million.
func requestCost(output int) string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.9f", float64(10+2*output)/1e6), "0"), ".")
}

func trimDecimal(v any) string {
	s, _ := v.(string)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}

// The Cost view's cost of one request
// and most expensive requests, scoped to the reader's teams; the same
// figures by any dimension of the usage query; the price source label on
// the cost series and the inference request series with streaming and
// outcome.
func TestCostRequestInsightsAndSeriesPostgres(t *testing.T) {
	l := newCostLab(t)
	for i := 1; i <= 10; i++ {
		l.chat(testToken, fmt.Sprintf("cost-acme-%02d", i), i*100)
	}
	l.chat(globexToken, "cost-globex-1", 5000)
	l.waitFor("the valued usage rows", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE v.state='known'`) == 11
	})

	var report store.ValuationReport
	read := func(cookie, query string) store.ValuationReport {
		t.Helper()
		got := adminGet(l.s, "/api/admin/valuation?"+query, cookie)
		if got.Code != 200 {
			t.Fatal(query, got.Code, got.Body.String())
		}
		var r store.ValuationReport
		if err := json.Unmarshal(got.Body.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	// The team administrator of Acme sees Acme's requests only.
	report = read(l.acmeUser, "top_requests=3")
	p := report.PerRequest
	if p == nil || p.Priced != 10 || p.Unpriced != 0 {
		t.Fatalf("per request = %+v", p)
	}
	if trimDecimal(*p.P50USD) != requestCost(500) || trimDecimal(*p.P95USD) != requestCost(1000) || trimDecimal(*p.P99USD) != requestCost(1000) || trimDecimal(*p.MaxUSD) != requestCost(1000) {
		t.Fatalf("percentiles = %s %s %s %s", *p.P50USD, *p.P95USD, *p.P99USD, *p.MaxUSD)
	}
	if trimDecimal(*p.AvgUSD) != requestCost(550) {
		t.Fatalf("mean = %s", *p.AvgUSD)
	}
	if len(report.MostExpensive) != 3 || report.MostExpensive[0].RequestID != "cost-acme-10" || report.MostExpensive[2].RequestID != "cost-acme-08" {
		t.Fatalf("most expensive = %+v", report.MostExpensive)
	}
	top := report.MostExpensive[0]
	if top.TraceID == "" || top.Team != l.acmeTeam || trimDecimal(top.AmountUSD) != requestCost(1000) || top.Origin != "app" || top.OutputTokens == nil || *top.OutputTokens != 1000 {
		t.Fatalf("top request = %+v", top)
	}
	// The global administrator sees Globex's costlier request first.
	report = read(l.admin, "")
	if len(report.MostExpensive) != defaultTopRequests || report.MostExpensive[0].RequestID != "cost-globex-1" || report.PerRequest.Priced != 11 {
		t.Fatalf("admin view = %+v %+v", report.PerRequest, report.MostExpensive[:1])
	}
	if got := adminGet(l.s, "/api/admin/valuation?top_requests=51", l.admin); got.Code != 400 {
		t.Fatal("top_requests bound", got.Code)
	}

	// The same figures by team in the usage query.
	a := (&qualityLab{resultsLab: &resultsLab{l}}).query(l.admin, "group_by=team&metrics=p50_cost_usd,p95_cost_usd,max_cost_usd,avg_cost_usd")
	if trimDecimal(a.cell(t, "p95_cost_usd", l.acmeTeam)) != requestCost(1000) || trimDecimal(a.cell(t, "p50_cost_usd", l.acmeTeam)) != requestCost(500) || trimDecimal(a.cell(t, "max_cost_usd", l.globTeam)) != requestCost(5000) || trimDecimal(a.cell(t, "avg_cost_usd", l.acmeTeam)) != requestCost(550) {
		t.Fatalf("usage query = %+v", a.Rows)
	}
	// A team reader's query covers its own teams.
	a = (&qualityLab{resultsLab: &resultsLab{l}}).query(l.acmeUser, "group_by=team&metrics=max_cost_usd")
	if len(a.Rows) != 1 || a.Rows[0][0] != l.acmeTeam {
		t.Fatalf("scoped usage query = %+v", a.Rows)
	}

	// The cost series by price source; the inference series by streaming
	// and outcome.
	text := (&qualityLab{resultsLab: &resultsLab{l}}).metricsText()
	if seriesSum(text, "gateway_cost_usd_total", `price_source="price_book"`) <= 0 || seriesSum(text, "gateway_cost_usd_total", `price_source="catalog"`) != 0 {
		t.Fatal("price source series:\n", text)
	}
	if n := seriesSum(text, "gateway_inference_requests_total", `streaming="false"`, `outcome="ok"`); n != 11 {
		t.Fatalf("inference requests = %v\n%s", n, text)
	}
	if seriesSum(text, "gateway_inference_request_duration_seconds_count", `outcome="ok"`) != 11 {
		t.Fatal("inference duration histogram")
	}

	// Flags off: the report, the query and the series read as before.
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["cost_request_insights"], c.Features["cost_price_source_label"], c.Features["inference_request_metrics"] = false, false, false
	})
	if report = read(l.admin, ""); report.PerRequest != nil || report.MostExpensive != nil {
		t.Fatal("per request without the flag")
	}
	if got := adminGet(l.s, "/api/v1/admin/analytics/query?metrics=p95_cost_usd", l.admin); got.Code != 400 || !strings.Contains(got.Body.String(), "cost_request_insights") {
		t.Fatal("metric without the flag", got.Code, got.Body.String())
	}
	l.chat(testToken, "cost-acme-off", 100)
	text = (&qualityLab{resultsLab: &resultsLab{l}}).metricsText()
	if seriesSum(text, "gateway_inference_requests_total") != 11 || !strings.Contains(text, `gateway_cost_usd_total{provider="a",model="public"} `) {
		t.Fatal("flags off changed the series:\n", text)
	}
}

func TestInferenceOutcomeAndPriceSource(t *testing.T) {
	for _, c := range []struct {
		status int
		code   string
		want   string
	}{{200, "", "ok"}, {499, "", "canceled"}, {200, streamClientClosedCode, "canceled"}, {200, streamInterruptedCode, "error"}, {200, streamAbortedCode, "error"}, {429, "", "error"}, {503, "rate_limit_unavailable", "error"}} {
		if got := inferenceOutcome(c.status, c.code); got != c.want {
			t.Fatalf("%d %q = %s", c.status, c.code, got)
		}
	}
	if metricPriceSource(nil) != "" || metricPriceSource(&store.RateSnapshot{Manual: true}) != telemetry.PriceSourcePriceBook || metricPriceSource(&store.RateSnapshot{Manual: true, Override: true}) != telemetry.PriceSourcePriceBookOverride || metricPriceSource(&store.RateSnapshot{Source: "cost_map"}) != telemetry.PriceSourceCatalog {
		t.Fatal("price source")
	}
	m := telemetry.NewMetrics()
	m.CostBySource("p", "m", "invented", 1)
	m.InferenceRequest("p", "m", true, "canceled", time.Second)
	m.InferenceRequest("p", "m", true, "invented", time.Second)
	var b strings.Builder
	m.Write(&b)
	if !strings.Contains(b.String(), `gateway_cost_usd_total{provider="p",model="m",price_source="other"} 1`) || !strings.Contains(b.String(), `gateway_inference_requests_total{provider="p",model="m",streaming="true",outcome="canceled"} 1`) || strings.Contains(b.String(), "invented") {
		t.Fatal(b.String())
	}
}

// The customer of a request as usage query dimensions
// (organization, team, member), and as dimensions of an evaluation query
// over the judged requests, on both result engines; a team reader sees
// its own teams' customers only.
func TestCustomerDimensionsPostgres(t *testing.T)           { runCustomerDimensions(t, false) }
func TestCustomerDimensionsPostgresClickHouse(t *testing.T) { runCustomerDimensions(t, true) }

func runCustomerDimensions(t *testing.T, analyticsStore bool) {
	l := newQualityLab(t, analyticsStore)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["customer_portal"], c.Features["budget_limits"] = true, true
	})
	ctx := context.Background()
	// A third request names its customer organization alone.
	if got := l.send(testToken, "POST", "/v1/chat/completions", "res-acme-2", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	for _, row := range []struct{ request, org, team, member string }{{"res-acme-1", "northwind", "ops", "ana"}, {"res-globex-1", "contoso", "lab", "rui"}, {"res-acme-2", "northwind", "", ""}} {
		if _, err := l.sql.Exec(ctx, `UPDATE gateway_usage_events SET customer_org=$2,customer_team=NULLIF($3,''),customer_member=NULLIF($4,'') WHERE request_id=$1`, row.request, row.org, row.team, row.member); err != nil {
			t.Fatal(err)
		}
	}
	a := l.query(l.admin, "group_by=customer_org,customer_team,customer_member&metrics=requests")
	if len(a.Rows) != 3 || a.cell(t, "requests", "northwind", "northwind/ops", "northwind/ana") != float64(1) || a.cell(t, "requests", "contoso", "contoso/lab", "contoso/rui") != float64(1) || a.cell(t, "requests", "northwind", "", "") != float64(1) {
		t.Fatalf("customer usage = %+v", a.Rows)
	}
	a = l.query(l.acmeUser, "group_by=customer_org&metrics=requests")
	if len(a.Rows) != 1 || a.Rows[0][0] != "northwind" || a.Rows[0][1] != float64(2) {
		t.Fatalf("scoped customer usage = %+v", a.Rows)
	}
	a = l.query(l.admin, "customer_member=contoso/rui&metrics=requests")
	if len(a.Rows) != 1 || a.Rows[0][0] != float64(1) {
		t.Fatalf("customer filter = %+v", a.Rows)
	}
	// Results of the judged requests, by customer.
	l.scoreOK(testToken, `{"request_id":"res-acme-1","name":"helpful","data_type":"boolean","value":1}`)
	l.scoreOK(globexToken, `{"request_id":"res-globex-1","name":"helpful","data_type":"boolean","value":0}`)
	l.scoreOK(testToken, `{"request_id":"res-acme-2","name":"helpful","data_type":"boolean","value":1}`)
	l.waitFor("the results", func() bool {
		a := l.query(l.admin, "group_by=evaluation&metrics=evaluations")
		return len(a.Rows) == 1 && a.Rows[0][1] == float64(3)
	})
	a = l.query(l.admin, "group_by=customer_org,customer_member&metrics=evaluations&evaluation=helpful")
	if a.cell(t, "evaluations", "northwind", "northwind/ana") != float64(1) || a.cell(t, "evaluations", "contoso", "contoso/rui") != float64(1) || a.cell(t, "evaluations", "northwind", "") != float64(1) {
		t.Fatalf("customer results = %+v", a.Rows)
	}
	// The organization alone groups both of northwind's results, on
	// either engine.
	a = l.query(l.admin, "group_by=customer_org&metrics=evaluations&evaluation=helpful")
	if a.cell(t, "evaluations", "northwind") != float64(2) {
		t.Fatalf("customer organization results = %+v", a.Rows)
	}
	a = l.query(l.globexUser, "group_by=customer_org&metrics=evaluations&evaluation=helpful")
	if len(a.Rows) != 1 || a.Rows[0][0] != "contoso" {
		t.Fatalf("scoped customer results = %+v", a.Rows)
	}
	if analyticsStore {
		// customer_team is the database's request log's only.
		if got := adminGet(l.s, "/api/v1/admin/analytics/query?group_by=customer_team&metrics=evaluations&evaluation=helpful", l.admin); got.Code != 400 || !strings.Contains(got.Body.String(), "customer_team") {
			t.Fatal(got.Code, got.Body.String())
		}
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["customer_portal"] = false })
	if got := adminGet(l.s, "/api/v1/admin/analytics/query?group_by=customer_org&metrics=requests", l.admin); got.Code != 400 || !strings.Contains(got.Body.String(), "customer_portal") {
		t.Fatal("customer dimension without the flag", got.Code, got.Body.String())
	}
}

// headerHook keeps the headers of each delivery.
type headerHook struct {
	mu      sync.Mutex
	headers []http.Header
}

func (h *headerHook) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		h.mu.Lock()
		h.headers = append(h.headers, r.Header.Clone())
		h.mu.Unlock()
		w.WriteHeader(204)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (h *headerHook) last() http.Header {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.headers) == 0 {
		return nil
	}
	return h.headers[len(h.headers)-1]
}

// A webhook channel's own headers, a secret one only by the name
// of an environment variable, never shown back; console channels may read
// only the variables the operator lists; the gateway's headers cannot be
// replaced.
func TestAlertWebhookHeadersPostgres(t *testing.T) {
	l := newOrgAdminLab(t)
	hook := &headerHook{}
	t.Setenv("TEST_HEADER_HOOK", hook.serve(t))
	t.Setenv("TEST_HEADER_TOKEN", "Bearer receiver-secret-value")
	t.Setenv("TEST_HEADER_OTHER", "other-secret-value")
	t.Setenv("TEST_HEADER_KEY", strings.Repeat("cd", 32))
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"alert_channels", "alert_channel_management", "alert_webhook_headers"} {
			c.Features[f] = true
		}
		c.Storage.ProviderEncryptionKeyEnv = "TEST_HEADER_KEY"
		c.Alerting.AllowLoopbackHTTP = true
		c.Alerting.WebhookHeaderEnvs = []string{"TEST_HEADER_TOKEN"}
		c.Alerting.Channels = []config.AlertChannel{{ID: "yaml-hook", Name: "YAML hook", Kind: "webhook", URLEnv: "TEST_HEADER_HOOK", Events: []string{"key_created"}, Headers: []config.AlertHeader{{Name: "X-Tenant", Value: "acme"}, {Name: "Authorization", ValueEnv: "TEST_HEADER_OTHER"}}}}
	})
	test := func(id string) {
		t.Helper()
		if got := l.asAdmin("POST", "/api/admin/alert-channels/"+id+"/test", `{}`); got.Code != 200 {
			t.Fatal("test", id, got.Code, got.Body.String())
		}
	}
	test("yaml-hook")
	h := hook.last()
	if h.Get("X-Tenant") != "acme" || h.Get("Authorization") != "other-secret-value" || h.Get("User-Agent") != "m7gtw-alerts/1" || h.Get("Idempotency-Key") == "" {
		t.Fatalf("delivered headers = %v", h)
	}
	list := adminGet(l.s, "/api/admin/alert-channels", l.admin).Body.String()
	if strings.Contains(list, "secret-value") || !strings.Contains(list, `"value_env":"TEST_HEADER_OTHER"`) || !strings.Contains(list, `"header_status":[{"name":"Authorization","set":true,"allowed":true}]`) || !strings.Contains(list, `"gateway_headers"`) {
		t.Fatal("channel list", list)
	}
	// A console channel.
	for name, c := range map[string]struct {
		headers string
		code    int
		text    string
	}{
		"variable not listed": {`[{"name":"Authorization","value_env":"TEST_HEADER_OTHER"}]`, 422, "webhook_header_envs"},
		"plain credential":    {`[{"name":"X-Api-Key","value":"abc"}]`, 422, "value_env"},
		"reserved header":     {`[{"name":"User-Agent","value":"x"}]`, 422, "cannot be replaced"},
		"gateway header":      {`[{"name":"X-Gateway-Event","value":"x"}]`, 422, "cannot be replaced"},
		"line break":          {`[{"name":"X-Note","value":"a\nb"}]`, 422, "line breaks"},
		"both":                {`[{"name":"X-Note","value":"a","value_env":"TEST_HEADER_TOKEN"}]`, 422, "either"},
		"too many":            {`[` + strings.TrimSuffix(strings.Repeat(`{"name":"X-H","value":"1"},`, 11), ",") + `]`, 422, ""},
	} {
		got := l.consoleHook(hook, c.headers)
		if got.Code != c.code || !strings.Contains(got.Body.String(), c.text) {
			t.Fatal(name, got.Code, got.Body.String())
		}
	}
	if got := l.consoleHook(hook, `[{"name":"Authorization","value_env":"TEST_HEADER_TOKEN"},{"name":"X-Source","value":"gateway"}]`); got.Code != 200 {
		t.Fatal("console channel", got.Code, got.Body.String())
	}
	test("console-hook")
	if h = hook.last(); h.Get("Authorization") != "Bearer receiver-secret-value" || h.Get("X-Source") != "gateway" {
		t.Fatalf("console delivered headers = %v", h)
	}
	if strings.Contains(adminGet(l.s, "/api/admin/alert-channels", l.admin).Body.String(), "receiver-secret-value") {
		t.Fatal("secret echoed")
	}
	// An unlisted variable later refuses the delivery instead of sending
	// without the header.
	editLiveConfig(l.s, func(c *config.Config) { c.Alerting.WebhookHeaderEnvs = nil })
	before := len(hook.headers)
	got := l.asAdmin("POST", "/api/admin/alert-channels/console-hook/test", `{}`)
	if len(hook.headers) != before || !strings.Contains(got.Body.String(), "credentials_unavailable") {
		t.Fatal("unlisted variable still delivered", got.Code, got.Body.String())
	}
	// Flag off: deliveries carry no custom header, writes refuse them.
	editLiveConfig(l.s, func(c *config.Config) { c.Features["alert_webhook_headers"] = false })
	test("yaml-hook")
	if h = hook.last(); h.Get("X-Tenant") != "" || h.Get("Authorization") != "" {
		t.Fatalf("headers sent with the flag off: %v", h)
	}
	if got := l.consoleHook(hook, `[{"name":"X-Source","value":"gateway"}]`); got.Code != 403 {
		t.Fatal("write with the flag off", got.Code, got.Body.String())
	}
}

// consoleHook writes the console channel with these headers.
func (l *orgAdminLab) consoleHook(_ *headerHook, headers string) *httptest.ResponseRecorder {
	l.t.Helper()
	version := l.s.version.Load()
	return l.asAdmin("PUT", "/api/admin/alert-channels/console-hook", `{"version":`+strconv.FormatInt(version, 10)+`,"url":"`+os.Getenv("TEST_HEADER_HOOK")+`","channel":{"id":"console-hook","name":"Console hook","kind":"webhook","events":["key_created"],"headers":`+headers+`}}`)
}

// An observe-only rate policy counts and reports the requests
// past its limit and never refuses them; an enforced one still does.
func TestRateLimitObserveModePostgres(t *testing.T) {
	l := newCostLab(t)
	hook := &headerHook{}
	t.Setenv("TEST_RATE_HOOK", hook.serve(t))
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"rate_limits", "model_rate_limits", "long_window_rate_limits", "rate_limit_observe_mode", "alert_channels"} {
			c.Features[f] = true
		}
		c.Alerting.AllowLoopbackHTTP = true
		c.Alerting.Channels = []config.AlertChannel{{ID: "rates", Name: "Rates", Kind: "webhook", URLEnv: "TEST_RATE_HOOK", Events: []string{config.RateLimitWouldLimitEvent}}}
		c.RatePolicies = []config.RatePolicy{
			{ID: "acme-watch", Subject: "team", SubjectID: l.acmeTeam, RPM: 2, Mode: config.RateModeObserve},
			{ID: "public-watch", Subject: "model", SubjectID: "public", RequestsPerWindow: 3, Window: "1h", Mode: config.RateModeObserve},
		}
	})
	if err := l.s.config.Load().ValidateRatePolicies(); err != nil {
		t.Fatal(err)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["span_store"] = true })
	l.s.spans = newSpanWriter(l.s, l.s.newSpanSink(l.db), config.SpanStoreWriter{QueueSize: 1024, BatchSize: 100, Flush: 20 * time.Millisecond, MaxConnections: 2})
	l.s.spans.start()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = l.s.spans.shutdown(ctx)
	})
	for i := 0; i < 5; i++ {
		l.chat(testToken, fmt.Sprintf("watch-%d", i), 1)
	}
	// The request span names the observed policies the request went past.
	l.waitFor("the request spans", func() bool {
		return l.count(`SELECT count(*) FROM gateway_spans WHERE kind='request' AND request_id LIKE 'watch-%'`) == 5
	})
	if n := l.count(`SELECT count(*) FROM gateway_spans WHERE kind='request' AND request_id='watch-4' AND attributes->>'rate_limit_would_limit' LIKE '%public-watch%'`); n != 1 {
		t.Fatal("span attribute")
	}
	if n := l.count(`SELECT count(*) FROM gateway_spans WHERE kind='request' AND request_id='watch-0' AND attributes ? 'rate_limit_would_limit'`); n != 0 {
		t.Fatal("span attribute on an admitted request within the limit")
	}
	status := func() map[string]map[string]any {
		t.Helper()
		got := adminGet(l.s, "/api/v1/admin/rate-policies/status?status_version=2", l.admin)
		if got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
		var v struct {
			Items []map[string]any `json:"items"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &v)
		out := map[string]map[string]any{}
		for _, it := range v.Items {
			out[it["id"].(string)] = it
		}
		return out
	}
	st := status()
	team, model := st["acme-watch"], st["public-watch"]
	// The minute window may roll over between requests: what the counter
	// took past its limit is what the status reports.
	if team["mode"] != "observe" || model["mode"] != "observe" || model["used"] != float64(5) || model["would_limit"] != float64(2) || model["would_limit_15m"] != float64(2) {
		t.Fatalf("status = %v %v", team, model)
	}
	if team["would_limit_15m"].(float64) < 1 || team["would_limit_15m"].(float64) > 3 {
		t.Fatalf("team status = %v", team)
	}
	text := (&qualityLab{resultsLab: &resultsLab{l}}).metricsText()
	if seriesSum(text, "gateway_rate_limit_would_limit_total", `policy="public-watch"`) != 2 || seriesSum(text, "gateway_rate_limit_would_limit_total", `policy="acme-watch"`) != team["would_limit_15m"].(float64) {
		t.Fatal("would-limit series:\n", text)
	}
	// One alert event per policy for the 15-minute bucket.
	if n := l.count(`SELECT count(*) FROM gateway_alert_events WHERE event=$1`, config.RateLimitWouldLimitEvent); n != 2 {
		t.Fatalf("alert events = %d", n)
	}
	// Enforced, the same window refuses.
	editLiveConfig(l.s, func(c *config.Config) { c.RatePolicies[1].Mode = config.RateModeEnforce })
	if got := l.send(testToken, "POST", "/v1/chat/completions", "watch-enforced", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 429 {
		t.Fatal("enforced policy admitted", got.Code)
	}
	// The flag is required for an observed policy, and max_concurrent is
	// not observed.
	c := l.s.config.Load()
	c2 := *c
	c2.Features = map[string]bool{"rate_limits": true}
	c2.RatePolicies = []config.RatePolicy{{ID: "watch-x", Subject: "team", SubjectID: l.acmeTeam, RPM: 1, Mode: config.RateModeObserve}}
	if err := c2.ValidateRatePolicies(); err == nil || !strings.Contains(err.Error(), "rate_limit_observe_mode") {
		t.Fatal(err)
	}
	c2.Features["rate_limit_observe_mode"] = true
	c2.RatePolicies[0].MaxConcurrent = 2
	if err := c2.ValidateRatePolicies(); err == nil {
		t.Fatal("observed max_concurrent accepted")
	}
	c2.RatePolicies[0].MaxConcurrent, c2.RatePolicies[0].Mode = 0, "shadow"
	if err := c2.ValidateRatePolicies(); err == nil {
		t.Fatal("unknown mode accepted")
	}
}

// A span_query monitor that names a trace aggregate counts the
// traces whose summaries match, per step, on both span engines; counts:
// spans refuses a trace aggregate.
func TestTraceMonitorsPostgres(t *testing.T)           { runTraceMonitors(t, false) }
func TestTraceMonitorsPostgresClickHouse(t *testing.T) { runTraceMonitors(t, true) }

func runTraceMonitors(t *testing.T, analyticsStore bool) {
	l := newQualityLab(t, analyticsStore)
	editLiveConfig(l.s, func(c *config.Config) { c.Features[corekit.TraceQueryFlag] = true })
	m := config.Monitor{ID: "big-traces", Name: "Big traces", TeamID: l.acmeTeam, Type: config.MonitorSpanQuery, Query: "trace.tokens>=1 trace.spans>=1", Threshold: 0, Window: "1h", Every: "5m"}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	if m.MonitorCountScope() != "traces" {
		t.Fatal("scope", m.MonitorCountScope())
	}
	bad := m
	bad.Counts = config.MonitorCountsSpans
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "trace.tokens") {
		t.Fatal("spans with a trace aggregate", err)
	}
	spans := m
	spans.Query = "tokens.total>=1"
	if spans.MonitorCountScope() != "spans" {
		t.Fatal("plain span query", spans.MonitorCountScope())
	}
	now := time.Now().UTC()
	to := now.Truncate(5 * time.Minute).Add(5 * time.Minute)
	from := to.Add(-2 * time.Hour)
	steps, readStore, err := l.s.monitorSteps(context.Background(), l.s.config.Load(), m.Applied(), from, to)
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, c := range steps {
		total += int(c.n)
	}
	// Acme's one trace (res-acme-1); Globex's is another team's.
	if total != 1 {
		t.Fatalf("trace steps = %v (%s)", steps, readStore)
	}
	if (readStore == "analytics_store") != analyticsStore {
		t.Fatal("read store", readStore)
	}
	query, scope := monitorTracesQuery(m.Applied(), "")
	if query != m.Query || scope != "traces" {
		t.Fatal("link", query, scope)
	}
	// Through the API: the monitor is created and its view says what it
	// counts.
	m.ID = ""
	body, _ := json.Marshal(m)
	got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/admin/monitors", string(body))
	if got.Code != 201 || !strings.Contains(got.Body.String(), `"counts":"traces"`) {
		t.Fatal("create", got.Code, got.Body.String())
	}
}

// An observe-only policy far below real traffic logs one line a minute
// and offers its alert event once per 15-minute bucket, per replica.
func TestObserveReportsThrottle(t *testing.T) {
	var o observeReports
	at := time.Date(2026, 11, 25, 12, 0, 1, 0, time.UTC)
	logLine, count, alert := o.note("p", at)
	if !logLine || count != 1 || !alert {
		t.Fatal("first", logLine, count, alert)
	}
	// Not queued (no subscriber, a full queue): offered again.
	if _, _, alert = o.note("p", at); !alert {
		t.Fatal("an offer that was not queued is retried")
	}
	o.offered("p", at)
	for i := 0; i < 50; i++ {
		if logLine, _, alert = o.note("p", at.Add(time.Duration(i)*time.Second)); logLine || alert {
			t.Fatal("same minute", i)
		}
	}
	logLine, count, alert = o.note("p", at.Add(time.Minute))
	if !logLine || count != 52 || alert {
		t.Fatal("next minute", logLine, count, alert)
	}
	if _, _, alert = o.note("p", at.Add(15*time.Minute)); !alert {
		t.Fatal("next bucket")
	}
	if logLine, _, alert = o.note("q", at); !logLine || !alert {
		t.Fatal("another policy")
	}
}
