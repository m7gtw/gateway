package store

import (
	"context"
	"github.com/jackc/pgx/v5"
)

// Valuation belongs to the persisted usage event, not a client supplied request
// ID. Existing events remain unvalued; migrations never invent historical rates.
func migrateUsageValuation(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=20)`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	for _, sql := range []string{
		`ALTER TABLE gateway_usage_events ADD COLUMN internal_event_id TEXT UNIQUE, ADD COLUMN event_fingerprint TEXT`,
		`CREATE TABLE gateway_usage_rate_snapshots (id TEXT PRIMARY KEY, body JSONB NOT NULL CHECK(jsonb_typeof(body)='object'), created_at TIMESTAMPTZ NOT NULL DEFAULT now())`,
		`CREATE TABLE gateway_usage_valuations (
    usage_id BIGINT PRIMARY KEY REFERENCES gateway_usage_events(id) ON DELETE CASCADE,
    rate_snapshot_id TEXT REFERENCES gateway_usage_rate_snapshots(id),
    state TEXT NOT NULL CHECK(state IN ('known','partial','unknown')),
    reason TEXT NOT NULL,
    amount_usd NUMERIC, input_amount_usd NUMERIC, output_amount_usd NUMERIC,
    CHECK ((state='known' AND amount_usd IS NOT NULL) OR (state<>'known' AND amount_usd IS NULL)),
    CHECK (amount_usd IS NULL OR amount_usd>=0),
    CHECK (input_amount_usd IS NULL OR input_amount_usd>=0),
    CHECK (output_amount_usd IS NULL OR output_amount_usd>=0)
   )`,
		`INSERT INTO gateway_schema_migrations(version) VALUES(20)`,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return err
		}
	}
	return nil
}
