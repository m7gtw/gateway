package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// RealtimeSessionLimitExceeded refuses a realtime session because its key
// already holds the configured number of live sessions.
type RealtimeSessionLimitExceeded struct {
	Active, Limit int
	RetryAfter    int
}

func (e *RealtimeSessionLimitExceeded) Error() string { return "realtime session limit reached" }

// realtimeLeasePruneBatch bounds the expired leases one acquisition removes
// for keys other than its own, so a key that never connects again does not
// leave rows behind forever and no acquisition does unbounded work.
const realtimeLeasePruneBatch = 100

// AcquireRealtimeLease records a live realtime session of keyID, unless the
// key already holds limit live sessions. A lease whose lease_until passed
// belongs to a replica that stopped renewing it (it died or lost the
// database) and no longer counts. The per-key advisory lock serializes
// acquisitions of one key across replicas, so two replicas cannot both take
// the last slot.
func (s *Store) AcquireRealtimeLease(ctx context.Context, sessionID, keyID, instanceID string, limit int, ttl time.Duration) error {
	if !valuationEventID.MatchString(sessionID) || keyID == "" || len(keyID) > 256 || len(instanceID) > 256 || limit < 1 || ttl <= 0 {
		return ErrConflict
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('gateway_realtime_sessions:'||$1, 0))`, keyID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_realtime_sessions WHERE key_id=$1 AND lease_until < clock_timestamp()`, keyID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_realtime_sessions WHERE ctid IN (SELECT ctid FROM gateway_realtime_sessions WHERE lease_until < clock_timestamp() - interval '1 minute' LIMIT $1 FOR UPDATE SKIP LOCKED)`, realtimeLeasePruneBatch); err != nil {
		return err
	}
	var active int
	var soonest *time.Time
	var now time.Time
	if err = tx.QueryRow(ctx, `SELECT count(*), min(lease_until), clock_timestamp() FROM gateway_realtime_sessions WHERE key_id=$1`, keyID).Scan(&active, &soonest, &now); err != nil {
		return err
	}
	if active >= limit {
		// Live sessions renew their lease, so the soonest expiry is only the
		// earliest moment a dead replica's slot can come back.
		retry := int(ttl.Seconds())
		if soonest != nil {
			retry = int(soonest.Sub(now).Seconds()) + 1
		}
		return &RealtimeSessionLimitExceeded{Active: active, Limit: limit, RetryAfter: max(1, retry)}
	}
	tag, err := tx.Exec(ctx, `INSERT INTO gateway_realtime_sessions(session_id,key_id,instance_id,lease_until) VALUES($1,$2,$3,clock_timestamp()+$4*interval '1 millisecond') ON CONFLICT(session_id) DO NOTHING`, sessionID, keyID, instanceID, ttl.Milliseconds())
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return tx.Commit(ctx)
}

// RenewRealtimeLease extends a live session's lease. It reports false when
// the lease is gone (it expired and another acquisition pruned it); the
// session keeps running, and the caller takes the lease back.
func (s *Store) RenewRealtimeLease(ctx context.Context, sessionID string, ttl time.Duration) (bool, error) {
	if ttl <= 0 {
		return false, ErrConflict
	}
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_realtime_sessions SET lease_until=clock_timestamp()+$2*interval '1 millisecond' WHERE session_id=$1`, sessionID, ttl.Milliseconds())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// RestoreRealtimeLease takes back the lease of a session that is still
// running after its row was pruned. It does not check the limit: the
// session was admitted, and closing it because of a database hiccup would
// hurt the client more than one extra slot for a moment.
func (s *Store) RestoreRealtimeLease(ctx context.Context, sessionID, keyID, instanceID string, ttl time.Duration) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_realtime_sessions(session_id,key_id,instance_id,lease_until) VALUES($1,$2,$3,clock_timestamp()+$4*interval '1 millisecond') ON CONFLICT(session_id) DO UPDATE SET lease_until=EXCLUDED.lease_until`, sessionID, keyID, instanceID, ttl.Milliseconds())
	return err
}

// ReleaseRealtimeLease frees the slot of a session that ended.
func (s *Store) ReleaseRealtimeLease(ctx context.Context, sessionID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM gateway_realtime_sessions WHERE session_id=$1`, sessionID)
	return err
}

// RealtimeLeases counts the live leases of a key, for tests and status.
func (s *Store) RealtimeLeases(ctx context.Context, keyID string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_realtime_sessions WHERE key_id=$1 AND lease_until >= clock_timestamp()`, keyID).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return n, err
}

// v91: leases of live realtime sessions, so the per-key session limit holds
// across replicas. The rows carry no payload, only identities and times.
func migrateRealtimeSessions(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=91)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS gateway_realtime_sessions(
  session_id text PRIMARY KEY,
  key_id text NOT NULL,
  instance_id text NOT NULL,
  lease_until timestamptz NOT NULL,
  created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX IF NOT EXISTS gateway_realtime_sessions_key_idx ON gateway_realtime_sessions(key_id, lease_until);
CREATE INDEX IF NOT EXISTS gateway_realtime_sessions_expiry_idx ON gateway_realtime_sessions(lease_until);
INSERT INTO gateway_schema_migrations(version) VALUES(91)`)
	return e
}
