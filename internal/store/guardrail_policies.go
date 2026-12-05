package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/controlrepo"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

// ErrGuardrailPolicyNotFound is a policy the console never saved.
var ErrGuardrailPolicyNotFound = controlrepo.ErrGuardrailPolicyNotFound

// v75: console-managed guardrail policies, merged over YAML like
// guardrails themselves.
func migrateGuardrailPolicies(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=75)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_guardrail_policy_overrides(id TEXT PRIMARY KEY,body JSONB NOT NULL CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=32768),updated_at TIMESTAMPTZ NOT NULL DEFAULT now()); INSERT INTO gateway_schema_migrations(version) VALUES(75)`)
	return e
}

func guardrailPolicyOverrides(ctx context.Context, tx pgx.Tx) (map[string]config.GuardrailPolicy, error) {
	out := map[string]config.GuardrailPolicy{}
	rows, err := tx.Query(ctx, `SELECT id,body FROM gateway_guardrail_policy_overrides`)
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
		var p config.GuardrailPolicy
		if err = json.Unmarshal(raw, &p); err != nil || p.ID != id {
			return nil, errors.New("guardrail policy override malformed")
		}
		out[id] = p
	}
	return out, rows.Err()
}

// UpsertGuardrailPolicies saves one or more policies and, for templates, the
// guardrails they bring, in one versioned control mutation.
func (s *Store) UpsertGuardrailPolicies(ctx context.Context, policies []config.GuardrailPolicy, guardrails []config.Guardrail, expected int64, requestID string) (int64, error) {
	target := ""
	if len(policies) > 0 {
		target = policies[0].ID
	}
	return s.controlMutation(ctx, expected, requestID, "guardrail_policy.upsert", target, func(tx pgx.Tx) error {
		for _, g := range guardrails {
			g.Source = ""
			body, err := json.Marshal(g)
			if err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, `INSERT INTO gateway_guardrail_overrides(id,body) VALUES($1,$2) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body,updated_at=now()`, g.ID, body); err != nil {
				return err
			}
		}
		for _, p := range policies {
			p.Source = ""
			body, err := json.Marshal(p)
			if err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, `INSERT INTO gateway_guardrail_policy_overrides(id,body) VALUES($1,$2) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body,updated_at=now()`, p.ID, body); err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteGuardrailPolicyOverride reverts a YAML policy or removes a console one.
func (s *Store) DeleteGuardrailPolicyOverride(ctx context.Context, id string, expected int64, requestID string) (int64, error) {
	return s.controlMutation(ctx, expected, requestID, "guardrail_policy.delete", id, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM gateway_guardrail_policy_overrides WHERE id=$1`, id)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrGuardrailPolicyNotFound
		}
		return err
	})
}
