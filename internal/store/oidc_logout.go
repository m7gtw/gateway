package store

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"time"
)

var ErrOIDCLogoutReplay = identityrepo.ErrOIDCLogoutReplay
var ErrOIDCSessionRevoked = identityrepo.ErrOIDCSessionRevoked
var ErrOIDCSessionCapacity = identityrepo.ErrOIDCSessionCapacity
var ErrOIDCLogoutInvalid = identityrepo.ErrOIDCLogoutInvalid

const oidcStorageLimit = 100000

type OIDCFederatedSession = identityrepo.OIDCFederatedSession
type OIDCLogoutEvent = identityrepo.OIDCLogoutEvent

func (s *Store) OIDCSessionClock(ctx context.Context) (time.Time, error) {
	var now time.Time
	e := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now)
	return now, e
}
func oidcLogoutTransaction(ctx context.Context, tx pgx.Tx) error {
	// One short transaction lock serializes admission and logout across replicas.
	// Callers bound their context; there is no unbounded process-local queue.
	if _, e := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(714662122)`); e != nil {
		return e
	}
	for _, statement := range []string{
		`DELETE FROM gateway_oidc_sessions WHERE session_hash IN (SELECT session_hash FROM gateway_oidc_sessions WHERE expires_at<=clock_timestamp() ORDER BY expires_at LIMIT 1000)`,
		`DELETE FROM gateway_oidc_logout_replays WHERE (issuer_key,jti_hash) IN (SELECT issuer_key,jti_hash FROM gateway_oidc_logout_replays WHERE expires_at<=clock_timestamp() ORDER BY expires_at LIMIT 1000)`,
		`DELETE FROM gateway_oidc_logout_tombstones WHERE (issuer_key,subject_hash,sid_hash) IN (SELECT issuer_key,subject_hash,sid_hash FROM gateway_oidc_logout_tombstones WHERE expires_at<=clock_timestamp() ORDER BY expires_at LIMIT 1000)`,
	} {
		if _, e := tx.Exec(ctx, statement); e != nil {
			return e
		}
	}
	return nil
}
func oidcTableCapacity(ctx context.Context, tx pgx.Tx, table string) error {
	var count int
	var query string
	switch table {
	case "sessions":
		query = `SELECT count(*) FROM (SELECT 1 FROM gateway_oidc_sessions LIMIT 100000) bounded`
	case "replays":
		query = `SELECT count(*) FROM (SELECT 1 FROM gateway_oidc_logout_replays LIMIT 100000) bounded`
	case "tombstones":
		query = `SELECT count(*) FROM (SELECT 1 FROM gateway_oidc_logout_tombstones LIMIT 100000) bounded`
	default:
		return ErrOIDCLogoutInvalid
	}
	if e := tx.QueryRow(ctx, query).Scan(&count); e != nil {
		return e
	}
	if count >= oidcStorageLimit {
		return ErrOIDCSessionCapacity
	}
	return nil
}
func (s *Store) CreateOIDCFederatedSession(ctx context.Context, session OIDCFederatedSession) error {
	if len(session.SessionHash) != 64 || len(session.IssuerKey) != 64 || len(session.TrustFingerprint) != 32 || session.UserID == "" || len(session.SubjectHash) != 64 || len(session.SIDHash) != 0 && len(session.SIDHash) != 64 {
		return ErrOIDCLogoutInvalid
	}
	tx, e := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = lockFederatedMFAProof(ctx, tx); e != nil {
		return e
	}
	if e = createOIDCFederatedSessionInTx(ctx, tx, session, false); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
func (s *Store) OIDCFederatedSessionUser(ctx context.Context, sessionHash, issuerKey, fingerprint string) (string, error) {
	var id string
	e := s.pool.QueryRow(ctx, `SELECT user_id FROM gateway_oidc_sessions WHERE session_hash=$1 AND issuer_key=$2 AND trust_fingerprint=$3 AND revoked_at IS NULL AND expires_at>clock_timestamp()`, sessionHash, issuerKey, fingerprint).Scan(&id)
	if errors.Is(e, pgx.ErrNoRows) {
		return "", ErrOIDCSessionRevoked
	}
	return id, e
}
func (s *Store) ApplyOIDCLogout(ctx context.Context, event OIDCLogoutEvent) error {
	if len(event.IssuerKey) != 64 || len(event.JTIHash) != 64 || event.SubjectHash == "" && event.SIDHash == "" || len(event.SubjectHash) != 0 && len(event.SubjectHash) != 64 || len(event.SIDHash) != 0 && len(event.SIDHash) != 64 {
		return ErrOIDCLogoutInvalid
	}
	tx, e := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = applyOIDCLogoutInTx(ctx, tx, event); e != nil {
		return e
	}
	return tx.Commit(ctx)
}

func applyOIDCLogoutInTx(ctx context.Context, tx pgx.Tx, event OIDCLogoutEvent) error {
	var e error
	if e = oidcLogoutTransaction(ctx, tx); e != nil {
		return e
	}
	var valid bool
	if e = tx.QueryRow(ctx, `SELECT $1::timestamptz>clock_timestamp() AND $1<=clock_timestamp()+INTERVAL '6 minutes' AND $2::timestamptz<=clock_timestamp()+INTERVAL '30 seconds' AND $2>=clock_timestamp()-INTERVAL '5 minutes 30 seconds'`, event.ExpiresAt, event.IssuedAt).Scan(&valid); e != nil {
		return e
	}
	if !valid {
		return ErrOIDCLogoutInvalid
	}
	var replay bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_oidc_logout_replays WHERE issuer_key=$1 AND jti_hash=$2)`, event.IssuerKey, event.JTIHash).Scan(&replay); e != nil {
		return e
	}
	if replay {
		return ErrOIDCLogoutReplay
	}
	if e = oidcTableCapacity(ctx, tx, "replays"); e != nil {
		return e
	}
	var existing bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_oidc_logout_tombstones WHERE issuer_key=$1 AND subject_hash=$2 AND sid_hash=$3)`, event.IssuerKey, event.SubjectHash, event.SIDHash).Scan(&existing); e != nil {
		return e
	}
	if !existing {
		if e = oidcTableCapacity(ctx, tx, "tombstones"); e != nil {
			return e
		}
	}
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_oidc_logout_replays(issuer_key,jti_hash,expires_at) VALUES($1,$2,$3::timestamptz+INTERVAL '30 seconds')`, event.IssuerKey, event.JTIHash, event.ExpiresAt); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_oidc_logout_tombstones(issuer_key,subject_hash,sid_hash,logout_issued_at,received_at,expires_at) VALUES($1,$2,$3,$4,clock_timestamp(),clock_timestamp()+INTERVAL '6 minutes') ON CONFLICT(issuer_key,subject_hash,sid_hash) DO UPDATE SET logout_issued_at=GREATEST(gateway_oidc_logout_tombstones.logout_issued_at,EXCLUDED.logout_issued_at),received_at=EXCLUDED.received_at,expires_at=EXCLUDED.expires_at`, event.IssuerKey, event.SubjectHash, event.SIDHash, event.IssuedAt); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `UPDATE gateway_oidc_sessions SET revoked_at=clock_timestamp() WHERE issuer_key=$1 AND (subject_hash=$2 OR $2='') AND (sid_hash=$3 OR $3='') AND revoked_at IS NULL`, event.IssuerKey, event.SubjectHash, event.SIDHash); e != nil {
		return e
	}
	return nil
}

func createOIDCFederatedSessionInTx(ctx context.Context, tx pgx.Tx, session OIDCFederatedSession, locked bool) error {
	var e error
	if !locked {
		if e = oidcLogoutTransaction(ctx, tx); e != nil {
			return e
		}
	}
	var valid, revoked bool
	if e = tx.QueryRow(ctx, `SELECT $1::timestamptz>clock_timestamp() AND $1<=clock_timestamp()+INTERVAL '8 hours 30 seconds' AND $2::timestamptz<=clock_timestamp()+INTERVAL '30 seconds' AND $2>=clock_timestamp()-INTERVAL '5 minutes 30 seconds' AND $3::timestamptz<=clock_timestamp() AND $3>=clock_timestamp()-INTERVAL '30 seconds'`, session.ExpiresAt, session.TokenIssuedAt, session.CallbackStartedAt).Scan(&valid); e != nil {
		return e
	}
	if !valid {
		return ErrOIDCLogoutInvalid
	}
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_oidc_logout_tombstones WHERE issuer_key=$1 AND (subject_hash='' OR subject_hash=$2) AND (sid_hash='' OR sid_hash=$3) AND expires_at>clock_timestamp() AND (received_at >= $4 OR logout_issued_at >= $5))`, session.IssuerKey, session.SubjectHash, session.SIDHash, session.CallbackStartedAt, session.TokenIssuedAt).Scan(&revoked); e != nil {
		return e
	}
	if revoked {
		return ErrOIDCSessionRevoked
	}
	if e = oidcTableCapacity(ctx, tx, "sessions"); e != nil {
		return e
	}
	_, e = tx.Exec(ctx, `INSERT INTO gateway_oidc_sessions(session_hash,issuer_key,trust_fingerprint,user_id,subject_hash,sid_hash,token_issued_at,callback_started_at,expires_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, session.SessionHash, session.IssuerKey, session.TrustFingerprint, session.UserID, session.SubjectHash, session.SIDHash, session.TokenIssuedAt, session.CallbackStartedAt, session.ExpiresAt)
	if e != nil {
		return e
	}
	return nil
}
