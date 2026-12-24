package store

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/m7gtw/gateway/internal/usagemodel"
)

// The ClickHouse copy. PostgreSQL stays the source of truth; an
// optional read store receives a copy of gateway_usage_events through
// CopyAnalyticsPass, which any replica may run: the single state row is
// locked FOR UPDATE SKIP LOCKED, so one pass runs at a time and a crashed
// pass leaves the state as it was before it.
//
// Inserts are found by the identifier cursor. A BIGSERIAL identifier is
// taken before its transaction commits, so a smaller identifier can become
// visible after a larger one: every identifier missing between copied
// events is kept as a gap range and looked for again on each pass, until
// every transaction that was in progress when it was seen has ended (the
// snapshot xmin passed the ID of the pass that recorded it). Updates and
// deletes (end-user redaction, retention) are logged by statement triggers
// into gateway_analytics_copy_changes while the copy is enabled, and a pass
// deletes those events in the read store and inserts their current row
// again. A change row is removed by its own sequence number after it was
// applied, so out-of-order commits are never skipped.
//
// The read store write is idempotent: a pass asks which of its events are
// already present and inserts only the others, so a pass that crashed after
// writing and before its commit is repeated without duplicates.
//
// caught_up_through is the start of the latest pass that found nothing more
// to copy: every event committed before it is in the read store. Reads use
// the read store only while it is within clickhouse.copy.max_lag.

// AnalyticsRow is one usage event as the read store keeps it.
type AnalyticsRow struct {
	ID int64
	usagemodel.UsageEvent
	// Charge is the event's money (budget_charge_reports): its
	// estimate and its budget charge, as they stand when the row is copied.
	Charge *AnalyticsCharge
}

// AnalyticsCharge is the estimate and the budget charge of a copied event.
type AnalyticsCharge struct {
	QuotaReservationID string
	ValuationState     string
	EstimatedUSD       *string
	BudgetChargeState  string
	BudgetChargeUnits  *int64
}

// AnalyticsSink is the read store side of the copy.
type AnalyticsSink interface {
	// Reset empties the read store (first enable, or enable after the copy
	// was off and missed changes).
	Reset(ctx context.Context) error
	// Present reports which of the identifiers the read store holds.
	Present(ctx context.Context, ids []int64) (map[int64]bool, error)
	Insert(ctx context.Context, rows []AnalyticsRow) error
	Delete(ctx context.Context, ids []int64) error
}

// AnalyticsCopyOptions bounds one pass.
type AnalyticsCopyOptions struct {
	BatchSize int
	// GapGrace is unused by the pass (a gap closes only when no open
	// transaction can fill it); the status reports older gaps as stuck.
	GapGrace time.Duration
	// MaxGaps stops the cursor (never drops a gap early) once this many
	// ranges are open; zero means 50000.
	MaxGaps int
	// GapSettle is the least age of a gap the snapshot test may close;
	// zero means gapSettle.
	GapSettle time.Duration
	// Charges copies each event's estimate and budget charge
	// (budget_charge_reports).
	Charges bool
}

// AnalyticsCopyPass is what one pass did.
type AnalyticsCopyPass struct {
	// Busy: another replica holds the pass.
	Busy bool `json:"busy"`
	// Enabled and Truncated report the two setup steps, each a pass of its own.
	Enabled   bool  `json:"enabled"`
	Truncated bool  `json:"truncated"`
	Copied    int   `json:"copied"`
	Changed   int   `json:"changed"`
	Cursor    int64 `json:"cursor"`
	// More is set when the pass stopped at a batch bound after progress.
	More bool `json:"more"`
	// Waiting: the enable waits for older transactions to end.
	Waiting bool `json:"waiting"`
	// Blocked: too many open gap ranges; the cursor waits for them.
	Blocked bool `json:"blocked"`
}

