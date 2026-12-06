package store

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var ErrRollupRange = errors.New("rollup range must be 1-90 whole UTC days")

// RollupDay aggregates one UTC day of persisted usage.
type RollupDay struct {
	Day          string `json:"day"`
	Requests     int64  `json:"requests"`
	Errors       int64  `json:"errors"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	DurationMS   int64  `json:"duration_ms_sum"`
}

type RollupModel struct {
	Model        string `json:"model"`
	Requests     int64  `json:"requests"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
}

type RollupReport struct {
	Days    []RollupDay   `json:"days"`
	Models  []RollupModel `json:"by_model"`
	BuiltAt *time.Time    `json:"built_at,omitempty"`
	Missing []string      `json:"missing_days"`
}

// v48 stores daily rollups keyed by every dimension analytics filters on.
func migrateRollups(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=48)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_usage_rollups(day DATE NOT NULL,team TEXT NOT NULL,key_id TEXT NOT NULL,model TEXT NOT NULL,provider TEXT NOT NULL,operation TEXT NOT NULL,requests BIGINT NOT NULL,errors BIGINT NOT NULL,input_tokens BIGINT NOT NULL,output_tokens BIGINT NOT NULL,duration_ms_sum BIGINT NOT NULL,built_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),PRIMARY KEY(day,team,key_id,model,provider,operation));
CREATE TABLE gateway_usage_rollup_days(day DATE PRIMARY KEY,built_at TIMESTAMPTZ NOT NULL);
INSERT INTO gateway_schema_migrations(version) VALUES(48)`)
	return e
}

func rollupBounds(from, to time.Time) (time.Time, time.Time, error) {
	from, to = from.UTC().Truncate(24*time.Hour), to.UTC().Truncate(24*time.Hour)
	if to.Before(from) || to.Sub(from) > 89*24*time.Hour {
		return from, to, ErrRollupRange
	}
	return from, to, nil
}

// v50 adds what analytics needs to answer from rollups exactly: principal as
// a dimension, success and token report counts. Old rows lack them, so the
// table is recreated empty and every day marker dropped: readers fall back to
// raw events until the job (or a rebuild) produces complete days again.
func migrateRollupReads(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=50)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `DROP TABLE gateway_usage_rollups;
DELETE FROM gateway_usage_rollup_days;
CREATE TABLE gateway_usage_rollups(day DATE NOT NULL,team TEXT NOT NULL,key_id TEXT NOT NULL,principal TEXT NOT NULL,model TEXT NOT NULL,provider TEXT NOT NULL,operation TEXT NOT NULL,requests BIGINT NOT NULL,success BIGINT NOT NULL,errors BIGINT NOT NULL,input_tokens BIGINT NOT NULL,output_tokens BIGINT NOT NULL,token_reports BIGINT NOT NULL,duration_ms_sum BIGINT NOT NULL,built_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),PRIMARY KEY(day,team,key_id,principal,model,provider,operation));
INSERT INTO gateway_schema_migrations(version) VALUES(50)`)
	return e
}

// migrateRollupOrganization (v213): the organization a
// request ran in joins the rollup key, so a day's rollup can answer for one
// organization and a team's past spend stays with the organization it was
// in. A rollup built before this migration says nothing of the
// organization, and counting it for the team's current one would hand a
// moved team's earlier spend to its new organization. So no earlier day is
// trusted any more: its marker is removed (readers answer that day from the
// request log, as for any day not built yet) and the day is queued in
// gateway_usage_rollup_rebuild, which RebuildPendingRollups works through
// one day per transaction.
//
// The migration itself reads only the day markers (one row per built day).
// The earlier rollup rows stay until their day is rebuilt and are reached
// by no read meanwhile. The primary key is rebuilt over them under the
// table lock: seconds per ten million rollup rows, during which rollup
// reads wait.
//
// organization_id has no default on purpose: a replica still running the
// earlier release fails its rollup build (logged, retried) instead of
// writing a day without the organization under a marker that says it is
// complete.
func migrateRollupOrganization(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=213)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_usage_rollup_rebuild(day DATE PRIMARY KEY);
INSERT INTO gateway_usage_rollup_rebuild(day) SELECT day FROM gateway_usage_rollup_days;
DELETE FROM gateway_usage_rollup_days;
ALTER TABLE gateway_usage_rollups ADD COLUMN organization_id TEXT NOT NULL DEFAULT '';
ALTER TABLE gateway_usage_rollups ALTER COLUMN organization_id DROP DEFAULT;
ALTER TABLE gateway_usage_rollups DROP CONSTRAINT gateway_usage_rollups_pkey, ADD PRIMARY KEY(day,team,organization_id,key_id,principal,model,provider,operation);
INSERT INTO gateway_schema_migrations(version) VALUES(213)`)
	return e
}

