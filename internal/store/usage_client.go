package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// migrateUsageClient (390, ai_tool_budgets) adds the recognized
// client to the request log: the coding agent or IDE assistant
// agent_recognition named, so the usage query groups requests and cost by
// it. The column is nullable with no default, so adding it rewrites
// nothing; a row written before it, or with the flag off, holds NULL (not
// recorded), never an empty name. No index: the usage query reads a time
// range and groups it, as it does for every other dimension.
func migrateUsageClient(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_usage_events ADD COLUMN IF NOT EXISTS client TEXT CHECK(client IS NULL OR char_length(client) BETWEEN 1 AND 80);
INSERT INTO gateway_schema_migrations(version) VALUES(390)`)
	return err
}
