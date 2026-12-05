package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/controlrepo"

	"github.com/jackc/pgx/v5"
)

var ErrCacheBackendNotFound = controlrepo.ErrCacheBackendNotFound

// CacheBackendRecord is the persisted console override. Body is the
// non-secret JSON; ciphertexts are opaque to the store and decrypted only by
// the gateway with the control-plane key.
type CacheBackendRecord = controlrepo.CacheBackendRecord

func migrateCacheBackend(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=36)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_cache_backend_override(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=131072),url_ciphertext BYTEA,key_ciphertext BYTEA,updated_at TIMESTAMPTZ NOT NULL DEFAULT now()); INSERT INTO gateway_schema_migrations(version) VALUES(36)`)
	return e
}

func cacheBackendOverride(ctx context.Context, tx pgx.Tx) (*CacheBackendRecord, error) {
	var r CacheBackendRecord
	err := tx.QueryRow(ctx, `SELECT body,url_ciphertext,key_ciphertext FROM gateway_cache_backend_override WHERE id=1`).Scan(&r.Body, &r.URLCiphertext, &r.KeyCiphertext)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// SetCacheBackend shares the global configuration version and audit trail.
// The gateway validates and connects to the candidate before calling it. A nil
// record reverts to the declarative base.
func (s *Store) SetCacheBackend(ctx context.Context, record *CacheBackendRecord, expected int64, requestID string) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, err
	}
	if version != expected {
		return version, ErrConflict
	}
	action := "cache_backend.revert"
	if record == nil {
		result, err := tx.Exec(ctx, `DELETE FROM gateway_cache_backend_override WHERE id=1`)
		if err != nil {
			return 0, err
		}
		if result.RowsAffected() == 0 {
			return version, ErrCacheBackendNotFound
		}
	} else {
		action = "cache_backend.set"
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_cache_backend_override(id,body,url_ciphertext,key_ciphertext,updated_at) VALUES(1,$1,$2,$3,now()) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body,url_ciphertext=EXCLUDED.url_ciphertext,key_ciphertext=EXCLUDED.key_ciphertext,updated_at=now()`, []byte(record.Body), record.URLCiphertext, record.KeyCiphertext); err != nil {
			return 0, err
		}
	}
	version++
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,'cache_backend',$2,$3,$4)`, action, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}

// CacheBackendCurrent returns the persisted override, used by the editor to
// preserve secrets that the administrator chose not to retype.
func (s *Store) CacheBackendCurrent(ctx context.Context) (*CacheBackendRecord, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	return cacheBackendOverride(ctx, tx)
}