// migrateRollupStaging (v235) lets a queued day be rebuilt in slices. A
// day whose request log does not aggregate inside one run's time bound
// was rolled back at every run and stayed queued for good. Its queue row
// now carries the progress (as an hour count here; migration 238 makes it
// a time cursor) and staged_from, when the first slice began, and
// gateway_usage_rollup_stage holds the sums of the slices under the
// rollup's own key, out of every read. The staged rows go with their
// queue row (ON DELETE CASCADE): when the day is built, when retention
// removes it, and when a replica of the release before builds it whole.
func migrateRollupStaging(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=235)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_usage_rollup_rebuild ADD COLUMN staged_hours SMALLINT CHECK(staged_hours BETWEEN 0 AND 24), ADD COLUMN staged_from TIMESTAMPTZ;
CREATE TABLE gateway_usage_rollup_stage(day DATE NOT NULL REFERENCES gateway_usage_rollup_rebuild(day) ON DELETE CASCADE,team TEXT NOT NULL,organization_id TEXT NOT NULL,key_id TEXT NOT NULL,principal TEXT NOT NULL,model TEXT NOT NULL,provider TEXT NOT NULL,operation TEXT NOT NULL,requests BIGINT NOT NULL,success BIGINT NOT NULL,errors BIGINT NOT NULL,input_tokens BIGINT NOT NULL,output_tokens BIGINT NOT NULL,token_reports BIGINT NOT NULL,duration_ms_sum BIGINT NOT NULL,PRIMARY KEY(day,team,organization_id,key_id,principal,model,provider,operation));
INSERT INTO gateway_schema_migrations(version) VALUES(235)`)
	return e
}

// migrateRollupSlices (v238) replaces the hour count of a sliced rebuild by
// a time cursor and gives a day a memory of the slice width it needs.
//
// An hour that did not aggregate inside a run stayed queued for good, as a
// whole day did before slices: the unit of progress has to shrink until it
// fits. The queue row now says how far the day is staged (staged_through,
// NULL before the first slice), which holds for any width, and
// gateway_usage_rollup_slices says how wide the day's slices are. A day has
// a row there from the moment it exceeded its bound as one aggregate, and
// keeps it after it is built: every later build of that day, the periodic
// one included, goes straight to slices of the width that worked instead
// of spending a minute under the build lock to find out again. Retention
// removes the row with the day.
//
// staged_hours is translated (h hours staged become a cursor h hours into
// the day, at the hour width) and dropped: a replica of the release before
// then fails its queued steps (logged, retried) instead of staging an hour
// again over a cursor it cannot see.
func migrateRollupSlices(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=238)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_usage_rollup_slices(day DATE PRIMARY KEY,seconds INTEGER NOT NULL CHECK(seconds BETWEEN 1 AND 86400));
INSERT INTO gateway_usage_rollup_slices(day,seconds) SELECT day,3600 FROM gateway_usage_rollup_rebuild WHERE staged_hours IS NOT NULL;
ALTER TABLE gateway_usage_rollup_rebuild ADD COLUMN staged_through TIMESTAMPTZ;
UPDATE gateway_usage_rollup_rebuild SET staged_through=(day::timestamp AT TIME ZONE 'UTC')+staged_hours*interval '1 hour' WHERE staged_hours>0;
ALTER TABLE gateway_usage_rollup_rebuild DROP COLUMN staged_hours;
ALTER TABLE gateway_usage_rollup_rebuild ADD COLUMN requested_again BOOLEAN NOT NULL DEFAULT false;
INSERT INTO gateway_schema_migrations(version) VALUES(238)`)
	return e
}

