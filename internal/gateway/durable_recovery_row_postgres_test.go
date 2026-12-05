package gateway

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
)

// TestDurableRecoveryKeepsTheRequestPostgres: a request whose process
// died before its usage was written stays in the request log once recovery
// marks its receipt indeterminate: one row, tokens and cost unknown, a
// failed status. A second pass adds nothing; a late real observation
// replaces the placeholder.
func TestDurableRecoveryKeepsTheRequestPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	e := valuationEvent("platform")
	id := corekit.RandomHex(16)
	if err := db.BeginDurableUsage(ctx, id, e); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `UPDATE gateway_durable_usage SET lease_until=clock_timestamp()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	row := func() (n int, status int, input *int64, valuation string) {
		t.Helper()
		if err := conn.QueryRow(ctx, `SELECT count(*),coalesce(max(e.status),0),max(e.input_tokens),coalesce(max(v.state||':'||v.reason),'') FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.internal_event_id=$1`, id).Scan(&n, &status, &input, &valuation); err != nil {
			t.Fatal(err)
		}
		return
	}
	for pass := 0; pass < 2; pass++ {
		if _, err := db.ReconcileDurableUsage(ctx, 10); err != nil {
			t.Fatal(err)
		}
		if n, status, input, valuation := row(); n != 1 || status != 502 || input != nil || valuation != "unknown:durable_outcome_indeterminate" {
			t.Fatalf("pass %d: rows %d status %d input %v valuation %q", pass, n, status, input, valuation)
		}
	}
	if err := db.FinalizeDurableUsage(ctx, id, e, nil, false); err != nil {
		t.Fatal(err)
	}
	if n, status, input, _ := row(); n != 1 || status != e.Status || input == nil || *input != *e.InputTokens {
		t.Fatalf("after the late observation: rows %d status %d input %v, want the real one", n, status, input)
	}
}
