package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// v40 adds the client-declared end user and time to first byte. Both are
// nullable: events before the migration, or with the flags off, stay unknown
// rather than zero.
func migrateRequestTiming(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=40)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	for _, q := range []string{
		`ALTER TABLE gateway_usage_events ADD COLUMN end_user TEXT CHECK(end_user IS NULL OR char_length(end_user) BETWEEN 1 AND 128)`,
		`ALTER TABLE gateway_usage_events ADD COLUMN ttfb_ms BIGINT CHECK(ttfb_ms IS NULL OR ttfb_ms>=0)`,
		`CREATE INDEX gateway_usage_events_end_user_idx ON gateway_usage_events(end_user,occurred_at DESC) WHERE end_user IS NOT NULL`,
		`ALTER TABLE gateway_durable_usage ADD COLUMN end_user TEXT`,
		`INSERT INTO gateway_schema_migrations(version) VALUES(40)`,
	} {
		if _, e := tx.Exec(ctx, q); e != nil {
			return e
		}
	}
	return nil
}
