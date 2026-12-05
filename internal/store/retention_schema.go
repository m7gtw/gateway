package store

import (
	"context"
	"github.com/jackc/pgx/v5"
)

func migrateRetention(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=26)`).Scan(&exists); err != nil || exists {
		return err
	}
	for _, q := range []string{
		`CREATE TABLE gateway_metadata_retention(id SMALLINT PRIMARY KEY CHECK(id=1),base_revision BIGINT NOT NULL CHECK(base_revision>=0),base_fingerprint TEXT NOT NULL,base_policy JSONB NOT NULL CHECK(jsonb_typeof(base_policy)='object'),override_policy JSONB,version BIGINT NOT NULL DEFAULT 0 CHECK(version>=0),base_conflict BOOLEAN NOT NULL DEFAULT false,next_run_at TIMESTAMPTZ NOT NULL,last_run_at TIMESTAMPTZ,last_cutoff TIMESTAMPTZ,deleted_usage BIGINT NOT NULL DEFAULT 0,deleted_receipts BIGINT NOT NULL DEFAULT 0,CHECK(override_policy IS NULL OR jsonb_typeof(override_policy)='object'))`,
		`CREATE INDEX gateway_durable_usage_finalized_idx ON gateway_durable_usage(finalized_at,internal_event_id) WHERE finalized_at IS NOT NULL AND final_fingerprint IS NOT NULL`,
		`INSERT INTO gateway_schema_migrations(version) VALUES(26)`,
	} {
		if _, err := tx.Exec(ctx, q); err != nil {
			return err
		}
	}
	return nil
}