// migrateRollupCalls (v395) adds calls to a rollup row: every row of
// the request log, helper calls and fallback attempts included. Token
// sums and token_reports are read from every row, while requests leaves
// those rows out, so "token coverage" computed as token_reports over
// requests passed 100%. calls is the denominator that matches.
//
// A day built before this migration does not know its calls, and zero
// would be a wrong value, so no earlier day is trusted any more, as in
// v213: its marker is removed (readers answer that day from the request
// log) and the day is queued for RebuildPendingRollups. A day that was
// being staged in slices starts again from its first slice, because the
// slices already staged did not count calls.
//
// calls has no default on purpose, as organization_id: a replica still
// running the earlier release fails its rollup build (logged, retried)
// instead of writing a day without calls under a marker that says it is
// complete.
//
// The migration takes the rollup build lock first. A build of that release
// that is running when the migration starts would otherwise commit its day
// marker after the markers were read here and before the column exists,
// and its rows would get calls 0 under a marker that says the day is
// complete. With the lock the migration waits for that build and then
// removes its marker with the others.
func migrateRollupCalls(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=395)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(714662130);
DELETE FROM gateway_usage_rollup_stage;
UPDATE gateway_usage_rollup_rebuild SET staged_through=NULL,staged_from=NULL,requested_again=false;
INSERT INTO gateway_usage_rollup_rebuild(day) SELECT day FROM gateway_usage_rollup_days ON CONFLICT(day) DO NOTHING;
DELETE FROM gateway_usage_rollup_days;
ALTER TABLE gateway_usage_rollups ADD COLUMN calls BIGINT NOT NULL DEFAULT 0;
ALTER TABLE gateway_usage_rollups ALTER COLUMN calls DROP DEFAULT;
ALTER TABLE gateway_usage_rollup_stage ADD COLUMN calls BIGINT NOT NULL DEFAULT 0;
ALTER TABLE gateway_usage_rollup_stage ALTER COLUMN calls DROP DEFAULT;
INSERT INTO gateway_schema_migrations(version) VALUES(395)`)
	return e
}

// rollupKey and rollupMeasures are the columns of a rollup row after its
// day; rollupEventKey and rollupEventSums compute them from request log
// rows. A row keeps the organization its requests ran in; requests that
// record none (organizations off) share the empty one, as in the request
// log. The whole-day build and the sliced one share these, so both count
// alike.
const (
	rollupKey      = `team,organization_id,key_id,principal,model,provider,operation`
	rollupMeasures = `requests,success,errors,input_tokens,output_tokens,token_reports,duration_ms_sum,calls`
	rollupEventKey = `team,COALESCE(organization_id,''),key_id,principal,model,provider,operation`
)

var rollupEventSums = `count(*) FILTER(WHERE ` + countedRequest("") + `),count(*) FILTER(WHERE ` + countedRequest("") + ` AND ` + succeededRow + `),count(*) FILTER(WHERE ` + countedRequest("") + ` AND ` + failedRow + `),COALESCE(sum(input_tokens),0),COALESCE(sum(output_tokens),0),count(*) FILTER(WHERE input_tokens IS NOT NULL OR output_tokens IS NOT NULL),COALESCE(sum(duration_ms) FILTER(WHERE ` + countedRequest("") + `),0),count(*)`

// rollupBuildSQL aggregates the request log of the whole UTC days [$1, $2]
// into rollup rows, and rollupDaysSQL marks those days built. They are
// statements of their own because the store benchmarks seed their rollups
// with the same text (bench_read_sql_test.go).
var rollupBuildSQL = `INSERT INTO gateway_usage_rollups(day,` + rollupKey + `,` + rollupMeasures + `)
		SELECT (occurred_at AT TIME ZONE 'UTC')::date,` + rollupEventKey + `,` + rollupEventSums + `
		FROM gateway_usage_events WHERE occurred_at>=$1 AND occurred_at<$2::timestamptz+interval '1 day'
		GROUP BY 1,2,3,4,5,6,7,8`

const rollupDaysSQL = `INSERT INTO gateway_usage_rollup_days(day,built_at) SELECT d::date,clock_timestamp() FROM generate_series($1::date,$2::date,interval '1 day') d ON CONFLICT(day) DO UPDATE SET built_at=EXCLUDED.built_at`

// RollupQueuedError is what BuildRollups returns when days of its range
// were left to the queued rebuild (RebuildPendingRollups) instead of being
// built by the call: the days that are built in slices, and every day of a
// range that did not fit the call's time bound. Err is what ended the
// build, nil when nothing failed and the days were only handed over.
type RollupQueuedError struct {
	Days int
	Err  error
}

func (e *RollupQueuedError) Error() string {
	text := "rollup rebuild queued for " + strconv.Itoa(e.Days) + " day(s)"
	if e.Err != nil {
		text += ": " + e.Err.Error()
	}
	return text
}

func (e *RollupQueuedError) Unwrap() error { return e.Err }

// BuildRollups replaces the rollups of whole UTC days [from, to] in one
// transaction under an advisory lock, so replicas never double count and a
// rebuild picks up late events and retention deletions.
//
// A day known to need slices (gateway_usage_rollup_slices) is not
// aggregated here: it is queued, and a pass already under way for it keeps
// what it staged. When ctx ends on a deadline while the aggregate runs,
// the range did not fit the caller's bound and would not fit it at the
// next call either: all its days are queued, and a range of one day is
// remembered as needing slices. In both cases the error is a
// *RollupQueuedError, RebuildPendingRollups finishes the work, and until
// a queued day is rebuilt its earlier rollup rows and marker, if any, stay
// as they were.
func (s *Store) BuildRollups(ctx context.Context, from, to time.Time) error {
	return s.buildRollupRange(ctx, from, to, 0)
}

// buildRollupRange is BuildRollups with an optional bound on each of its
// statements (zero: only ctx bounds them), which tests use to make a range
// that does not fit without depending on the clock.
func (s *Store) buildRollupRange(ctx context.Context, from, to time.Time, bound time.Duration) error {
	budget := stepBudget(ctx)
	from, to, err := rollupBounds(from, to)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Waiting for another builder is not evidence about this range: only
	// a bound that expires once the lock is held queues its days.
	if err = lockRollupBuild(ctx, tx); err != nil {
		return err
	}
	held := time.Now()
	queued, err := buildUnslicedLocked(ctx, tx, from, to, bound)
	if err == nil {
		if err = tx.Commit(ctx); err == nil && queued > 0 {
			return &RollupQueuedError{Days: queued}
		}
		return err
	}
	if !errors.Is(err, context.DeadlineExceeded) && !statementTimedOut(err) {
		return err
	}
	tx.Rollback(ctx)
	// ctx is spent; the queue write gets the bound the caller gave the
	// build.
	queue, cancel := detachedStep(ctx, budget)
	defer cancel()
	// A single day that used the whole bound goes straight to slices, now
	// and at every later build; in a longer range any one day may still
	// fit, so each is tried whole once by the queued rebuild. The slice
	// width is remembered for good, so it takes evidence about the day
	// itself: a statement the server ended on its bound, or a context
	// that ran out after the aggregate had the lock for as long as a
	// queued day gets. A context mostly spent waiting for the lock says
	// nothing, and the day is only queued.
	if from.Equal(to) && (statementTimedOut(err) || time.Since(held) >= rollupDayBound) {
		if _, e := s.pool.Exec(queue, `INSERT INTO gateway_usage_rollup_slices(day,seconds) VALUES($1::date,$2) ON CONFLICT(day) DO NOTHING`, from, rollupFirstSlice); e != nil {
			return errors.Join(err, e)
		}
	}
	if _, e := s.pool.Exec(queue, `INSERT INTO gateway_usage_rollup_rebuild(day) SELECT d::date FROM generate_series($1::date,$2::date,interval '1 day') d `+rollupRequeue, from, to); e != nil {
		return errors.Join(err, e)
	}
	return &RollupQueuedError{Days: int(to.Sub(from)/(24*time.Hour)) + 1, Err: err}
}

// buildUnslicedLocked builds the days of [from, to] that are built whole
// and queues the ones built in slices, whose number it returns, inside the
// caller's transaction, which holds the build lock.
func buildUnslicedLocked(ctx context.Context, tx pgx.Tx, from, to time.Time, bound time.Duration) (int, error) {
	rows, err := tx.Query(ctx, `SELECT day::timestamp AT TIME ZONE 'UTC' FROM gateway_usage_rollup_slices WHERE day BETWEEN $1::date AND $2::date ORDER BY day`, from, to)
	if err != nil {
		return 0, err
	}
	sliced, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		return 0, err
	}
	if len(sliced) > 0 {
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_usage_rollup_rebuild(day) SELECT day FROM gateway_usage_rollup_slices WHERE day BETWEEN $1::date AND $2::date `+rollupRequeue, from, to); err != nil {
			return 0, err
		}
	}
	// The days between two sliced ones are built as one range each.
	first := from
	for _, day := range append(sliced, to.Add(24*time.Hour)) {
		day = day.UTC()
		if day.After(first) {
			if err = buildRollupsLocked(ctx, tx, first, day.Add(-24*time.Hour), bound); err != nil {
				return 0, err
			}
		}
		first = day.Add(24 * time.Hour)
	}
	return len(sliced), nil
}

