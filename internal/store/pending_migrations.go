package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Migrations 92–95 reconcile the additive schemas from the quota,
// configuration and stream-clock work. Their runtime features are integrated
// separately; applying this schema does not enable them.
func migrateQuotaSettings(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=92)`).Scan(&exists); err != nil || exists {
		return err
	}
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_quota_state ADD COLUMN IF NOT EXISTS settings_override JSONB CHECK(settings_override IS NULL OR (jsonb_typeof(settings_override)='object' AND octet_length(settings_override::text)<=4096));
ALTER TABLE gateway_quota_reservations ADD COLUMN IF NOT EXISTS overrun_alert JSONB CHECK(overrun_alert IS NULL OR (jsonb_typeof(overrun_alert)='object' AND octet_length(overrun_alert::text)<=256));
INSERT INTO gateway_schema_migrations(version) VALUES(92)`)
	return err
}

func migrateCostAdjustments(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=93)`).Scan(&exists); err != nil || exists {
		return err
	}
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_cost_adjustments_override(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL CHECK(jsonb_typeof(body)='object'));
INSERT INTO gateway_schema_migrations(version) VALUES(93)`)
	return err
}

func migrateTimeoutKind(ctx context.Context, tx pgx.Tx) error {
	var current, legacy bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=94),EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=193)`).Scan(&current, &legacy); err != nil || current {
		return err
	}
	if legacy {
		if err := validateLegacyTimeoutSchema(ctx, tx); err != nil {
			return err
		}
	} else if _, err := tx.Exec(ctx, `ALTER TABLE gateway_usage_events ADD COLUMN timeout_kind TEXT CHECK(timeout_kind IN('first_byte','idle','max_duration','client_stall','request'))`); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO gateway_schema_migrations(version) VALUES(94)`)
	return err
}

// migrateAttemptTimeoutKind lets a request row say that an attempt
// timeout ended it. The CHECK on timeout_kind is replaced by one that also
// accepts 'attempt'. It is found by its column, not by its name: a database
// adopted from the legacy history may carry another name. The new CHECK is
// NOT VALID: every stored value already satisfies it (the old set is a
// subset), so nothing needs the scan of the usage table a validated
// constraint would take under an exclusive lock; new rows are checked.
func migrateAttemptTimeoutKind(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=315)`).Scan(&exists); err != nil || exists {
		return err
	}
	_, err := tx.Exec(ctx, `DO $$
DECLARE c text;
BEGIN
 FOR c IN SELECT k.conname FROM pg_constraint k JOIN pg_attribute a ON a.attrelid=k.conrelid AND a.attname='timeout_kind'
  WHERE k.conrelid=to_regclass('gateway_usage_events') AND k.contype='c' AND k.conkey=ARRAY[a.attnum]
 LOOP
  EXECUTE format('ALTER TABLE gateway_usage_events DROP CONSTRAINT %I', c);
 END LOOP;
END $$;
ALTER TABLE gateway_usage_events ADD CONSTRAINT gateway_usage_events_timeout_kind_check CHECK(timeout_kind IN('first_byte','idle','max_duration','client_stall','request','attempt')) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(315)`)
	return err
}

func migrateStreamClocks(ctx context.Context, tx pgx.Tx) error {
	var current, legacy bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=95),EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=194)`).Scan(&current, &legacy); err != nil || current {
		return err
	}
	if legacy {
		if err := validateLegacyStreamSchema(ctx, tx); err != nil {
			return err
		}
	} else if _, err := tx.Exec(ctx, `CREATE TABLE gateway_stream_clock_override(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL CHECK(jsonb_typeof(body)='object'))`); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO gateway_schema_migrations(version) VALUES(95)`)
	return err
}

func validateLegacyTimeoutSchema(ctx context.Context, tx pgx.Tx) error {
	// Preserve the original 193 history and data, but never let a bare
	// high-numbered history row stand in for the schema it claims.
	var compatible bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(
 SELECT 1 FROM pg_attribute a WHERE a.attrelid=to_regclass('gateway_usage_events') AND a.attname='timeout_kind'
 AND NOT a.attisdropped AND a.atttypid='text'::regtype AND NOT a.attnotnull AND NOT a.atthasdef
 AND EXISTS(SELECT 1 FROM pg_constraint c WHERE c.conrelid=a.attrelid AND c.contype='c' AND c.convalidated
   AND c.conkey=ARRAY[a.attnum] AND pg_get_expr(c.conbin,c.conrelid)=$1))`,
		`(timeout_kind = ANY (ARRAY['first_byte'::text, 'idle'::text, 'max_duration'::text, 'client_stall'::text, 'request'::text]))`).Scan(&compatible); err != nil {
		return err
	}
	if !compatible {
		return fmt.Errorf("legacy migration 193 does not match timeout-kind schema")
	}
	return nil
}

func validateLegacyStreamSchema(ctx context.Context, tx pgx.Tx) error {
	var compatible bool
	if err := tx.QueryRow(ctx, `SELECT
 (SELECT count(*)=2 AND bool_and(
   NOT a.atthasdef AND a.attnotnull AND
   ((a.attname='id' AND a.atttypid='smallint'::regtype) OR (a.attname='body' AND a.atttypid='jsonb'::regtype)))
  FROM pg_attribute a WHERE a.attrelid=to_regclass('gateway_stream_clock_override') AND a.attnum>0 AND NOT a.attisdropped)
 AND EXISTS(SELECT 1 FROM pg_constraint c JOIN pg_attribute a ON a.attrelid=c.conrelid AND c.conkey=ARRAY[a.attnum]
  WHERE c.conrelid=to_regclass('gateway_stream_clock_override') AND c.contype='p' AND a.attname='id')
	AND (SELECT count(*)=2 AND count(DISTINCT pg_get_expr(c.conbin,c.conrelid))=2 AND bool_and(c.convalidated AND pg_get_expr(c.conbin,c.conrelid)=ANY($1::text[]))
  FROM pg_constraint c WHERE c.conrelid=to_regclass('gateway_stream_clock_override') AND c.contype='c')`,
		[]string{`(id = 1)`, `(jsonb_typeof(body) = 'object'::text)`}).Scan(&compatible); err != nil {
		return err
	}
	if !compatible {
		return fmt.Errorf("legacy migration 194 does not match stream-clock schema")
	}
	return nil
}
