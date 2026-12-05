package store

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

// v149 records the measurement split the valuation prices a
// request with: every input token it counted (cache reads and writes
// included, which some dialects leave out of input_tokens), the cache
// reads and the five-minute and one-hour cache writes. Nullable with no
// default, so adding them rewrites nothing: an event written before, or
// one whose answer proved no split, keeps NULL, which means unknown and
// never zero. The check is added NOT VALID because every existing row is
// NULL and passes it, so the table is not scanned under the lock; new rows
// are checked. The four columns are set together or not at all; the
// explicit IS NOT NULL tests keep a partial split from passing the check
// as unknown.
func migrateUsageTokenSplit(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=149)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_usage_events ADD COLUMN measured_input_tokens BIGINT, ADD COLUMN cache_read_tokens BIGINT, ADD COLUMN cache_write_tokens BIGINT, ADD COLUMN cache_write_1h_tokens BIGINT;
ALTER TABLE gateway_usage_events ADD CONSTRAINT gateway_usage_events_token_split_check CHECK((measured_input_tokens IS NULL AND cache_read_tokens IS NULL AND cache_write_tokens IS NULL AND cache_write_1h_tokens IS NULL) OR (measured_input_tokens IS NOT NULL AND cache_read_tokens IS NOT NULL AND cache_write_tokens IS NOT NULL AND cache_write_1h_tokens IS NOT NULL AND measured_input_tokens>=0 AND cache_read_tokens>=0 AND cache_write_tokens>=0 AND cache_write_1h_tokens>=0 AND cache_read_tokens+cache_write_tokens+cache_write_1h_tokens<=measured_input_tokens)) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(149)`)
	return e
}

// usageTokenSplit is the measurement split of an event for the v149
// columns, recorded only when the valuation priced the event from it: a
// measurement the valuation refused (a cache counter the answer omitted,
// cache_usage_unreported; a tier asked for and not reported) has not
// proved its categories, and a zero there is not a known zero. Four NULLs
// otherwise.
func usageTokenSplit(e UsageEvent, v *UsageValuation) (input, read, write, write1h *int64) {
	// A provisioned estimate is priced from the same split; a
	// measurement with media tokens is not a text split.
	if e.Tokens == nil || !e.Tokens.Valid() || e.Tokens.Media.Any() || v == nil {
		return nil, nil, nil, nil
	}
	// A request a person's own plan paid for is not priced, but its
	// split is the provider's own measurement of an answered request.
	covered := v.State == usagerepo.ValuationCovered
	if !covered && (v.State != "known" || v.Reason != "text_token_estimate" && v.Reason != "provisioned_estimated") {
		return nil, nil, nil, nil
	}
	t := *e.Tokens
	return &t.Input, &t.CacheRead, &t.CacheWrite, &t.CacheWrite1h
}
