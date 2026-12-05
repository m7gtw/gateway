package gateway

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// A finalized receipt is not independently expendable while its usage row is
// busy: it still proves that final observation cannot be recorded twice.
func TestRetentionReviewBusyUsagePreservesReceiptBundleWithPostgres(t *testing.T) {
	f := newRetentionFixture(t)
	ctx := context.Background()
	id := fmt.Sprintf("%032x", 901)
	f.event(t, id, 30*24*time.Hour, true, false)
	f.due(t)
	rates := f.count(t, "gateway_usage_rate_snapshots")
	audit := f.count(t, "gateway_control_audit")
	tx, err := f.conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var usageID int64
	if err = tx.QueryRow(ctx, `SELECT id FROM gateway_usage_events WHERE internal_event_id=$1 FOR UPDATE`, id).Scan(&usageID); err != nil {
		t.Fatal(err)
	}
	run, err := f.db.RunRetentionBatch(ctx, f.base, true, "review-locked-usage")
	if err != nil || run.DeletedUsage != 0 || run.DeletedReceipts != 0 {
		t.Fatalf("busy usage split bundle or blocked whole batch: %+v %v", run, err)
	}
	// Use the connection holding the usage lock to inspect the committed result.
	for _, table := range []string{"gateway_usage_events", "gateway_usage_valuations", "gateway_durable_usage"} {
		var count int
		if err = tx.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&count); err != nil || count != 1 {
			t.Fatalf("busy proof removed from %s: count=%d error=%v", table, count, err)
		}
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	f.due(t)
	run, err = f.db.RunRetentionBatch(ctx, f.base, true, "review-unlocked-usage")
	if err != nil || run.DeletedUsage != 1 || run.DeletedReceipts != 1 {
		t.Fatalf("released usage did not expire atomically: %+v %v", run, err)
	}
	if f.count(t, "gateway_usage_events") != 0 || f.count(t, "gateway_usage_valuations") != 0 || f.count(t, "gateway_durable_usage") != 0 {
		t.Fatal("committed purge left partial bundle")
	}
	if f.count(t, "gateway_usage_rate_snapshots") != rates || f.count(t, "gateway_control_audit") < audit+1 {
		t.Fatal("immutable rates or audit proof did not survive")
	}
}
