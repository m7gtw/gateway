package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testservices"
)

// clickhouseTestConfig creates a fresh ClickHouse database for one test.
func clickhouseTestConfig(t *testing.T) config.AnalyticsStoreConfig {
	t.Helper()
	// Inside the owned fixture a missing server fails the test.
	address := testservices.ClickHouse(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{address}, Auth: clickhouse.Auth{Username: os.Getenv("GATEWAY_TEST_CLICKHOUSE_USER"), Password: os.Getenv("GATEWAY_TEST_CLICKHOUSE_PASSWORD")}})
	if err != nil {
		t.Fatal(err)
	}
	name := "analytics_gw_" + corekit.RandomHex(6)
	if err = conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, done := context.WithTimeout(context.Background(), 30*time.Second)
		defer done()
		if err := conn.Exec(c, "DROP DATABASE "+name+" SYNC"); err != nil {
			t.Error(err)
		}
		conn.Close()
	})
	return config.AnalyticsStoreConfig{Engine: config.AnalyticsStoreEngineClickHouse, Addresses: []string{address}, Database: name, UsernameEnv: "GATEWAY_TEST_CLICKHOUSE_USER", PasswordEnv: "GATEWAY_TEST_CLICKHOUSE_PASSWORD", TLS: config.AnalyticsStoreTLS{Mode: "disable"}, Copy: config.AnalyticsStoreCopy{Interval: "200ms", MaxLag: "10s"}}
}

// withClickHouse gives the fixture the boot ClickHouse block and store.
func withClickHouse(t *testing.T, s *Server, conf config.AnalyticsStoreConfig) {
	t.Helper()
	s.base.AnalyticsStore = conf
	ch, err := clickhousestore.Open(conf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ch.Close() })
	s.analyticsStore = ch
}

func storeStatus(t *testing.T, s *Server, cookie string) (int, map[string]any) {
	t.Helper()
	got := adminGet(s, "/api/v1/admin/analytics-store", cookie)
	var v map[string]any
	_ = json.Unmarshal(got.Body.Bytes(), &v)
	return got.Code, v
}

