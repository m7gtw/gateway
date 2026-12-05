package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

var ErrModelRegistryPolicyNotFound = errors.New("model_registry override not found")

func migrateModelRegistry(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_model_registry_override(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL); INSERT INTO gateway_schema_migrations(version) VALUES(106)`)
	return err
}
func modelRegistryOverride(ctx context.Context, tx pgx.Tx) (*config.ModelRegistryPolicy, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT body FROM gateway_model_registry_override WHERE id=1`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var value config.ModelRegistryPolicy
	if json.Unmarshal(raw, &value) != nil {
		return nil, errors.New("invalid persisted model_registry override")
	}
	return &value, nil
}

// SetModelRegistryPolicy shares the global configuration CAS lock and committed actor audit.
// The gateway validates its complete candidate before calling this method.
func (s *Store) SetModelRegistryPolicy(ctx context.Context, value *config.ModelRegistryPolicy, expected int64, requestID string) (int64, error) {
	if value != nil {
		if err := value.Validate(); err != nil {
			return 0, err
		}
	}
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
	action := "model_registry.revert"
	if value == nil {
		result, err := tx.Exec(ctx, `DELETE FROM gateway_model_registry_override WHERE id=1`)
		if err != nil {
			return 0, err
		}
		if result.RowsAffected() == 0 {
			return version, ErrModelRegistryPolicyNotFound
		}
	} else {
		action = "model_registry.set"
		raw, err := json.Marshal(value)
		if err != nil {
			return 0, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_model_registry_override(id,body) VALUES(1,$1) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body`, raw); err != nil {
			return 0, err
		}
	}
	version++
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,'model_registry',$2,$3,$4)`, action, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}