// AnalyticsCopyStatus is the state of the copy for the API and console.
type AnalyticsCopyStatus struct {
	Enabled         bool       `json:"enabled"`
	ResetPending    bool       `json:"reset_pending"`
	Cursor          int64      `json:"cursor"`
	CaughtUpThrough *time.Time `json:"caught_up_through,omitempty"`
	// LagSeconds is now minus caught_up_through; absent before the first
	// complete pass.
	LagSeconds    *float64   `json:"lag_seconds,omitempty"`
	LastPassAt    *time.Time `json:"last_pass_at,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
	LastErrorAt   *time.Time `json:"last_error_at,omitempty"`
	CopiedTotal   int64      `json:"copied_total"`
	Resets        int64      `json:"resets"`
	PendingRows   int64      `json:"pending_rows"`
	PendingCapped bool       `json:"pending_rows_capped"`
	OpenGaps      int64      `json:"open_gaps"`
	// OldestGapSeconds is the age of the oldest open gap: a transaction
	// that has held an identifier that long, or a long transaction
	// elsewhere holding the snapshot horizon back.
	OldestGapSeconds *float64 `json:"oldest_gap_seconds,omitempty"`
	PendingChanges   int64    `json:"pending_changes"`
	// OrganizationBackfillPending: rows copied by an earlier release are
	// still being copied again with their organization (migration 214);
	// reads stay on PostgreSQL until it ends.
	OrganizationBackfillPending bool `json:"organization_backfill_pending,omitempty"`
}

const analyticsRowColumns = `id,occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens,tags,coalesce(owner_kind,''),coalesce(owner_id,''),coalesce(project_id,''),coalesce(key_created_by,''),coalesce(end_user,''),ttfb_ms,coalesce(session_id,''),attempts,coalesce(timeout_kind,''),coalesce(requested_model,''),coalesce(service_tier,''),coalesce(error_code,''),coalesce(guardrail_blocked,''),coalesce(origin,''),coalesce(helper_kind,''),coalesce(parent_request_id,''),coalesce(batch_id,''),coalesce(organization_id,''),coalesce(prompt_id,''),coalesce(prompt_revision,0),coalesce(prompt_source,''),coalesce(prompt_label,''),coalesce(stream_settle,'')`

// analyticsGapRowsSQL reads the committed rows of the open gap ranges with
// one index range scan per range, over every open range (a bound here
// would let the expiry below close ranges it never read). Both subqueries
// are fenced with OFFSET 0 so the planner cannot flatten them into a join that walks the
// whole events index in id order, which it chose for an empty or small gap
// table (measured: the copy fell to ~2,000 events/s at 10M events).
const analyticsGapRowsSQL = `SELECT e.* FROM (SELECT from_id,to_id FROM gateway_analytics_copy_gaps OFFSET 0) g
 CROSS JOIN LATERAL (SELECT ` + analyticsRowColumns + ` FROM gateway_usage_events WHERE id BETWEEN g.from_id AND g.to_id OFFSET 0) e ORDER BY 1 LIMIT $1`

// gapSettle covers the instant between a transaction taking its identifier
// and taking its transaction ID, which the snapshot test cannot see.
const gapSettle = 30 * time.Second

// v159: copy state, open gap ranges and the change log with its triggers.
func migrateAnalyticsCopy(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=159)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_analytics_copy_state(
 id SMALLINT PRIMARY KEY CHECK(id=1),
 enabled BOOLEAN NOT NULL DEFAULT false,
 truncate_pending BOOLEAN NOT NULL DEFAULT false,
 cursor_id BIGINT NOT NULL DEFAULT 0 CHECK(cursor_id>=0),
 caught_up_through TIMESTAMPTZ,
 last_pass_at TIMESTAMPTZ,
 last_error TEXT CHECK(last_error ~ '^[a-z][a-z0-9_]{0,63}$'),
 last_error_at TIMESTAMPTZ,
 copied_total BIGINT NOT NULL DEFAULT 0 CHECK(copied_total>=0),
 resets BIGINT NOT NULL DEFAULT 0 CHECK(resets>=0),
 enable_xid xid8);
INSERT INTO gateway_analytics_copy_state(id) VALUES(1);
CREATE TABLE gateway_analytics_copy_gaps(
 from_id BIGINT PRIMARY KEY,
 to_id BIGINT NOT NULL,
 first_seen TIMESTAMPTZ NOT NULL,
 fence_xid xid8 NOT NULL,
 CHECK(from_id>0 AND to_id>=from_id));
CREATE TABLE gateway_analytics_copy_changes(
 seq BIGSERIAL PRIMARY KEY,
 event_id BIGINT NOT NULL,
 logged_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
CREATE FUNCTION gateway_analytics_copy_log() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF EXISTS (SELECT 1 FROM gateway_analytics_copy_state WHERE id=1 AND enabled) THEN
  INSERT INTO gateway_analytics_copy_changes(event_id) SELECT id FROM changed_rows;
 END IF;
 RETURN NULL;
END $$;
CREATE TRIGGER gateway_analytics_copy_update AFTER UPDATE ON gateway_usage_events REFERENCING OLD TABLE AS changed_rows FOR EACH STATEMENT EXECUTE FUNCTION gateway_analytics_copy_log();
CREATE TRIGGER gateway_analytics_copy_delete AFTER DELETE ON gateway_usage_events REFERENCING OLD TABLE AS changed_rows FOR EACH STATEMENT EXECUTE FUNCTION gateway_analytics_copy_log();
INSERT INTO gateway_schema_migrations(version) VALUES(159)`)
	return e
}

