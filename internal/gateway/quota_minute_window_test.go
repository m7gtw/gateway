package gateway

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// withinOneQuotaMinute waits, when needed, until at least room is left before
// the next minute boundary of the database clock. A TPM counter is a fixed
// calendar-minute window on that clock (quotaWindow), so admissions made on
// both sides of a boundary land in two windows and both fit legitimately: a
// probe on 2026-11-20 spread ten concurrent admissions over a boundary
// and two were accepted, one per window, each window exactly at its limit.
// A test whose assertions are about one window calls this first; it never
// waits longer than room.
func withinOneQuotaMinute(t *testing.T, databaseURL string, room time.Duration) {
	t.Helper()
	if room <= 0 || room >= 30*time.Second {
		t.Fatalf("room %s outside (0, 30s)", room)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var now time.Time
	if err := conn.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	if left := now.Truncate(time.Minute).Add(time.Minute).Sub(now); left < room {
		// Past the boundary, plus a little so the database clock is too.
		time.Sleep(left + 50*time.Millisecond)
	}
}
