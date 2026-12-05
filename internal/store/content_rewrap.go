package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Content-key rotation. A content capture names the key that wrapped
// its data key in key_ref, and that reference is bound into the wrap AAD, so a
// rewrap only replaces key_ref and wrapped_key: the content ciphertext, its
// metadata and its expiry are never touched. Every batch commits on its own,
// so an interrupted run keeps its finished work and a rerun resumes from the
// records still naming another key.

var (
	// ErrContentRewrapUnknownKey is what a transform returns for a record
	// whose key reference is not configured. The record is left untouched.
	ErrContentRewrapUnknownKey = errors.New("content key reference is not configured")
	ErrContentRewrapBusy       = errors.New("content rewrap could not lock a record in time; rerun to resume")
	ErrContentRewrapOutcome    = errors.New("content rewrap batch commit outcome is unknown; run a check before retiring any key")
)

// contentWrappedKeyMaxBytes bounds a wrapped data key: 12-byte nonce, 32-byte
// key and 16-byte tag are 60 bytes. Anything far larger is corrupt and is
// never fetched.
const contentWrappedKeyMaxBytes = 1024

// v146: status counts and rewrap batches select by key reference.
func migrateContentKeyRefIndex(ctx context.Context, tx pgx.Tx) error {
	_, e := tx.Exec(ctx, `CREATE INDEX gateway_content_captures_key_ref_idx ON gateway_content_captures(key_ref,id); INSERT INTO gateway_schema_migrations(version) VALUES(146)`)
	return e
}

// ContentKeyUsage is the number of stored records wrapped by one key.
type ContentKeyUsage struct {
	Ref     string `json:"ref"`
	Records int64  `json:"records"`
}

