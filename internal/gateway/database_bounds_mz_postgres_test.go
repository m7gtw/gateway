package gateway

import (
	"context"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

// boundsLab is a console fixture on PostgreSQL for the database step bounds
// regressions (internal/gateway m–z): a global admin session, a direct
// connection that holds table locks, and the step bounds set by hand.
type boundsLab struct {
	t           *testing.T
	s           *Server
	sql         *pgx.Conn
	admin, csrf string
}

func newBoundsLab(t *testing.T, flags ...string) *boundsLab {
	t.Helper()
	return newBoundsLabWith(t, nil, flags...)
}

// newBoundsLabWith is newBoundsLab with a change to the configuration.
func newBoundsLabWith(t *testing.T, edit func(*config.Config), flags ...string) *boundsLab {
	t.Helper()
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	editLiveConfig(s, func(c *config.Config) {
		for _, f := range flags {
			c.Features[f] = true
		}
		if edit != nil {
			edit(c)
		}
	})
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal("the fixture's flags", err)
	}
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return &boundsLab{t: t, s: s, sql: conn, admin: admin, csrf: strings.Split(admin, ".")[1]}
}

// bounds sets the admission, admin and background bounds of the server.
func (l *boundsLab) bounds(admission, admin, background time.Duration) {
	l.s.databaseBounds.admission.Store(int64(admission))
	l.s.databaseBounds.admin.Store(int64(admin))
	l.s.databaseBounds.background.Store(int64(background))
}

// hold locks the tables for d and returns once they are locked; the
// returned channel closes when they are released.
func (l *boundsLab) hold(d time.Duration, tables ...string) <-chan struct{} {
	l.t.Helper()
	tx, err := l.sql.Begin(context.Background())
	if err != nil {
		l.t.Fatal(err)
	}
	if _, err := tx.Exec(context.Background(), `LOCK TABLE `+strings.Join(tables, ", ")+` IN ACCESS EXCLUSIVE MODE`); err != nil {
		l.t.Fatal(err)
	}
	released := make(chan struct{})
	time.AfterFunc(d, func() { _ = tx.Rollback(context.Background()); close(released) })
	return released
}

type boundsStep struct {
	method, path, body string
	want               int
}

type boundsAnswer struct {
	name string
	code int
	body string
	took time.Duration
}

// run sends the console steps at once and collects their answers.
func (l *boundsLab) run(steps map[string]boundsStep) map[string]boundsAnswer {
	out := make(chan boundsAnswer, len(steps))
	for name, st := range steps {
		go func() {
			start := time.Now()
			w := adminProviderRequest(l.s, st.method, st.path, l.admin, l.csrf, st.body)
			out <- boundsAnswer{name, w.Code, w.Body.String(), time.Since(start)}
		}()
	}
	got := map[string]boundsAnswer{}
	for range steps {
		a := <-out
		got[a.name] = a
	}
	return got
}

// expect fails for every step whose answer is not the one it wants.
func (l *boundsLab) expect(steps map[string]boundsStep, got map[string]boundsAnswer, why string) {
	l.t.Helper()
	for name, a := range got {
		if a.code != steps[name].want {
			l.t.Error(name, why, a.code, a.body, a.took)
		}
	}
}

// settingsPages are console settings pages whose GET refreshes the control
// snapshot (RefreshControl) before it answers.
var settingsPages = map[string]boundsStep{
	"model registry settings": {"GET", "/api/admin/model-registry/settings", "", 200},
	"managed key cache":       {"GET", "/api/admin/security/managed-key-cache", "", 200},
	"model rankings settings": {"GET", "/api/admin/model-rankings/settings", "", 200},
	"price book":              {"GET", "/api/admin/price-book", "", 200},
	"usage tags":              {"GET", "/api/admin/usage-tags", "", 200},
	"realtime policy":         {"GET", "/api/admin/realtime-policy", "", 200},
	"stream timeouts":         {"GET", "/api/admin/stream-timeouts", "", 200},
	"resiliency":              {"GET", "/api/admin/resiliency", "", 200},
	"local MFA policy":        {"GET", "/api/admin/security/local-mfa", "", 200},
	"OTLP ingest settings":    {"GET", "/api/admin/otlp-ingest/settings", "", 200},
	"span store settings":     {"GET", "/api/admin/span-store/settings", "", 200},
}