// rollupRequeue ends an insert into the rebuild queue. A day already there
// stays as it is, except one whose slices are being staged: a build asked
// for it after the pass began, so what the pass already staged may miss
// events written since. The pass is not thrown away (readers get its day
// when it ends); it is marked to run once more from the first slice.
const rollupRequeue = `ON CONFLICT(day) DO UPDATE SET requested_again=true WHERE gateway_usage_rollup_rebuild.staged_through IS NOT NULL AND NOT gateway_usage_rollup_rebuild.requested_again`

// lockRollupBuild serializes rollup builders of every replica for the
// rest of the transaction.
func lockRollupBuild(ctx context.Context, tx pgx.Tx) error {
	// A rebuild of many days, or the wait for another replica's, can
	// outlast the pool's statement_timeout; the caller's context is the
	// bound.
	if err := relaxStatementTimeout(ctx, tx); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(714662130)`)
	return err
}

// statementTimedOut reports a statement the server ended on its
// statement_timeout (or on a cancel request).
func statementTimedOut(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "57014"
}

// boundStatements gives each later statement of the transaction a
// statement_timeout; a bound of zero leaves them to the context.
func boundStatements(ctx context.Context, tx pgx.Tx, bound time.Duration) error {
	if bound <= 0 {
		return nil
	}
	// A statement that waits for a row lock (retention deletes queue rows
	// without the build lock) ends on lock_timeout first, a different
	// error from the bound: the wait says nothing about the aggregate, so
	// it must not read as "this range does not fit".
	ms := max(bound.Milliseconds(), 1)
	_, err := tx.Exec(ctx, `SET LOCAL statement_timeout=`+strconv.FormatInt(ms, 10)+`; SET LOCAL lock_timeout=`+strconv.FormatInt(max(ms/2, 1), 10))
	return err
}

// buildRollupsLocked replaces the rollups of [from, to] inside the
// caller's transaction, which holds the build lock. A positive bound is a
// statement_timeout for each of its statements.
func buildRollupsLocked(ctx context.Context, tx pgx.Tx, from, to time.Time, bound time.Duration) error {
	if err := boundStatements(ctx, tx, bound); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM gateway_usage_rollups WHERE day BETWEEN $1::date AND $2::date`, from, to); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, rollupBuildSQL, from, to); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, rollupDaysSQL, from, to); err != nil {
		return err
	}
	// A day built here no longer waits in the queue, and what was staged
	// for it goes with its queue row.
	_, err := tx.Exec(ctx, `DELETE FROM gateway_usage_rollup_rebuild WHERE day BETWEEN $1::date AND $2::date`, from, to)
	return err
}