// ContentKeyUsage counts every stored record by key reference, expired rows
// awaiting the purge included: they still need their key until deleted. The
// task text of an agent run is wrapped by the same key and counts
// as a record, so a rotation is complete only when it moved too.
func (s *Store) ContentKeyUsage(ctx context.Context) ([]ContentKeyUsage, error) {
	rows, err := s.pool.Query(ctx, `SELECT key_ref,sum(n)::bigint FROM (
SELECT key_ref,count(*) AS n FROM gateway_content_captures GROUP BY key_ref
UNION ALL SELECT task_key_ref,count(*) FROM gateway_agent_runs WHERE task_key_ref IS NOT NULL GROUP BY task_key_ref
UNION ALL SELECT key_ref,count(*) FROM gateway_topic_summaries WHERE key_ref IS NOT NULL GROUP BY key_ref) u GROUP BY key_ref ORDER BY key_ref`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ContentKeyUsage{}
	for rows.Next() {
		var u ContentKeyUsage
		if err := rows.Scan(&u.Ref, &u.Records); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// LiveContentKeyRefs lists the distinct key references of records that can
// still be revealed (not expired). It walks the (key_ref,id) index one
// reference at a time instead of counting the table, so the boot check stays
// fast on a large or freshly rewrapped table. Expired records awaiting the
// purge are never revealed and do not hold a key back.
func (s *Store) LiveContentKeyRefs(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `WITH RECURSIVE refs(ref) AS (
SELECT min(key_ref) FROM gateway_content_captures
UNION ALL
SELECT (SELECT min(key_ref) FROM gateway_content_captures WHERE key_ref>refs.ref) FROM refs WHERE refs.ref IS NOT NULL)
SELECT ref FROM refs WHERE ref IS NOT NULL AND EXISTS(SELECT 1 FROM gateway_content_captures c WHERE c.key_ref=refs.ref AND c.expires_at>now())
UNION SELECT DISTINCT task_key_ref FROM gateway_agent_runs WHERE task_key_ref IS NOT NULL AND task_expires_at>now()
UNION SELECT DISTINCT key_ref FROM gateway_topic_summaries WHERE key_ref IS NOT NULL AND expires_at>now()`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, err
		}
		out = append(out, ref)
	}
	return out, rows.Err()
}

// ContentRewrapOptions bounds one run. BatchSize records are locked, rewrapped
// and committed together; LockTimeout bounds the wait on a record that a
// reader or a deletion holds.
type ContentRewrapOptions struct {
	BatchSize   int
	Apply       bool
	RequestID   string
	LockTimeout time.Duration
}

// ContentRewrapResult counts records. Rewrapped counts only committed work,
// so it stays true after an interrupted run.
type ContentRewrapResult struct {
	Scanned        int64 `json:"scanned"`
	AlreadyCurrent int64 `json:"already_current"`
	Pending        int64 `json:"pending"`
	Rewrapped      int64 `json:"rewrapped"`
	UnknownKey     int64 `json:"unknown_key"`
	Unreadable     int64 `json:"unreadable"`
	Vanished       int64 `json:"vanished"`
	Batches        int64 `json:"batches"`
	Applied        bool  `json:"applied"`
}

// ContentRewrapTransform returns the record's data key wrapped under the
// current key. It authenticates the old wrap first; it returns
// ErrContentRewrapUnknownKey when the record's key is not configured and any
// other error when the wrap does not authenticate.
type ContentRewrapTransform func(rec ContentCapture) ([]byte, error)

// RewrapContentCaptures moves every record not wrapped by currentRef to it. A
// check (Apply false) authenticates the same records without writing. Records
// with an unknown key or a wrap that does not authenticate are counted and
// left exactly as they are: nothing is deleted or overwritten to make a run
// look complete. Each update is a compare-and-swap on the old reference and
// wrapped key, so a concurrent reader, deletion or second run never sees a
// mixed record and never loses one.
func (s *Store) RewrapContentCaptures(ctx context.Context, currentRef string, opt ContentRewrapOptions, transform ContentRewrapTransform) (ContentRewrapResult, error) {
	var result ContentRewrapResult
	if opt.BatchSize < 1 || opt.BatchSize > 1000 || transform == nil || currentRef == "" || (opt.Apply && opt.RequestID == "") || opt.LockTimeout < time.Millisecond || opt.LockTimeout > time.Minute {
		return result, errors.New("invalid content rewrap options")
	}
	after := ""
	for {
		batch, last, done, err := s.rewrapContentBatch(ctx, currentRef, after, opt, transform)
		if err != nil {
			return result, err
		}
		result.Scanned += batch.Scanned
		result.Pending += batch.Pending
		result.Rewrapped += batch.Rewrapped
		result.UnknownKey += batch.UnknownKey
		result.Unreadable += batch.Unreadable
		result.Vanished += batch.Vanished
		if batch.Scanned > 0 {
			result.Batches++
		}
		if done {
			break
		}
		after = last
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_content_captures WHERE key_ref=$1`, currentRef).Scan(&result.AlreadyCurrent); err != nil {
		return result, safePostgresError("content rewrap status", err)
	}
	result.Applied = opt.Apply
	return result, nil
}

func (s *Store) rewrapContentBatch(ctx context.Context, currentRef, after string, opt ContentRewrapOptions, transform ContentRewrapTransform) (batch ContentRewrapResult, last string, done bool, err error) {
	txopt := pgx.TxOptions{AccessMode: pgx.ReadOnly}
	if opt.Apply {
		txopt.AccessMode = pgx.ReadWrite
	}
	tx, err := s.pool.BeginTx(ctx, txopt)
	if err != nil {
		return batch, "", false, safePostgresError("content rewrap", err)
	}
	defer tx.Rollback(ctx)
	lock := ""
	if opt.Apply {
		// Record ids are random, so keyset order over id is stable but not
		// chronological: a record inserted behind the cursor by a replica that
		// still writes with an old key is found by the next run, never lost.
		// SKIP LOCKED: the rewrap never waits on a record that a reveal, a
		// deletion or another run holds, so it cannot deadlock them or make a
		// user-facing deletion the victim. A skipped record stays on its key
		// and the live count after the run sends the operator back (exit 3).
		lock = " FOR UPDATE SKIP LOCKED"
		if _, err = tx.Exec(ctx, fmt.Sprintf("SET LOCAL lock_timeout = %d", opt.LockTimeout.Milliseconds())); err != nil {
			return batch, "", false, safePostgresError("content rewrap", err)
		}
	}
	rows, err := tx.Query(ctx, `SELECT `+contentColumns+`,CASE WHEN octet_length(wrapped_key)<=$4 THEN wrapped_key END FROM gateway_content_captures WHERE key_ref<>$1 AND id>$2 ORDER BY id LIMIT $3`+lock, currentRef, after, opt.BatchSize, contentWrappedKeyMaxBytes)
	if err != nil {
		return batch, "", false, rewrapLockError(err)
	}
	var page []ContentCapture
	for rows.Next() {
		var c ContentCapture
		if err = rows.Scan(&c.ID, &c.RequestID, &c.TeamID, &c.KeyID, &c.Model, &c.Operation, &c.Status, &c.Captured, &c.Stream, &c.RequestBytes, &c.ResponseBytes, &c.RequestTruncated, &c.ResponseTruncated, &c.OutputBlocked, &c.KeyRef, &c.OccurredAt, &c.CreatedAt, &c.ExpiresAt, &c.RequestView, &c.Purposes, &c.SentBytes, &c.SentTruncated, &c.EvaluationExpiresAt, &c.MediaCount, &c.MediaBytes, &c.ReasoningBytes, &c.ReasoningTruncated, &c.WrappedKey); err != nil {
			rows.Close()
			return batch, "", false, safePostgresError("content rewrap", err)
		}
		page = append(page, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return batch, "", false, rewrapLockError(err)
	}
	if len(page) == 0 {
		return batch, "", true, nil
	}
	for _, c := range page {
		batch.Scanned++
		if c.WrappedKey == nil {
			batch.Unreadable++
			continue
		}
		next, terr := transform(c)
		if errors.Is(terr, ErrContentRewrapUnknownKey) {
			batch.UnknownKey++
			continue
		}
		if terr != nil {
			batch.Unreadable++
			continue
		}
		batch.Pending++
		if !opt.Apply {
			clear(next)
			continue
		}
		tag, uerr := tx.Exec(ctx, `UPDATE gateway_content_captures SET key_ref=$1,wrapped_key=$2 WHERE id=$3 AND key_ref=$4 AND wrapped_key=$5`, currentRef, next, c.ID, c.KeyRef, c.WrappedKey)
		clear(next)
		if uerr != nil {
			return ContentRewrapResult{}, "", false, rewrapLockError(uerr)
		}
		if tag.RowsAffected() == 1 {
			batch.Rewrapped++
		} else {
			batch.Vanished++
		}
	}
	last = page[len(page)-1].ID
	done = len(page) < opt.BatchSize
	if !opt.Apply {
		return batch, last, done, nil
	}
	if batch.Rewrapped > 0 {
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES('content_key.rewrap',$1,'cli',$2,$3)`, "content_keyring:"+currentRef, opt.RequestID, batch.Rewrapped); err != nil {
			return ContentRewrapResult{}, "", false, safePostgresError("content rewrap audit", err)
		}
	}
	if err = tx.Commit(ctx); err != nil {
		// The server may have committed. Report nothing from this batch as
		// done or undone; a check tells the truth.
		return ContentRewrapResult{}, "", false, ErrContentRewrapOutcome
	}
	return batch, last, done, nil
}

func rewrapLockError(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && (pg.Code == "55P03" || pg.Code == "40P01") {
		return ErrContentRewrapBusy
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return safePostgresError("content rewrap", err)
}