// The console settings pages refresh the control snapshot within
// admin_timeout: a snapshot held 5.6 s answers under a 10 s bound (the fixed
// 5 s refused every page with 503 configuration_unavailable).
func TestSettingsPagesFollowTheAdminBoundPostgres(t *testing.T) {
	l := newBoundsLab(t, "external_model_catalog", "circuit_breaker", "model_rankings", "model_registry", "realtime", "stream_timeouts", "manual_price_catalog", "resilience_management", "model_rankings_management", "model_registry_management", "realtime_management", "stream_timeout_management", "price_book_management", "usage_tag_management", "usage_tags", "span_store", "usage_analytics", otlpIngestFlag)
	l.expect(settingsPages, l.run(settingsPages), "unlocked")
	if t.Failed() {
		t.FailNow()
	}
	l.bounds(2*time.Second, 10*time.Second, 5*time.Second)
	released := l.hold(5600*time.Millisecond, "gateway_control_state")
	l.expect(settingsPages, l.run(settingsPages), "held 5.6 s under a 10 s admin bound")
	<-released
}

// The console's trace, span, stage and prompt reads (the explorer family)
// follow admin_timeout: held 5.6 s they answer under a 10 s bound (the
// fixed 5 s refused them; the 8 s and 10 s reads keep their own budget).
func TestExplorerReadsFollowTheAdminBoundPostgres(t *testing.T) {
	l := newBoundsLab(t, "request_journey", "request_logs", "session_tracking", "span_store", "usage_analytics", "trace_explorer", "session_explorer", "stage_denominators", "prompt_registry")
	steps := map[string]boundsStep{
		"span store status": {"GET", "/api/admin/span-store", "", 200},
		"stage coverage":    {"GET", "/api/admin/analytics/stages", "", 200},
		"prompts":           {"GET", "/api/admin/prompts", "", 200},
		"request journey":   {"GET", "/api/admin/requests/req_absent/journey", "", 404},
		"request trace":     {"GET", "/api/admin/requests/req_absent/trace", "", 404},
		"traces":            {"GET", "/api/admin/traces", "", 200},
		"sessions":          {"GET", "/api/admin/sessions", "", 200},
	}
	l.expect(steps, l.run(steps), "unlocked")
	if t.Failed() {
		t.FailNow()
	}
	l.bounds(2*time.Second, 10*time.Second, 5*time.Second)
	released := l.hold(5600*time.Millisecond, "gateway_spans", "gateway_trace_summaries", "gateway_session_summaries", "gateway_session_org_summaries", "gateway_stage_counts", "gateway_prompt_states", "gateway_prompt_revisions", "gateway_usage_events")
	l.expect(steps, l.run(steps), "held 5.6 s under a 10 s admin bound")
	<-released
}

// The console's registry and identity steps (MCP servers and their credentials,
// vector stores, reversible disable) follow admin_timeout: held 3.6 s they
// answer under a 10 s bound (the fixed 3 s refused them).
func TestConsoleRegistryStepsFollowTheAdminBoundPostgres(t *testing.T) {
	l := newBoundsLabWith(t, func(c *config.Config) { c.MCPExecution.ProtocolVersion = "auto" }, "mcp_execution", "mcp_connect", "vector_stores", "reversible_disable")
	steps := map[string]boundsStep{
		"managed MCP servers": {"GET", "/api/admin/mcp/managed-servers", "", 200},
		"vector stores":       {"GET", "/api/admin/vector-stores", "", 200},
		"disable a key":       {"POST", "/api/admin/keys/vk_absent/disable", "", 404},
	}
	l.expect(steps, l.run(steps), "unlocked")
	if t.Failed() {
		t.FailNow()
	}
	l.bounds(2*time.Second, 10*time.Second, 5*time.Second)
	released := l.hold(3600*time.Millisecond, "gateway_mcp_managed_servers", "gateway_vector_stores", "gateway_managed_keys")
	l.expect(steps, l.run(steps), "held 3.6 s under a 10 s admin bound")
	<-released
}

