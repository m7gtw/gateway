package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The organization recorded on the rows that used to borrow it.
//
// Seven tables hold rows about a request or a target that recorded no
// organization of their own: agent steps, content captures, durable
// receipts, evaluation team captures, quota reservations, comments and
// review queue items. Their readers asked the request log row nearest in
// time, and that compared two clocks: the request log's occurred_at is the
// gateway's, a comment's created_at the database's. With a request ID or a
// session the client sent again after its team moved, a clock skew larger
// than the gap between the two uses placed the row on the other side of the
// move: a comment written in the new organization read as the former one's.
//
// Since migration 270 each of them records the organization at write time,
// and readers decide by it (organization_scope.go). A NULL organization
// means "not recorded": a row written before the migration that the
// backfill has not reached yet or could not place, or a request-bound row of a request that
// recorded none (organizations off). Only those keep the nearest-in-time
// rule, which for them gives what it always gave.
//
// Mentions record nothing: every reader of a mention joins its comment and
// applies the comment's organization, so a copy would be a second source of
// truth that could disagree with the first.

// migrateRecordedOrganizationRows (v270) adds the columns, nullable and
// with no default and with NOT VALID checks (no table rewrite, no scan),
// and the backfill's state. It does not place existing rows: that would
// hold each table's lock for as long as one probe of the request log per
// row takes (about 50 seconds a million rows, measured), past the default
// migration timeout, with every receipt and capture write waiting. The
// retention worker places them afterwards in short transactions
// (BackfillRecordedOrganizations, then SweepRecordedOrganizations); until a
// row is placed it keeps the rule it had before the migration, so the wait
// is never worse than the release before.
//
// organization_unplaced marks a row a sweep tried and could not place, so
// that it is not tried again; it keeps the earlier rule for good.
func migrateRecordedOrganizationRows(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=270)`).Scan(&exists); e != nil || exists {
		return e
	}
	for _, table := range recordedOrganizationTables {
		if _, e := tx.Exec(ctx, `ALTER TABLE `+table+` ADD COLUMN IF NOT EXISTS organization_id TEXT, ADD COLUMN IF NOT EXISTS organization_unplaced BOOLEAN;
