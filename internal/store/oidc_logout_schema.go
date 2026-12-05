package store

import (
	"context"
	"github.com/jackc/pgx/v5"
)

func migrateOIDCLogout(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=22)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	for _, statement := range []string{
		`CREATE TABLE gateway_oidc_sessions (
   session_hash TEXT PRIMARY KEY CHECK(length(session_hash)=64), issuer_key TEXT NOT NULL CHECK(length(issuer_key)=64), trust_fingerprint TEXT NOT NULL CHECK(length(trust_fingerprint)=32),
   user_id TEXT NOT NULL REFERENCES gateway_console_users(id), subject_hash TEXT NOT NULL CHECK(length(subject_hash)=64), sid_hash TEXT NOT NULL CHECK(length(sid_hash) IN (0,64)),
   token_issued_at TIMESTAMPTZ NOT NULL, callback_started_at TIMESTAMPTZ NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(), expires_at TIMESTAMPTZ NOT NULL, revoked_at TIMESTAMPTZ)`,
		`CREATE INDEX gateway_oidc_sessions_expiry ON gateway_oidc_sessions(expires_at)`,
		`CREATE INDEX gateway_oidc_sessions_subject ON gateway_oidc_sessions(issuer_key,subject_hash) WHERE revoked_at IS NULL`,
		`CREATE INDEX gateway_oidc_sessions_sid ON gateway_oidc_sessions(issuer_key,sid_hash) WHERE revoked_at IS NULL`,
		`CREATE TABLE gateway_oidc_logout_replays (issuer_key TEXT NOT NULL CHECK(length(issuer_key)=64), jti_hash TEXT NOT NULL CHECK(length(jti_hash)=64), expires_at TIMESTAMPTZ NOT NULL, PRIMARY KEY(issuer_key,jti_hash))`,
		`CREATE INDEX gateway_oidc_logout_replays_expiry ON gateway_oidc_logout_replays(expires_at)`,
		`CREATE TABLE gateway_oidc_logout_tombstones (issuer_key TEXT NOT NULL CHECK(length(issuer_key)=64), subject_hash TEXT NOT NULL CHECK(length(subject_hash) IN (0,64)), sid_hash TEXT NOT NULL CHECK(length(sid_hash) IN (0,64)), logout_issued_at TIMESTAMPTZ NOT NULL, received_at TIMESTAMPTZ NOT NULL, expires_at TIMESTAMPTZ NOT NULL, CHECK(subject_hash<>'' OR sid_hash<>''), PRIMARY KEY(issuer_key,subject_hash,sid_hash))`,
		`CREATE INDEX gateway_oidc_logout_tombstones_expiry ON gateway_oidc_logout_tombstones(expires_at)`,
		`INSERT INTO gateway_schema_migrations(version) VALUES(22)`,
	} {
		if _, e := tx.Exec(ctx, statement); e != nil {
			return e
		}
	}
	return nil
}
