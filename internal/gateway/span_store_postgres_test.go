package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

// End to end on PostgreSQL: real requests through the root
// handler, the writer, the store and the admin API. A fallback request
// (attempt 1 a 500 with estimated cost, attempt 2 answered and measured) is a
// trace of request, routing and two attempts whose costs are the charge
// lines; the caller's traceparent is joined; a second team's request in
// the same W3C trace is invisible to the first team; the journey links the
// trace and drops the gaps spans cover; sampling at 0.01 keeps fallbacks;
// the settings have API parity; the metrics carry the writer's series.
func TestSpanStoreEndToEndPostgres(t *testing.T) {
	testSpanStoreEndToEnd(t, config.SpanEngineDatabase)
}

// The same contract with spans.engine analytics_store: the spans,
// summaries and every read in ClickHouse, the ledger in PostgreSQL.
func TestSpanStoreEndToEndPostgresClickHouse(t *testing.T) {
	testSpanStoreEndToEnd(t, config.SpanEngineAnalyticsStore)
}

func testSpanStoreEndToEnd(t *testing.T, engine string) {
	var chConf config.AnalyticsStoreConfig
	if engine == config.SpanEngineAnalyticsStore {
		chConf = clickhouseTestConfig(t)
	}
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer failing.Close()
	answering := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
	}))
	defer answering.Close()
	s, db, admin := ownershipFixture(t, failing.URL)
	csrf := strings.Split(admin, ".")[1]
	var teamA, teamB store.Team
	for i, team := range []*store.Team{&teamA, &teamB} {
		w := adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Spans `+string(rune('A'+i))+`"}`)
		if w.Code >= 300 {
			t.Fatal(w.Code, w.Body.String())
		}
		_ = json.Unmarshal(w.Body.Bytes(), team)
	}
	otherToken := "gw_other_team_token_with_enough_entropy"
	otherHash := sha256.Sum256([]byte(otherToken))
	editLiveConfig(s, func(c *config.Config) {
		for _, flag := range []string{"span_store", "usage_valuation", "attempt_charge_lines", "manual_price_catalog", "request_journey", "journey_attempt_lines", "metrics_endpoint", "session_tracking", "end_user_tracking"} {
			c.Features[flag] = true
		}
		c.Providers = append(c.Providers, config.Provider{ID: "b", Protocol: "openai", BaseURL: answering.URL, APIKeyEnv: "TEST_PROVIDER_KEY"})
		c.Models[0].Targets = append(c.Models[0].Targets, config.Target{Provider: "b", Model: "upstream-model"})
		// direct answers at once: no fallback, nothing a keep rule keeps.
		c.Models = append(c.Models, config.Model{ID: "direct", Targets: []config.Target{{Provider: "b", Model: "upstream-model"}}})
		c.Keys[0].AllowedModels = append(c.Keys[0].AllowedModels, "direct")
		addTestTextPrices(c, "b", "upstream-model")
		c.Keys[0].Team = teamA.ID
		c.Keys = append(c.Keys, config.Key{ID: "other", Principal: "other-app", Kind: "service_account", Team: teamB.ID, SHA256: hex.EncodeToString(otherHash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if engine == config.SpanEngineAnalyticsStore {
		withClickHouse(t, s, chConf)
		s.base.Spans.Engine = engine
	}
	readTrace := func(ctx context.Context, id string, teams []string) (store.TraceRead, error) {
		read, _, err := s.readStoredTrace(ctx, id, teams)
		return read, err
	}
	s.spans = newSpanWriter(s, s.newSpanSink(db), config.SpanStoreWriter{QueueSize: 1024, BatchSize: 100, Flush: 20 * time.Millisecond, MaxConnections: 2})
	s.spans.start()
	flush := func() {
		t.Helper()
		// Every queued request has been decided once its request span is
		// counted (written, sampled out or failed): an empty queue alone
		// still leaves the batch in flight, which a loaded machine stretches.
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			snap := s.spans.snapshot()
			var decided uint64
			for _, n := range snap.Spans[store.SpanKindRequest] {
				decided += n
			}
			if snap.QueueDepth == 0 && decided >= snap.Queued {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("span queue did not drain")
	}
	send := func(token, requestID, traceparent, model string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Request-Id", requestID)
		r.Header.Set("X-Gateway-Session-Id", "sess-e2e")
		r.Header.Set("X-Gateway-End-User", "user-e2e")
		if traceparent != "" {
			r.Header.Set("traceparent", traceparent)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	callerTrace := "4bf92f3577b34da6a3ce929d0e0e4736"
	caller := "00-" + callerTrace + "-00f067aa0ba902b7-01"
	if got := send(testToken, "req-fallback-e2e", caller, "public"); got.Code != 200 || got.Header().Get("X-Gateway-Provider") != "b" {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := send(otherToken, "req-other-team", caller, "public"); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	// A refused request is still a (one-span) trace.
	if got := send(testToken, "req-refused", "", "not-allowed"); got.Code < 400 || got.Code >= 500 {
		t.Fatal(got.Code, got.Body.String())
	}
	flush()
	get := func(cookie, path string) (int, map[string]any) {
		t.Helper()
		w := adminProviderRequest(s, "GET", path, cookie, "", "")
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	// A global admin sees both teams' spans of the W3C trace and no single
	// summary for them.
	code, trace := get(admin, "/api/v1/admin/traces/"+callerTrace)
	if code != 200 {
		t.Fatal(code, trace)
	}
	spans := trace["spans"].([]any)
	if trace["summary"] != nil {
		t.Fatal("a cross-team trace has no single summary for an unscoped reader")
	}
	fallbackSpans := 0
	for _, raw := range spans {
		if raw.(map[string]any)["request_id"] == "req-fallback-e2e" {
			fallbackSpans++
		}
	}
	if fallbackSpans != 4 || len(spans) < 5 {
		t.Fatalf("fallback spans %d of %d: %v", fallbackSpans, len(spans), spans)
	}
	// A team viewer sees only the team's spans, with its summary; another
	// team's viewer sees only theirs, and never this team's request.
	_, viewer := namedConsoleUser(t, s, admin, csrf, "team_viewer", teamA.ID)
	code, scoped := get(viewer, "/api/v1/admin/traces/"+callerTrace)
	if code != 200 || len(scoped["spans"].([]any)) != 4 || scoped["summary"] == nil {
		t.Fatal(code, scoped)
	}
	for _, raw := range scoped["spans"].([]any) {
		if raw.(map[string]any)["request_id"] != "req-fallback-e2e" {
			t.Fatal("a team viewer sees another team's span", raw)
		}
	}
	_, otherViewer := namedConsoleUser(t, s, admin, csrf, "team_viewer", teamB.ID)
	if code, out := get(otherViewer, "/api/v1/admin/requests/req-fallback-e2e/trace"); code != 404 {
		t.Fatal("another team's request trace must be 404", code, out)
	}
	stored, err := readTrace(ctx, callerTrace, []string{teamA.ID})
	if err != nil || len(stored.Spans) != 4 || stored.Summary == nil {
		t.Fatalf("team-a read %+v %v", stored, err)
	}
	kinds := []string{}
	var req, a1, a2 store.SpanRow
	for _, sp := range stored.Spans {
		kinds = append(kinds, sp.Kind)
		switch {
		case sp.Kind == store.SpanKindRequest:
			req = sp
		case sp.Kind == store.SpanKindProviderAttempt && sp.Attempt != nil && *sp.Attempt == 1:
			a1 = sp
		case sp.Kind == store.SpanKindProviderAttempt && sp.Attempt != nil && *sp.Attempt == 2:
			a2 = sp
		}
	}
	if strings.Join(kinds, ",") != "request,routing,provider_attempt,provider_attempt" {
		t.Fatal(kinds)
	}
	if req.ParentSpanID != "00f067aa0ba902b7" || req.TraceSource != "caller" || req.SessionID != "sess-e2e" {
		t.Fatalf("request span %+v", req)
	}
	if a1.Status != "error" || a1.HTTPStatus == nil || *a1.HTTPStatus != 500 || a1.CostState != "estimated" || a1.CostUSD == nil {
		t.Fatalf("attempt 1 %+v", a1)
	}
	if a2.Status != "ok" || a2.CostState != "known" || a2.CostUSD == nil || a2.Provider != "b" {
		t.Fatalf("attempt 2 %+v", a2)
	}
	first, firstOK := new(big.Rat).SetString(*a1.CostUSD)
	second, secondOK := new(big.Rat).SetString(*a2.CostUSD)
	if !firstOK || !secondOK || req.CostState != "estimated" || req.CostUSD == nil ||
		!sameDecimal(*req.CostUSD, first.Add(first, second).FloatString(24)) {
		t.Fatalf("request cost %s %v is not the sum of attempts %s and %s", req.CostState, req.CostUSD, *a1.CostUSD, *a2.CostUSD)
	}
	reqEnd := req.StartedAt.Add(time.Duration(req.DurationUS) * time.Microsecond)
	for _, sp := range []store.SpanRow{a1, a2} {
		if sp.StartedAt.Before(req.StartedAt) || sp.StartedAt.Add(time.Duration(sp.DurationUS)*time.Microsecond).After(reqEnd) {
			t.Fatal("attempt does not nest inside the request")
		}
	}
	// The costs came from what each request wrote, not a read-back, and
	// equal the stored charge lines exactly.
	if reads := s.spans.snapshot().LedgerReads; reads != 0 {
		t.Fatalf("%d requests read their cost back; each carried its own", reads)
	}
	lines := map[int16]*string{}
	conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	lrows, err := conn.Query(ctx, `SELECT l.attempt,l.amount_usd::text FROM gateway_usage_charge_lines l JOIN gateway_usage_events e ON e.id=l.usage_id WHERE e.request_id='req-fallback-e2e'`)
	if err != nil {
		t.Fatal(err)
	}
	for lrows.Next() {
		var n int16
		var amount *string
		if err := lrows.Scan(&n, &amount); err != nil {
			t.Fatal(err)
		}
		lines[n] = amount
	}
	lrows.Close()
	if len(lines) != 2 {
		t.Fatal("charge lines", lines)
	}
	if lines[1] == nil || !sameDecimal(*lines[1], *a1.CostUSD) || lines[2] == nil || !sameDecimal(*lines[2], *a2.CostUSD) {
		t.Fatalf("attempt costs %v %v against charge lines %v %v", a1.CostUSD, a2.CostUSD, lines[1], lines[2])
	}
	sum := stored.Summary
	if sum.LLMCalls != 2 || !sum.FellBack || sum.Errors != 1 || sum.CostState != "estimated" || sum.RootRequestID != "req-fallback-e2e" {
		t.Fatalf("summary %+v", sum)
	}
	// Team isolation in SQL: team-b reads only its own span of the trace.
	if other, err := readTrace(ctx, callerTrace, []string{teamB.ID}); err != nil || len(other.Spans) == 0 || other.Spans[0].RequestID != "req-other-team" {
		t.Fatal(other, err)
	} else {
		for _, sp := range other.Spans {
			if sp.TeamID != teamB.ID {
				t.Fatal("team-b sees another team's span")
			}
		}
	}
	// The request → trace bridge, the span read and the journey.
	if code, out := get(admin, "/api/v1/admin/requests/req-fallback-e2e/trace"); code != 200 || out["trace_id"] != callerTrace || out["span_id"] != req.SpanID {
		t.Fatal(code, out)
	}
	if code, out := get(admin, "/api/v1/admin/traces/"+callerTrace+"/spans/"+a2.SpanID); code != 200 || out["span"].(map[string]any)["kind"] != "provider_attempt" || out["capture_state"] != "not_captured" {
		t.Fatal(code, out)
	}
	code, journey := get(admin, "/api/v1/admin/requests/req-fallback-e2e/journey")
	if code != 200 || journey["stored_trace"].(map[string]any)["trace_id"] != callerTrace {
		t.Fatal(code, journey)
	}
	for _, g := range journey["gaps"].([]any) {
		if spanCoveredGaps[g.(map[string]any)["code"].(string)] {
			t.Fatal("a gap the spans cover is still listed", g)
		}
	}
	if code, out := get(admin, "/api/v1/admin/requests/req-refused/trace"); code != 200 {
		t.Fatal("a refused request is a one-span trace", code, out)
	} else if read, err := readTrace(ctx, out["trace_id"].(string), nil); err != nil || len(read.Spans) != 1 || read.Spans[0].HTTPStatus == nil || *read.Spans[0].HTTPStatus < 400 {
		t.Fatal(read, err)
	}
	if code, _ := get(admin, "/api/v1/admin/traces/ffffffffffffffffffffffffffffffff"); code != 404 {
		t.Fatal("an unknown trace is 404", code)
	}
	if code, _ := get(admin, "/api/v1/admin/traces/not-a-trace"); code != 400 {
		t.Fatal("a malformed trace id is 400", code)
	}

	// Settings parity: PUT a whole policy at the read version, then sample
	// at 0.01; the fallback is kept, plain requests mostly are not.
	code, settings := get(admin, "/api/v1/admin/span-store/settings")
	if code != 200 || settings["sources"].(map[string]any)["sample_rate"] != "default" {
		t.Fatal(code, settings)
	}
	policy := settings["spans"].(map[string]any)
	policy["sample_rate"] = 0.01
	body, _ := json.Marshal(map[string]any{"version": settings["version"], "spans": policy})
	if w := adminProviderRequest(s, "PUT", "/api/v1/admin/span-store/settings", admin, csrf, string(body)); w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	code, settings = get(admin, "/api/v1/admin/span-store/settings")
	if code != 200 || settings["sources"].(map[string]any)["sample_rate"] != "console" || settings["spans"].(map[string]any)["sample_rate"] != 0.01 {
		t.Fatal(code, settings)
	}
	stale, _ := json.Marshal(map[string]any{"version": 0, "spans": policy})
	if w := adminProviderRequest(s, "PUT", "/api/v1/admin/span-store/settings", admin, csrf, string(stale)); w.Code != 409 {
		t.Fatal("a stale version conflicts", w.Code)
	}
	partial, _ := json.Marshal(map[string]any{"version": settings["version"], "spans": map[string]any{"sample_rate": 0.5}})
	if w := adminProviderRequest(s, "PUT", "/api/v1/admin/span-store/settings", admin, csrf, string(partial)); w.Code != 400 {
		t.Fatal("a partial policy is refused", w.Code)
	}
	before := s.spans.snapshot().Spans[store.SpanKindRequest][spanResultSampledOut]
	for i := 0; i < 30; i++ {
		if got := send(testToken, "req-plain-"+string(rune('a'+i)), "", "direct"); got.Code != 200 {
			t.Fatal(got.Code)
		}
	}
	if got := send(testToken, "req-fallback-sampled", "", "public"); got.Code != 200 {
		t.Fatal(got.Code)
	}
	flush()
	if _, _, _, err := s.traceOfRequest(ctx, "req-fallback-sampled", nil); err != nil {
		t.Fatal("a fallback is kept at sample_rate 0.01", err)
	}
	if out := s.spans.snapshot().Spans[store.SpanKindRequest][spanResultSampledOut] - before; out < 25 {
		t.Fatalf("only %d of 31 plain requests sampled out at 0.01", out)
	}
	revert, _ := json.Marshal(map[string]any{"version": settings["version"]})
	if w := adminProviderRequest(s, "DELETE", "/api/v1/admin/span-store/settings", admin, csrf, string(revert)); w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	if code, out := get(admin, "/api/v1/admin/span-store"); code != 200 || out["writer"].(map[string]any)["running"] != true || out["engine"] != engine ||
		// The database's estimates are planner statistics (zero before an
		// ANALYZE); the analytics store counts its parts.
		engine == config.SpanEngineAnalyticsStore && (out["storage"].(map[string]any)["estimated_spans"].(float64) < 5 || out["storage"].(map[string]any)["estimated_traces"].(float64) < 2) {
		t.Fatal(code, out)
	}
	// The summary rebuild recomputes today's summaries from the spans: the
	// fallback's summary is unchanged.
	today := time.Now().UTC().Format("2006-01-02")
	if w := adminProviderRequest(s, "POST", "/api/v1/admin/traces/summaries/rebuild?from="+today+"&to="+today, admin, csrf, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"traces":`) {
		t.Fatal("rebuild", w.Code, w.Body.String())
	}
	if rebuilt, err := readTrace(ctx, callerTrace, []string{teamA.ID}); err != nil || rebuilt.Summary == nil || rebuilt.Summary.LLMCalls != 2 || !rebuilt.Summary.FellBack || rebuilt.Summary.CostState != "estimated" || rebuilt.Summary.RootRequestID != "req-fallback-e2e" {
		t.Fatalf("rebuilt summary %+v %v", rebuilt.Summary, err)
	}
	// An unreachable analytics store is a 503, never an absence.
	if engine == config.SpanEngineAnalyticsStore {
		held := s.analyticsStore
		s.analyticsStore = nil
		for _, path := range []string{"/api/v1/admin/traces/" + callerTrace, "/api/v1/admin/requests/req-fallback-e2e/trace", "/api/v1/admin/traces/" + callerTrace + "/spans/" + a2.SpanID} {
			if code, out := get(admin, path); code != 503 || out["error"].(map[string]any)["code"] != "analytics_store_unavailable" {
				t.Fatal(path, code, out)
			}
		}
		// The status still shows the writer's counters, and why the storage
		// half is missing.
		if code, out := get(admin, "/api/v1/admin/span-store"); code != 200 || out["storage"].(map[string]any)["unavailable"] != "analytics_store_unavailable" || out["writer"].(map[string]any)["running"] != true {
			t.Fatal("status during an outage", code, out)
		}
		s.analyticsStore = held
		// A completed end-user erasure (logged by the job, store tests) is
		// applied to the analytics store's spans and summaries.
		if read, err := readTrace(ctx, callerTrace, []string{teamA.ID}); err != nil || read.Spans[0].EndUser != "user-e2e" || read.Summary.EndUser != "user-e2e" {
			t.Fatal("end user before the erasure", err)
		}
		erasure, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := erasure.Exec(ctx, `INSERT INTO gateway_span_copy_erasures(team_id,subject_kind,subject) VALUES($1,'end_user','user-e2e')`, teamA.ID); err != nil {
			t.Fatal(err)
		}
		s.applyEngineErasures(ctx)
		var pending int
		if err := erasure.QueryRow(ctx, `SELECT count(*) FROM gateway_span_copy_erasures`).Scan(&pending); err != nil || pending != 0 {
			t.Fatal("erasure not applied", pending, err)
		}
		erasure.Close(ctx)
		read, err := readTrace(ctx, callerTrace, []string{teamA.ID})
		if err != nil || len(read.Spans) != 4 || read.Summary == nil || read.Summary.EndUser != "" || read.Summary.LLMCalls != 2 {
			t.Fatalf("after the erasure %+v %v", read.Summary, err)
		}
		for _, sp := range read.Spans {
			if sp.EndUser != "" {
				t.Fatal("an erased end user is still on a span", sp.SpanID)
			}
		}
	}
	metrics := httptest.NewRecorder()
	s.Handler().ServeHTTP(metrics, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(metrics.Body.String(), `gateway_span_store_spans_total{kind="provider_attempt",result="written"}`) || !strings.Contains(metrics.Body.String(), "gateway_span_store_write_seconds_count") {
		t.Fatal("span store metrics missing")
	}
	shutdown, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	if err := s.FlushSpanStore(shutdown); err != nil {
		t.Fatal(err)
	}
}