// Background steps (the stage counts flush, a durable queue spill) follow
// background_timeout: held 5.6 s they finish under a 10 s background bound
// (the fixed 5 s and 2 s gave up), and a raised admin or admission bound
// does not raise them.
func TestBackgroundStepsFollowTheBackgroundBoundPostgres(t *testing.T) {
	l := newBoundsLab(t, "stage_denominators", "durable_queues", "log_destinations")
	n := 0
	attempt := func() (flushed, spilled bool) {
		n++
		done := make(chan bool, 1)
		go func() {
			l.s.stages.add(0)
			l.s.flushStages(context.Background())
			done <- len(l.s.stages.take()) == 0
		}()
		spilled = l.s.spillLogBatch("bounds", [][]byte{[]byte(`{"attempt":` + strconv.Itoa(n) + `}`)})
		return <-done, spilled
	}
	if flushed, spilled := attempt(); !flushed || !spilled {
		t.Fatal("unlocked", flushed, spilled)
	}
	tables := []string{"gateway_stage_counts", "gateway_queue_jobs"}

	l.bounds(2*time.Second, 2*time.Second, 10*time.Second)
	released := l.hold(5600*time.Millisecond, tables...)
	if flushed, spilled := attempt(); !flushed || !spilled {
		t.Error("held 5.6 s under a 10 s background bound", flushed, spilled)
	}
	<-released

	l.bounds(20*time.Second, 20*time.Second, time.Second)
	released = l.hold(5600*time.Millisecond, tables...)
	if flushed, spilled := attempt(); flushed || spilled {
		t.Error("a 20 s admin and admission bound raised a background step held 5.6 s", flushed, spilled)
	}
	<-released
}

// Monitors: a console write follows admin_timeout and the scheduler's
// claim follows background_timeout. Held 5.6 s, a monitor is created under
// a 10 s admin bound and judged under a 10 s background bound (the fixed
// 5 s refused both); a raised admin or admission bound does not raise the
// judgement.
func TestMonitorStepsFollowTheirDatabaseBoundsPostgres(t *testing.T) {
	l := newQualityLab(t, false)
	locks := &boundsLab{t: t, s: l.s}
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	locks.sql = conn
	body := `{"name":"Helpfulness pass rate","team_id":"` + l.acmeTeam + `","type":"evaluation_pass_rate","evaluation":"helpfulness","comparison":"lt","threshold":0.8,"window":"5m","every":"1m","min_count":4,"severity":"critical","channels":["acme-hook"]}`

	locks.bounds(2*time.Second, 10*time.Second, 10*time.Second)
	released := locks.hold(5600*time.Millisecond, "gateway_monitors")
	start := time.Now()
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/monitors", body); got.Code != 201 {
		t.Fatal("a monitor created with its table held 5.6 s under a 10 s admin bound", got.Code, got.Body.String(), time.Since(start))
	}
	<-released
	c := l.s.config.Load()
	monitors, err := l.s.effectiveMonitors(t.Context(), c, store.MonitorVisibility{All: true})
	if err != nil || len(monitors) == 0 {
		t.Fatal("monitors", len(monitors), err)
	}
	m := monitors[0].Monitor
	judge := func() bool {
		if _, err := conn.Exec(context.Background(), `UPDATE gateway_monitor_states SET next_due_at=NULL, lease_token=NULL, lease_until=NULL WHERE monitor_id=$1`, m.ID); err != nil {
			t.Fatal(err)
		}
		released := locks.hold(5600*time.Millisecond, "gateway_monitor_states")
		judged := l.s.judgeMonitor(t.Context(), c, m)
		<-released
		return judged
	}
	if !judge() {
		t.Error("a monitor whose state was held 5.6 s was not judged under a 10 s background bound")
	}
	locks.bounds(20*time.Second, 20*time.Second, time.Second)
	if judge() {
		t.Error("a 20 s admin and admission bound raised the judgement's claim held 5.6 s")
	}
}

