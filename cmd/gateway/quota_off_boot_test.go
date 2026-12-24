package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// With every quota flag off, after budgets were used, the gateway records
// a quota off period at start, so budgets switched back on charge
// what it served meanwhile. That write ran in the background, unwatched: a
// gateway that stopped at once (here its port is taken) cancelled it or
// closed the database under it, the period was not recorded, and
// quota_off_period_not_recorded was logged or not depending on which came
// first. Holding the table the write reads for a moment makes it
// slower than the stop: the period must still be recorded when run returns.
func TestQuotaOffPeriodRecordedBeforeAQuickStopPostgres(t *testing.T) {
	databaseURL := bootDatabase(t)
	t.Setenv("GATEWAY_DATABASE_URL", databaseURL)
	previous := slog.Default()
	defer slog.SetDefault(previous)
	t.Setenv("QUOTA_OFF_BOOT_PROVIDER", "synthetic")
	boot := func() string {
		t.Helper()
		occupied, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer occupied.Close()
		path := filepath.Join(t.TempDir(), "gateway.yaml")
		raw := fmt.Sprintf(`version: 1
listen: %q
features: {chat_completions: true}
keys: [{id: test, team: platform, principal: synthetic, kind: virtual, sha256: %q, allowed_models: [public], scopes: [route:chat]}]
providers: [{id: provider, protocol: openai, base_url: "http://127.0.0.1:1/v1", api_key_env: QUOTA_OFF_BOOT_PROVIDER}]
models: [{id: public, capabilities: [chat], targets: [{provider: provider, model: exact-model}]}]
`, occupied.Addr().String(), strings.Repeat("d", 64))
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		stdout, stderr := &lockedBuffer{}, &lockedBuffer{}
		done := make(chan int, 1)
		go func() { done <- run(nil, envOf(map[string]string{"GATEWAY_CONFIG": path}), stdout, stderr) }()
		select {
		case code := <-done:
			if code != 1 {
				t.Fatalf("exit %d: %s", code, stderr.String())
			}
		case <-time.After(30 * time.Second):
			t.Fatal("run did not return")
		}
		return stdout.String()
	}
	// The first start migrates the database, so the lock below finds its table.
	boot()

	ctx := context.Background()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	// Budgets were in use: one reservation. The database is the package's
	// shared one, so what this test adds goes with it.
	var lastPeriod int64
	if err := conn.QueryRow(ctx, `SELECT coalesce(max(id),0) FROM gateway_quota_off_periods`).Scan(&lastPeriod); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO gateway_quota_reservations(id,request_id,trace_id,key_id,team_id,model,provider_id,upstream_model,state,reserved_tokens,reserved_units,charges)
VALUES ('quota-off-boot','quota-off-boot',repeat('0',32),'test','','public','provider','exact-model','released',0,0,'[]')`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, err := pgx.Connect(context.Background(), databaseURL)
		if err != nil {
			t.Error(err)
			return
		}
		defer cleanup.Close(context.Background())
		if _, err := cleanup.Exec(context.Background(), `DELETE FROM gateway_quota_reservations WHERE id='quota-off-boot'`); err != nil {
			t.Error(err)
		}
		if _, err := cleanup.Exec(context.Background(), `DELETE FROM gateway_quota_off_periods WHERE id>$1`, lastPeriod); err != nil {
			t.Error(err)
		}
	})
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `LOCK TABLE gateway_quota_reservations IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	go func() {
		defer close(released)
		time.Sleep(time.Second)
		_ = tx.Rollback(context.Background())
	}()
	out := boot()
	<-released
	if !strings.Contains(out, `"msg":"server failed"`) {
		t.Fatalf("the start did not reach the listener:\n%s", out)
	}
	var open int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_off_periods WHERE id>$1 AND ended_at IS NULL`, lastPeriod).Scan(&open); err != nil || open != 1 {
		t.Fatalf("a quick stop left the off period unrecorded (%d open, %v):\n%s", open, err, out)
	}
	if strings.Contains(out, "quota_off_period_not_recorded") || !strings.Contains(out, "quota_off_period_opened") {
		t.Fatalf("the off period's record was not logged as opened:\n%s", out)
	}
}
