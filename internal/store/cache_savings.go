package store

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
)

// migrateCacheHitSavings (migration 447) adds what a chat answer cache hit
// saved (cache_hit_savings) to its usage event: the original call's cost
// and the latency the hit spared, as columns the usage query sums, and the
// whole record as JSON. The three columns are nullable, with no default and
// no constraint, so PostgreSQL adds them in the catalog without rewriting or
// scanning the usage table, and every existing event reads as unknown. A
// CHECK would make the step scan every usage event under its lock; the
// gateway is the only writer and refuses a negative saving before it writes
// one (decodeCachedCall, cachedCall.saving).
func migrateCacheHitSavings(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=447)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_usage_events ADD COLUMN saved_cost_usd NUMERIC, ADD COLUMN saved_latency_ms BIGINT, ADD COLUMN cache_saving JSONB;
INSERT INTO gateway_schema_migrations(version) VALUES(447)`)
	return e
}

// cacheSavingColumns are the three columns of an event's cache saving: the
// saved cost and latency the usage query sums, and the record itself. All
// NULL for an event without one, and the cost or the latency alone when
// that one is unknown.
func cacheSavingColumns(e UsageEvent) (cost *string, latency *int64, record []byte) {
	if e.CacheSaving == nil {
		return nil, nil, nil
	}
	record, err := json.Marshal(e.CacheSaving)
	if err != nil {
		return nil, nil, nil
	}
	return e.CacheSaving.CostUSD, e.CacheSaving.LatencyMS, record
}
