package gateway

import (
	"context"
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

// Each family of database steps follows its named bound. Every test holds a lock longer than the fixed
// bound the steps had and within the fixtures' generous configured bound
// (30 s for admission, admin and background alike). The timings only
// assert lower bounds and generous upper ones, so a slow machine cannot
// fail them.

// stepLab is the ownership fixture with a direct connection that takes
// the locks.
type stepLab struct {
	t           *testing.T
	s           *Server
	sql         *pgx.Conn
	admin, csrf string
}

func newStepLab(t *testing.T) *stepLab {
	t.Helper()
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if s.admissionBound() < 10*time.Second || s.adminBound() < 10*time.Second || s.backgroundBound() < 10*time.Second {
		t.Fatal("the fixture's bounds", s.admissionBound(), s.adminBound(), s.backgroundBound())
	}
	return &stepLab{t: t, s: s, sql: conn, admin: admin, csrf: strings.Split(admin, ".")[1]}
}

// hold locks the tables for d and returns once they are locked; the
// returned channel closes when they are released.
func (l *stepLab) hold(d time.Duration, tables ...string) <-chan struct{} {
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

type stepAnswer struct {
	path string
	w    *httptest.ResponseRecorder
	took time.Duration
}

// consoleGets sends every GET at once as the global admin.
func (l *stepLab) consoleGets(paths ...string) <-chan stepAnswer {
	out := make(chan stepAnswer, len(paths))
	for _, path := range paths {
		go func() {
			start := time.Now()
			w := adminProviderRequest(l.s, "GET", path, l.admin, l.csrf, "")
			out <- stepAnswer{path, w, time.Since(start)}
		}()
	}
	return out
}

// The console's settings pages refresh the control snapshot before they
// answer. That refresh is a console database step: it had a fixed 5 s
// (503 configuration_unavailable past it) and now takes
// storage.database.admin_timeout when that is larger.
func TestConsoleSettingsPagesFollowTheAdminBoundPostgres(t *testing.T) {
	l := newStepLab(t)
	// On the base too: the refresh rebuilds the live configuration from it.
	for _, flag := range []string{"logging_management", "cost_adjustments"} {
		l.s.base.Features[flag] = true
		editLiveConfig(l.s, func(c *config.Config) { c.Features[flag] = true })
	}
	pages := []string{"/api/admin/logging", "/api/admin/cost-adjustments"}
	unlocked := l.consoleGets(pages...)
	for range pages {
		if a := <-unlocked; a.w.Code != 200 {
			t.Fatal("unlocked", a.path, a.w.Code, a.w.Body.String())
		}
	}
	released := l.hold(5600*time.Millisecond, "gateway_control_state")
	answers := l.consoleGets(pages...)
	for range pages {
		if a := <-answers; a.w.Code != 200 {
			t.Error(a.path, "held 5.6 s under the fixture's 30 s admin bound", a.w.Code, a.w.Body.String(), a.took)
		}
	}
	<-released
}

// The console's reads of usage: the analytics overview (one deadline for
// both engines), the usage query and the durable usage view each had a
// fixed 5 s, and now take admin_timeout when that is larger.
func TestConsoleUsageReadsFollowTheAdminBoundPostgres(t *testing.T) {
	l := newStepLab(t)
	editLiveConfig(l.s, func(c *config.Config) { c.Features["durable_usage"] = true })
	reads := []string{"/api/admin/analytics", "/api/admin/analytics/query?metrics=requests", "/api/admin/durable-usage"}
	unlocked := l.consoleGets(reads...)
	for range reads {
		if a := <-unlocked; a.w.Code != 200 {
			t.Fatal("unlocked", a.path, a.w.Code, a.w.Body.String())
		}
	}
	released := l.hold(5600*time.Millisecond, "gateway_usage_events", "gateway_durable_usage")
	answers := l.consoleGets(reads...)
	for range reads {
		if a := <-answers; a.w.Code != 200 {
			t.Error(a.path, "held 5.6 s under the fixture's 30 s admin bound", a.w.Code, a.w.Body.String(), a.took)
		}
	}
	<-released
}

// Background work follows storage.database.background_timeout: a
// retention sweep (a fixed 5 s before) and the agent step written after a
// response (a fixed 1.5 s before) finish behind a lock within the generous
// bound. With a 1 s background bound they keep their own budgets, and give
// up there even though admission_timeout and admin_timeout stay at 30 s:
// neither raises background work.
func TestBackgroundStepFamiliesFollowTheBackgroundBoundPostgres(t *testing.T) {
	l := newStepLab(t)
	ctx := context.Background()
	expired := func(id string) {
		t.Helper()
		if _, err := l.sql.Exec(ctx, `INSERT INTO gateway_request_client_sources(request_id,trace_id,key_id,team,client_ip,observed_at,expires_at) VALUES($1,'t','k','team','192.0.2.1'::inet,now()-interval '2 days',now()-interval '1 day')`, id); err != nil {
			t.Fatal(err)
		}
	}
	left := func(id string) int {
		t.Helper()
		var n int
		if err := l.sql.QueryRow(ctx, `SELECT count(*) FROM gateway_request_client_sources WHERE request_id=$1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	step := func(id string) store.AgentStep {
		now := time.Now()
		return store.AgentStep{Kind: store.AgentStepUsage, RequestID: id, TraceID: "t", KeyID: "test", Team: "team", SessionID: "session", EventAt: now, ObservedAt: now}
	}
	steps := func(id string) int {
		t.Helper()
		var n int
		if err := l.sql.QueryRow(ctx, `SELECT count(*) FROM gateway_agent_steps WHERE request_id=$1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)

	// The generous bound: the sweep held 6 s deletes the row, and the step
	// held 3 s is written.
	expired("swept")
	released := l.hold(6*time.Second, "gateway_request_client_sources")
	l.s.runClientSourceRetention(ctx)
	<-released
	if n := left("swept"); n != 0 {
		t.Error("a sweep held 6 s under the fixture's 30 s background bound left", n, "rows")
	}
	released = l.hold(3*time.Second, "gateway_agent_steps")
	l.s.writeAgentStep(ctx, r, step("written"))
	<-released
	if n := steps("written"); n != 1 {
		t.Error("an agent step held 3 s under the fixture's 30 s background bound was not written", n)
	}

	// A 1 s background bound: the sweep gives up after its own 5 s and the
	// step after its own 1.5 s; the 30 s admission and admin bounds do not
	// raise them.
	generous := l.s.backgroundBound()
	l.s.databaseBounds.background.Store(int64(time.Second))
	defer l.s.databaseBounds.background.Store(int64(generous))
	expired("kept")
	released = l.hold(6500*time.Millisecond, "gateway_request_client_sources")
	start := time.Now()
	l.s.runClientSourceRetention(ctx)
	took := time.Since(start)
	<-released
	if n := left("kept"); n != 1 || took < 5*time.Second || took >= 6400*time.Millisecond {
		t.Error("a sweep held 6.5 s under a 1 s background bound", n, took)
	}
	released = l.hold(3*time.Second, "gateway_agent_steps")
	start = time.Now()
	l.s.writeAgentStep(ctx, r, step("dropped"))
	took = time.Since(start)
	<-released
	if n := steps("dropped"); n != 0 || took < 1500*time.Millisecond || took >= 2900*time.Millisecond {
		t.Error("an agent step held 3 s under a 1 s background bound", n, took)
	}
}

// A data-plane step before the provider call keeps its own budget or takes
// storage.database.admission_timeout when that is larger. The content
// policy read that decides whether a team's identifiers leave hashed had a
// fixed 2 s: held 3 s it failed closed (hashed) although no policy asks for
// it; under the fixture's 30 s admission bound it reads the policies.
func TestDataPlaneStepsFollowTheAdmissionBoundPostgres(t *testing.T) {
	l := newStepLab(t)
	c := l.s.config.Load()
	released := l.hold(3*time.Second, "gateway_content_capture_policies")
	start := time.Now()
	hashed := l.s.identifiersHashed(context.Background(), c, "team")
	took := time.Since(start)
	<-released
	if hashed || took < 2*time.Second {
		t.Error("the content policy read held 3 s under the fixture's 30 s admission bound", hashed, took)
	}
}

// Agent run generation is an optional read before the provider call that
// never refuses a request: it keeps its own 150 ms whatever
// storage.database.admission_timeout says. With the runs table held 3 s
// under the fixture's 30 s admission bound, the request goes on with the
// run's base ID after about 150 ms. Before, it waited out the lock.
func TestAgentRunGenerationKeepsItsOwnBudgetPostgres(t *testing.T) {
	l := newStepLab(t)
	u := &usageState{team: "team", keyID: "test"}
	run := &agentRun{baseRunID: "run-base", freshStart: true}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	released := l.hold(3*time.Second, "gateway_agent_runs")
	start := time.Now()
	got := l.s.agentRunGeneration(r, u, run)
	took := time.Since(start)
	<-released
	if got != "run-base" || took >= time.Second {
		t.Fatal("agent run generation under a held table", got, took)
	}
}

// The records after the usage write (here an agent step) are written off
// the handler: with the steps table held 3 s under the fixture's 30 s
// background bound, the response ends at once, and the step is written
// once the table is free. Before, the handler waited out the lock.
func TestPostResponseRecordsDoNotHoldTheHandlerPostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","model":"upstream-model","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	t.Cleanup(upstream.Close)
	tl := newTenantLab(t, upstream.URL)
	editLiveConfig(tl.s, func(c *config.Config) { c.Features["session_tracking"], c.Features["agent_sessions"] = true, true })
	release := lockTables(t, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"), "gateway_agent_steps")
	time.AfterFunc(3*time.Second, release)
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("X-Request-Id", "after-response-1")
	r.Header.Set("X-Gateway-Session-Id", "session-1")
	w := httptest.NewRecorder()
	start := time.Now()
	tl.s.Handler().ServeHTTP(w, r)
	took := time.Since(start)
	if w.Code != 200 || took >= 2*time.Second {
		t.Fatal("the handler waited for the agent step", w.Code, took)
	}
	tl.waitFor("the agent step", func() bool {
		return tl.count(`SELECT count(*) FROM gateway_agent_steps WHERE request_id='after-response-1'`) == 1
	})
}