// usageCopyCursor is the cursor column of the usage copy's state. Migration
// 214 renamed it from cursor_id.
const usageCopyCursor = "copied_through_id"

// migrateCopyOrganization (v214): the copied request
// log rows carry the organization the request ran in, so the read store
// can keep a team's past spend with the organization it was in.
//
//   - The cursor column is renamed. A replica still running the earlier
//     release would go on copying rows without their organization, and a
//     row copied that way counts for whatever organization its team is in
//     later. Its passes now fail (logged as analytics_copy_failed, and its
//     copy status view answers 503) until it is replaced, and the replicas
//     of this release do all the copying.
//   - Rows the earlier release already copied are copied again with their
//     organization by BackfillCopyOrganization, from the first identifier
//     to the newest request log row of this moment: past the cursor, since
//     a pass of that release that was interrupted after its write left
//     rows in the read store which the cursor does not cover (a queued row
//     not copied yet is simply copied). Only rows that record an organization
//     are queued: a deployment that never had organizations on queues
//     none. Until that ends the read store is not used for reads
//     (AnalyticsCopyFreshness). A copy that is off, or about to start
//     over, has nothing to repair.
func migrateCopyOrganization(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=214)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_analytics_copy_state RENAME COLUMN cursor_id TO `+usageCopyCursor+`;
CREATE TABLE gateway_analytics_copy_organization(
 id SMALLINT PRIMARY KEY CHECK(id=1),
 cursor_id BIGINT NOT NULL DEFAULT 0 CHECK(cursor_id>=0),
 target_id BIGINT NOT NULL CHECK(target_id>=0),
 resets BIGINT NOT NULL,
 queued BIGINT NOT NULL DEFAULT 0 CHECK(queued>=0),
 started_at TIMESTAMPTZ,
 finished_at TIMESTAMPTZ);
INSERT INTO gateway_analytics_copy_organization(id,target_id,resets,finished_at)
 SELECT 1,CASE WHEN enabled AND NOT truncate_pending AND `+usageCopyCursor+`>0 THEN (SELECT coalesce(max(id),0) FROM gateway_usage_events) ELSE 0 END,resets,
  CASE WHEN enabled AND NOT truncate_pending AND `+usageCopyCursor+`>0 THEN NULL ELSE clock_timestamp() END
 FROM gateway_analytics_copy_state WHERE id=1;
INSERT INTO gateway_schema_migrations(version) VALUES(214)`)
	return e
}

// BackfillCopyOrganization queues the next rows an earlier release copied
// without their organization: at most one span of identifiers that holds
// any. Each row that records an organization enters the copy's change
// log, and the next pass replaces it in the read store with its current
// row. The cursor moves in the same transaction, so an interrupted run
// repeats nothing and loses nothing; replicas take the state row in turn.
// It ends at the newest request log row of migration 214, or at once when
// the copy has started over since (a full copy by this release already
// carries the organization). While the change log already holds a span of
// rows (the passes are failing, or behind), nothing more is queued: the
// backfill never adds to a backlog. It returns the rows queued and whether
// the backfill is finished.
func (s *Store) BackfillCopyOrganization(ctx context.Context, span int64) (int64, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)
	var cursor, target int64
	var finished, current bool
	err = tx.QueryRow(ctx, `SELECT b.cursor_id,b.target_id,b.finished_at IS NOT NULL,st.enabled AND NOT st.truncate_pending AND st.resets=b.resets
 FROM gateway_analytics_copy_organization b JOIN gateway_analytics_copy_state st ON st.id=1 WHERE b.id=1 FOR UPDATE OF b SKIP LOCKED`).Scan(&cursor, &target, &finished, &current)
	if errors.Is(err, pgx.ErrNoRows) {
		// Another replica holds the row.
		return 0, false, nil
	}
	if err != nil || finished {
		return 0, finished, err
	}
	if !current || cursor >= target {
		if _, err = tx.Exec(ctx, `UPDATE gateway_analytics_copy_organization SET finished_at=clock_timestamp() WHERE id=1`); err != nil {
			return 0, false, err
		}
		return 0, true, tx.Commit(ctx)
	}
	span = max(span, 1)
	var waiting int64
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM gateway_analytics_copy_changes LIMIT $1) c`, span).Scan(&waiting); err != nil || waiting >= span {
		return 0, false, err
	}
	var queued int64
	// Spans with no such row cost one index range scan each and are
	// passed in the same call, up to copyOrganizationSpans of them, so a
	// long history written with organizations off is crossed in a few
	// calls; the call stops at the first span that queued rows, which the
	// next copy pass applies before more are queued.
	for spans := 0; spans < copyOrganizationSpans && cursor < target && queued == 0; spans++ {
		next := min(cursor+span, target)
		tag, err := tx.Exec(ctx, `INSERT INTO gateway_analytics_copy_changes(event_id) SELECT id FROM gateway_usage_events WHERE id>$1 AND id<=$2 AND organization_id IS NOT NULL AND organization_id<>'' ORDER BY id`, cursor, next)
		if err != nil {
			return 0, false, err
		}
		cursor, queued = next, tag.RowsAffected()
	}
	done := cursor >= target
	if _, err = tx.Exec(ctx, `UPDATE gateway_analytics_copy_organization SET cursor_id=$1,queued=queued+$2,started_at=coalesce(started_at,clock_timestamp()),finished_at=CASE WHEN $3 THEN clock_timestamp() END WHERE id=1`, cursor, queued, done); err != nil {
		return 0, false, err
	}
	return queued, done, tx.Commit(ctx)
}

