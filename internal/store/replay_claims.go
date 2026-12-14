package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// Replay idempotency. An operator's replay that names an Idempotency-Key
// claims it before anything is sent: a second replay with the same key, by
// the same operator in the same team, within ReplayClaimWindow, is refused
// instead of running again, whatever the first one's outcome, so a retried
// click or request never replays twice. Only a replay that sent nothing
// (its dispatch failed, or the operator left before it) releases its
// claim. The claim keeps a digest of the key, never the key, and is gone
// once the window is over (PurgeReplayClaims), with its team's deletion, or
// with an end-user deletion that erases the request it names.

// migrateReplayClaims (migration 451) adds the claims. A new, empty table:
// nothing the previous release wrote is read or rewritten. It holds at most
// one row per key an operator used in a team within ReplayClaimWindow:
// each claim removes that operator's older ones in the team.
func migrateReplayClaims(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=451)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_request_replay_claims(
 team_id TEXT NOT NULL CHECK(char_length(team_id)<=256),
 actor TEXT NOT NULL CHECK(char_length(actor)<=256),
 key_sha256 TEXT NOT NULL CHECK(key_sha256 ~ '^[0-9a-f]{64}$'),
 original_request_id TEXT NOT NULL CHECK(char_length(original_request_id) BETWEEN 1 AND 256),
 replay_request_id TEXT NOT NULL DEFAULT '' CHECK(char_length(replay_request_id)<=256),
 status INTEGER NOT NULL DEFAULT 0,
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(team_id,actor,key_sha256));
INSERT INTO gateway_schema_migrations(version) VALUES(451)`)
	return e
}

// ReplayClaim is one claimed Idempotency-Key of a replay.
type ReplayClaim struct {
	TeamID, Actor, KeySHA256, OriginalRequestID string
	// ReplayRequestID and Status are the replay's, once it was answered;
	// empty and 0 while it runs, or when it was never answered.
	ReplayRequestID string
	Status          int
}

// ReplayClaimWindow is how long a replay's Idempotency-Key is remembered.
const ReplayClaimWindow = "24 hours"

// ClaimReplay claims the key for a replay. claimed is false when the
// operator already used it in the team within ReplayClaimWindow; earlier
// is then that claim.
func (s *Store) ClaimReplay(ctx context.Context, c ReplayClaim) (claimed bool, earlier ReplayClaim, err error) {
	// The operator's claims past the window are forgotten first: bounded
	// by the primary key's prefix, and a key used again after it replays.
	if _, err = s.pool.Exec(ctx, `DELETE FROM gateway_request_replay_claims WHERE team_id=$1 AND actor=$2 AND created_at < clock_timestamp() - $3::interval`, c.TeamID, c.Actor, ReplayClaimWindow); err != nil {
		return false, ReplayClaim{}, err
	}
	tag, err := s.pool.Exec(ctx, `INSERT INTO gateway_request_replay_claims(team_id,actor,key_sha256,original_request_id) VALUES($1,$2,$3,$4) ON CONFLICT(team_id,actor,key_sha256) DO NOTHING`, c.TeamID, c.Actor, c.KeySHA256, c.OriginalRequestID)
	if err != nil || tag.RowsAffected() == 1 {
		return err == nil, ReplayClaim{}, err
	}
	earlier = ReplayClaim{TeamID: c.TeamID, Actor: c.Actor, KeySHA256: c.KeySHA256}
	err = s.pool.QueryRow(ctx, `SELECT original_request_id,replay_request_id,status FROM gateway_request_replay_claims WHERE team_id=$1 AND actor=$2 AND key_sha256=$3`, c.TeamID, c.Actor, c.KeySHA256).Scan(&earlier.OriginalRequestID, &earlier.ReplayRequestID, &earlier.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		// Gone between the two statements (past the window, forgotten
		// by another claim of the operator): refuse all the same.
		err = nil
	}
	return false, earlier, err
}

// FinishReplayClaim records the replay a claim ran.
func (s *Store) FinishReplayClaim(ctx context.Context, c ReplayClaim) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_request_replay_claims SET replay_request_id=$4,status=$5 WHERE team_id=$1 AND actor=$2 AND key_sha256=$3`, c.TeamID, c.Actor, c.KeySHA256, c.ReplayRequestID, c.Status)
	return err
}

// ReleaseReplayClaim forgets a claim whose replay sent nothing: its
// dispatch failed before sending, or the operator's connection dropped
// before it. The operator's retry with the same key then replays. A claim
// whose replay was answered stays.
func (s *Store) ReleaseReplayClaim(ctx context.Context, c ReplayClaim) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM gateway_request_replay_claims WHERE team_id=$1 AND actor=$2 AND key_sha256=$3 AND replay_request_id='' AND status=0`, c.TeamID, c.Actor, c.KeySHA256)
	return err
}

// replayClaimPurgeBatch bounds one pass of PurgeReplayClaims.
const replayClaimPurgeBatch = 10000

// PurgeReplayClaims removes the claims past ReplayClaimWindow of every
// operator and team, up to replayClaimPurgeBatch a pass; more is true when
// a pass was full. ClaimReplay forgets only the claiming operator's.
func (s *Store) PurgeReplayClaims(ctx context.Context) (n int64, more bool, err error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_request_replay_claims WHERE ctid IN (SELECT ctid FROM gateway_request_replay_claims WHERE created_at < clock_timestamp() - $1::interval LIMIT $2)`, ReplayClaimWindow, replayClaimPurgeBatch)
	if err != nil {
		return 0, false, err
	}
	return tag.RowsAffected(), tag.RowsAffected() == replayClaimPurgeBatch, nil
}
