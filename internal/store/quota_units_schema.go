package store

import (
	"context"
	"github.com/jackc/pgx/v5"
)

func migrateQuotaUnits(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=32)`).Scan(&exists); err != nil || exists {
		return err
	}
	for _, query := range []string{
		`ALTER TABLE gateway_quota_reservations ADD COLUMN measurement_unit TEXT NOT NULL DEFAULT '',ADD COLUMN measurement_variant TEXT NOT NULL DEFAULT '',ADD COLUMN reserved_measurement BIGINT NOT NULL DEFAULT 0 CHECK(reserved_measurement>=0),ADD COLUMN actual_measurement BIGINT CHECK(actual_measurement>=0)`,
		`CREATE TABLE gateway_quota_measurements(id TEXT PRIMARY KEY,body JSONB NOT NULL CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=8192),fingerprint TEXT NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp())`,
		`INSERT INTO gateway_schema_migrations(version)VALUES(32)`,
	} {
		if _, err := tx.Exec(ctx, query); err != nil {
			return err
		}
	}
	return nil
}