// copyOrganizationSpans bounds the identifier spans one backfill call
// crosses when none of them holds a row to queue.
const copyOrganizationSpans = 200

// CopyAnalyticsPass runs one pass of the copy into sink.
func (s *Store) CopyAnalyticsPass(ctx context.Context, sink AnalyticsSink, o AnalyticsCopyOptions) (AnalyticsCopyPass, error) {
	return copyPass(ctx, s, usageCopyStream, o, func(tx pgx.Tx) copySink[AnalyticsRow] {
		if o.Charges {
			return chargeSink{AnalyticsSink: sink, tx: tx}
		}
		return sink
	})
}

// copyStream names one copied table and its copy state (added the
// spans to the usage events): the same cursor, gap and change-log pass
// runs over either.
type copyStream[R any] struct {
	// state, gaps and changes are the stream's tables; cursor is the
	// state's cursor column.
	state, gaps, changes, cursor string
	// after reads rows after a cursor ($1) up to a bound ($2); gapRows the
	// committed rows of the open gap ranges ($1 bound); byIDs the current
	// rows of identifiers ($1 bigint[]); count the rows after the cursor,
	// for the status.
	after, gapRows, byIDs, pendingCount string
	scan                                func(pgx.Rows) (R, error)
	id                                  func(R) int64
}

// copySink is the read store side of one stream.
type copySink[R any] interface {
	Reset(ctx context.Context) error
	Present(ctx context.Context, ids []int64) (map[int64]bool, error)
	Insert(ctx context.Context, rows []R) error
	Delete(ctx context.Context, ids []int64) error
}

var usageCopyStream = copyStream[AnalyticsRow]{
	state: "gateway_analytics_copy_state", gaps: "gateway_analytics_copy_gaps", changes: "gateway_analytics_copy_changes", cursor: usageCopyCursor,
	after:        `SELECT ` + analyticsRowColumns + ` FROM gateway_usage_events WHERE id > $1 ORDER BY id LIMIT $2`,
	gapRows:      analyticsGapRowsSQL,
	byIDs:        `SELECT ` + analyticsRowColumns + ` FROM gateway_usage_events WHERE id=ANY($1::bigint[]) ORDER BY id`,
	pendingCount: `(SELECT count(*) FROM (SELECT 1 FROM gateway_usage_events e WHERE e.id>st.` + usageCopyCursor + ` LIMIT 100001) p)`,
	scan:         scanAnalyticsRow,
	id:           func(r AnalyticsRow) int64 { return r.ID },
}