// The semantic cache's lookup runs before the provider on the admission
// bound, never below its own 5 s: held 5.6 s under a 10 s admission bound
// the stored answer is served (the fixed 5 s gave up and the request went
// to the provider as a miss).
func TestSemanticCacheLookupFollowsTheAdmissionBoundPostgres(t *testing.T) {
	f := &semanticFixture{}
	url := f.semanticUpstream(t) + "/v1"
	s, _, _ := ownershipFixture(t, url)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL" })
	enableSemanticCache(t, s, semanticPolicy())
	question := chatBody(user("write a python function"))
	if w := call(s, "POST", "/v1/chat/completions", testToken, question); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("first: %v %s", w.Header(), w.Body)
	}
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	var rows int
	waitFor(t, "the first answer stored in the semantic cache", func() bool {
		_ = conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_semantic_cache`).Scan(&rows)
		return rows != 0
	})
	if rows != 1 {
		t.Fatalf("stored rows = %d", rows)
	}
	l := &boundsLab{t: t, s: s, sql: conn}
	l.bounds(10*time.Second, 10*time.Second, 5*time.Second)
	released := l.hold(5600*time.Millisecond, "gateway_semantic_cache")
	start := time.Now()
	w := call(s, "POST", "/v1/chat/completions", testToken, question)
	<-released
	if w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("a lookup held 5.6 s under a 10 s admission bound: %d %v (%s)", w.Code, w.Header(), time.Since(start))
	}
}

// A key's read of the public trace API (an API read off the inference
// path) follows admin_timeout: held 5.6 s under a 10 s bound it answers
// (the fixed 5 s answered 503).
func TestPublicTraceReadFollowsTheAdminBoundPostgres(t *testing.T) {
	l := newLadderLab(t, false)
	const token = "gw_bounds_trace_reader_0123456789abcd"
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features[publicTraceAPIFlag] = true
		c.Keys = append(c.Keys, otlpKey("bounds-reader", l.acmeTeam, token, "traces:read"))
	})
	path := "/v1/traces/" + strings.Repeat("ab", 16)
	if got := l.keyCall(token, "GET", path, "", nil); got.Code != 404 {
		t.Fatal("unlocked", got.Code, got.Body.String())
	}
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	locks := &boundsLab{t: t, s: l.s, sql: conn}
	locks.bounds(2*time.Second, 10*time.Second, 5*time.Second)
	released := locks.hold(5600*time.Millisecond, "gateway_spans", "gateway_trace_summaries")
	start := time.Now()
	got := l.keyCall(token, "GET", path, "", nil)
	<-released
	if got.Code != 404 {
		t.Fatal("a trace read held 5.6 s under a 10 s admin bound", got.Code, got.Body.String(), time.Since(start))
	}
}

// MCP health: the console's manual check records its snapshot within
// admin_timeout, and the scheduler's steps follow background_timeout. Held
// 3.6 s, the snapshot is recorded under a 10 s admin bound (the fixed 3 s
// lost it); held 5.6 s, the scheduled check runs under a 10 s background
// bound (the fixed 5 s skipped it), and a raised admin or admission bound
// does not raise it.
func TestMCPHealthStepsFollowTheirDatabaseBoundsPostgres(t *testing.T) {
	s, cookie, csrf := scheduledFixture(t)
	var variant atomic.Int32
	checks := countingUpstream(t, s, &variant)
	s.config.Load().Features["mcp_boot_discovery_history"] = true
	conn, err := pgx.Connect(context.Background(), scheduledDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	locks := &boundsLab{t: t, s: s, sql: conn}

	locks.bounds(2*time.Second, 10*time.Second, 5*time.Second)
	released := locks.hold(3600*time.Millisecond, "gateway_mcp_boot_snapshots")
	if got := adminWrite(s, "/api/admin/mcp/servers/internal/health", cookie, csrf, ""); got.Code != 200 {
		t.Fatal("manual check", got.Code, got.Body.String())
	}
	<-released
	if got := adminGet(s, "/api/admin/mcp/boot-servers/internal/snapshots", cookie); got.Code != 200 || !strings.Contains(got.Body.String(), `"source":"test"`) {
		t.Error("a snapshot held 3.6 s under a 10 s admin bound was not recorded", got.Code, got.Body.String())
	}

	on := true
	s.base.MCPExecution.Servers[0].ScheduledHealth = &on
	before := checks.Load()
	locks.bounds(2*time.Second, 2*time.Second, 10*time.Second)
	released = locks.hold(5600*time.Millisecond, "gateway_mcp_scheduled_health")
	s.runMCPScheduledHealth(context.Background())
	<-released
	if checks.Load() != before+1 {
		t.Error("a schedule held 5.6 s under a 10 s background bound was not checked", checks.Load()-before)
	}
	dueNow(t, s, "internal")
	locks.bounds(20*time.Second, 20*time.Second, time.Second)
	released = locks.hold(5600*time.Millisecond, "gateway_mcp_scheduled_health")
	s.runMCPScheduledHealth(context.Background())
	<-released
	if checks.Load() != before+1 {
		t.Error("a 20 s admin and admission bound raised the scheduler's steps held 5.6 s")
	}
}
