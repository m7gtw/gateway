package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// The origin of a request (flag evaluation_tracing): how it
// entered the gateway. gateway_usage_events.origin is written by the
// request path while the flag is on; NULL (a row of before, or of a
// replica with the flag off) reads as app. A resumable background pass
// classifies older rows of the gateway's own evaluation traffic.

// migrateUsageOrigin (v203) adds the column and the backfill's state. The
// CHECK is added NOT VALID: existing rows hold NULL, which it accepts, and
// the table is not scanned under the lock.
func migrateUsageOrigin(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=203)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_usage_events ADD COLUMN IF NOT EXISTS origin TEXT;
ALTER TABLE gateway_usage_events ADD CONSTRAINT gateway_usage_events_origin_check CHECK(origin IS NULL OR origin IN ('app','evaluation','experiment','playground','helper','shadow','replay')) NOT VALID;
CREATE TABLE gateway_usage_origin_backfill(
 id SMALLINT PRIMARY KEY CHECK(id = 1),
 cursor_id BIGINT NOT NULL DEFAULT 0 CHECK(cursor_id >= 0),
 started_at TIMESTAMPTZ,
 finished_at TIMESTAMPTZ,
 classified BIGINT NOT NULL DEFAULT 0,
 batches BIGINT NOT NULL DEFAULT 0,
 last_error TEXT,
 updated_at TIMESTAMPTZ);
INSERT INTO gateway_usage_origin_backfill(id) VALUES(1);
INSERT INTO gateway_schema_migrations(version) VALUES(203)`)
	return e
}

// UsageOriginBackfillState is the backfill's progress (GET
// /usage/origin-backfill). Done says the pass reached the newest row it
// was started for; rows written later are stamped as they are written.
type UsageOriginBackfillState struct {
	Cursor     int64      `json:"cursor"`
	Target     int64      `json:"target"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Classified int64      `json:"classified"`
	Batches    int64      `json:"batches"`
	LastError  string     `json:"last_error,omitempty"`
	UpdatedAt  *time.Time `json:"updated_at,omitempty"`
	Done       bool       `json:"done"`
}

// UsageOriginBackfill reads the progress; Target is the newest request
// log row now.
func (s *Store) UsageOriginBackfill(ctx context.Context) (UsageOriginBackfillState, error) {
	var st UsageOriginBackfillState
	err := s.pool.QueryRow(ctx, `SELECT b.cursor_id,(SELECT coalesce(max(id),0) FROM gateway_usage_events),b.started_at,b.finished_at,b.classified,b.batches,coalesce(b.last_error,''),b.updated_at FROM gateway_usage_origin_backfill b WHERE b.id=1`).Scan(&st.Cursor, &st.Target, &st.StartedAt, &st.FinishedAt, &st.Classified, &st.Batches, &st.LastError, &st.UpdatedAt)
	st.Done = err == nil && st.FinishedAt != nil
	return st, err
}

// UsageOriginTarget is the newest request log row: the backfill of a
// process stops there, because later rows are stamped as they are written.
func (s *Store) UsageOriginTarget(ctx context.Context) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `SELECT coalesce(max(id),0) FROM gateway_usage_events`).Scan(&id)
	return id, err
}

// usageOriginBackfillSQL classifies the rows of one identifier range that
// have no origin yet. Only identifiers the gateway mints for its own
// calls are used, and always the pair of them: the in-process caller's
// key ID (eval:rule:<rule>, eval:<run>, evaltest:<hex>; managed keys are
// key_<hex>) together with the request ID it gave the call (evalrule.…,
// eval.<run>.<item>, ….judge…). A client that sends a look-alike
// X-Request-Id with its own key stays app. Helper and shadow calls of
// before cannot be told apart from their rows and stay app. A row of
// before whose request ID ends like a judge's (".judge.<id>.<n>") is
// a judge's unless it is the run's own call for one of its items (a
// dataset item ID may itself end that way); new rows are stamped from the
// call path and never guess.
const usageOriginBackfillSQL = `UPDATE gateway_usage_events SET origin = CASE
 WHEN key_id LIKE 'eval:rule:%' THEN 'evaluation'
 WHEN key_id LIKE 'evaltest:%' THEN 'playground'
 WHEN request_id ~ '^eval\..+\.judge\.[A-Za-z0-9_-]+\.[0-9]+$' AND NOT EXISTS (SELECT 1 FROM gateway_eval_run_items i
  WHERE i.run_id=substr(gateway_usage_events.key_id,6)
   AND i.item_id=substr(gateway_usage_events.request_id,length('eval.'||substr(gateway_usage_events.key_id,6)||'.')+1)) THEN 'evaluation'
 ELSE 'experiment' END
WHERE id > $1 AND id <= $2 AND origin IS NULL
 AND ((key_id LIKE 'eval:rule:%' AND request_id LIKE 'evalrule.%')
  OR (key_id LIKE 'evaltest:%' AND request_id LIKE '%.judge%')
  OR (key_id LIKE 'eval:%' AND key_id NOT LIKE 'eval:rule:%' AND request_id LIKE 'eval.%'))`