ALTER TABLE `+table+` ADD CONSTRAINT `+table+`_organization_id_len CHECK(char_length(organization_id) BETWEEN 1 AND 64) NOT VALID;
ALTER TABLE `+table+` ADD CONSTRAINT `+table+`_organization_unplaced_true CHECK(organization_unplaced) NOT VALID`); e != nil {
			return e
		}
	}
	// One row per table: the next page to read, the last page that held
	// rows at the migration, and how many pages one step reads (halved
	// after a step that does not finish in time).
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_recorded_organization_backfill(
 table_name TEXT PRIMARY KEY,
 next_page BIGINT NOT NULL DEFAULT 0,
 last_page BIGINT NOT NULL,
 step_pages INT NOT NULL DEFAULT 1024 CHECK(step_pages BETWEEN 1 AND 1024),
 placed BIGINT NOT NULL DEFAULT 0,
 unplaced BIGINT NOT NULL DEFAULT 0,
 finished_at TIMESTAMPTZ)`)
	if e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_recorded_organization_backfill(table_name,last_page)
 SELECT t,pg_relation_size(t::regclass)/current_setting('block_size')::bigint FROM unnest($1::text[]) t`, recordedOrganizationTables); e != nil {
		return e
	}
	_, e = tx.Exec(ctx, `INSERT INTO gateway_schema_migrations(version) VALUES(270)`)
	return e
}

var recordedOrganizationTables = []string{"gateway_agent_steps", "gateway_content_captures", "gateway_durable_usage", "gateway_eval_team_captures", "gateway_quota_reservations", "gateway_eval_comments", "gateway_eval_queue_items"}

// recordedOrganizationTime is each table's own instant, the one the time
// rule compared.
var recordedOrganizationTime = map[string]string{
	"gateway_agent_steps": "event_at", "gateway_content_captures": "occurred_at", "gateway_durable_usage": "accepted_at",
	"gateway_eval_team_captures": "created_at", "gateway_quota_reservations": "created_at", "gateway_eval_comments": "created_at", "gateway_eval_queue_items": "created_at",
}

// recordedOrganizationSettle is how old a row must be before it is tried:
// the window within which the time rule looks for a request log row
// (requestRowWindow). Until then a request log row that is not written yet
// could still become the nearest one.
const recordedOrganizationSettle = 6 * time.Hour

// recordedOrganizationStepBound bounds one step on the server, so a step
// that would run long is stopped there (and its locks released) instead of
// being abandoned by a cancelled client, and the next one reads fewer
// pages; recordedOrganizationLockWait is its lock wait. Both are kept short
// on purpose, below the caller's background bound: the step's size adapts
// to them, and history never holds a lock a request waits for.
const (
	recordedOrganizationStepBound = 4 * time.Second
	recordedOrganizationLockWait  = time.Second
)

// BackfillRecordedOrganizations is the page sweep: in one short transaction
// it tries the rows of the next pages of one table that existed at
// migration 270, record no organization, carry no mark and are older than
// the settle time, with the rule their readers applied before (the request
// log row within six hours nearest to a request-bound row; for a comment or
// a queue item the newest request log row at or before it, else the oldest
// after it; a trace or a span the nearest, a run its run). Each is placed,
// or marked organization_unplaced. It is best effort for history: exactly
// as right as that rule was, skew included. A durable receipt still pending
// (the request path is about to finalize it, and must not wait on this
// transaction) and a row too recent are left for the index sweep.
//
// A step that does not finish within its statement timeout, or waits on a
// lock, is undone and the table's step halved; the next call reads fewer
// pages. Replicas share the work: a table being read by one is skipped by
// the others. worked is false when no table was free to read (all
// finished, or held by other replicas); done is true when every table is
// finished.
func (s *Store) BackfillRecordedOrganizations(ctx context.Context) (placed int64, worked, done bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, false, false, err
	}
	defer tx.Rollback(ctx)
	var table string
	var next, last int64
	var step int
	err = tx.QueryRow(ctx, `SELECT table_name,next_page,last_page,step_pages FROM gateway_recorded_organization_backfill WHERE finished_at IS NULL ORDER BY table_name LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&table, &next, &last, &step)
	if errors.Is(err, pgx.ErrNoRows) {
		var open bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_recorded_organization_backfill WHERE finished_at IS NULL)`).Scan(&open); err != nil {
			return 0, false, false, err
		}
		return 0, false, !open, nil
	}
	if err != nil {
		return 0, false, false, err
	}
	statement, ok := recordedOrganizationPageSweep[table]
	if !ok {
		return 0, false, false, fmt.Errorf("store: no backfill for %s", table)
	}
	if _, err = tx.Exec(ctx, `SAVEPOINT step;`+stepBoundsSQL(ctx, recordedOrganizationStepBound, recordedOrganizationLockWait)); err != nil {
		return 0, false, false, err
	}
	var p, u int64
	err = tx.QueryRow(ctx, statement, fmt.Sprintf("(%d,0)", next), fmt.Sprintf("(%d,0)", next+int64(step)), recordedOrganizationInterval()).Scan(&p, &u)
	var pgErr *pgconn.PgError
	if err != nil && errors.As(err, &pgErr) && (pgErr.Code == "57014" || pgErr.Code == "55P03") {
		// Too slow, or a row of the range is locked: undo the step and
		// read fewer pages next time.
		if _, err = tx.Exec(ctx, `ROLLBACK TO SAVEPOINT step`); err != nil {
			return 0, false, false, err
		}
		if _, err = tx.Exec(ctx, `UPDATE gateway_recorded_organization_backfill SET step_pages=greatest(step_pages/2,1) WHERE table_name=$1`, table); err != nil {
			return 0, false, false, err
		}
		return 0, true, false, tx.Commit(ctx)
	}
	if err != nil {
		return 0, false, false, err
	}
	if _, err = tx.Exec(ctx, `RELEASE SAVEPOINT step;SET LOCAL statement_timeout=DEFAULT;SET LOCAL lock_timeout=DEFAULT`); err != nil {
		return 0, false, false, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_recorded_organization_backfill SET next_page=next_page+$2,placed=placed+$3,unplaced=unplaced+$4,finished_at=CASE WHEN next_page+$2>last_page THEN clock_timestamp() END WHERE table_name=$1`, table, int64(step), p, u); err != nil {
		return 0, false, false, err
	}
	return p + u, true, false, tx.Commit(ctx)
}

