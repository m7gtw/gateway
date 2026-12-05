package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/controlrepo"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

var ErrCostAdjustmentsNotFound = controlrepo.ErrCostAdjustmentsNotFound

func costAdjustmentsOverride(ctx context.Context, tx pgx.Tx) (*config.CostAdjustments, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT body FROM gateway_cost_adjustments_override WHERE id=1`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	value, err := config.DecodeCostAdjustments(raw)
	if err != nil {
		return nil, err
	}
	return &value, nil
}

// SetCostAdjustments writes (or, with nil, removes) the override under the
// configuration version lock, with an audit record. The gateway validates
// the whole candidate snapshot first.
func (s *Store) SetCostAdjustments(ctx context.Context, value *config.CostAdjustments, expected int64, requestID string) (int64, error) {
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
	action := "cost_adjustments.revert"
	if value == nil {
		result, err := tx.Exec(ctx, `DELETE FROM gateway_cost_adjustments_override WHERE id=1`)
		if err != nil {
			return 0, err
		}
		if result.RowsAffected() == 0 {
			return version, ErrCostAdjustmentsNotFound
		}
	} else {
		action = "cost_adjustments.set"
		raw, err := json.Marshal(value)
		if err != nil {
			return 0, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_cost_adjustments_override(id,body) VALUES(1,$1) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body`, raw); err != nil {
			return 0, err
		}
	}
	version++
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,'cost_adjustments',$2,$3,$4)`, action, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}