// ErrBackfillBusy: another replica holds the backfill's row.
var ErrBackfillBusy = errors.New("usage origin backfill is running elsewhere")

// BackfillUsageOrigin classifies the next span identifiers after the stored
// cursor, never past target, and advances the cursor in the same
// transaction: an interrupted pass repeats nothing and loses nothing.
// Replicas take the state row in turn (SKIP LOCKED). It returns the rows
// classified and whether the cursor reached target.
func (s *Store) BackfillUsageOrigin(ctx context.Context, span, target int64) (int64, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)
	var cursor int64
	err = tx.QueryRow(ctx, `SELECT cursor_id FROM gateway_usage_origin_backfill WHERE id=1 FOR UPDATE SKIP LOCKED`).Scan(&cursor)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, ErrBackfillBusy
	}
	if err != nil {
		return 0, false, err
	}
	if cursor >= target {
		if _, err := tx.Exec(ctx, `UPDATE gateway_usage_origin_backfill SET finished_at=coalesce(finished_at,clock_timestamp()),last_error=NULL WHERE id=1 AND (finished_at IS NULL OR last_error IS NOT NULL)`); err != nil {
			return 0, false, err
		}
		return 0, true, tx.Commit(ctx)
	}
	next := min(cursor+span, target)
	tag, err := tx.Exec(ctx, usageOriginBackfillSQL, cursor, next)
	if err != nil {
		return 0, false, err
	}
	done := next >= target
	if _, err := tx.Exec(ctx, `UPDATE gateway_usage_origin_backfill SET cursor_id=$1,started_at=coalesce(started_at,clock_timestamp()),finished_at=CASE WHEN $2 THEN clock_timestamp() ELSE NULL END,classified=classified+$3,batches=batches+1,last_error=NULL,updated_at=clock_timestamp() WHERE id=1`, next, done, tag.RowsAffected()); err != nil {
		return 0, false, err
	}
	return tag.RowsAffected(), done, tx.Commit(ctx)
}

// UsageOriginBackfillFailed records the last failure of a pass.
func (s *Store) UsageOriginBackfillFailed(ctx context.Context, msg string) error {
	if len(msg) > 300 {
		msg = msg[:300]
	}
	_, err := s.pool.Exec(ctx, `UPDATE gateway_usage_origin_backfill SET last_error=$1,updated_at=clock_timestamp() WHERE id=1`, msg)
	return err
}

// JudgeRunCost is what a judge run cost: the usage events of its trace
// (the judge's model calls, retries included) with their valuations and
// charge lines, exactly as LedgerCost reads an experiment's. A run with
// no request in the ledger (a code evaluator) has Requests 0.
type JudgeRunCost struct {
	LedgerCost
	InputTokens, OutputTokens *int64
}

// JudgeRunLedgerCost reads the cost of the requests a judge run made: the
// team's usage events of the run's own trace. The trace is the run's
// alone (the gateway minted it), so this covers every call of the run:
// retries, and the calls a judge request makes itself (a fallback, a
// summary, a guardrail), whatever their request IDs.
func (s *Store) JudgeRunLedgerCost(ctx context.Context, team, traceID string) (JudgeRunCost, error) {
	var c JudgeRunCost
	var known int
	err := s.pool.QueryRow(ctx, `WITH ev AS (
 SELECT e.id,e.input_tokens,e.output_tokens FROM gateway_usage_events e WHERE e.trace_id=$2 AND e.team=$1
), val AS (
 SELECT ev.input_tokens,ev.output_tokens,v.state,
  CASE WHEN v.state IN ('known','estimated') THEN v.amount_usd
   ELSE (SELECT sum(l.amount_usd) FROM gateway_usage_charge_lines l WHERE l.usage_id=ev.id AND l.state IN ('known','estimated')) END AS known
 FROM ev LEFT JOIN gateway_usage_valuations v ON v.usage_id=ev.id
)
SELECT count(*),count(*) FILTER (WHERE state IS DISTINCT FROM 'known'),COALESCE(sum(known),0)::text,count(known),sum(input_tokens)::bigint,sum(output_tokens)::bigint FROM val`, team, traceID).Scan(&c.Requests, &c.UnvaluedRequests, &c.KnownUSD, &known, &c.InputTokens, &c.OutputTokens)
	if err != nil {
		return c, err
	}
	if c.Requests > 0 {
		c.State = ledgerState(c.Requests, c.UnvaluedRequests, known)
	}
	return c, nil
}

