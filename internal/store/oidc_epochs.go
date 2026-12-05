package store

import (
	"context"
	"crypto/sha256"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ErrOIDCEpochRetired refuses a legacy OIDC session_epoch that was used
// before and is not the most recent one (oidc_epoch_guard): going back
// to it would make old session cookies, still within their 8 hours, valid
// again. ErrOIDCEpochRemoved refuses an empty epoch once one was recorded.
var (
	ErrOIDCEpochRetired = errors.New("admin.oidc.session_epoch was used before and is not the latest; advance to a new epoch")
	ErrOIDCEpochRemoved = errors.New("admin.oidc.session_epoch is empty but an epoch was recorded; keep the latest or advance to a new one")
)

// OIDCEpochStatus is the outcome of admitting an epoch at startup.
type OIDCEpochStatus struct {
	// Advanced is true when the epoch was new and became the latest.
	Advanced bool
	// Sequence is the position of the admitted epoch in its history.
	Sequence int64
}

// oidcEpochHash stores a digest, not the value: an epoch is configuration,
// and the table only has to recognize a reused one.
func oidcEpochHash(epoch string) []byte {
	sum := sha256.Sum256([]byte("oidc-session-epoch:v1:" + epoch))
	return sum[:]
}

func migrateOIDCSessionEpochs(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=169)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_oidc_session_epochs(
 epoch_hash BYTEA PRIMARY KEY CHECK(octet_length(epoch_hash)=32),
 seq BIGINT NOT NULL UNIQUE CHECK(seq>0),
 first_seen TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 last_seen TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
INSERT INTO gateway_schema_migrations(version) VALUES(169)`)
	return err
}

// AdmitOIDCSessionEpoch keeps the legacy OIDC session epoch monotonic across
// replicas and restarts. The latest epoch is admitted again; an epoch never
// seen becomes the latest; an older one, or an empty epoch once any was
// recorded, is refused. One transaction under an advisory lock, so two
// replicas advancing at once agree on one order.
func (s *Store) AdmitOIDCSessionEpoch(ctx context.Context, epoch string) (OIDCEpochStatus, error) {
	return s.oidcSessionEpoch(ctx, epoch, true)
}

// CheckOIDCSessionEpoch applies the same rules without recording a new
// epoch: startup checks early, and records only once every other boot step
// has passed, so a boot that fails later never advances the history.
func (s *Store) CheckOIDCSessionEpoch(ctx context.Context, epoch string) (OIDCEpochStatus, error) {
	return s.oidcSessionEpoch(ctx, epoch, false)
}

func (s *Store) oidcSessionEpoch(ctx context.Context, epoch string, record bool) (OIDCEpochStatus, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return OIDCEpochStatus{}, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('gateway_oidc_session_epochs'))`); err != nil {
		return OIDCEpochStatus{}, err
	}
	var latest []byte
	var latestSeq int64
	err = tx.QueryRow(ctx, `SELECT epoch_hash,seq FROM gateway_oidc_session_epochs ORDER BY seq DESC LIMIT 1`).Scan(&latest, &latestSeq)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return OIDCEpochStatus{}, err
	}
	if epoch == "" {
		if latestSeq > 0 {
			return OIDCEpochStatus{}, ErrOIDCEpochRemoved
		}
		return OIDCEpochStatus{}, tx.Commit(ctx)
	}
	hash := oidcEpochHash(epoch)
	if latestSeq > 0 && string(latest) == string(hash) {
		if !record {
			return OIDCEpochStatus{Sequence: latestSeq}, nil
		}
		if _, err = tx.Exec(ctx, `UPDATE gateway_oidc_session_epochs SET last_seen=clock_timestamp() WHERE seq=$1`, latestSeq); err != nil {
			return OIDCEpochStatus{}, err
		}
		return OIDCEpochStatus{Sequence: latestSeq}, tx.Commit(ctx)
	}
	var seen bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_oidc_session_epochs WHERE epoch_hash=$1)`, hash).Scan(&seen); err != nil {
		return OIDCEpochStatus{}, err
	}
	if seen {
		return OIDCEpochStatus{}, ErrOIDCEpochRetired
	}
	if !record {
		return OIDCEpochStatus{Advanced: true, Sequence: latestSeq + 1}, nil
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_oidc_session_epochs(epoch_hash,seq) VALUES($1,$2)`, hash, latestSeq+1); err != nil {
		return OIDCEpochStatus{}, err
	}
	return OIDCEpochStatus{Advanced: true, Sequence: latestSeq + 1}, tx.Commit(ctx)
}
