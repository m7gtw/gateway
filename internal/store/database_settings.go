package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/controlrepo"
)

// ErrDatabaseSettingsNotFound: a revert found no stored override.
var ErrDatabaseSettingsNotFound = controlrepo.ErrDatabaseSettingsNotFound

// migrateDatabaseSettings creates the one-row table of the console override
// of the database step bounds (admission_timeout, admin_timeout,
// background_timeout), adopted by each replica at its next restart.
func migrateDatabaseSettings(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=430)`).Scan(&exists); err != nil || exists {
		return err
	}
	_, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS gateway_database_settings_override(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL); INSERT INTO gateway_schema_migrations(version) VALUES(430)`)
	return err
}

// databaseSettingsOverride reads the stored override. The body decodes
// leniently: members a later release adds are ignored, so an older replica
// keeps reading what it knows. A body whose bounds do not validate here (a
// later release that widened a range saved a value this one refuses, during
// a mixed-version rollout or after a rollback) is left out with ignored
// set: the override only applies at a restart, so refusing the whole
// snapshot for it would stop every replica's configuration sync and every
// boot while the database answers.
func databaseSettingsOverride(ctx context.Context, tx pgx.Tx) (value *config.DatabaseStepBounds, ignored bool, err error) {
	var raw []byte
	err = tx.QueryRow(ctx, `SELECT body FROM gateway_database_settings_override WHERE id=1`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var stored config.DatabaseStepBounds
	if json.Unmarshal(raw, &stored) != nil || stored.Validate() != nil {
		return nil, true, nil
	}
	return &stored, false, nil
}

// SetDatabaseSettings stores (value) or removes (nil) the override under the
// global configuration version, with its audit row in the same
// transaction. Saving the value already stored still moves the version, like
// every other control write: the caller compared the version it read.
func (s *Store) SetDatabaseSettings(ctx context.Context, value *config.DatabaseStepBounds, expected int64, requestID string) (int64, error) {
	if value != nil {
		if err := value.Validate(); err != nil {
			return 0, err
		}
		canonical := value.Canonical()
		value = &canonical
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
	action := "database_settings.revert"
	if value == nil {
		result, err := tx.Exec(ctx, `DELETE FROM gateway_database_settings_override WHERE id=1`)
		if err != nil {
			return 0, err
		}
		if result.RowsAffected() == 0 {
			return version, ErrDatabaseSettingsNotFound
		}
	} else {
		action = "database_settings.set"
		raw, err := json.Marshal(value)
		if err != nil {
			return 0, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_database_settings_override(id,body) VALUES(1,$1) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body`, raw); err != nil {
			return 0, err
		}
	}
	version++
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,'database_settings',$2,$3,$4)`, action, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}