// recordedOrganizationInterval is the settle time as a PostgreSQL interval.
func recordedOrganizationInterval() string {
	return fmt.Sprintf("%d seconds", int64(recordedOrganizationSettle/time.Second))
}

// recordedOrganizationRule is, for each table, the organization the time
// rule gives a row y of it.
var recordedOrganizationRule = func() map[string]string {
	request := func(team, requestID, at string) string {
		return `(SELECT NULLIF(ue.organization_id,'') FROM gateway_usage_events ue WHERE ue.request_id=y.` + requestID + ` AND ue.team=y.` + team + ` AND ue.occurred_at BETWEEN y.` + at + `-` + requestRowWindow + ` AND y.` + at + `+` + requestRowWindow + ` ORDER BY abs(extract(epoch FROM ue.occurred_at-y.` + at + `)),ue.id LIMIT 1)`
	}
	return map[string]string{
		"gateway_agent_steps":        request("team", "request_id", "event_at"),
		"gateway_content_captures":   request("team_id", "request_id", "occurred_at"),
		"gateway_durable_usage":      request("team", "request_id", "accepted_at"),
		"gateway_eval_team_captures": request("team_id", "request_id", "created_at"),
		"gateway_quota_reservations": request("team_id", "request_id", "created_at"),
		"gateway_eval_comments":      targetOrganizationAt("y.team_id", "y.target_type", "y.target_id", "y.created_at"),
		"gateway_eval_queue_items":   targetOrganizationAt("(SELECT qq.team_id FROM gateway_eval_queues qq WHERE qq.id=y.queue_id)", "y.target_type", "y.target_id", "y.created_at"),
	}
}()

// recordedOrganizationTry is the part both sweeps share: the rows of y
// still to try (no organization, no mark, older than the settle time, not
// a pending receipt).
func recordedOrganizationTry(table, settle string) string {
	out := `y.organization_id IS NULL AND y.organization_unplaced IS NULL AND y.` + recordedOrganizationTime[table] + `<clock_timestamp()-` + settle + `::interval`
	if table == "gateway_durable_usage" {
		out += ` AND y.state<>'pending'`
	}
	return out
}

// recordedOrganizationApply is an UPDATE of the rows the inner SELECT
// chose, placed or marked, answering how many of each. tail ends the inner
// SELECT; its OFFSET 0 keeps the SELECT a fence, so the rule runs once per
// row.
func recordedOrganizationApply(table, choose, tail string) string {
	return `WITH done AS (UPDATE ` + table + ` x SET organization_id=v.o,organization_unplaced=CASE WHEN v.o IS NULL THEN true END FROM (SELECT y.ctid c,` + recordedOrganizationRule[table] + ` o FROM ` + table + ` y WHERE ` + choose + ` ` + tail + `) v WHERE x.ctid=v.c RETURNING x.organization_id)
SELECT count(*) FILTER (WHERE organization_id IS NOT NULL),count(*) FILTER (WHERE organization_id IS NULL) FROM done`
}

// recordedOrganizationPageSweep is, for each table, the page sweep's
// statement over one page range ($1 to $2, as TIDs).
var recordedOrganizationPageSweep = func() map[string]string {
	out := map[string]string{}
	for _, table := range recordedOrganizationTables {
		out[table] = recordedOrganizationApply(table, `y.ctid>=$1::tid AND y.ctid<$2::tid AND `+recordedOrganizationTry(table, "$3"), `OFFSET 0`)
	}
	return out
}()

