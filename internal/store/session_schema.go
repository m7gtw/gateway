package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// v43 adds the client-declared session ID that groups the requests of one
// conversation or agent run. Nullable: unknown stays unknown.
func migrateSessions(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=43)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	for _, q := range []string{
		`ALTER TABLE gateway_usage_events ADD COLUMN session_id TEXT CHECK(session_id IS NULL OR char_length(session_id) BETWEEN 1 AND 128)`,
		`CREATE INDEX gateway_usage_events_session_idx ON gateway_usage_events(session_id,occurred_at) WHERE session_id IS NOT NULL`,
		`INSERT INTO gateway_schema_migrations(version) VALUES(43)`,
	} {
		if _, e := tx.Exec(ctx, q); e != nil {
			return e
		}
	}
	return nil
}
