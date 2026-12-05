package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// v35 is additive: legacy keys, receipts and usage rows keep NULL owners, and a
// rollback binary ignores the new columns without changing authentication.
func migrateOwnership(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=35)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	for _, q := range []string{
		`CREATE TABLE gateway_workloads(id TEXT PRIMARY KEY,team_id TEXT NOT NULL REFERENCES gateway_teams(id),name TEXT NOT NULL CHECK(char_length(name) BETWEEN 2 AND 128),description TEXT NOT NULL DEFAULT '' CHECK(char_length(description)<=512),responsible_user_id TEXT REFERENCES gateway_console_users(id),source TEXT NOT NULL CHECK(source IN('yaml','console')),version BIGINT NOT NULL DEFAULT 0,disabled_at TIMESTAMPTZ,deleted_at TIMESTAMPTZ,created_at TIMESTAMPTZ NOT NULL DEFAULT now(),updated_at TIMESTAMPTZ NOT NULL DEFAULT now())`,
		`CREATE INDEX gateway_workloads_team_idx ON gateway_workloads(team_id,name,id) WHERE deleted_at IS NULL`,
		`ALTER TABLE gateway_managed_keys ADD COLUMN owner_kind TEXT CHECK(owner_kind IN('user','workload'))`,
		`ALTER TABLE gateway_managed_keys ADD COLUMN owner_id TEXT`,
		`ALTER TABLE gateway_managed_keys ADD COLUMN owner_version BIGINT NOT NULL DEFAULT 0`,
		`ALTER TABLE gateway_managed_keys ADD CONSTRAINT gateway_managed_keys_owner_pair CHECK((owner_kind IS NULL)=(owner_id IS NULL))`,
		`CREATE INDEX gateway_managed_keys_owner_idx ON gateway_managed_keys(owner_kind,owner_id) WHERE owner_id IS NOT NULL AND deleted_at IS NULL`,
		`ALTER TABLE gateway_usage_events ADD COLUMN owner_kind TEXT CHECK(owner_kind IN('user','workload'))`,
		`ALTER TABLE gateway_usage_events ADD COLUMN owner_id TEXT`,
		`CREATE INDEX gateway_usage_events_owner_idx ON gateway_usage_events(owner_kind,owner_id,occurred_at DESC) WHERE owner_id IS NOT NULL`,
		`ALTER TABLE gateway_durable_usage ADD COLUMN owner_kind TEXT CHECK(owner_kind IN('user','workload'))`,
		`ALTER TABLE gateway_durable_usage ADD COLUMN owner_id TEXT`,
		`INSERT INTO gateway_schema_migrations(version) VALUES(35)`,
	} {
		if _, e := tx.Exec(ctx, q); e != nil {
			return e
		}
	}
	return nil
}