// waitState polls the status until state is reached.
func waitState(t *testing.T, s *Server, cookie, state string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		code, v := storeStatus(t, s, cookie)
		if code == 200 && v["state"] == state {
			return v
		}
		if time.Now().After(deadline) {
			t.Fatalf("state %q never reached: %d %v", state, code, v)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestAnalyticsStoreCopyWorkerAndStatusPostgresClickHouse runs the copy
// worker against real PostgreSQL and ClickHouse: off until a purpose flag
// is on, then copying and current with its lag; a team-scoped session sees
// only state and lag; turning the purposes off stops the change log.
func TestAnalyticsStoreCopyWorkerAndStatusPostgresClickHouse(t *testing.T) {
	s, db, admin := ownershipFixture(t, "http://127.0.0.1:1")
	previous := copyUnwantedAfter
	copyUnwantedAfter = 0
	t.Cleanup(func() { copyUnwantedAfter = previous })
	conf := clickhouseTestConfig(t)
	csrf := strings.Split(admin, ".")[1]

	// Not configured: the state says so and the worker only stops the log.
	if code, v := storeStatus(t, s, admin); code != 200 || v["state"] != "not_configured" || v["configured"] != false {
		t.Fatal(code, v)
	}
	withClickHouse(t, s, conf)
	ctx, cancel := context.WithCancel(context.Background())
	done := s.StartAnalyticsCopy(ctx)
	t.Cleanup(func() { cancel(); <-done })
	if code, v := storeStatus(t, s, admin); code != 200 || v["state"] != "off" {
		t.Fatal(code, v)
	}
	now := time.Now().UTC()
	for i := 0; i < 25; i++ {
		if err := db.Record(context.Background(), store.UsageEvent{At: now.Add(-time.Duration(i) * time.Minute), RequestID: "copy-" + corekit.RandomHex(4), Principal: "p", Team: "platform", Operation: "chat", Model: "public", Provider: "a", Status: 200}); err != nil {
			t.Fatal(err)
		}
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["analytics_store_usage"] = true })
	v := waitState(t, s, admin, "current")
	copyView := v["copy"].(map[string]any)
	if copyView["copied_total"].(float64) != 25 || copyView["pending_rows"].(float64) != 0 || v["reachable"] != true || v["settings"].(map[string]any)["database"] != conf.Database {
		t.Fatal(v)
	}
	if lag := v["lag_seconds"].(float64); lag < 0 || lag > 10 {
		t.Fatal("lag", lag)
	}
	if body, _ := json.Marshal(v); strings.Contains(string(body), conf.Addresses[0]) || strings.Contains(string(body), "GATEWAY_TEST_CLICKHOUSE") {
		t.Fatal("status leaks the address or an environment name", string(body))
	}
	n, err := s.analyticsStore.Count(context.Background())
	if err != nil || n != 25 {
		t.Fatal("copied rows", n, err)
	}

	// A team viewer sees the state and lag, never the deployment counts.
	teamResp := adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Scoped team"}`)
	var team store.Team
	_ = json.Unmarshal(teamResp.Body.Bytes(), &team)
	_, viewer := namedConsoleUser(t, s, admin, csrf, "team_viewer", team.ID)
	code, scoped := storeStatus(t, s, viewer)
	if code != 200 || scoped["state"] != "current" || scoped["copy"] != nil || scoped["settings"] != nil || scoped["reachable"] != nil {
		t.Fatal("scoped view", code, scoped)
	}
	// No session, no status; usage analytics off, 404.
	if got := adminGet(s, "/api/v1/admin/analytics-store", ""); got.Code != 401 {
		t.Fatal("anonymous", got.Code)
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["usage_analytics"] = false })
	if code, _ := storeStatus(t, s, admin); code != 404 {
		t.Fatal("flag off", code)
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["usage_analytics"] = true })

	// Both purposes off: the copy turns off and logs no more changes.
	editLiveConfig(s, func(c *config.Config) { c.Features["analytics_store_usage"] = false })
	waitState(t, s, admin, "off")
	deadline := time.Now().Add(10 * time.Second)
	for {
		status, err := db.AnalyticsCopyStatus(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !status.Enabled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("copy still enabled", status)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func drainCopy(t *testing.T, s *Server, db *store.Store) {
	t.Helper()
	// A waiting pass waits for every older transaction of the server to
	// end (other tests share it): wait for it, bounded, instead of
	// counting it as a step.
	deadline := time.Now().Add(60 * time.Second)
	for steps := 0; steps < 50; {
		p, err := db.CopyAnalyticsPass(context.Background(), s.analyticsStore, store.AnalyticsCopyOptions{BatchSize: 1000})
		if err != nil {
			t.Fatal(err)
		}
		if p.Waiting {
			if time.Now().After(deadline) {
				t.Fatal("the copy still waits for older transactions")
			}
			time.Sleep(20 * time.Millisecond)
			continue
		}
		if !p.More {
			return
		}
		steps++
	}
	t.Fatal("copy did not drain")
}

func analyticsReport(t *testing.T, s *Server, path, cookie string) store.Report {
	t.Helper()
	got := adminGet(s, path, cookie)
	var report store.Report
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &report) != nil {
		t.Fatalf("%s: %d %s", path, got.Code, got.Body.String())
	}
	return report
}

// fixtureSQL runs one statement on the ownership fixture's schema.
func fixtureSQL(t *testing.T, sql string) {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err = conn.Exec(context.Background(), sql); err != nil {
		t.Fatal(err)
	}
}

// TestAnalyticsReadsClickHouseWithFallbackPostgresClickHouse: with the
// purpose on and the copy current, the analytics view answers from
// ClickHouse with the same numbers as PostgreSQL; a team-scoped session
// sees only its team; a copy behind max_lag, an unreachable ClickHouse or
// the flag off answer from PostgreSQL and say why.
func TestAnalyticsReadsClickHouseWithFallbackPostgresClickHouse(t *testing.T) {
	s, db, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	withClickHouse(t, s, clickhouseTestConfig(t))
	var team store.Team
	_ = json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Scoped team"}`).Body.Bytes(), &team)
	now := time.Now().UTC().Truncate(time.Second)
	for i := 0; i < 40; i++ {
		owner := []string{"platform", team.ID}[i%2]
		in := int64(i)
		if err := db.Record(context.Background(), store.UsageEvent{At: now.Add(-time.Duration(i)*time.Hour - time.Minute), RequestID: "an-" + corekit.RandomHex(4), Principal: "p" + owner, Team: owner, Operation: "chat", Model: []string{"public", "other"}[i%3%2], Provider: "a", Status: []int{200, 500}[i%4/3], DurationMS: int64(10 * i), InputTokens: &in}); err != nil {
			t.Fatal(err)
		}
	}
	path := "/api/admin/analytics?from=" + now.Add(-7*24*time.Hour).Format(time.RFC3339) + "&to=" + now.Format(time.RFC3339)
	editLiveConfig(s, func(c *config.Config) {
		c.Features["analytics_comparison"], c.Features["analytics_status_breakdown"] = true, true
	})
	pg := analyticsReport(t, s, path, admin)
	if pg.ReadStore != nil || pg.Summary.Requests != 40 {
		t.Fatal("flag off keeps the PostgreSQL shape", pg.ReadStore, pg.Summary)
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["analytics_store_usage"] = true })
	if r := analyticsReport(t, s, path, admin); r.ReadStore == nil || r.ReadStore.Source != "postgresql" || r.ReadStore.FallbackReason != "copying" || r.Summary.Requests != 40 {
		t.Fatal("before the copy", r.ReadStore)
	}
	drainCopy(t, s, db)
	ch := analyticsReport(t, s, path, admin)
	if ch.ReadStore == nil || ch.ReadStore.Source != "clickhouse" || ch.ReadStore.LagSeconds == nil {
		t.Fatal("source", ch.ReadStore)
	}
	if ch.Summary.Requests != pg.Summary.Requests || ch.Summary.Errors != pg.Summary.Errors || ch.Summary.InputTokens != pg.Summary.InputTokens || ch.Summary.P95LatencyMS != pg.Summary.P95LatencyMS || len(ch.ByStatus) != len(pg.ByStatus) || ch.PreviousSummary == nil || len(ch.Recent) != len(pg.Recent) || len(ch.Timeline) != len(pg.Timeline) {
		t.Fatalf("ClickHouse %+v\nPostgreSQL %+v", ch.Summary, pg.Summary)
	}
	// Authorization before aggregation: a team viewer's view counts only
	// its own team, in ClickHouse as in PostgreSQL.
	_, viewer := namedConsoleUser(t, s, admin, csrf, "team_viewer", team.ID)
	scoped := analyticsReport(t, s, path, viewer)
	if scoped.ReadStore == nil || scoped.ReadStore.Source != "clickhouse" || scoped.Summary.Requests != 20 {
		t.Fatal("scoped", scoped.ReadStore, scoped.Summary)
	}
	for _, row := range scoped.ByTeam {
		if row.Name != team.ID {
			t.Fatal("other team in a scoped view", row.Name)
		}
	}
	if got := adminGet(s, path+"&team=platform", viewer); got.Code < 400 {
		t.Fatal("scoped session named another team", got.Code)
	}
	// Behind max_lag: PostgreSQL answers and says so.
	fixtureSQL(t, `UPDATE gateway_analytics_copy_state SET caught_up_through=clock_timestamp()-interval '1 hour'`)
	if r := analyticsReport(t, s, path, admin); r.ReadStore.Source != "postgresql" || r.ReadStore.FallbackReason != "behind" || r.Summary.Requests != 40 {
		t.Fatal("behind", r.ReadStore)
	}
	drainCopy(t, s, db)
	// Unreachable: the view still answers, from PostgreSQL.
	down := clickhouseTestConfig(t)
	down.Addresses = []string{"127.0.0.1:1"}
	down.DialTimeout = "200ms"
	withClickHouse(t, s, down)
	if r := analyticsReport(t, s, path, admin); r.ReadStore.Source != "postgresql" || r.ReadStore.FallbackReason != "unavailable" || r.Summary.Requests != 40 {
		t.Fatal("unreachable", r.ReadStore)
	}
}