// copyPass runs one pass of a stream. sinkFor wraps the sink with the
// pass's own transaction when a stream reads more rows for each insert.
func copyPass[R any](ctx context.Context, s *Store, st copyStream[R], o AnalyticsCopyOptions, sinkFor func(pgx.Tx) copySink[R]) (AnalyticsCopyPass, error) {
	var out AnalyticsCopyPass
	if o.BatchSize <= 0 {
		o.BatchSize = 5000
	}
	if o.MaxGaps <= 0 {
		o.MaxGaps = 50000
	}
	if o.GapSettle <= 0 {
		o.GapSettle = gapSettle
	}
	pool, err := s.copyPool.get(ctx, s.pool)
	if err != nil {
		return out, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(context.Background())
	sink := sinkFor(tx)
	var enabled, truncate bool
	var settled *bool
	var started time.Time
	var horizon string
	// horizon is the snapshot xmin before any read of this pass: every
	// transaction below it has ended, so its rows are visible to the reads.
	err = tx.QueryRow(ctx, `SELECT enabled,truncate_pending,`+st.cursor+`,clock_timestamp(),pg_snapshot_xmin(pg_current_snapshot())::text,
 enable_xid<pg_snapshot_xmin(pg_current_snapshot()) FROM `+st.state+` WHERE id=1 FOR UPDATE SKIP LOCKED`).Scan(&enabled, &truncate, &out.Cursor, &started, &horizon, &settled)
	if errors.Is(err, pgx.ErrNoRows) {
		out.Busy = true
		return out, nil
	}
	if err != nil {
		return out, err
	}
	if !enabled {
		// Enabling commits first, so the triggers log every change made
		// while the read store is emptied and filled again. enable_xid (this
		// transaction's ID) lets the next step wait until every older
		// transaction has ended: their statements ran before the enable,
		// and the triggers did not log them.
		if _, err = tx.Exec(ctx, `DELETE FROM `+st.gaps+`; DELETE FROM `+st.changes+`;
UPDATE `+st.state+` SET enabled=true,truncate_pending=true,`+st.cursor+`=0,caught_up_through=NULL,resets=resets+1,last_pass_at=clock_timestamp(),enable_xid=pg_current_xact_id() WHERE id=1`); err != nil {
			return out, err
		}
		out.Enabled, out.Cursor, out.More = true, 0, true
		return out, tx.Commit(ctx)
	}
	if truncate {
		if settled == nil || !*settled {
			// A transaction older than the enable is still open; its
			// update or delete may not be logged, so nothing is read yet.
			out.Waiting = true
			return out, tx.Commit(ctx)
		}
		if err = sink.Reset(ctx); err != nil {
			return out, err
		}
		if _, err = tx.Exec(ctx, `UPDATE `+st.state+` SET truncate_pending=false,last_pass_at=clock_timestamp(),last_error=NULL WHERE id=1`); err != nil {
			return out, err
		}
		out.Truncated, out.More = true, true
		return out, tx.Commit(ctx)
	}
	// 1. Changes: delete in the read store, then insert the current rows.
	changed, err := applyCopyChanges(ctx, tx, st, sink, o.BatchSize)
	if err != nil {
		return out, err
	}
	out.Changed = changed
	// 2. Open gaps: copy what committed since and take those identifiers
	// out of their ranges; then close the ranges no open transaction can
	// still fill.
	var anyGap bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM `+st.gaps+`)`).Scan(&anyGap); err != nil {
		return out, err
	}
	var gapRows []R
	if anyGap {
		// The estimates of this join are far off; JIT compilation would
		// cost more than the read.
		if _, err = tx.Exec(ctx, `SET LOCAL jit = off`); err != nil {
			return out, err
		}
		if gapRows, err = queryCopyRows(ctx, tx, st, st.gapRows, o.BatchSize); err != nil {
			return out, err
		}
	}
	n, err := insertAbsent(ctx, st, sink, gapRows)
	if err != nil {
		return out, err
	}
	out.Copied += n
	if err = splitCopyGaps(ctx, tx, st.gaps, copyIDs(st, gapRows)); err != nil {
		return out, err
	}
	gapsFull := len(gapRows) == o.BatchSize
	if !gapsFull {
		// Only when every committed row of the open ranges was read: a
		// range closes once the horizon taken before that read passed
		// its recorded fence. Age alone never closes one.
		if _, err = tx.Exec(ctx, `DELETE FROM `+st.gaps+` WHERE first_seen < $1::timestamptz - $2::bigint*interval '1 millisecond' AND fence_xid < $3::xid8`, started, o.GapSettle.Milliseconds(), horizon); err != nil {
			return out, err
		}
	}
	// 3. New rows after the cursor.
	var openGaps int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM `+st.gaps).Scan(&openGaps); err != nil {
		return out, err
	}
	var rows []R
	blocked := openGaps >= o.MaxGaps
	if !blocked {
		if rows, err = queryCopyRows(ctx, tx, st, st.after, out.Cursor, o.BatchSize); err != nil {
			return out, err
		}
	}
	if n, err = insertAbsent(ctx, st, sink, rows); err != nil {
		return out, err
	}
	out.Copied += n
	if len(rows) > 0 {
		var gapFrom, gapTo []int64
		previous := out.Cursor
		for _, r := range rows {
			if id := st.id(r); id > previous+1 {
				gapFrom, gapTo = append(gapFrom, previous+1), append(gapTo, id-1)
			}
			previous = st.id(r)
		}
		if len(gapFrom) > 0 {
			// The fence is this pass's own transaction ID, taken after the
			// read: every transaction that could still commit one of these
			// identifiers already had a smaller ID. (A snapshot's xmax would
			// not do: it is one past the newest completed transaction, and a
			// running one may be above it.)
			if _, err = tx.Exec(ctx, `INSERT INTO `+st.gaps+`(from_id,to_id,first_seen,fence_xid)
SELECT f,t,$3,pg_current_xact_id() FROM unnest($1::bigint[],$2::bigint[]) AS g(f,t) ON CONFLICT (from_id) DO NOTHING`, gapFrom, gapTo, started); err != nil {
				return out, err
			}
		}
		out.Cursor = st.id(rows[len(rows)-1])
	}
	// More: a bound stopped a pass that made progress, so the next one
	// follows at once. Blocked (too many open ranges) waits the interval.
	out.More = len(rows) == o.BatchSize || gapsFull || changed == o.BatchSize
	out.Blocked = blocked
	drained := !out.More && !blocked
	// A drained pass moves caught_up_through to its own start.
	if _, err = tx.Exec(ctx, `UPDATE `+st.state+` SET `+st.cursor+`=$1,copied_total=copied_total+$2,last_pass_at=clock_timestamp(),last_error=NULL,
 caught_up_through=CASE WHEN $3 THEN $4::timestamptz ELSE caught_up_through END WHERE id=1`, out.Cursor, out.Copied, drained, started); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

