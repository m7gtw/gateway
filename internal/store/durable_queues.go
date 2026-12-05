package store

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Durable queues. A job is a PostgreSQL row committed before Enqueue
// returns. Workers lease jobs with the same contract as batches and
// evaluation runs (work_leases.go): an owner, an expiry, a heartbeat through
// renew, and SKIP LOCKED claims, so an expired lease is the visibility
// timeout and a crashed worker's job is redelivered after it. The lease
// owner of a job is the process instance plus a token of the claim, so a
// later claim of the same process never inherits an earlier one's lease.
//
// An attempt is counted when the job is claimed, not when it fails: a job
// that crashes its worker every time still reaches max_attempts and becomes
// a dead letter (last_error_class lease_expired) instead of looping.
//
// status is ready (waiting, delayed by available_at, or leased), dead or
// done. Ready and dead jobs count against max_depth, so a failing workload
// cannot grow storage without bound; done jobs keep no payload, only the
// idempotency key until their retention ends.

var (
	// ErrQueueFull refuses an enqueue past the queue's max_depth.
	ErrQueueFull = errors.New("queue is full")
	// ErrQueuePayloadTooLarge refuses a payload past max_payload_bytes.
	ErrQueuePayloadTooLarge = errors.New("queue payload too large")
	// ErrQueueLeaseLost reports that the worker no longer holds the job: its
	// lease expired and another worker took it, or an operator removed it.
	ErrQueueLeaseLost = errors.New("queue job lease lost")
	// ErrQueueJobNotFound reports an unknown job or one in another state.
	ErrQueueJobNotFound = errors.New("queue job not found")
)

// queueJobWork is the job table for the shared lease helpers; a job is open
// while it is ready.
var queueJobWork = leasedWork{table: "gateway_queue_jobs", open: `status='ready'`}

var (
	queueNamePattern   = lazyregexp.New(`^[a-z][a-z0-9_]{0,47}$`)
	queueClassPattern  = lazyregexp.New(`^[a-z][a-z0-9_]{0,63}$`)
	queueJobIDPattern  = lazyregexp.New(`^qj_[0-9a-f]{32}$`)
	queueSubjectLimit  = 128
	queueIdemKeyLimit  = 200
	queuePreviewLimit  = 4096
	queueOperatorLimit = 500
)

// ValidQueueJobID reports a well-formed job ID.
func ValidQueueJobID(id string) bool { return queueJobIDPattern.MatchString(id) }

// QueueErrorClass returns class when it is a safe identifier and "failed"
// otherwise, so no error text (which may quote a payload) is ever stored.
func QueueErrorClass(class string) string {
	if queueClassPattern.MatchString(class) {
		return class
	}
	return "failed"
}

// v155: durable queue jobs.
func migrateDurableQueues(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=155)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_queue_jobs(
 id TEXT PRIMARY KEY CHECK(id ~ '^qj_[0-9a-f]{32}$'),
 queue TEXT NOT NULL CHECK(queue ~ '^[a-z][a-z0-9_]{0,47}$'),
 subject TEXT NOT NULL DEFAULT '' CHECK(length(subject)<=128),
 idempotency_key TEXT CHECK(idempotency_key IS NULL OR length(idempotency_key) BETWEEN 1 AND 200),
 status TEXT NOT NULL DEFAULT 'ready' CHECK(status IN('ready','dead','done')),
 payload BYTEA NOT NULL,
 payload_bytes INTEGER NOT NULL CHECK(payload_bytes>=0),
 payload_sha256 TEXT NOT NULL,
 attempts INTEGER NOT NULL DEFAULT 0 CHECK(attempts>=0),
 max_attempts INTEGER NOT NULL CHECK(max_attempts BETWEEN 1 AND 100),
 available_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 lease_owner TEXT,
 lease_until TIMESTAMPTZ,
 last_error_class TEXT CHECK(last_error_class IS NULL OR last_error_class ~ '^[a-z][a-z0-9_]{0,63}$'),
 reprocessed INTEGER NOT NULL DEFAULT 0,
 enqueued_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 dead_at TIMESTAMPTZ,
 completed_at TIMESTAMPTZ);