// recordedOrganizationIndex names the partial index of the rows still to
// try. Once the page sweep is done, every row it reached is placed or
// marked, and rows that record their organization (everything this release
// writes with organizations on) are never in it: it holds what an earlier
// release writes during a rolling upgrade, rows that were too recent or
// pending when the page sweep passed, and old rows whose new version
// landed on a page it had already read.
func recordedOrganizationIndex(table string) string { return table + "_organization_pending" }

// EnsureRecordedOrganizationIndexes builds the index sweep's partial
// indexes that are missing, CONCURRENTLY, so that no write waits on the
// build; an index a failed build left invalid is dropped and built again.
// One replica builds each (a session advisory lock, the state read again
// once it is held); the others skip it. ready is true when every index is
// valid. Called once the page sweep is done, when the indexes are small.
func (s *Store) EnsureRecordedOrganizationIndexes(ctx context.Context) (ready bool, err error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Release()
	state := func(name string) (*bool, error) {
		var valid *bool
		err := conn.QueryRow(ctx, `SELECT (SELECT i.indisvalid FROM pg_index i WHERE i.indexrelid=to_regclass($1))`, name).Scan(&valid)
		return valid, err
	}
	ready = true
	for _, table := range recordedOrganizationTables {
		name := recordedOrganizationIndex(table)
		valid, err := state(name)
		if err != nil {
			return false, err
		}
		if valid != nil && *valid {
			continue
		}
		var locked bool
		key := `recorded_organization_index:` + name
		if err = conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext(current_schema()||'.'||$1))`, key).Scan(&locked); err != nil {
			return false, err
		}
		if !locked {
			// Another replica is building it.
			ready = false
			continue
		}
		if valid, err = state(name); err == nil && (valid == nil || !*valid) {
			if _, err = conn.Exec(ctx, `SET statement_timeout=0; SET lock_timeout=0`); err == nil {
				if valid != nil {
					_, err = conn.Exec(ctx, `DROP INDEX CONCURRENTLY IF EXISTS `+name)
				}
				if err == nil {
					_, err = conn.Exec(ctx, `CREATE INDEX CONCURRENTLY IF NOT EXISTS `+name+` ON `+table+`(`+recordedOrganizationTime[table]+`) WHERE organization_id IS NULL AND organization_unplaced IS NULL`)
				}
				_, _ = conn.Exec(context.WithoutCancel(ctx), `RESET statement_timeout; RESET lock_timeout`)
			}
		}
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtext(current_schema()||'.'||$1))`, key)
		if err != nil {
			return false, err
		}
	}
	return ready, nil
}

// SweepRecordedOrganizations is the index sweep: in one short transaction
// per table it tries up to limit of the rows still to try (see
// recordedOrganizationIndex), placed by the time rule or marked
// organization_unplaced, so each is tried once (a mark keeps the earlier
// rule for good). Rows another transaction holds are skipped and tried on a
// later pass.
func (s *Store) SweepRecordedOrganizations(ctx context.Context, limit int) (placed, unplaced int64, err error) {
	for _, table := range recordedOrganizationTables {
		var p, u int64
		at := recordedOrganizationTime[table]
		err = s.pool.QueryRow(ctx, recordedOrganizationApply(table, recordedOrganizationTry(table, "$2"), `ORDER BY y.`+at+` LIMIT $1 OFFSET 0 FOR UPDATE OF y SKIP LOCKED`), limit, recordedOrganizationInterval()).Scan(&p, &u)
		if err != nil {
			return placed, unplaced, err
		}
		if p+u > 0 {
			if _, err = s.pool.Exec(ctx, `UPDATE gateway_recorded_organization_backfill SET placed=placed+$2,unplaced=unplaced+$3 WHERE table_name=$1`, table, p, u); err != nil {
				return placed, unplaced, err
			}
		}
		placed, unplaced = placed+p, unplaced+u
	}
	return placed, unplaced, nil
}

