package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func migrateDurableUsage(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=24)`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	for _, sql := range []string{
		`CREATE TABLE gateway_durable_usage (
 internal_event_id TEXT PRIMARY KEY CHECK(internal_event_id ~ '^[a-f0-9]{32}$'),
 accepted_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 lease_until TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()+interval '5 minutes',
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 finalized_at TIMESTAMPTZ,
 request_id TEXT NOT NULL, trace_id TEXT NOT NULL,
 principal TEXT NOT NULL, key_id TEXT NOT NULL, team TEXT NOT NULL,
 operation TEXT NOT NULL, model TEXT NOT NULL,
 state TEXT NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','completed','indeterminate')),
 reason TEXT NOT NULL DEFAULT 'accepted',
 provider TEXT NOT NULL DEFAULT '',
 status INTEGER, duration_ms BIGINT, input_tokens BIGINT, output_tokens BIGINT,
 final_fingerprint TEXT,
 CHECK((finalized_at IS NULL AND final_fingerprint IS NULL) OR (finalized_at IS NOT NULL AND final_fingerprint IS NOT NULL)),
 CHECK(state<>'completed' OR finalized_at IS NOT NULL)
 )`,
		`CREATE INDEX gateway_durable_usage_pending_idx ON gateway_durable_usage(lease_until,internal_event_id) WHERE state='pending'`,
		`CREATE INDEX gateway_durable_usage_team_time_idx ON gateway_durable_usage(team,accepted_at DESC,internal_event_id)`,
		`CREATE INDEX gateway_durable_usage_time_idx ON gateway_durable_usage(accepted_at DESC,internal_event_id)`,
		`CREATE INDEX gateway_durable_usage_request_idx ON gateway_durable_usage(request_id,accepted_at DESC)`,
		`INSERT INTO gateway_schema_migrations(version) VALUES(24)`,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return err
		}
	}
	return nil
}