CREATE UNIQUE INDEX gateway_queue_jobs_idempotency ON gateway_queue_jobs(queue,idempotency_key) WHERE idempotency_key IS NOT NULL;
CREATE INDEX gateway_queue_jobs_ready ON gateway_queue_jobs(queue,available_at,id) WHERE status='ready';
CREATE INDEX gateway_queue_jobs_dead ON gateway_queue_jobs(queue,dead_at DESC,id DESC) WHERE status='dead';
CREATE INDEX gateway_queue_jobs_done ON gateway_queue_jobs(queue,completed_at) WHERE status='done';
INSERT INTO gateway_schema_migrations(version) VALUES(155)`)
	return e
}

// QueueEnqueue is one job to admit. The bounds are the queue profile's.
type QueueEnqueue struct {
	Queue          string
	Subject        string
	IdempotencyKey string
	Payload        []byte
	MaxDepth       int
	MaxAttempts    int
	MaxPayload     int
}

// QueueJob is a job as workers and operators see it. Payload is only loaded
// by a claim and by an explicit operator inspection.
type QueueJob struct {
	ID             string     `json:"id"`
	Queue          string     `json:"queue"`
	Subject        string     `json:"subject,omitempty"`
	State          string     `json:"state"`
	Attempts       int        `json:"attempts"`
	MaxAttempts    int        `json:"max_attempts"`
	LastErrorClass string     `json:"last_error_class,omitempty"`
	PayloadBytes   int        `json:"payload_bytes"`
	PayloadSHA256  string     `json:"payload_sha256"`
	Reprocessed    int        `json:"reprocessed"`
	Idempotent     bool       `json:"idempotent"`
	EnqueuedAt     time.Time  `json:"enqueued_at"`
	AvailableAt    time.Time  `json:"available_at"`
	LeaseUntil     *time.Time `json:"lease_until,omitempty"`
	DeadAt         *time.Time `json:"dead_at,omitempty"`
	CompletedAt    *time.Time `json:"completed_at,omitempty"`
	Payload        []byte     `json:"-"`
	LeaseOwner     string     `json:"-"`
}

// The state is derived from the row: a ready job is leased while its lease
// is live and delayed until available_at.
const queueJobColumns = `id,queue,subject,CASE WHEN status='ready' AND lease_until>now() THEN 'leased' WHEN status='ready' AND available_at>now() THEN 'delayed' ELSE status END,attempts,max_attempts,COALESCE(last_error_class,''),payload_bytes,payload_sha256,reprocessed,idempotency_key IS NOT NULL,enqueued_at,available_at,CASE WHEN lease_until>now() THEN lease_until END,dead_at,completed_at`

func scanQueueJob(row pgx.Row, extra ...any) (QueueJob, error) {
	var j QueueJob
	dest := append([]any{&j.ID, &j.Queue, &j.Subject, &j.State, &j.Attempts, &j.MaxAttempts, &j.LastErrorClass, &j.PayloadBytes, &j.PayloadSHA256, &j.Reprocessed, &j.Idempotent, &j.EnqueuedAt, &j.AvailableAt, &j.LeaseUntil, &j.DeadAt, &j.CompletedAt}, extra...)
	err := row.Scan(dest...)
	return j, err
}

func validQueueInput(e QueueEnqueue) error {
	if !queueNamePattern.MatchString(e.Queue) || len(e.Subject) > queueSubjectLimit || strings.ContainsAny(e.Subject, "\x00\r\n") || len(e.IdempotencyKey) > queueIdemKeyLimit || strings.ContainsRune(e.IdempotencyKey, 0) || e.MaxDepth < 1 || e.MaxAttempts < 1 || e.MaxAttempts > 100 || e.MaxPayload < 1 {
		return errors.New("invalid queue job")
	}
	if len(e.Payload) > e.MaxPayload {
		return ErrQueuePayloadTooLarge
	}
	return nil
}

// EnqueueQueueJob admits a job and returns once it is committed. A known
// idempotency key returns the existing job with duplicate true and admits
// nothing. A full queue is refused with ErrQueueFull.
func (s *Store) EnqueueQueueJob(ctx context.Context, e QueueEnqueue) (QueueJob, bool, error) {
	if err := validQueueInput(e); err != nil {
		return QueueJob{}, false, err
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return QueueJob{}, false, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	job, duplicate, err := EnqueueQueueJobTx(ctx, tx, e)
	if err != nil {
		return QueueJob{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return QueueJob{}, false, err
	}
	return job, duplicate, nil
}

// EnqueueQueueJobTx admits a job inside the caller's transaction, so a job
// exists exactly when the caller's own writes commit (a transactional
// outbox). Admission takes a per-queue transaction lock, so the depth check
// and the insert are exact across replicas. The caller's transaction must be
// READ COMMITTED (the default): a REPEATABLE READ snapshot taken before the
// lock could miss a concurrent job. The lock is held until the caller
// commits, so keep that transaction short.
func EnqueueQueueJobTx(ctx context.Context, tx pgx.Tx, e QueueEnqueue) (QueueJob, bool, error) {
	if err := validQueueInput(e); err != nil {
		return QueueJob{}, false, err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('gateway_queue:'||$1,0))`, e.Queue); err != nil {
		return QueueJob{}, false, err
	}
	var key any
	if e.IdempotencyKey != "" {
		key = e.IdempotencyKey
		job, err := scanQueueJob(tx.QueryRow(ctx, `SELECT `+queueJobColumns+` FROM gateway_queue_jobs WHERE queue=$1 AND idempotency_key=$2`, e.Queue, e.IdempotencyKey))
		if err == nil {
			return job, true, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return QueueJob{}, false, err
		}
	}
	var depth int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM gateway_queue_jobs WHERE queue=$1 AND status IN('ready','dead') LIMIT $2) d`, e.Queue, e.MaxDepth).Scan(&depth); err != nil {
		return QueueJob{}, false, err
	}
	if depth >= e.MaxDepth {
		return QueueJob{}, false, ErrQueueFull
	}
	id, err := randomHex(16)
	if err != nil {
		return QueueJob{}, false, err
	}
	sum := sha256.Sum256(e.Payload)
	payload := e.Payload
	if payload == nil {
		payload = []byte{}
	}
	job, err := scanQueueJob(tx.QueryRow(ctx, `INSERT INTO gateway_queue_jobs(id,queue,subject,idempotency_key,payload,payload_bytes,payload_sha256,max_attempts) VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING `+queueJobColumns,
		"qj_"+id, e.Queue, e.Subject, key, payload, len(payload), hex.EncodeToString(sum[:]), e.MaxAttempts))
	return job, false, err
}

// ClaimQueueJobs leases up to limit due jobs of queue, oldest due first, and
// counts the attempt. A job whose lease expired on its last attempt (its
// worker crashed or hung) becomes a dead letter instead of being delivered
// again.
func (s *Store) ClaimQueueJobs(ctx context.Context, queue, owner string, ttl time.Duration, limit int) ([]QueueJob, error) {
	if limit <= 0 || !queueNamePattern.MatchString(queue) {
		return nil, nil
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_queue_jobs SET status='dead',dead_at=now(),updated_at=now(),last_error_class='lease_expired',lease_owner=NULL,lease_until=NULL WHERE id IN (SELECT id FROM gateway_queue_jobs WHERE queue=$1 AND status='ready' AND attempts>=max_attempts AND (lease_until IS NULL OR lease_until<now()) FOR UPDATE SKIP LOCKED LIMIT 100)`, queue); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `UPDATE gateway_queue_jobs SET lease_owner=$2,lease_until=now()+make_interval(secs=>$3),attempts=attempts+1,updated_at=now() WHERE id IN (SELECT id FROM gateway_queue_jobs WHERE queue=$1 AND status='ready' AND available_at<=now() AND attempts<max_attempts AND (lease_until IS NULL OR lease_until<now()) ORDER BY available_at,id FOR UPDATE SKIP LOCKED LIMIT $4) RETURNING `+queueJobColumns+`,payload`, queue, owner, seconds(ttl), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []QueueJob{}
	for rows.Next() {
		var payload []byte
		j, err := scanQueueJob(rows, &payload)
		if err != nil {
			return nil, err
		}
		j.Payload, j.LeaseOwner = payload, owner
		out = append(out, j)
	}
	return out, rows.Err()
}