// JudgeRequestsLedgerCost reads the cost of a nested judge run:
// the team's usage events of the trace with the run's own request IDs,
// written since the run started. The trace also holds the experiment
// item's call and its other judges, and a run evaluation reuses the
// request IDs of the judge it replaces, so neither the trace nor the IDs
// alone name only this run's calls.
func (s *Store) JudgeRequestsLedgerCost(ctx context.Context, team, traceID string, requests []string, since time.Time) (JudgeRunCost, error) {
	var c JudgeRunCost
	var known int
	err := s.pool.QueryRow(ctx, `WITH ev AS (
 SELECT e.id,e.input_tokens,e.output_tokens FROM gateway_usage_events e WHERE e.trace_id=$2 AND e.team=$1 AND e.request_id=ANY($3::text[]) AND e.occurred_at>=$4::timestamptz-interval '1 second'
), val AS (
 SELECT ev.input_tokens,ev.output_tokens,v.state,
  CASE WHEN v.state IN ('known','estimated') THEN v.amount_usd
   ELSE (SELECT sum(l.amount_usd) FROM gateway_usage_charge_lines l WHERE l.usage_id=ev.id AND l.state IN ('known','estimated')) END AS known
 FROM ev LEFT JOIN gateway_usage_valuations v ON v.usage_id=ev.id
)
SELECT count(*),count(*) FILTER (WHERE state IS DISTINCT FROM 'known'),COALESCE(sum(known),0)::text,count(known),sum(input_tokens)::bigint,sum(output_tokens)::bigint FROM val`, team, traceID, requests, since).Scan(&c.Requests, &c.UnvaluedRequests, &c.KnownUSD, &known, &c.InputTokens, &c.OutputTokens)
	if err != nil {
		return c, err
	}
	if c.Requests > 0 {
		c.State = ledgerState(c.Requests, c.UnvaluedRequests, known)
	}
	return c, nil
}

// RequestLedgerCost reads the cost of one request of a team, by its
// request ID (a judge guardrail's call): its usage rows, their
// valuations and charge lines, as JudgeRunLedgerCost reads a judge run's.
func (s *Store) RequestLedgerCost(ctx context.Context, team, requestID string) (JudgeRunCost, error) {
	var c JudgeRunCost
	var known int
	err := s.pool.QueryRow(ctx, `WITH ev AS (
 SELECT e.id,e.input_tokens,e.output_tokens FROM gateway_usage_events e WHERE e.request_id=$2 AND e.team=$1
), val AS (
 SELECT ev.input_tokens,ev.output_tokens,v.state,
  CASE WHEN v.state IN ('known','estimated') THEN v.amount_usd
   ELSE (SELECT sum(l.amount_usd) FROM gateway_usage_charge_lines l WHERE l.usage_id=ev.id AND l.state IN ('known','estimated')) END AS known
 FROM ev LEFT JOIN gateway_usage_valuations v ON v.usage_id=ev.id
)
SELECT count(*),count(*) FILTER (WHERE state IS DISTINCT FROM 'known'),COALESCE(sum(known),0)::text,count(known),sum(input_tokens)::bigint,sum(output_tokens)::bigint FROM val`, team, requestID).Scan(&c.Requests, &c.UnvaluedRequests, &c.KnownUSD, &known, &c.InputTokens, &c.OutputTokens)
	if err != nil {
		return c, err
	}
	if c.Requests > 0 {
		c.State = ledgerState(c.Requests, c.UnvaluedRequests, known)
	}
	return c, nil
}
