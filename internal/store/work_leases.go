package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Work leases: batches and evaluation runs are executed by one replica at a
// time. The owner is a process instance ID; the lease expires unless the
// owner renews it, so the work of a replica that crashed or stopped is
// claimed by another one, and never by two at once. Every paid call of a
// batch or a run happens under its lease.

// ErrBatchClosed reports that a batch was cancelled, expired or completed by
// someone else while its worker was finishing it.
var ErrBatchClosed = errors.New("batch is no longer open")

// EvalJobLease bounds how long a claimed live-evaluation job may run before
// another replica may take it back. A job is one judge call with a two
// minute deadline plus its writes, so it never needs a renewal.
const EvalJobLease = 5 * time.Minute

type leasedWork struct {
	table string
	open  string // the statuses a worker still has to act on
	// held is what a lease owner may keep renewing: open without the due
	// check of a provider batch, whose worker sets its next poll before
	// it returns. Empty means open.
	held string
}

var (
	// A provider batch between polls is not due: next_poll_at
	// keeps it out of every sweep until its next poll.
	batchWork   = leasedWork{table: "gateway_batches", open: `status IN('validating','in_progress','finalizing','cancelling') AND (next_poll_at IS NULL OR next_poll_at<=now())`, held: `status IN('validating','in_progress','finalizing','cancelling')`}
	evalRunWork = leasedWork{table: "gateway_eval_runs", open: `status IN('queued','running')`}
)

// v86: owner and expiry of the lease of a batch and of an evaluation run.
func migrateWorkLeases(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=86)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_batches ADD COLUMN lease_owner TEXT,ADD COLUMN lease_until TIMESTAMPTZ;
ALTER TABLE gateway_eval_runs ADD COLUMN lease_owner TEXT,ADD COLUMN lease_until TIMESTAMPTZ;
CREATE INDEX gateway_batches_open_idx ON gateway_batches(created_at) WHERE status IN('validating','in_progress','finalizing','cancelling');
CREATE INDEX gateway_eval_runs_open_idx ON gateway_eval_runs(created_at) WHERE status IN('queued','running');
INSERT INTO gateway_schema_migrations(version) VALUES(86)`)
	return e
}

// v87: live-evaluation jobs carry a lease too, so a booting replica only
// takes back the jobs of a replica that stopped, not of one still judging.
// Jobs already running get a fresh lease: their owner may be alive.
func migrateEvalJobLeases(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=87)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_eval_jobs ADD COLUMN lease_owner TEXT,ADD COLUMN lease_until TIMESTAMPTZ;
UPDATE gateway_eval_jobs SET lease_until=now()+interval '5 minutes' WHERE status='running';
CREATE INDEX gateway_eval_jobs_running_idx ON gateway_eval_jobs(lease_until) WHERE status='running';
INSERT INTO gateway_schema_migrations(version) VALUES(87)`)
	return e
}

func seconds(d time.Duration) float64 { return d.Seconds() }

// claimMany leases up to limit open items whose lease is free or expired,
// oldest first. SKIP LOCKED lets replicas claim concurrently without
// waiting on each other or taking the same item.
func (s *Store) claimMany(ctx context.Context, w leasedWork, owner string, ttl time.Duration, limit int) ([]string, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `UPDATE `+w.table+` SET lease_owner=$1,lease_until=now()+make_interval(secs=>$2) WHERE id IN (SELECT id FROM `+w.table+` WHERE `+w.open+` AND (lease_until IS NULL OR lease_until<now()) ORDER BY created_at,id FOR UPDATE SKIP LOCKED LIMIT $3) RETURNING id`, owner, seconds(ttl), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// claimOne leases one open item unless another owner holds a live lease.
func (s *Store) claimOne(ctx context.Context, w leasedWork, id, owner string, ttl time.Duration) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE `+w.table+` SET lease_owner=$2,lease_until=now()+make_interval(secs=>$3) WHERE id=$1 AND `+w.open+` AND (lease_until IS NULL OR lease_until<now() OR lease_owner=$2)`, id, owner, seconds(ttl))
	return err == nil && tag.RowsAffected() == 1, err
}

// renew extends a lease the owner still holds on an open item. False means
// the worker must stop: the item was cancelled or closed, or the lease
// expired and another replica took it.
func (s *Store) renew(ctx context.Context, w leasedWork, id, owner string, ttl time.Duration) (bool, error) {
	live := w.held
	if live == "" {
		live = w.open
	}
	tag, err := s.pool.Exec(ctx, `UPDATE `+w.table+` SET lease_until=now()+make_interval(secs=>$3) WHERE id=$1 AND lease_owner=$2 AND `+live, id, owner, seconds(ttl))
	return err == nil && tag.RowsAffected() == 1, err
}

// release frees a lease so another replica may resume at once.
func (s *Store) release(ctx context.Context, w leasedWork, id, owner string) error {
	_, err := s.pool.Exec(ctx, `UPDATE `+w.table+` SET lease_owner=NULL,lease_until=NULL WHERE id=$1 AND lease_owner=$2`, id, owner)
	return err
}

func (s *Store) ClaimBatches(ctx context.Context, owner string, ttl time.Duration, limit int) ([]string, error) {
	return s.claimMany(ctx, batchWork, owner, ttl, limit)
}

func (s *Store) ClaimBatch(ctx context.Context, id, owner string, ttl time.Duration) (bool, error) {
	return s.claimOne(ctx, batchWork, id, owner, ttl)
}

func (s *Store) RenewBatchLease(ctx context.Context, id, owner string, ttl time.Duration) (bool, error) {
	return s.renew(ctx, batchWork, id, owner, ttl)
}

func (s *Store) ReleaseBatchLease(ctx context.Context, id, owner string) error {
	return s.release(ctx, batchWork, id, owner)
}

func (s *Store) ClaimEvalRuns(ctx context.Context, owner string, ttl time.Duration, limit int) ([]string, error) {
	return s.claimMany(ctx, evalRunWork, owner, ttl, limit)
}

func (s *Store) ClaimEvalRun(ctx context.Context, id, owner string, ttl time.Duration) (bool, error) {
	return s.claimOne(ctx, evalRunWork, id, owner, ttl)
}

func (s *Store) RenewEvalRunLease(ctx context.Context, id, owner string, ttl time.Duration) (bool, error) {
	return s.renew(ctx, evalRunWork, id, owner, ttl)
}

func (s *Store) ReleaseEvalRunLease(ctx context.Context, id, owner string) error {
	return s.release(ctx, evalRunWork, id, owner)
}

// IsInvalidInput reports an error the database raised because of the bytes
// of a value (a NUL byte, invalid UTF-8, a malformed number): the caller's
// input, not an outage. Its text names internals and stays server-side.
func IsInvalidInput(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && len(pgErr.Code) == 5 && pgErr.Code[:2] == "22"
}
