package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/controlrepo"
)

var ErrResiliencyNotFound = controlrepo.ErrResiliencyNotFound

func migrateResiliency(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=23)`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	if _, err := tx.Exec(ctx, `CREATE TABLE gateway_resiliency_override(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL CHECK(jsonb_typeof(body)='object')); INSERT INTO gateway_schema_migrations(version) VALUES(23)`); err != nil {
		return err
	}
	return nil
}

func resiliencyOverride(ctx context.Context, tx pgx.Tx) (*config.ResiliencyConfig, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT body FROM gateway_resiliency_override WHERE id=1`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var value config.ResiliencyConfig
	if err = json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	return &value, nil
}

// SetResiliency shares the configuration version lock and committed audit trail.
// The gateway validates the complete candidate snapshot before calling this method.
func (s *Store) SetResiliency(ctx context.Context, value *config.ResiliencyConfig, expected int64, requestID string) (int64, error) {
	if value != nil {
		c := config.Config{Resiliency: *value}
		if err := c.ValidateActiveResilience(); err != nil {
			return 0, err
		}
		if err := c.ValidateResiliency(); err != nil {
			return 0, err
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err = lockResilienceMutation(ctx, tx); err != nil {
		return 0, err
	}
	var version int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, err
	}
	if version != expected {
		return version, ErrConflict
	}
	previous, err := resiliencyOverride(ctx, tx)
	if err != nil {
		return 0, err
	}
	before := resilienceMutationBase(ctx)
	after := resilienceMutationBase(ctx)
	presence := func(v *config.ResiliencyConfig) ResiliencePolicyPresence {
		return ResiliencePolicyPresence{HealthChecks: v.HealthChecks != nil, SharedCircuit: v.SharedCircuit != nil, StateRetention: v.StateRetention != "", StateTimeout: v.StateTimeout != ""}
	}
	if previous != nil {
		before = presence(previous)
	}
	if value != nil {
		after = presence(value)
	}
	if err = checkResilienceMutation(ctx, tx, version, before, after); err != nil {
		return 0, err
	}
	action := "resiliency.revert"
	if value == nil {
		result, err := tx.Exec(ctx, `DELETE FROM gateway_resiliency_override WHERE id=1`)
		if err != nil {
			return 0, err
		}
		if result.RowsAffected() == 0 {
			return version, ErrResiliencyNotFound
		}
	} else {
		action = "resiliency.set"
		raw, err := json.Marshal(value)
		if err != nil {
			return 0, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_resiliency_override(id,body) VALUES(1,$1) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body`, raw); err != nil {
			return 0, err
		}
	}
	version++
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,'resiliency',$2,$3,$4)`, action, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}
