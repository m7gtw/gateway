package gateway

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// On PostgreSQL, end to end with two organizations: what a request
// paid by a person's own plan records (tokens, the covered valuation, no
// amount), who can read it, what budgets and token ceilings do with it, and
// that the plan credential is in no row of any table.
func TestSubscriptionPassthroughPostgres(t *testing.T) {
	t.Setenv("TEST_SUBSCRIPTION_CONTENT_KEY", strings.Repeat("5c", 32))
	upstream := newPlanUpstream(t)
	l := newTenantLab(t, upstream.server.URL+"/v1")
	pinToFake(l.s, upstream)
	logs := &lockedBuffer{}
	l.s.log = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	editLiveConfig(l.s, func(c *config.Config) {
		c.Providers[0].ID = "up-main"
		c.Models[0].Targets[0].Provider = "up-main"
		c.Models[0].Targets[0].Model = "claude-plan"
		planConfig(c)
		for _, flag := range []string{"usage_valuation", "manual_price_catalog", "pricing_coverage", "inference_request_metrics", "budget_limits", "tpm_limits", "durable_usage", "quota_management", "quota_native_protocols", "stream_usage"} {
			c.Features[flag] = true
		}
		// Every sink that keeps something of a request: spans, sessions,
		// recognized agent runs, the request journey and captured bodies.
		for _, flag := range []string{"span_store", "session_tracking", "agent_sessions", "agent_recognition", "request_journey", "trace_explorer", "content_capture"} {
			c.Features[flag] = true
		}
		// The Codex profile's connection and alias, beside Claude Code's.
		c.Features["openai_responses"] = true
		c.Providers = append(c.Providers, config.Provider{ID: "chatgpt-plan", Protocol: "openai", BaseURL: "https://chatgpt.com/backend-api/codex", Auth: &config.ProviderAuth{Type: config.AuthClientSubscription}})
		c.Models = append(c.Models, config.Model{ID: "gpt-plan", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "chatgpt-plan", Model: "gpt-plan"}}})
		for i := range c.Keys {
			c.Keys[i].AllowedModels = append(c.Keys[i].AllowedModels, "gpt-plan")
		}
		c.Storage.ContentEncryptionKeyEnv = "TEST_SUBSCRIPTION_CONTENT_KEY"
		c.ContentCapture.Policies = []config.ContentCapturePolicy{{Team: l.acmeTeam, Capture: "both", RetentionDays: 30}, {Team: l.globTeam, Capture: "both", RetentionDays: 30}}
	})
	base := l.s.config.Load()
	provider, target := base.Providers[0], base.Models[0].Targets[0]
	editLiveConfig(l.s, func(c *config.Config) {
		// The plan's connection has a published price too: it only works
		// out the list price of a covered request.
		c.PriceBook = []config.ManualPrice{
			{ProviderID: provider.ID, ModelID: target.Model, InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"},
			{ProviderID: "plan", ModelID: "claude-plan", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"},
		}
		c.Quotas.Rates = []config.QuotaRate{{ProviderID: provider.ID, Model: target.Model, Connection: config.QuotaConnection(provider), InputUSDPerMillion: "1", OutputUSDPerMillion: "2", Revision: "subscription_v1"}}
	})
	if err := l.s.config.Load().Validate(); err != nil {
		t.Fatal(err)
	}
	adoptQuotaServerBase(t, l.db, l.s)
	l.s.spans = newSpanWriter(l.s, l.s.newSpanSink(l.db), config.SpanStoreWriter{QueueSize: 1024, BatchSize: 100, Flush: 20 * time.Millisecond, MaxConnections: 2})
	l.s.spans.start()
	pinToFake(l.s, upstream)
	ctx := context.Background()

	plan := func(gatewayKey, planToken, requestID string) *httptest.ResponseRecorder {
		path := "/v1/messages?beta=true"
		if strings.Contains(requestID, "globex") {
			// Globex's answers report no cache tokens, so this price
			// book (which has no cache prices) can work out a list price.
			path += "&plain-usage=1"
		}
		r := planRequest(path, planBody, gatewayKey, planToken)
		r.Header.Set("X-Request-Id", requestID)
		return serve(l.s, r)
	}
	keyed := func(gatewayKey, requestID string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(strings.Replace(planBody, "claude-plan", "public", 1)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+gatewayKey)
		r.Header.Set("X-Request-Id", requestID)
		return serve(l.s, r)
	}

	// Two people of Acme's team share its gateway key here; Sam is Globex's.
	for id, who := range map[string][2]string{"subscription-acme-1": {testToken, planTokenAlex}, "subscription-acme-2": {testToken, planTokenAlex}, "subscription-globex-1": {globexToken, planTokenSam}} {
		if got := plan(who[0], who[1], id); got.Code != 200 {
			t.Fatal(id, got.Code, got.Body.String())
		}
		if sent := upstream.last(t).authorization; sent != "Bearer "+who[1] {
			t.Fatalf("%s reached the provider with %q", id, sent)
		}
	}
	if got := keyed(testToken, "subscription-acme-keyed"); got.Code != 200 {
		t.Fatal("keyed", got.Code, got.Body.String())
	}
	l.waitFor("the valued usage rows", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id LIKE 'subscription-%'`) == 4
	})

	// What a covered request records: the provider's tokens, the state and
	// its reason, no amount and no rate. The keyed one is priced as ever.
	rows, err := l.sql.Query(ctx, `SELECT e.request_id,e.provider,e.input_tokens,e.output_tokens,v.state,v.reason,v.amount_usd IS NULL,v.rate_snapshot_id IS NULL,e.measured_input_tokens,e.cache_read_tokens,e.cache_write_tokens,trim(trailing '0' from v.list_price_usd::text) FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id LIKE 'subscription-%' ORDER BY e.request_id`)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for rows.Next() {
		var request, providerID, state, reason string
		var input, output *int64
		var noAmount, noRate bool
		var measured, cacheRead, cacheWrite *int64
		var listPrice *string
		if err := rows.Scan(&request, &providerID, &input, &output, &state, &reason, &noAmount, &noRate, &measured, &cacheRead, &cacheWrite, &listPrice); err != nil {
			t.Fatal(err)
		}
		seen++
		if request == "subscription-acme-keyed" {
			if state != "known" || noAmount || providerID != "up-main" {
				t.Errorf("%s: %s (%s) at %s, amount missing %v", request, state, reason, providerID, noAmount)
			}
			continue
		}
		if providerID != "plan" || input == nil || *input != 11 || output == nil || *output != 7 || state != "covered" || reason != "covered_by_subscription" || !noAmount {
			t.Errorf("%s: provider %s tokens %v/%v valuation %s (%s), no amount %v", request, providerID, shown(input), shown(output), state, reason, noAmount)
		}
		if request == "subscription-globex-1" {
			// Plain counters and a published price: 11 input at US$1 and 7
			// output at US$2 per million, as a list price beside the state.
			if listPrice == nil || *listPrice != "0.000025" || noRate || measured == nil || *measured != 11 {
				t.Errorf("%s: list price %v, no rate %v, measured %v", request, shown(listPrice), noRate, shown(measured))
			}
			continue
		}
		// The cache split the provider reported: 11 fresh, 40 read, 6
		// written. This price book has no cache prices, so the request has
		// no list price; it is covered all the same.
		if measured == nil || *measured != 57 || cacheRead == nil || *cacheRead != 40 || cacheWrite == nil || *cacheWrite != 6 || listPrice != nil || !noRate {
			t.Errorf("%s: measured %v, cache read %v, cache write %v, list price %v, no rate %v", request, shown(measured), shown(cacheRead), shown(cacheWrite), shown(listPrice), noRate)
		}
	}
	rows.Close()
	if seen != 4 {
		t.Fatalf("%d rows", seen)
	}

	// Analytics and the metric name the status; each organization reads
	// its own calls only.
	q := &qualityLab{resultsLab: &resultsLab{l}}
	a := q.query(l.admin, "group_by=pricing_status&metrics=calls&non_empty=pricing_status")
	if a.cell(t, "calls", "covered") != float64(3) || a.cell(t, "calls", "complete") != float64(1) {
		t.Fatalf("pricing status = %+v", a.Rows)
	}
	if a = q.query(l.globexUser, "group_by=pricing_status&metrics=calls"); len(a.Rows) != 1 || a.Rows[0][0] != "covered" || a.Rows[0][1] != float64(1) {
		t.Fatalf("Globex reads %+v", a.Rows)
	}
	if a = q.query(l.acmeUser, "group_by=pricing_status&metrics=calls"); a.cell(t, "calls", "covered") != float64(2) {
		t.Fatalf("Acme reads %+v", a.Rows)
	}
	text := q.metricsText()
	if n := seriesSum(text, "gateway_pricing_coverage_total", `status="covered"`); n != 3 {
		t.Fatalf("covered calls on the metric = %v", n)
	}
	if n := seriesSum(text, "gateway_pricing_coverage_total", `status="unavailable"`); n != 0 {
		t.Fatalf("a covered call counted as unavailable: %v", n)
	}
	got := adminGet(l.s, "/api/admin/valuation?", l.admin)
	var report store.ValuationReport
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &report) != nil {
		t.Fatal("valuation report", got.Code, got.Body.String())
	}
	if report.Coverage.Covered != 3 || report.Coverage.Known != 1 || report.Coverage.Unknown != 0 || report.Coverage.Partial != 0 {
		t.Fatalf("coverage = %+v", report.Coverage)
	}
	// The dollar total is the keyed request's alone: 11 input at US$1 and
	// 7 output at US$2 per million. The covered request's list price, the
	// same figure here, is reported apart and added to nothing.
	if report.KnownAmountUSD == nil || trimDecimal(*report.KnownAmountUSD) != "0.000025" {
		t.Fatalf("known amount = %v", shown(report.KnownAmountUSD))
	}
	if report.Coverage.CoveredListPriceUSD == nil || trimDecimal(*report.Coverage.CoveredListPriceUSD) != "0.000025" {
		t.Fatalf("covered list price = %v", shown(report.Coverage.CoveredListPriceUSD))
	}
	listed := 0
	for _, item := range report.Items {
		if item.ListPriceUSD != nil {
			listed++
			if item.RequestID != "subscription-globex-1" || item.AmountUSD != nil || item.State != "covered" {
				t.Errorf("list price on %s (%s, amount %v)", item.RequestID, item.State, shown(item.AmountUSD))
			}
		}
	}
	if listed != 1 {
		t.Fatalf("%d rows with a list price", listed)
	}

	// A dollar budget smaller than the keyed request's reservation refuses
	// the keyed alias for good (422) and does not count, or refuse, the
	// request the person's plan pays.
	team := l.acmeTeam
	if got := l.putQuota(l.admin, l.csrf, "acme-usd", `{"id":"acme-usd","subject":"team","subject_id":"`+team+`","budget_usd":"0.000001","budget_period":"month"}`); got.Code != 200 {
		t.Fatal("team budget", got.Code, got.Body.String())
	}
	if got := keyed(testToken, "subscription-acme-keyed-over"); got.Code != 422 || !strings.Contains(got.Body.String(), "quota_request_exceeds_limit") {
		t.Fatal("keyed over the budget", got.Code, got.Body.String())
	}
	if got := plan(testToken, planTokenAlex, "subscription-acme-budget"); got.Code != 200 {
		t.Fatal("plan under a spent dollar budget", got.Code, got.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_quota_reservations WHERE request_id='subscription-acme-budget'`); n != 0 {
		t.Fatalf("a covered request holds %d budget reservations", n)
	}
	// A token ceiling counts it like any request: one token is below its
	// reservation alone, so the refusal is the final 422.
	if got := l.putQuota(l.admin, l.csrf, "acme-tpm", `{"id":"acme-tpm","subject":"team","subject_id":"`+team+`","tpm":1}`); got.Code != 200 {
		t.Fatal("team tpm", got.Code, got.Body.String())
	}
	before := upstream.count()
	if got := plan(testToken, planTokenAlex, "subscription-acme-tpm"); got.Code != 422 || got.Header().Get("X-Gateway-Quota-Policy") != "acme-tpm" || upstream.count() != before {
		t.Fatal("plan over the token ceiling", got.Code, got.Header(), got.Body.String())
	}
	// Globex has neither policy.
	if got := plan(globexToken, planTokenSam, "subscription-globex-2"); got.Code != 200 {
		t.Fatal("globex", got.Code, got.Body.String())
	}

	// Codex on a ChatGPT plan records the same way: the tokens of the
	// stream's final event, covered, no amount.
	upstream.answer(200, codexAnswer, map[string]string{"Content-Type": "text/event-stream", "X-Codex-Primary-Used-Percent": "42", "X-Codex-Turn-State": "turn-state-made-up"})
	codex := codexRequest(codexBody, globexToken, codexToken)
	codex.Header.Set("X-Request-Id", "subscription-globex-codex")
	if got := serve(l.s, codex); got.Code != 200 {
		t.Fatal("codex", got.Code, got.Body.String())
	}
	l.waitFor("the Codex usage row", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id='subscription-globex-codex' AND e.provider='chatgpt-plan' AND e.input_tokens=13 AND e.output_tokens=5 AND v.state='covered' AND v.reason='covered_by_subscription' AND v.amount_usd IS NULL`) == 1
	})
	upstream.answer(200, newPlanUpstream(t).body, nil)

	// The credential is in no row of any table, and in no log line.
	l.waitFor("the last usage row", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='subscription-globex-2'`) == 1
	})
	// The sinks were written: the scan below reads what they kept.
	l.waitFor("spans, captured bodies and agent runs", func() bool {
		return l.count(`SELECT count(*) FROM gateway_spans`) > 0 && l.count(`SELECT count(*) FROM gateway_content_captures`) > 0 && l.count(`SELECT count(*) FROM gateway_agent_runs`) > 0
	})
	// The request's span names the plan's client and the plan usage the
	// provider reported; the session state the client echoes is not kept.
	l.waitFor("the Codex span", func() bool {
		return l.count(`SELECT count(*) FROM gateway_spans WHERE request_id='subscription-globex-codex' AND attributes->>'subscription_client'='codex' AND attributes->>'subscription_plan_usage'='x_codex_primary_used_percent=42' AND attributes::text NOT LIKE '%turn-state%'`) == 1
	})
	// An answered covered request's span shows no cost, never an unknown or
	// a zero (the request the token ceiling refused was never answered).
	if n := l.count(`SELECT count(*) FROM gateway_spans WHERE request_id LIKE 'subscription-%' AND request_id NOT LIKE '%keyed%' AND request_id<>'subscription-acme-tpm' AND (cost_state<>'none' OR cost_usd IS NOT NULL)`); n != 0 {
		t.Errorf("%d spans of covered requests carry a cost", n)
	}
	tables, err := l.sql.Query(ctx, `SELECT quote_ident(tablename) FROM pg_tables WHERE schemaname='public' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var name string
		if err := tables.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	tables.Close()
	if len(names) < 100 {
		t.Fatalf("only %d tables were scanned", len(names))
	}
	scanned := 0
	for _, name := range names {
		// The plan credential, and the device and account the client names
		// in metadata.user_id: personal data the gateway does not keep.
		for _, secret := range []string{"ALEX-made-up", "SAM-made-up", "sk-ant-oat", "DEVICE-made-up", "ACCOUNT-made-up", "CODEX-made-up"} {
			if n := l.count(`SELECT count(*) FROM `+name+` x WHERE x::text LIKE '%'||$1||'%'`, secret); n != 0 {
				t.Errorf("table %s holds %q in %d rows", name, secret, n)
			}
		}
		scanned += l.count(`SELECT count(*) FROM ` + name)
	}
	if scanned == 0 {
		t.Fatal("the scanned tables are empty")
	}
	if lines := logs.text(); lines == "" {
		t.Fatal("no log line was captured")
	} else {
		for _, secret := range []string{"ALEX-made-up", "SAM-made-up", "sk-ant-oat", "DEVICE-made-up", "ACCOUNT-made-up", "CODEX-made-up"} {
			if strings.Contains(lines, secret) {
				t.Errorf("a log line carries %q", secret)
			}
		}
	}
}

// On PostgreSQL, the Antigravity profile: a Code Assist call paid by a
// person's own plan records the tokens Google reported inside the envelope,
// covered with no amount, outside dollar budgets and inside token
// ceilings; the flag off answers 404; Google's credential is in no row.
func TestCodeAssistPassthroughPostgres(t *testing.T) {
	upstream := newPlanUpstream(t)
	l := newTenantLab(t, upstream.server.URL+"/v1")
	pinToFake(l.s, upstream)
	logs := &lockedBuffer{}
	l.s.log = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	editLiveConfig(l.s, func(c *config.Config) {
		codeAssistConfig(c, "cloudcode-pa.googleapis.com")
		for _, flag := range []string{"usage_valuation", "inference_request_metrics", "budget_limits", "tpm_limits", "durable_usage", "quota_management", "quota_native_protocols", "stream_usage", "quota_streaming"} {
			c.Features[flag] = true
		}
	})
	if err := l.s.config.Load().Validate(); err != nil {
		t.Fatal(err)
	}
	adoptQuotaServerBase(t, l.db, l.s)
	pinToFake(l.s, upstream)
	ctx := context.Background()
	call := func(path, gatewayKey, requestID string) *httptest.ResponseRecorder {
		r := codeAssistRequest(path, codeAssistBody, gatewayKey, codeAssistToken("ALEX"))
		r.Header.Set("X-Request-Id", requestID)
		return serve(l.s, r)
	}
	stream, plain := "/code-assist/v1internal:streamGenerateContent?alt=sse", "/code-assist/v1internal:generateContent"
	upstream.answer(200, codeAssistStream, map[string]string{"Content-Type": "text/event-stream"})
	if got := call(stream, testToken, "code-assist-acme-stream"); got.Code != 200 || got.Body.String() != codeAssistStream {
		t.Fatal("stream", got.Code, got.Body.String())
	}
	// Agent recognition reads the envelope's request as a Gemini body: the
	// built-in antigravity rule takes the run from request.session_id.
	editLiveConfig(l.s, func(c *config.Config) {
		for _, flag := range []string{"agent_recognition", "agent_sessions", "session_tracking"} {
			c.Features[flag] = true
		}
	})
	upstream.answer(200, codeAssistStream, map[string]string{"Content-Type": "text/event-stream"})
	if got := call(stream, testToken, "recognized-code-assist-acme"); got.Code != 200 {
		t.Fatal("recognized call", got.Code, got.Body.String())
	}
	l.waitFor("the recognized Code Assist run", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events e JOIN gateway_agent_steps a ON a.request_id=e.request_id AND a.session_id=e.session_id WHERE e.request_id='recognized-code-assist-acme' AND e.session_id='sess-made-up-0003' AND a.agent_id='antigravity'`) == 1
	})
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["agent_recognition"] = false
	})
	upstream.answer(200, codeAssistJSON, map[string]string{"Content-Type": "application/json"})
	if got := call(plain, globexToken, "code-assist-globex-json"); got.Code != 200 || got.Body.String() != codeAssistJSON {
		t.Fatal("json", got.Code, got.Body.String())
	}
	l.waitFor("the covered Code Assist rows", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id LIKE 'code-assist-%' AND e.provider='antigravity-plan' AND e.input_tokens=21 AND e.output_tokens=4 AND v.state='covered' AND v.reason='covered_by_subscription' AND v.amount_usd IS NULL`) == 2
	})
	// Each organization's row is its own.
	if n := l.count(`SELECT count(DISTINCT e.team) FROM gateway_usage_events e WHERE e.request_id LIKE 'code-assist-%'`); n != 2 {
		t.Fatalf("the two calls are recorded under %d teams", n)
	}
	// A dollar budget already spent does not count or refuse it; a token
	// ceiling does, before anything is sent.
	team := l.acmeTeam
	if got := l.putQuota(l.admin, l.csrf, "acme-usd", `{"id":"acme-usd","subject":"team","subject_id":"`+team+`","budget_usd":"0.000001","budget_period":"month"}`); got.Code != 200 {
		t.Fatal("team budget", got.Code, got.Body.String())
	}
	upstream.answer(200, codeAssistStream, map[string]string{"Content-Type": "text/event-stream"})
	if got := call(stream, testToken, "code-assist-acme-budget"); got.Code != 200 {
		t.Fatal("plan under a spent dollar budget", got.Code, got.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_quota_reservations WHERE request_id='code-assist-acme-budget'`); n != 0 {
		t.Fatalf("a covered call holds %d budget reservations", n)
	}
	if got := l.putQuota(l.admin, l.csrf, "acme-tpm", `{"id":"acme-tpm","subject":"team","subject_id":"`+team+`","tpm":1}`); got.Code != 200 {
		t.Fatal("team tpm", got.Code, got.Body.String())
	}
	before := upstream.count()
	if got := call(stream, testToken, "code-assist-acme-tpm"); got.Code != 422 || got.Header().Get("X-Gateway-Quota-Policy") != "acme-tpm" || upstream.count() != before {
		t.Fatal("plan over the token ceiling", got.Code, got.Header(), got.Body.String())
	}
	// The route flag off: 404, nothing sent, the other routes as before.
	editLiveConfig(l.s, func(c *config.Config) { c.Features["google_code_assist"] = false })
	if got := call(stream, globexToken, "code-assist-globex-off"); got.Code != 404 || upstream.count() != before {
		t.Fatal("flag off", got.Code, got.Body.String())
	}
	l.waitFor("the last Code Assist row", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='code-assist-acme-budget'`) == 1
	})
	// Google's credential is in no row of any table and in no log line.
	tables, err := l.sql.Query(ctx, `SELECT quote_ident(tablename) FROM pg_tables WHERE schemaname='public' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var name string
		if err := tables.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	tables.Close()
	for _, name := range names {
		if n := l.count(`SELECT count(*) FROM ` + name + ` x WHERE x::text LIKE '%ALEX-made-up%'`); n != 0 {
			t.Errorf("table %s holds the Google credential in %d rows", name, n)
		}
	}
	if strings.Contains(logs.text(), "ALEX-made-up") {
		t.Error("a log line carries the Google credential")
	}
}
