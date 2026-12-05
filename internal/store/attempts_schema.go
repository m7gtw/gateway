package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// v47 records how many upstream attempts (retries and fallbacks) a request
// made. Nullable: unknown stays unknown.
func migrateAttempts(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=47)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_usage_events ADD COLUMN attempts SMALLINT CHECK(attempts IS NULL OR attempts BETWEEN 1 AND 100); INSERT INTO gateway_schema_migrations(version) VALUES(47)`)
	return e
}