// RenewQueueJobLease is the heartbeat; false means the worker must stop.
func (s *Store) RenewQueueJobLease(ctx context.Context, id, owner string, ttl time.Duration) (bool, error) {
	return s.renew(ctx, queueJobWork, id, owner, ttl)
}

// CompleteQueueJob marks a leased job done and drops its payload; only the
// idempotency key and metadata stay until the completed retention.
func (s *Store) CompleteQueueJob(ctx context.Context, id, owner string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_queue_jobs SET status='done',completed_at=now(),updated_at=now(),payload=''::bytea,lease_owner=NULL,lease_until=NULL,last_error_class=NULL WHERE id=$1 AND lease_owner=$2 AND status='ready'`, id, owner)
	if err == nil && tag.RowsAffected() != 1 {
		err = ErrQueueLeaseLost
	}
	return err
}

// FailQueueJob records a failed attempt with its error class. A permanent
// failure, or the last allowed attempt, makes the job a dead letter (dead
// true); otherwise it waits retryIn before it is due again.
func (s *Store) FailQueueJob(ctx context.Context, id, owner, class string, permanent bool, retryIn time.Duration) (bool, error) {
	var dead bool
	err := s.pool.QueryRow(ctx, `UPDATE gateway_queue_jobs SET
 status=CASE WHEN $4 OR attempts>=max_attempts THEN 'dead' ELSE 'ready' END,
 dead_at=CASE WHEN $4 OR attempts>=max_attempts THEN now() END,
 available_at=now()+make_interval(secs=>$5),
 last_error_class=$3,lease_owner=NULL,lease_until=NULL,updated_at=now()
 WHERE id=$1 AND lease_owner=$2 AND status='ready' RETURNING status='dead'`, id, owner, QueueErrorClass(class), permanent, seconds(retryIn)).Scan(&dead)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrQueueLeaseLost
	}
	return dead, err
}

// ReleaseQueueJob gives a leased job back unprocessed (shutdown drain): the
// attempt it was charged is refunded and it is due at once elsewhere.
func (s *Store) ReleaseQueueJob(ctx context.Context, id, owner string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_queue_jobs SET attempts=GREATEST(attempts-1,0),available_at=now(),lease_owner=NULL,lease_until=NULL,updated_at=now() WHERE id=$1 AND lease_owner=$2 AND status='ready'`, id, owner)
	if err == nil && tag.RowsAffected() != 1 {
		err = ErrQueueLeaseLost
	}
	return err
}

