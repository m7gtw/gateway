package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/controlrepo"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

var ErrGuardrailNotFound = controlrepo.ErrGuardrailNotFound

func migrateGuardrails(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=44)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_guardrail_overrides(id TEXT PRIMARY KEY,body JSONB NOT NULL CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=16384),updated_at TIMESTAMPTZ NOT NULL DEFAULT now()); INSERT INTO gateway_schema_migrations(version) VALUES(44)`)
	return e
}

func guardrailOverrides(ctx context.Context, tx pgx.Tx) (map[string]config.Guardrail, error) {
	out := map[string]config.Guardrail{}
	rows, err := tx.Query(ctx, `SELECT id,body FROM gateway_guardrail_overrides`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var raw []byte
		if err = rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var g config.Guardrail
		if err = json.Unmarshal(raw, &g); err != nil || g.ID != id {
			return nil, errors.New("guardrail override malformed")
		}
		out[id] = g
	}
	return out, rows.Err()
}

func (s *Store) UpsertGuardrail(ctx context.Context, g config.Guardrail, expected int64, requestID string) (int64, error) {
	g.Source = ""
	body, err := json.Marshal(g)
	if err != nil {
		return 0, err
	}
	return s.controlMutation(ctx, expected, requestID, "guardrail.upsert", g.ID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO gateway_guardrail_overrides(id,body) VALUES($1,$2) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body,updated_at=now()`, g.ID, body)
		return err
	})
}

// DeleteGuardrailOverride reverts a YAML guardrail or removes a console one.
func (s *Store) DeleteGuardrailOverride(ctx context.Context, id string, expected int64, requestID string) (int64, error) {
	return s.controlMutation(ctx, expected, requestID, "guardrail.delete", id, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM gateway_guardrail_overrides WHERE id=$1`, id)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrGuardrailNotFound
		}
		return err
	})
}
