package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/controlrepo"
)

// ErrAskAISettingsNotFound: no console override of ask_ai exists to revert.
var ErrAskAISettingsNotFound = controlrepo.ErrAskAISettingsNotFound

// m7 ai's model settings are one gateway-wide row: models are shared
// infrastructure, so the default and the allowed list are global too.
func migrateAskAISettings(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_ask_ai_settings_override(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL); INSERT INTO gateway_schema_migrations(version) VALUES(345)`)
	return err
}

func askAISettingsOverride(ctx context.Context, tx pgx.Tx) (*config.AskAISettings, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT body FROM gateway_ask_ai_settings_override WHERE id=1`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var value config.AskAISettings
	if json.Unmarshal(raw, &value) != nil {
		return nil, errors.New("invalid persisted ask_ai override")
	}
	return &value, nil
}

// SetAskAISettings stores (or, with nil, removes) the ask_ai override under
// the global configuration CAS lock with committed actor audit. The gateway
// validates its complete candidate, models included, before calling this.
func (s *Store) SetAskAISettings(ctx context.Context, value *config.AskAISettings, expected int64, requestID string) (int64, error) {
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
	action := "ask_ai.revert"
	if value == nil {
		result, err := tx.Exec(ctx, `DELETE FROM gateway_ask_ai_settings_override WHERE id=1`)
		if err != nil {
			return 0, err
		}
		if result.RowsAffected() == 0 {
			return version, ErrAskAISettingsNotFound
		}
	} else {
		action = "ask_ai.set"
		stored := value.Clone()
		if stored.Models == nil {
			stored.Models = []string{}
		}
		raw, err := json.Marshal(stored)
		if err != nil {
			return 0, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_ask_ai_settings_override(id,body) VALUES(1,$1) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body`, raw); err != nil {
			return 0, err
		}
	}
	version++
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,'ask_ai',$2,$3,$4)`, action, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}