// QueueStats are the counts of one queue.
type QueueStats struct {
	Ready          int64      `json:"ready"`
	Delayed        int64      `json:"delayed"`
	Leased         int64      `json:"leased"`
	DeadLetters    int64      `json:"dead_letters"`
	Done           int64      `json:"done"`
	OldestReadyAt  *time.Time `json:"oldest_ready_at,omitempty"`
	LastDeadLetter *time.Time `json:"last_dead_letter_at,omitempty"`
}

// QueueStatistics counts the jobs of each named queue.
func (s *Store) QueueStatistics(ctx context.Context, queues []string) (map[string]QueueStats, error) {
	out := map[string]QueueStats{}
	for _, q := range queues {
		out[q] = QueueStats{}
	}
	rows, err := s.pool.Query(ctx, `SELECT queue,
 count(*) FILTER (WHERE status='ready' AND (lease_until IS NULL OR lease_until<=now()) AND available_at<=now()),
 count(*) FILTER (WHERE status='ready' AND (lease_until IS NULL OR lease_until<=now()) AND available_at>now()),
 count(*) FILTER (WHERE status='ready' AND lease_until>now()),
 count(*) FILTER (WHERE status='dead'),
 count(*) FILTER (WHERE status='done'),
 min(enqueued_at) FILTER (WHERE status='ready'),
 max(dead_at) FILTER (WHERE status='dead')
 FROM gateway_queue_jobs WHERE queue=ANY($1) GROUP BY queue`, queues)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var q string
		var st QueueStats
		if err := rows.Scan(&q, &st.Ready, &st.Delayed, &st.Leased, &st.DeadLetters, &st.Done, &st.OldestReadyAt, &st.LastDeadLetter); err != nil {
			return nil, err
		}
		out[q] = st
	}
	return out, rows.Err()
}