// rollupDayBound is how long one aggregate of the queued rebuild may take:
// a queued day tried whole, and each slice of a day built in slices. It is
// a quarter of the gateway's run, so a day that exceeds it leaves most of
// that run to its slices.
const rollupDayBound = time.Minute

// rollupFirstSlice is the width, in seconds, of the slices of a day that
// exceeded rollupDayBound as one aggregate: an hour, a twenty-fourth of
// what did not fit. A slice that exceeds the bound in turn halves the
// day's width, down to one second.
const rollupFirstSlice = 3600

// rollupRebuildLimits bound one RebuildPendingRollups call. Tests set them
// so that what fits and what does not never depends on the clock.
type rollupRebuildLimits struct {
	days     int           // days to complete
	steps    int           // transactions to run; zero is no limit
	dayBound time.Duration // bound of a queued day tried whole
	// sliceBound is the bound of one slice of the given width in seconds
	// (zero: none); nil is rollupDayBound for every width.
	sliceBound func(seconds int) time.Duration
	// periodicFrom is the first day of the periodic build's lane; zero is
	// yesterday (UTC).
	periodicFrom time.Time
}

// RebuildPendingRollups rebuilds the queued days (those migration 213
// stopped trusting, those a BuildRollups could not finish in time and
// those it knows to need slices) until none is left, maxDays were rebuilt
// or ctx ends. It returns the days rebuilt, the slices staged and the days
// still queued.
//
// A day is first tried whole, in one transaction bounded by
// rollupDayBound: one aggregate over that day's request log rows, what the
// periodic build pays for it. Nearly every day ends there, which is why
// slices are not the rule: they would cost every ordinary day twenty-five
// transactions and a second write of its rows for nothing.
//
// A day that exceeds the bound is remembered in gateway_usage_rollup_slices
// and built in slices from then on, at this rebuild and at every later
// build of that day. Each transaction aggregates one slice of the day
// (the width that table holds, an hour at first) into
// gateway_usage_rollup_stage, adding to the sums the earlier slices left
// under the same key, and moves the cursor staged_through on the queue row
// to the slice's end; a last transaction replaces the day's rollup rows
// with the staged ones, writes the marker and drops the queue row. The
// swap moves rollup rows and reads no request log row, so it is bounded by
// the day's distinct keys. Until the swap, readers see the day as before:
// with no marker, from the request log; with the marker and rows of an
// earlier build, those.
//
// A slice is bounded by rollupDayBound as well. One that exceeds it is
// rolled back and the day's width is halved, durably, so the next step
// tries half the time span from the same cursor; the slices staged so far
// stay. The width only narrows: an hour needs at most twelve halvings to
// reach one second, each costing one bound, once for the day.
//
// What remains unbuilt: a day in which a single second of request log does
// not aggregate within rollupDayBound (one minute). Such a day stays
// queued with the progress it has, the run reports the timeout and moves
// on to the other days, and the next run tries that second again.
//
// Order. Queued days form two lanes: the periodic build's own days
// (yesterday and today, which it queues again every five minutes when they
// need slices) and the older ones. Within a lane the newest day goes
// first. While both lanes have days, the transactions of a run alternate
// between them, so a today that never stops being rebuilt takes half of a
// run at most and every older day is reached; an older day is queued again
// only by a manual rebuild, so that lane drains. A day whose step fails
// for a reason other than the end of the run is left out for the rest of
// the run: the days behind it go on, and the error is returned at the end.
//
// It is resumable by construction: the queue row is the state, every step
// commits its progress with its work, and a run that ends mid-step loses
// that step only. Replicas take turns on the build's advisory lock and
// each reads the progress under it, so a slice is staged once.
//
// Late events. The marker of a day built in slices carries the time its
// first slice began (staged_from), not the time of the swap. An event
// written into a span already staged is therefore not in the rollup, and
// the marker does not claim it: it is the same case as an event written
// after a whole-day build, and it is handled the same way. The settle
// rule (rollupSettle) trusts a day only when its build began ten minutes
// after the day ended; the periodic build queues today and yesterday for
// a new pass every five minutes once the pass before is swapped in; the
// manual rebuild does the same for any day. Not covered, as for any day:
// an event that arrives after its day stopped being yesterday stays out
// of the rollup until a manual rebuild of that day.
func (s *Store) RebuildPendingRollups(ctx context.Context, maxDays int) (rebuilt, slices, remaining int, err error) {
	return s.rebuildPendingRollups(ctx, rollupRebuildLimits{days: maxDays, dayBound: rollupDayBound})
}