// targetOrganizationAt is, for the backfill, the organization the readers
// placed a target row in before migration 270 (targetInCurrentOrganization
// and targetRows): a request or a session by the newest request log row at
// or before the row (else the oldest after it), a trace or a span by the
// nearest one, a run or a run item by its run. NULL where they found none,
// and always for a prompt, which is team configuration and follows the team.
func targetOrganizationAt(team, kind, id, at string) string {
	qualified(team, kind, id, at)
	// The row the reader asked ends the lookup even when it records no
	// organization (the reader answered for it, it did not pass on to the
	// next row): the newest at or before, else the oldest after, and only
	// then its organization.
	ledger := func(column string) string {
		row := `FROM gateway_usage_events ue WHERE ue.` + column + `=` + id + ` AND ue.team=` + team
		return `(SELECT NULLIF(z.o,'') FROM ((SELECT ue.organization_id o,0 k ` + row + ` AND ue.occurred_at<=` + at + ` ORDER BY ue.occurred_at DESC LIMIT 1) UNION ALL (SELECT ue.organization_id,1 ` + row + ` AND ue.occurred_at>` + at + ` ORDER BY ue.occurred_at LIMIT 1)) z ORDER BY z.k LIMIT 1)`
	}
	trace := func(traceID string) string {
		return `(SELECT NULLIF(ue.organization_id,'') FROM gateway_usage_events ue WHERE ue.trace_id=` + traceID + ` AND ue.team=` + team + ` ORDER BY abs(extract(epoch FROM ue.occurred_at-` + at + `)),ue.id LIMIT 1)`
	}
	run := func(runID string) string {
		return `(SELECT NULLIF(er.organization_id,'') FROM gateway_eval_runs er WHERE er.id=` + runID + ` AND er.team_id=` + team + `)`
	}
	return `(CASE ` + kind + ` WHEN 'request' THEN ` + ledger("request_id") + ` WHEN 'session' THEN ` + ledger("session_id") + ` WHEN 'trace' THEN ` + trace(id) + ` WHEN 'span' THEN ` + trace(`split_part(`+id+`,'/',1)`) + ` WHEN 'run_item' THEN ` + run(`split_part(`+id+`,'/',1)`) + ` WHEN 'run' THEN ` + run(id) + ` END)`
}

// targetOrganizationNow is the organization a comment or a review queue
// item records when it is written, with no clock in the decision. current
// is the organization the gateway records for the team now (a SQL
// expression; NULL with organizations off, when no row records one, as the
// request log does). It is current, unless every request log row of the
// target records an organization and none of them is current (a global
// administrator writing about what the team recorded before it moved), and
// then the newest of those. A target used in both organizations (a request
// ID or a session sent again after the move), or with a row that records
// none, is current's: the writer acts there, and a scoped writer, whose
// target check admits such a row, can reach no other. A run follows its
// run, or current when the run records none; a prompt records none, as the
// team's configuration.
func targetOrganizationNow(team, kind, id, current string) string {
	qualified(team, kind, id)
	ledger := func(column, value string) string {
		rows := `FROM gateway_usage_events ue WHERE ue.` + column + `=` + value + ` AND ue.team=` + team
		return `(CASE WHEN ` + current + ` IS NULL OR NOT EXISTS(SELECT 1 ` + rows + `) OR EXISTS(SELECT 1 ` + rows + ` AND (coalesce(ue.organization_id,'')='' OR ue.organization_id=` + current + `)) THEN ` + current + ` ELSE (SELECT ue.organization_id ` + rows + ` ORDER BY ue.occurred_at DESC,ue.id DESC LIMIT 1) END)`
	}
	run := func(runID string) string {
		return `COALESCE((SELECT NULLIF(er.organization_id,'') FROM gateway_eval_runs er WHERE er.id=` + runID + ` AND er.team_id=` + team + `),` + current + `)`
	}
	return `(CASE ` + kind + ` WHEN 'request' THEN ` + ledger("request_id", id) + ` WHEN 'session' THEN ` + ledger("session_id", id) + ` WHEN 'trace' THEN ` + ledger("trace_id", id) + ` WHEN 'span' THEN ` + ledger("trace_id", `split_part(`+id+`,'/',1)`) + ` WHEN 'run_item' THEN ` + run(`split_part(`+id+`,'/',1)`) + ` WHEN 'run' THEN ` + run(id) + ` WHEN 'prompt' THEN NULL ELSE ` + current + ` END)`
}