// ListDeadLetters pages the dead letters of a queue, newest first, without
// payloads. errorClass filters when set.
func (s *Store) ListDeadLetters(ctx context.Context, queue, errorClass, cursor string, limit int) ([]QueueJob, string, error) {
	if limit < 1 || limit > 200 {
		limit = 50
	}
	var at *time.Time
	var after string
	if cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		parts := strings.SplitN(string(raw), "|", 2)
		if err != nil || len(parts) != 2 || !ValidQueueJobID(parts[1]) {
			return nil, "", ErrInvalidCursor
		}
		t, err := time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			return nil, "", ErrInvalidCursor
		}
		at, after = &t, parts[1]
	}
	rows, err := s.pool.Query(ctx, `SELECT `+queueJobColumns+` FROM gateway_queue_jobs WHERE queue=$1 AND status='dead' AND ($2='' OR last_error_class=$2) AND ($3::timestamptz IS NULL OR (dead_at,id)<($3,$4)) ORDER BY dead_at DESC,id DESC LIMIT $5`, queue, errorClass, at, after, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []QueueJob{}
	for rows.Next() {
		j, err := scanQueueJob(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, j)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[limit-1]
		if last.DeadAt != nil {
			next = base64.RawURLEncoding.EncodeToString([]byte(last.DeadAt.UTC().Format(time.RFC3339Nano) + "|" + last.ID))
		}
	}
	return out, next, nil
}

// QueueJobPreview is a dead letter with the start of its payload, for an
// operator's inspection; the inspection itself is audited.
type QueueJobPreview struct {
	QueueJob
	Preview   string `json:"payload_preview"`
	Truncated bool   `json:"payload_truncated"`
	Binary    bool   `json:"payload_binary"`
}

