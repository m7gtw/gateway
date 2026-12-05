package gateway

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

// Each replica reports the control version it applies, the age of
// its last good refresh and its failed refreshes; nothing without the flag.
func TestControlSnapshotMetricsPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	s := fixture(t, "http://127.0.0.1:1/v1")
	t.Setenv("TEST_CONTROL_METRICS_DB", url)
	s.base.Storage.DatabaseURLEnv = "TEST_CONTROL_METRICS_DB"
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Storage.DatabaseURLEnv = "TEST_CONTROL_METRICS_DB" })
	s.SetStore(db, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	scrape := func() string {
		var b bytes.Buffer
		s.writeMetrics(ctx, &b)
		return b.String()
	}
	if strings.Contains(scrape(), "gateway_control_version") {
		t.Fatal("series exported with the flag off")
	}
	s.base.Features["control_snapshot_metrics"] = true
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["control_snapshot_metrics"] = true })
	before := scrape()
	if !strings.Contains(before, "gateway_control_version ") || strings.Contains(before, "gateway_control_refresh_age_seconds") || !strings.Contains(before, "gateway_control_refresh_failures_total 0") {
		t.Fatal("before the first refresh", before)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	after := scrape()
	if !strings.Contains(after, "gateway_control_refresh_age_seconds ") || !strings.Contains(after, "gateway_control_version "+itoa64(s.version.Load())+"\n") {
		t.Fatal("after a refresh", after)
	}
	// A failed refresh counts and keeps the last valid snapshot.
	version := s.version.Load()
	db.Close()
	if err := s.RefreshControl(ctx); err == nil {
		t.Fatal("refresh against a closed database succeeded")
	}
	failed := scrape()
	if !strings.Contains(failed, "gateway_control_refresh_failures_total 1") || s.version.Load() != version {
		t.Fatal("after a failed refresh", failed)
	}
}