func (s *Store) rebuildPendingRollups(ctx context.Context, limits rollupRebuildLimits) (rebuilt, slices, remaining int, err error) {
	if limits.periodicFrom.IsZero() {
		limits.periodicFrom = time.Now().UTC().Truncate(24 * time.Hour).Add(-24 * time.Hour)
	}
	var failed []time.Time // days left out for the rest of this run
	var failures []error
	older := false // whose turn it is: the periodic lane starts
	for steps := 0; rebuilt < limits.days && (limits.steps == 0 || steps < limits.steps); steps++ {
		did, day, e := s.rebuildPendingStep(ctx, limits, failed, older)
		older = !older
		if e != nil {
			// Without a day there was no step to leave out, and a run
			// that ended says nothing about the day it was on.
			if day.IsZero() || ctx.Err() != nil {
				err = e
				break
			}
			failed, failures = append(failed, day), append(failures, e)
			continue
		}
		if did == rollupQueueEmpty {
			break
		}
		switch did {
		case rollupDayBuilt:
			rebuilt++
		case rollupSliceStaged:
			slices++
		}
	}
	err = errors.Join(append(failures, err)...)
	if e := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_rollup_rebuild`).Scan(&remaining); e != nil && err == nil {
		err = e
	}
	return rebuilt, slices, remaining, err
}

type rollupStep int

const (
	rollupQueueEmpty rollupStep = iota // nothing left that this run may still try
	rollupDayBuilt
	rollupSliceStaged
	rollupDayMarked     // the day exceeded its bound and is built in slices from now on
	rollupSliceNarrowed // a slice exceeded its bound and the day's width was halved
	rollupDayGone       // retention removed the day while this step waited for its queue row
)

// rebuildPendingStep advances one queued day by one transaction: the
// newest of the lane whose turn it is (older: the days before
// limits.periodicFrom), or of the other lane when that one is empty,
// leaving out the days in failed. The day and its progress are read under
// the build's advisory lock, so a replica that waited for another's step
// takes the next one instead of repeating it. An error comes with the day
// it belongs to, or with the zero time when no day was reached.
func (s *Store) rebuildPendingStep(ctx context.Context, limits rollupRebuildLimits, failed []time.Time, older bool) (rollupStep, time.Time, error) {
	var day time.Time
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return rollupQueueEmpty, day, err
	}
	defer tx.Rollback(ctx)
	if err = lockRollupBuild(ctx, tx); err != nil {
		return rollupQueueEmpty, day, err
	}
	var through *time.Time
	var width *int
	err = tx.QueryRow(ctx, `SELECT q.day::timestamp AT TIME ZONE 'UTC',q.staged_through,w.seconds
		FROM gateway_usage_rollup_rebuild q LEFT JOIN gateway_usage_rollup_slices w ON w.day=q.day
		WHERE NOT q.day=ANY(COALESCE($1::date[],'{}')) ORDER BY ((q.day<$2::date)=$3) DESC,q.day DESC LIMIT 1`, failed, limits.periodicFrom, older).Scan(&day, &through, &width)
	if errors.Is(err, pgx.ErrNoRows) {
		return rollupQueueEmpty, day, nil
	}
	if err != nil {
		return rollupQueueEmpty, time.Time{}, err
	}
	// The day is bound as a date from the time's own calendar fields, so
	// it has to be the UTC day, not the same instant in the local zone.
	day = day.UTC()
	end := day.Add(24 * time.Hour)
	switch {
	case width == nil && through == nil:
		if err = buildRollupsLocked(ctx, tx, day, day, limits.dayBound); err == nil {
			return rollupDayBuilt, day, tx.Commit(ctx)
		}
		// Only the day's own bound says the day is too large; a run that
		// ended meanwhile says nothing about it.
		if !statementTimedOut(err) || ctx.Err() != nil {
			return rollupQueueEmpty, day, err
		}
		if err = tx.Rollback(ctx); err != nil {
			return rollupQueueEmpty, day, err
		}
		_, err = s.pool.Exec(ctx, `INSERT INTO gateway_usage_rollup_slices(day,seconds) VALUES($1::date,$2) ON CONFLICT(day) DO NOTHING`, day, rollupFirstSlice)
		return rollupDayMarked, day, err
	case through != nil && !through.Before(end):
		if err = swapStagedRollups(ctx, tx, day); err != nil {
			return rollupQueueEmpty, day, err
		}
		return rollupDayBuilt, day, tx.Commit(ctx)
	}
	// A cursor without a width is a queue row whose day lost its memory
	// (removed by hand): it goes on at the first width.
	seconds := rollupFirstSlice
	if width != nil {
		seconds = *width
	}
	from := day
	if through != nil {
		from = through.UTC()
	}
	bound := rollupDayBound
	if limits.sliceBound != nil {
		bound = limits.sliceBound(seconds)
	}
	queued, err := stageRollupSlice(ctx, tx, day, from, minTime(from.Add(time.Duration(seconds)*time.Second), end), bound)
	if err == nil {
		if !queued {
			return rollupDayGone, day, nil
		}
		return rollupSliceStaged, day, tx.Commit(ctx)
	}
	if !statementTimedOut(err) || ctx.Err() != nil {
		return rollupQueueEmpty, day, err
	}
	if seconds <= 1 {
		return rollupQueueEmpty, day, errors.Join(errors.New("rollup day "+day.Format("2006-01-02")+": the second from "+from.Format(time.RFC3339)+" does not aggregate within its bound"), err)
	}
	if err = tx.Rollback(ctx); err != nil {
		return rollupQueueEmpty, day, err
	}
	// Compared with the width this step read, so two replicas that both
	// saw the slice fail halve it once.
	_, err = s.pool.Exec(ctx, `INSERT INTO gateway_usage_rollup_slices(day,seconds) VALUES($1::date,$3) ON CONFLICT(day) DO UPDATE SET seconds=EXCLUDED.seconds WHERE gateway_usage_rollup_slices.seconds=$2`, day, seconds, seconds/2)
	return rollupSliceNarrowed, day, err
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// stageRollupSlice adds the request log of [from, to), a slice of the day,
// to the staged sums and moves the queue row's cursor to its end, in the
// caller's transaction; a positive bound is a statement_timeout for each
// of its statements. It reports false, having staged nothing, when the
// queue row is gone: retention does not take the build lock.
func stageRollupSlice(ctx context.Context, tx pgx.Tx, day, from, to time.Time, bound time.Duration) (bool, error) {
	if err := boundStatements(ctx, tx, bound); err != nil {
		return false, err
	}
	first := from.Equal(day)
	if first {
		// Rows staged for an earlier attempt at this day (a queue row
		// rewound by hand) would be counted twice.
		if _, err := tx.Exec(ctx, `DELETE FROM gateway_usage_rollup_stage WHERE day=$1::date`, day); err != nil {
			return false, err
		}
	}
	// staged_from is read before the aggregate takes its snapshot, so
	// the marker never claims an event the first slice could not see.
	tag, err := tx.Exec(ctx, `UPDATE gateway_usage_rollup_rebuild SET staged_through=$2,staged_from=CASE WHEN $3 THEN clock_timestamp() ELSE staged_from END WHERE day=$1::date`, day, to, first)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO gateway_usage_rollup_stage(day,`+rollupKey+`,`+rollupMeasures+`)
		SELECT $1::date,`+rollupEventKey+`,`+rollupEventSums+`
		FROM gateway_usage_events WHERE occurred_at>=$2 AND occurred_at<$3
		GROUP BY 2,3,4,5,6,7,8
		ON CONFLICT(day,`+rollupKey+`) DO UPDATE SET requests=gateway_usage_rollup_stage.requests+EXCLUDED.requests,success=gateway_usage_rollup_stage.success+EXCLUDED.success,errors=gateway_usage_rollup_stage.errors+EXCLUDED.errors,input_tokens=gateway_usage_rollup_stage.input_tokens+EXCLUDED.input_tokens,output_tokens=gateway_usage_rollup_stage.output_tokens+EXCLUDED.output_tokens,token_reports=gateway_usage_rollup_stage.token_reports+EXCLUDED.token_reports,duration_ms_sum=gateway_usage_rollup_stage.duration_ms_sum+EXCLUDED.duration_ms_sum,calls=gateway_usage_rollup_stage.calls+EXCLUDED.calls`, day, from, to)
	return err == nil, err
}