// InspectDeadLetter returns one dead letter with a bounded payload preview
// and records the inspection in the audit trail in the same transaction.
func (s *Store) InspectDeadLetter(ctx context.Context, queue, id, actor, requestID string) (QueueJobPreview, error) {
	if !ValidQueueJobID(id) {
		return QueueJobPreview{}, ErrQueueJobNotFound
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return QueueJobPreview{}, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	var head []byte
	j, err := scanQueueJob(tx.QueryRow(ctx, `SELECT `+queueJobColumns+`,substring(payload from 1 for $3) FROM gateway_queue_jobs WHERE queue=$1 AND id=$2 AND status='dead'`, queue, id, queuePreviewLimit+4), &head)
	if errors.Is(err, pgx.ErrNoRows) {
		return QueueJobPreview{}, ErrQueueJobNotFound
	}
	if err != nil {
		return QueueJobPreview{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES('queue.dead_letter.inspect',$1,$2,$3)`, queue+"/"+id, actor, requestID); err != nil {
		return QueueJobPreview{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return QueueJobPreview{}, err
	}
	return previewOf(j, head), nil
}

func previewOf(j QueueJob, head []byte) QueueJobPreview {
	p := QueueJobPreview{QueueJob: j, Truncated: j.PayloadBytes > queuePreviewLimit}
	if len(head) > queuePreviewLimit {
		head = head[:queuePreviewLimit]
	}
	// Cut at a rune boundary: a multi-byte character split by the limit is
	// not a sign of binary content.
	for i := 0; i < 4 && len(head) > 0 && !utf8.Valid(head); i++ {
		head = head[:len(head)-1]
	}
	if !utf8.Valid(head) || strings.ContainsRune(string(head), 0) {
		p.Binary = true
		return p
	}
	p.Preview = string(head)
	return p
}

// DeadLetterSelection names the dead letters an operator action applies to:
// explicit IDs, or every dead letter of the queue (optionally of one error
// class), at most limit per call.
type DeadLetterSelection struct {
	IDs        []string
	All        bool
	ErrorClass string
	Limit      int
}

func (d DeadLetterSelection) bounded() (DeadLetterSelection, error) {
	if d.Limit < 1 || d.Limit > queueOperatorLimit {
		d.Limit = queueOperatorLimit
	}
	if d.All == (len(d.IDs) > 0) || len(d.IDs) > queueOperatorLimit {
		return d, errors.New("select explicit ids or all")
	}
	for _, id := range d.IDs {
		if !ValidQueueJobID(id) {
			return d, ErrQueueJobNotFound
		}
	}
	if d.ErrorClass != "" && !queueClassPattern.MatchString(d.ErrorClass) {
		return d, errors.New("invalid error class")
	}
	return d, nil
}

// ErrInvalidDeadLetterSelection reports a selection that names neither, or
// both, explicit IDs and all dead letters.
var ErrInvalidDeadLetterSelection = errors.New("invalid dead letter selection")

const deadLetterTarget = `SELECT id FROM gateway_queue_jobs WHERE queue=$1 AND status='dead' AND (($2::text[] IS NOT NULL AND id=ANY($2)) OR ($2::text[] IS NULL AND ($3='' OR last_error_class=$3))) ORDER BY dead_at,id FOR UPDATE SKIP LOCKED LIMIT $4`

// ReprocessDeadLetters returns selected dead letters to the queue with a
// fresh attempt budget, one audit row per job in the same statement. It
// returns the IDs it moved; an ID that is no longer a dead letter is skipped.
func (s *Store) ReprocessDeadLetters(ctx context.Context, queue string, sel DeadLetterSelection, actor, requestID string) ([]string, error) {
	sel, err := sel.bounded()
	if err != nil {
		return nil, errors.Join(ErrInvalidDeadLetterSelection, err)
	}
	return s.deadLetterAction(ctx, `WITH moved AS (UPDATE gateway_queue_jobs SET status='ready',attempts=0,available_at=now(),dead_at=NULL,lease_owner=NULL,lease_until=NULL,reprocessed=reprocessed+1,updated_at=now() WHERE id IN (`+deadLetterTarget+`) RETURNING id),
audit AS (INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) SELECT 'queue.dead_letter.reprocess',$1||'/'||id,$5,$6 FROM moved)
SELECT id FROM moved ORDER BY id`, queue, sel, actor, requestID)
}

// PurgeDeadLetters deletes selected dead letters for good, one audit row per
// job in the same statement, and returns the deleted IDs.
func (s *Store) PurgeDeadLetters(ctx context.Context, queue string, sel DeadLetterSelection, actor, requestID string) ([]string, error) {
	sel, err := sel.bounded()
	if err != nil {
		return nil, errors.Join(ErrInvalidDeadLetterSelection, err)
	}
	return s.deadLetterAction(ctx, `WITH gone AS (DELETE FROM gateway_queue_jobs WHERE id IN (`+deadLetterTarget+`) RETURNING id),
audit AS (INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) SELECT 'queue.dead_letter.purge',$1||'/'||id,$5,$6 FROM gone)
SELECT id FROM gone ORDER BY id`, queue, sel, actor, requestID)
}

func (s *Store) deadLetterAction(ctx context.Context, query, queue string, sel DeadLetterSelection, actor, requestID string) ([]string, error) {
	var ids any
	if !sel.All {
		ids = sel.IDs
	}
	rows, err := s.pool.Query(ctx, query, queue, ids, sel.ErrorClass, sel.Limit, actor, requestID)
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

// PruneQueueJobs deletes, in a bounded batch, done jobs past doneFor and dead
// letters past deadFor. Ready jobs are never pruned.
func (s *Store) PruneQueueJobs(ctx context.Context, queue string, doneFor, deadFor time.Duration, limit int) (int64, error) {
	// The predicate is repeated outside the locked subquery: a dead letter an
	// operator is reprocessing right now is skipped, and one reprocessed
	// after the subquery read it no longer matches.
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_queue_jobs WHERE id IN (SELECT id FROM gateway_queue_jobs WHERE queue=$1 AND ((status='done' AND completed_at<now()-make_interval(secs=>$2)) OR (status='dead' AND dead_at<now()-make_interval(secs=>$3))) FOR UPDATE SKIP LOCKED LIMIT $4) AND ((status='done' AND completed_at<now()-make_interval(secs=>$2)) OR (status='dead' AND dead_at<now()-make_interval(secs=>$3)))`, queue, seconds(doneFor), seconds(deadFor), limit)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
