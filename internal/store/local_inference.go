package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/controlrepo"

	"github.com/jackc/pgx/v5"
)

var ErrLocalInferenceNotFound = controlrepo.ErrLocalInferenceNotFound

// v209 stores one local inference override: the pool list written
// through the admin API, which replaces the YAML's list. What may be
// executed (the runtimes, the model directories, the container images) is
// never stored: it stays in the gateway YAML. The config validator bounds
// the list; the column check is a second, coarser ceiling.
func migrateLocalInference(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=209)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_local_inference_override(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL CHECK(jsonb_typeof(body)='array' AND octet_length(body::text)<=262144),updated_at TIMESTAMPTZ NOT NULL DEFAULT now()); INSERT INTO gateway_schema_migrations(version) VALUES(209)`)
	return e
}

func localInferenceOverride(ctx context.Context, tx pgx.Tx) (*[]config.LocalInferencePool, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT body FROM gateway_local_inference_override WHERE id=1`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	pools := []config.LocalInferencePool{}
	if err := json.Unmarshal(raw, &pools); err != nil {
		return nil, err
	}
	return &pools, nil
}

// SetLocalInference shares the global configuration version and audit
// trail. A nil list reverts to the pools the YAML declares.
func (s *Store) SetLocalInference(ctx context.Context, pools *[]config.LocalInferencePool, expected int64, requestID string) (int64, error) {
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
	action := "local_inference.revert"
	if pools == nil {
		result, err := tx.Exec(ctx, `DELETE FROM gateway_local_inference_override WHERE id=1`)
		if err != nil {
			return 0, err
		}
		if result.RowsAffected() == 0 {
			return version, ErrLocalInferenceNotFound
		}
	} else {
		action = "local_inference.set"
		list := *pools
		if list == nil {
			list = []config.LocalInferencePool{}
		}
		body, err := json.Marshal(list)
		if err != nil {
			return 0, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_local_inference_override(id,body,updated_at) VALUES(1,$1,now()) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body,updated_at=now()`, body); err != nil {
			return 0, err
		}
	}
	version++
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,'local_inference',$2,$3,$4)`, action, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}