func logPage(t *testing.T, s *Server, path, cookie string) store.LogPage {
	t.Helper()
	got := adminGet(s, path, cookie)
	var page store.LogPage
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &page) != nil {
		t.Fatalf("%s: %d %s", path, got.Code, got.Body.String())
	}
	return page
}

// TestRequestLogsReadClickHouseWithFallbackPostgresClickHouse: with the
// request-log purpose on, pages and lookups answer from ClickHouse with the
// same rows; a team viewer sees only its team in both; a request newer than
// the copy and an unreachable ClickHouse answer from PostgreSQL.
func TestRequestLogsReadClickHouseWithFallbackPostgresClickHouse(t *testing.T) {
	s, db, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	withClickHouse(t, s, clickhouseTestConfig(t))
	var team store.Team
	_ = json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Logs team"}`).Body.Bytes(), &team)
	now := time.Now().UTC().Truncate(time.Second)
	for i := 0; i < 30; i++ {
		owner := []string{"platform", team.ID}[i%2]
		if err := db.Record(context.Background(), store.UsageEvent{At: now.Add(-time.Duration(i)*time.Minute - time.Second), RequestID: fmt.Sprintf("log-%02d", i), TraceID: fmt.Sprintf("%032x", i+1), Principal: "p", Team: owner, Operation: "chat", Model: "public", Provider: "a", Status: []int{200, 502}[i%5/4], DurationMS: int64(i)}); err != nil {
			t.Fatal(err)
		}
	}
	path := "/api/admin/logs?limit=10&from=" + now.Add(-24*time.Hour).Format(time.RFC3339) + "&to=" + now.Format(time.RFC3339)
	pg := logPage(t, s, path, admin)
	if pg.ReadStore != nil || len(pg.Items) != 10 || !pg.HasMore {
		t.Fatal("flag off", pg.ReadStore, len(pg.Items))
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["analytics_store_request_logs"] = true })
	drainCopy(t, s, db)
	ch := logPage(t, s, path, admin)
	if ch.ReadStore == nil || ch.ReadStore.Source != "clickhouse" || len(ch.Items) != 10 || ch.NextOffset != pg.NextOffset {
		t.Fatal("source", ch.ReadStore, len(ch.Items))
	}
	for i := range pg.Items {
		if pg.Items[i].RequestID != ch.Items[i].RequestID || !pg.Items[i].At.Equal(ch.Items[i].At) {
			t.Fatal("order differs at", i, pg.Items[i].RequestID, ch.Items[i].RequestID)
		}
	}
	trace := logPage(t, s, path+"&trace_id="+fmt.Sprintf("%032x", 8), admin)
	if trace.ReadStore.Source != "clickhouse" || len(trace.Items) != 1 || trace.Items[0].RequestID != "log-07" {
		t.Fatal("trace", trace.Items)
	}
	// Team viewer: only its own team's rows, from ClickHouse too.
	_, viewer := namedConsoleUser(t, s, admin, csrf, "team_viewer", team.ID)
	scoped := logPage(t, s, strings.Replace(path, "limit=10", "limit=100", 1), viewer)
	if scoped.ReadStore.Source != "clickhouse" || len(scoped.Items) != 15 {
		t.Fatal("scoped page", scoped.ReadStore, len(scoped.Items))
	}
	for _, e := range scoped.Items {
		if e.Team != team.ID {
			t.Fatal("scoped page leaked", e.Team)
		}
	}
	// Lookups stay on PostgreSQL: a reused request ID's newest event is
	// found even before the copy has it; a viewer never sees another team's.
	if err := db.Record(context.Background(), store.UsageEvent{At: now, RequestID: "log-01", Principal: "p", Team: team.ID, Operation: "chat", Model: "public", Provider: "a", Status: 201}); err != nil {
		t.Fatal(err)
	}
	var event store.UsageEvent
	got := adminGet(s, "/api/admin/requests/log-01", admin)
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &event) != nil || event.Status != 201 || got.Header().Get("X-Read-Store") != "" {
		t.Fatal("lookup", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/admin/requests/log-00", viewer); got.Code != 404 {
		t.Fatal("viewer looked up another team's request", got.Code)
	}
	// A redaction not applied to the copy yet keeps pages on PostgreSQL.
	fixtureSQL(t, `UPDATE gateway_usage_events SET end_user=NULL WHERE request_id='log-02'`)
	if p := logPage(t, s, path, admin); p.ReadStore.Source != "postgresql" || p.ReadStore.FallbackReason != "behind" {
		t.Fatal("pending redaction", p.ReadStore)
	}
	drainCopy(t, s, db)
	// Unreachable: pages still answer, from PostgreSQL.
	down := clickhouseTestConfig(t)
	down.Addresses, down.DialTimeout = []string{"127.0.0.1:1"}, "200ms"
	withClickHouse(t, s, down)
	if p := logPage(t, s, path, admin); p.ReadStore.Source != "postgresql" || p.ReadStore.FallbackReason != "unavailable" || len(p.Items) != 10 {
		t.Fatal("unreachable", p.ReadStore)
	}
}
