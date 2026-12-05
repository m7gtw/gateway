package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/controlrepo"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

var ErrBrandingNotFound = controlrepo.ErrBrandingNotFound

// v41 stores one console branding override. The logo is bounded by the
// config validator; the column check is a second, coarser ceiling.
func migrateBranding(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=41)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_branding_override(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=98304),updated_at TIMESTAMPTZ NOT NULL DEFAULT now()); INSERT INTO gateway_schema_migrations(version) VALUES(41)`)
	return e
}

func brandingOverride(ctx context.Context, tx pgx.Tx) (*config.Branding, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT body FROM gateway_branding_override WHERE id=1`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var b config.Branding
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, err
	}
	b.Source = ""
	return &b, nil
}

// SetBranding shares the global configuration version and audit trail. A nil
// branding reverts to the declarative base.
func (s *Store) SetBranding(ctx context.Context, b *config.Branding, expected int64, requestID string) (int64, error) {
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
	action := "branding.revert"
	if b == nil {
		result, err := tx.Exec(ctx, `DELETE FROM gateway_branding_override WHERE id=1`)
		if err != nil {
			return 0, err
		}
		if result.RowsAffected() == 0 {
			return version, ErrBrandingNotFound
		}
	} else {
		action = "branding.set"
		clean := *b
		clean.Source = ""
		body, err := json.Marshal(clean)
		if err != nil {
			return 0, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_branding_override(id,body,updated_at) VALUES(1,$1,now()) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body,updated_at=now()`, body); err != nil {
			return 0, err
		}
	}
	version++
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,'branding',$2,$3,$4)`, action, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}