func copyIDs[R any](st copyStream[R], rows []R) []int64 {
	ids := make([]int64, len(rows))
	for i, r := range rows {
		ids[i] = st.id(r)
	}
	return ids
}

// splitCopyGaps takes copied identifiers out of their open ranges, so
// a later pass reads the rest of a range instead of the same rows again.
func splitCopyGaps(ctx context.Context, tx pgx.Tx, gaps string, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT g.from_id,g.to_id,g.first_seen,g.fence_xid::text FROM `+gaps+` g
 WHERE EXISTS (SELECT 1 FROM unnest($1::bigint[]) i WHERE i BETWEEN g.from_id AND g.to_id) ORDER BY g.from_id`, ids)
	if err != nil {
		return err
	}
	type gap struct {
		from, to int64
		seen     time.Time
		xmax     string
	}
	var hit []gap
	for rows.Next() {
		var g gap
		if err = rows.Scan(&g.from, &g.to, &g.seen, &g.xmax); err != nil {
			rows.Close()
			return err
		}
		hit = append(hit, g)
	}
	rows.Close()
	if err = rows.Err(); err != nil || len(hit) == 0 {
		return err
	}
	var drop, from, to []int64
	var seen []time.Time
	var xmax []string
	k := 0 // ids are ascending, ranges are disjoint and ascending
	for _, g := range hit {
		drop = append(drop, g.from)
		next := g.from
		for k < len(ids) && ids[k] < g.from {
			k++
		}
		for ; k < len(ids) && ids[k] <= g.to; k++ {
			if ids[k] > next {
				from, to, seen, xmax = append(from, next), append(to, ids[k]-1), append(seen, g.seen), append(xmax, g.xmax)
			}
			next = ids[k] + 1
		}
		if next <= g.to {
			from, to, seen, xmax = append(from, next), append(to, g.to), append(seen, g.seen), append(xmax, g.xmax)
		}
	}
	if _, err = tx.Exec(ctx, `DELETE FROM `+gaps+` WHERE from_id=ANY($1::bigint[])`, drop); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO `+gaps+`(from_id,to_id,first_seen,fence_xid) SELECT f,t,s,x::xid8 FROM unnest($1::bigint[],$2::bigint[],$3::timestamptz[],$4::text[]) AS g(f,t,s,x)`, from, to, seen, xmax)
	return err
}

func applyCopyChanges[R any](ctx context.Context, tx pgx.Tx, st copyStream[R], sink copySink[R], limit int) (int, error) {
	rows, err := tx.Query(ctx, `SELECT seq,event_id FROM `+st.changes+` ORDER BY seq LIMIT $1`, limit)
	if err != nil {
		return 0, err
	}
	var seqs, ids []int64
	seen := map[int64]bool{}
	for rows.Next() {
		var seq, id int64
		if err = rows.Scan(&seq, &id); err != nil {
			rows.Close()
			return 0, err
		}
		seqs = append(seqs, seq)
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil || len(seqs) == 0 {
		return 0, err
	}
	if err = sink.Delete(ctx, ids); err != nil {
		return 0, err
	}
	current, err := queryCopyRows(ctx, tx, st, st.byIDs, ids)
	if err != nil {
		return 0, err
	}
	if len(current) > 0 {
		if err = sink.Insert(ctx, current); err != nil {
			return 0, err
		}
	}
	if _, err = tx.Exec(ctx, `DELETE FROM `+st.changes+` WHERE seq=ANY($1::bigint[])`, seqs); err != nil {
		return 0, err
	}
	return len(seqs), nil
}

func insertAbsent[R any](ctx context.Context, st copyStream[R], sink copySink[R], rows []R) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	present, err := sink.Present(ctx, copyIDs(st, rows))
	if err != nil {
		return 0, err
	}
	missing := rows[:0:0]
	for _, r := range rows {
		if !present[st.id(r)] {
			missing = append(missing, r)
		}
	}
	if len(missing) == 0 {
		return 0, nil
	}
	return len(missing), sink.Insert(ctx, missing)
}

