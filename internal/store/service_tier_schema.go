package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// v110 records the service tier the provider reported serving a
// request in (priority, flex, default...). Nullable and additive: an answer
// that named no tier, and every event written before, keep NULL, so their
// fingerprints mean what they meant. The bound matches the tier names the
// gateway accepts from an answer.
func migrateServiceTier(ctx context.Context, tx pgx.Tx) error {
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_usage_events ADD COLUMN service_tier TEXT CHECK(service_tier ~ '^[a-z][a-z0-9_-]{0,31}$');
INSERT INTO gateway_schema_migrations(version) VALUES(110)`)
	return e
}
