package store

import (
	"context"
	"github.com/jackc/pgx/v5"
)

func migrateEntitlements(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=25)`).Scan(&exists); err != nil || exists {
		return err
	}
	for _, query := range []string{
		`CREATE TABLE gateway_entitlement_plans(id TEXT PRIMARY KEY,body JSONB,is_override BOOLEAN NOT NULL,version BIGINT NOT NULL CHECK(version>0),CHECK((is_override AND jsonb_typeof(body)='object') OR (NOT is_override AND body IS NULL)))`,
		`CREATE TABLE gateway_team_entitlements(team_id TEXT PRIMARY KEY REFERENCES gateway_teams(id),body JSONB,is_override BOOLEAN NOT NULL,version BIGINT NOT NULL CHECK(version>0),CHECK((is_override AND jsonb_typeof(body)='object') OR (NOT is_override AND body IS NULL)))`,
		`INSERT INTO gateway_schema_migrations(version) VALUES(25)`,
	} {
		if _, err := tx.Exec(ctx, query); err != nil {
			return err
		}
	}
	return nil
}