func queryCopyRows[R any](ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, st copyStream[R], sql string, args ...any) ([]R, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []R
	for rows.Next() {
		r, err := st.scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func scanAnalyticsRow(rows pgx.Rows) (AnalyticsRow, error) {
	var r AnalyticsRow
	e := &r.UsageEvent
	err := rows.Scan(&r.ID, &e.At, &e.RequestID, &e.TraceID, &e.Principal, &e.KeyID, &e.Team, &e.Operation, &e.Model, &e.Provider, &e.Status, &e.DurationMS, &e.InputTokens, &e.OutputTokens, &e.Tags, &e.OwnerKind, &e.OwnerID, &e.ProjectID, &e.KeyCreatedBy, &e.EndUser, &e.TTFBMS, &e.SessionID, &e.Attempts, &e.TimeoutKind, &e.RequestedModel, &e.ServiceTier, &e.ErrorCode, &e.GuardrailBlocked, &e.Origin, &e.HelperKind, &e.ParentRequestID, &e.BatchID, &e.Organization, &e.PromptID, &e.PromptRevision, &e.PromptSource, &e.PromptLabel, &e.StreamSettle)
	return r, err
}

// DisableAnalyticsCopy turns the change log off when no purpose reads the
// copy any more; the next enable empties the read store and copies again,
// because changes made meanwhile were not logged.
// It acts only when no pass ran for idle, so a replica whose view lags
// (configuration not yet refreshed, a block missing on one pod) does not
// empty the read store under replicas that still copy.
func (s *Store) DisableAnalyticsCopy(ctx context.Context, idle time.Duration) (bool, error) {
	return disableCopy(ctx, s, usageCopyStream.state, usageCopyStream.gaps, usageCopyStream.changes, idle)
}

func disableCopy(ctx context.Context, s *Store, state, gaps, changes string, idle time.Duration) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(context.Background())
	var enabled bool
	if err = tx.QueryRow(ctx, `SELECT enabled AND (last_pass_at IS NULL OR last_pass_at < clock_timestamp()-$1::bigint*interval '1 millisecond') FROM `+state+` WHERE id=1 FOR UPDATE`, idle.Milliseconds()).Scan(&enabled); err != nil || !enabled {
		return false, err
	}
	if _, err = tx.Exec(ctx, `UPDATE `+state+` SET enabled=false,truncate_pending=false,caught_up_through=NULL,last_pass_at=clock_timestamp() WHERE id=1;
DELETE FROM `+gaps+`; DELETE FROM `+changes); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// RecordAnalyticsCopyError keeps the class of the latest failed pass.
func (s *Store) RecordAnalyticsCopyError(ctx context.Context, class string) error {
	return recordCopyError(ctx, s, usageCopyStream.state, class)
}

func recordCopyError(ctx context.Context, s *Store, state, class string) error {
	pool, err := s.copyPool.get(ctx, s.pool)
	if err != nil {
		return err
	}
	_, err = pool.Exec(ctx, `UPDATE `+state+` SET last_error=$1,last_error_at=clock_timestamp() WHERE id=1`, class)
	return err
}

// AnalyticsCopyFreshness says whether the copy is complete up to a moment
// within maxLag; lag is nil before the first complete pass. changesWaiting
// reports a change (redaction or delete) logged more than changeWait ago
// and not applied yet: reads then stay on PostgreSQL, so a deleted end
// user does not linger in ClickHouse answers. The copy is not usable
// either while rows of an earlier release still wait to be copied again
// with their organization (migration 214): until then the read store
// could not tell a moved team's earlier rows from its later ones.
func (s *Store) AnalyticsCopyFreshness(ctx context.Context, changeWait time.Duration) (usable bool, lag *time.Duration, changesWaiting bool, err error) {
	var ready bool
	var through, oldestChange *time.Time
	var now time.Time
	if err = s.pool.QueryRow(ctx, `SELECT enabled AND NOT truncate_pending AND EXISTS(SELECT 1 FROM gateway_analytics_copy_organization WHERE id=1 AND finished_at IS NOT NULL),caught_up_through,clock_timestamp(),(SELECT logged_at FROM gateway_analytics_copy_changes ORDER BY seq LIMIT 1) FROM gateway_analytics_copy_state WHERE id=1`).Scan(&ready, &through, &now, &oldestChange); err != nil {
		return false, nil, false, err
	}
	if !ready || through == nil {
		return false, nil, false, nil
	}
	d := now.Sub(*through)
	return true, &d, oldestChange != nil && now.Sub(*oldestChange) > changeWait, nil
}

// AnalyticsCopyStatus reads the state for the API and console. The pending
// row count stops at 100000 so a large backlog stays cheap to report.
func (s *Store) AnalyticsCopyStatus(ctx context.Context) (AnalyticsCopyStatus, error) {
	v, err := copyStatus(ctx, s, usageCopyStream.state, usageCopyStream.cursor, usageCopyStream.gaps, usageCopyStream.changes, usageCopyStream.pendingCount)
	if err != nil {
		return v, err
	}
	err = s.pool.QueryRow(ctx, `SELECT finished_at IS NULL FROM gateway_analytics_copy_organization WHERE id=1`).Scan(&v.OrganizationBackfillPending)
	return v, err
}

func copyStatus(ctx context.Context, s *Store, state, cursor, gaps, changes, pending string) (AnalyticsCopyStatus, error) {
	var v AnalyticsCopyStatus
	var now time.Time
	err := s.pool.QueryRow(ctx, `SELECT st.enabled,st.truncate_pending,st.`+cursor+`,st.caught_up_through,st.last_pass_at,coalesce(st.last_error,''),st.last_error_at,st.copied_total,st.resets,clock_timestamp(),
 `+pending+`,
 (SELECT count(*) FROM `+gaps+`),(SELECT count(*) FROM `+changes+`),
 (SELECT extract(epoch FROM clock_timestamp()-min(first_seen))::float8 FROM `+gaps+`)
 FROM `+state+` st WHERE st.id=1`).Scan(&v.Enabled, &v.ResetPending, &v.Cursor, &v.CaughtUpThrough, &v.LastPassAt, &v.LastError, &v.LastErrorAt, &v.CopiedTotal, &v.Resets, &now, &v.PendingRows, &v.OpenGaps, &v.PendingChanges, &v.OldestGapSeconds)
	if err != nil {
		return v, err
	}
	if v.PendingRows > 100000 {
		v.PendingRows, v.PendingCapped = 100000, true
	}
	if !v.Enabled {
		v.PendingRows, v.PendingCapped = 0, false
	}
	if v.CaughtUpThrough != nil {
		lag := now.Sub(*v.CaughtUpThrough).Seconds()
		v.LagSeconds = &lag
	}
	return v, nil
}

// OrganizationTeams lists the teams of an organization, for a read store
// that cannot join gateway_teams (the OrganizationTeamFilter value).
func (s *Store) OrganizationTeams(ctx context.Context, organizationID string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT id FROM gateway_teams WHERE organization_id=$1 ORDER BY id`, organizationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// copyPool holds one connection with the request pool's settings, for the
// copy only. The pass keeps a transaction open while it writes to
// ClickHouse; on the shared pool a slow ClickHouse would take a connection
// from durable receipts at saturation (measured at c=32).
type copyPool struct {
	mu   sync.Mutex
	pool *pgxpool.Pool
}

func (c *copyPool) get(ctx context.Context, shared *pgxpool.Pool) (*pgxpool.Pool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pool != nil {
		return c.pool, nil
	}
	cfg := sidePoolConfig(shared)
	cfg.MaxConns, cfg.MinConns = 1, 0
	cfg.ConnConfig.RuntimeParams["application_name"] = "m7gtw-analytics-copy"
	p, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	c.pool = p
	return p, nil
}

func (c *copyPool) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pool != nil {
		c.pool.Close()
		c.pool = nil
	}
}

// UsageRowsForRequests reads, from the request log, the rows of the given
// requests (request ID and team) that occurred in [from, to), shaped as the
// analytics store copy holds them. It stands in for the copy when an
// evaluation breakdown by request fields (model, route, ...) runs on
// results the analytics store holds while analytics_store_usage is off, so
// the answer is the one the copy would give. Keys are read in batches.
func (s *Store) UsageRowsForRequests(ctx context.Context, from, to time.Time, keys []RequestKey) ([]AnalyticsRow, error) {
	out := []AnalyticsRow{}
	const batch = 5000
	for start := 0; start < len(keys); start += batch {
		part := keys[start:min(start+batch, len(keys))]
		ids, teams := make([]string, len(part)), make([]string, len(part))
		for i, k := range part {
			ids[i], teams[i] = k.RequestID, k.Team
		}
		rows, err := s.pool.Query(ctx, `SELECT `+analyticsRowColumns+` FROM gateway_usage_events
 WHERE occurred_at >= $1 AND occurred_at < $2 AND request_id = ANY($3::text[])
 AND (request_id, team) IN (SELECT * FROM unnest($3::text[], $4::text[]))`, from, to, ids, teams)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			r, err := scanAnalyticsRow(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// RequestKey names one request of one team.
type RequestKey struct {
	RequestID string
	Team      string
}