// swapStagedRollups makes a fully staged day the day's rollup, in the
// caller's transaction: readers see the earlier state or the whole day,
// never part of it.
func swapStagedRollups(ctx context.Context, tx pgx.Tx, day time.Time) error {
	if _, err := tx.Exec(ctx, `DELETE FROM gateway_usage_rollups WHERE day=$1::date`, day); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_usage_rollups(day,`+rollupKey+`,`+rollupMeasures+`) SELECT day,`+rollupKey+`,`+rollupMeasures+` FROM gateway_usage_rollup_stage WHERE day=$1::date`, day); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_usage_rollup_days(day,built_at) SELECT day,staged_from FROM gateway_usage_rollup_rebuild WHERE day=$1::date ON CONFLICT(day) DO UPDATE SET built_at=EXCLUDED.built_at`, day); err != nil {
		return err
	}
	// The staged rows go with the queue row. A day a build asked for again
	// while it was being staged stays queued for one more pass, from its
	// first slice (which clears what was staged).
	if _, err := tx.Exec(ctx, `DELETE FROM gateway_usage_rollup_rebuild WHERE day=$1::date AND NOT requested_again`, day); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE gateway_usage_rollup_rebuild SET staged_through=NULL,staged_from=NULL,requested_again=false WHERE day=$1::date`, day)
	return err
}

// Rollups reads built days in [from, to], optionally scoped by a Team
// filter (teamPredicate). Days never built are listed as missing rather
// than reported as zero, and only built days are summed: the rows of a day
// that waits for its rebuild are not read.
func (s *Store) Rollups(ctx context.Context, from, to time.Time, team string) (RollupReport, error) {
	r := RollupReport{Days: []RollupDay{}, Models: []RollupModel{}, Missing: []string{}}
	from, to, err := rollupBounds(from, to)
	if err != nil {
		return r, err
	}
	rows, err := s.pool.Query(ctx, `SELECT to_char(d.day,'YYYY-MM-DD'),d.built_at,COALESCE(sum(u.requests),0),COALESCE(sum(u.errors),0),COALESCE(sum(u.input_tokens),0),COALESCE(sum(u.output_tokens),0),COALESCE(sum(u.duration_ms_sum),0)
		FROM gateway_usage_rollup_days d LEFT JOIN gateway_usage_rollups u ON u.day=d.day AND `+teamPredicate("u.team", "u.organization_id", "$3")+`
		WHERE d.day BETWEEN $1::date AND $2::date GROUP BY d.day,d.built_at ORDER BY d.day`, from, to, team)
	if err != nil {
		return r, err
	}
	built := map[string]bool{}
	for rows.Next() {
		var v RollupDay
		var at time.Time
		if err := rows.Scan(&v.Day, &at, &v.Requests, &v.Errors, &v.InputTokens, &v.OutputTokens, &v.DurationMS); err != nil {
			rows.Close()
			return r, err
		}
		built[v.Day] = true
		if r.BuiltAt == nil || at.Before(*r.BuiltAt) {
			oldest := at
			r.BuiltAt = &oldest
		}
		r.Days = append(r.Days, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return r, err
	}
	for d := from; !d.After(to); d = d.Add(24 * time.Hour) {
		if key := d.Format("2006-01-02"); !built[key] {
			r.Missing = append(r.Missing, key)
		}
	}
	mrows, err := s.pool.Query(ctx, `SELECT u.model,sum(u.requests),sum(u.input_tokens),sum(u.output_tokens) FROM gateway_usage_rollups u JOIN gateway_usage_rollup_days d ON d.day=u.day WHERE u.day BETWEEN $1::date AND $2::date AND `+teamPredicate("u.team", "u.organization_id", "$3")+` GROUP BY u.model ORDER BY 2 DESC,1 LIMIT 20`, from, to, team)
	if err != nil {
		return r, err
	}
	defer mrows.Close()
	for mrows.Next() {
		var m RollupModel
		if err := mrows.Scan(&m.Model, &m.Requests, &m.InputTokens, &m.OutputTokens); err != nil {
			return r, err
		}
		r.Models = append(r.Models, m)
	}
	return r, mrows.Err()
}
