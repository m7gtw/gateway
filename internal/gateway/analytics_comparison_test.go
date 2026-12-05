package gateway

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/store"
)

func TestAnalyticsComparisonUsesPreviousWindowAndTeamFilter(t *testing.T) {
	url := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set GATEWAY_TEST_DATABASE_URL for PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// A database of its own (internal/testdatabase), not the shared one.
	db, cloned := isolatedPostgresStore(t)
	url = cloned
	principal := "comparison-" + requestID("")
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		conn, err := pgx.Connect(cleanupCtx, url)
		if err != nil {
			t.Errorf("comparison cleanup connection: %v", err)
			return
		}
		defer conn.Close(cleanupCtx)
		if _, err := conn.Exec(cleanupCtx, `DELETE FROM gateway_usage_events WHERE principal=$1`, principal); err != nil {
			t.Errorf("comparison cleanup: %v", err)
		}
	})
	to := time.Now().UTC().Truncate(time.Second)
	from := to.Add(-time.Hour)
	for i, event := range []struct {
		at     time.Time
		team   string
		status int
	}{{to.Add(-30 * time.Minute), "platform", 200}, {to.Add(-20 * time.Minute), "platform", 429}, {to.Add(-90 * time.Minute), "platform", 500}, {to.Add(-90 * time.Minute), "foreign", 500}, {to.Add(-20 * time.Minute), "foreign", 503}} {
		if err := db.Record(ctx, store.UsageEvent{At: event.at, RequestID: principal + "-" + string(rune('a'+i)), Principal: principal, Team: event.team, Operation: "chat", Model: "public", Provider: "a", Status: event.status}); err != nil {
			t.Fatal(err)
		}
	}
	s, cookie := adminFixture(t)
	s.SetStore(db, 0)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["analytics_comparison"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["analytics_status_breakdown"] = true })
	path := "/api/admin/analytics?from=" + from.Format(time.RFC3339) + "&to=" + to.Format(time.RFC3339) + "&principal=" + principal + "&team=platform"
	got := adminGet(s, path, cookie)
	var report store.Report
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &report) != nil || report.Summary.Requests != 2 || report.PreviousSummary == nil || report.PreviousSummary.Requests != 1 || len(report.ByStatus) != 2 || report.ByStatus[0].Name != "200" || report.ByStatus[1].Name != "429" || report.ByStatus[1].Errors != 1 {
		t.Fatalf("comparison = %d %+v %s", got.Code, report, got.Body.String())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["analytics_comparison"] = false })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["analytics_status_breakdown"] = false })
	got = adminGet(s, path, cookie)
	report = store.Report{}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &report) != nil || report.PreviousSummary != nil || len(report.ByStatus) != 0 {
		t.Fatalf("disabled comparison = %d %+v", got.Code, report)
	}
}
