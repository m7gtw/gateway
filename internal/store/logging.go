package store

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/controlrepo"
)

var ErrLoggingNotFound = controlrepo.ErrLoggingNotFound

func migrateLogging(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_logging_override(id SMALLINT PRIMARY KEY CHECK(id=1),level TEXT NOT NULL); INSERT INTO gateway_schema_migrations(version) VALUES(97)`)
	return err
}
func loggingOverride(ctx context.Context, tx pgx.Tx) (*string, error) {
	var level string
	err := tx.QueryRow(ctx, `SELECT level FROM gateway_logging_override WHERE id=1`).Scan(&level)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if config.ValidateLoggingLevel(level) != nil {
		return nil, errors.New("invalid persisted logging override")
	}
	return &level, nil
}

// SetLogging shares the global configuration CAS lock and committed actor audit.
// The gateway validates its complete candidate before calling this method.
func (s *Store) SetLogging(ctx context.Context, value *string, expected int64, requestID string) (int64, error) {
	if value != nil {
		if err := config.ValidateLoggingLevel(*value); err != nil {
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
	action := "logging.revert"
	if value == nil {
		result, err := tx.Exec(ctx, `DELETE FROM gateway_logging_override WHERE id=1`)
		if err != nil {
			return 0, err
		}
		if result.RowsAffected() == 0 {
			return version, ErrLoggingNotFound
		}
	} else {
		action = "logging.set"
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_logging_override(id,level) VALUES(1,$1) ON CONFLICT(id) DO UPDATE SET level=EXCLUDED.level`, *value); err != nil {
			return 0, err
		}
	}
	version++
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,'logging',$2,$3,$4)`, action, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}
