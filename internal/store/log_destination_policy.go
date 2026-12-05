package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/controlrepo"
)

var ErrLogDestinationPolicyNotFound = controlrepo.ErrLogDestinationPolicyNotFound

func migrateLogDestinationPolicy(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_log_destination_policy_override(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL); INSERT INTO gateway_schema_migrations(version) VALUES(99)`)
	return err
}
func logDestinationPolicyOverride(ctx context.Context, tx pgx.Tx) (*config.LogDestinationPolicy, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT body FROM gateway_log_destination_policy_override WHERE id=1`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var value config.LogDestinationPolicy
	if json.Unmarshal(raw, &value) != nil {
		return nil, errors.New("invalid persisted log_destination_policy override")
	}
	return &value, nil
}

// SetLogDestinationPolicy shares the global configuration CAS lock and committed actor audit.
// The gateway validates its complete candidate before calling this method.
func (s *Store) SetLogDestinationPolicy(ctx context.Context, value *config.LogDestinationPolicy, expected int64, requestID string) (int64, error) {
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
	action := "log_destination_policy.revert"
	if value == nil {
		result, err := tx.Exec(ctx, `DELETE FROM gateway_log_destination_policy_override WHERE id=1`)
		if err != nil {
			return 0, err
		}
		if result.RowsAffected() == 0 {
			return version, ErrLogDestinationPolicyNotFound
		}
	} else {
		action = "log_destination_policy.set"
		raw, err := json.Marshal(value)
		if err != nil {
			return 0, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_log_destination_policy_override(id,body) VALUES(1,$1) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body`, raw); err != nil {
			return 0, err
		}
	}
	version++
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,'log_destination_policy',$2,$3,$4)`, action, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}
