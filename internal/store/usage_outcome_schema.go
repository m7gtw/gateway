package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// v111 records how a request ended in the gateway's own words: the
// problem code the gateway answered with (rate_limited, guardrail_blocked,
// model_forbidden...) and the guardrail that blocked it. Both were only in
// the stdout request event, so "which guardrail blocked most" or "was this
// 429 ours or the provider's" had no stored answer. Nullable and additive:
// a success, a provider's own error and every event written before keep
// NULL, so their fingerprints mean what they meant. The bounds match the
// code shape the request event accepts and the guardrail ID length.
func migrateUsageOutcome(ctx context.Context, tx pgx.Tx) error {
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_usage_events ADD COLUMN error_code TEXT CHECK(error_code ~ '^[a-z][a-z0-9_]{0,63}$'), ADD COLUMN guardrail_blocked TEXT CHECK(char_length(guardrail_blocked) BETWEEN 1 AND 128);
INSERT INTO gateway_schema_migrations(version) VALUES(111)`)
	return e
}
