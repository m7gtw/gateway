package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/controlrepo"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

var ErrAgentNotFound = controlrepo.ErrAgentNotFound

// v62: A2A agents managed from the API and console.
// The row holds the agent as YAML would, including the name of the
// environment variable with its credential, never the credential.
func migrateAgents(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=62)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_agent_overrides(id TEXT PRIMARY KEY,body JSONB NOT NULL CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=16384),updated_at TIMESTAMPTZ NOT NULL DEFAULT now()); INSERT INTO gateway_schema_migrations(version) VALUES(62)`)
	return e
}

// agentRow keeps secret_env, which the config JSON omits.
type agentRow struct {
	config.Agent
	SecretEnv string `json:"secret_env,omitempty"`
}

func agentOverrides(ctx context.Context, tx pgx.Tx) (map[string]config.Agent, error) {
	out := map[string]config.Agent{}
	rows, err := tx.Query(ctx, `SELECT id,body FROM gateway_agent_overrides`)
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
		var row agentRow
		if err = json.Unmarshal(raw, &row); err != nil || row.ID != id {
			return nil, errors.New("agent override malformed")
		}
		row.Agent.SecretEnv = row.SecretEnv
		out[id] = row.Agent
	}
	return out, rows.Err()
}

func (s *Store) UpsertAgent(ctx context.Context, a config.Agent, expected int64, requestID string) (int64, error) {
	body, err := json.Marshal(agentRow{Agent: a, SecretEnv: a.SecretEnv})
	if err != nil {
		return 0, err
	}
	return s.controlMutation(ctx, expected, requestID, "agent.upsert", a.ID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO gateway_agent_overrides(id,body) VALUES($1,$2) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body,updated_at=now()`, a.ID, body)
		return err
	})
}

// DeleteAgentOverride reverts a YAML agent or removes a console one.
func (s *Store) DeleteAgentOverride(ctx context.Context, id string, expected int64, requestID string) (int64, error) {
	return s.controlMutation(ctx, expected, requestID, "agent.delete", id, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM gateway_agent_overrides WHERE id=$1`, id)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrAgentNotFound
		}
		return err
	})
}
