package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// v109 records the model alias a client sent beside the canonical
// model that served it. Nullable and additive: a request that named the
// canonical model, and every event written before, keep NULL, so their
// fingerprints and the existing model column mean what they meant.
func migrateModelAliases(ctx context.Context, tx pgx.Tx) error {
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_usage_events ADD COLUMN requested_model TEXT CHECK(char_length(requested_model) BETWEEN 1 AND 200);
INSERT INTO gateway_schema_migrations(version) VALUES(109)`)
	return e
}
