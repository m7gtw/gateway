package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// migrateEvalRunOrganization (v211): an experiment run records the
// organization its team was in when the run was created (with
// organizations on; none with it off), as a request log row does, so a team
// that later moves no longer targets the runs of its former organization.
// Nullable with no default: the column is added
// without rewriting the table, and a run from before this migration has
// none recorded and stays with its team.
func migrateEvalRunOrganization(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=211)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_eval_runs ADD COLUMN organization_id TEXT CHECK(char_length(organization_id)<=256);
INSERT INTO gateway_schema_migrations(version) VALUES(211)`)
	return err
}

// migrateTraceSummaryOrganization (v212): a trace summary records the
// organization named on its spans, so the trace explorer's list, facets,
// figures, histogram and chart, which read summaries and never the spans,
// can limit a team to what it recorded in its current organization. A join
// to the spans from every summary row of a window is the cost the
// summaries exist to avoid. Nullable with no default: no table rewrite; a
// summary from before this migration has none recorded and stays with its
// team until a summary rebuild (`POST /api/admin/traces/summaries/rebuild`) reads it back
// from the spans.
func migrateTraceSummaryOrganization(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=212)`).Scan(&exists); e != nil || exists {
		return e
	}
	// The length check is added NOT VALID, as on the span tables: the table
	// can hold millions of rows, and validating a check on a column that is
	// NULL in every one of them would scan it under the lock that stops the
	// span writer.
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_trace_summaries ADD COLUMN IF NOT EXISTS organization_id TEXT;
ALTER TABLE gateway_trace_summaries ADD CONSTRAINT gateway_trace_summaries_organization_id_len CHECK(char_length(organization_id)<=256) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(212)`)
	return err
}
