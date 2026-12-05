package store

import (
	"context"
	"github.com/jackc/pgx/v5"
)

func migrateQuotaGovernance(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=30)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	for _, q := range []string{
		`CREATE TABLE gateway_quota_accounts(id TEXT PRIMARY KEY DEFAULT 'qa_'||replace(gen_random_uuid()::text,'-',''),kind TEXT NOT NULL CHECK(kind IN('project','organization')),name TEXT NOT NULL CHECK(length(name) BETWEEN 1 AND 100),parent_id TEXT REFERENCES gateway_quota_accounts(id),version BIGINT NOT NULL DEFAULT 1,disabled BOOLEAN NOT NULL DEFAULT false,created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp())`,
		`CREATE TABLE gateway_quota_attributions(key_id TEXT PRIMARY KEY REFERENCES gateway_managed_keys(id),user_id TEXT REFERENCES gateway_console_users(id),project_id TEXT REFERENCES gateway_quota_accounts(id),organization_id TEXT REFERENCES gateway_quota_accounts(id),version BIGINT NOT NULL DEFAULT 1,disabled BOOLEAN NOT NULL DEFAULT false)`,
		`CREATE TABLE gateway_quota_alerts(id TEXT PRIMARY KEY DEFAULT 'qalert_'||replace(gen_random_uuid()::text,'-',''),policy_id TEXT NOT NULL,subject TEXT NOT NULL,subject_id TEXT NOT NULL,dimension TEXT NOT NULL,window_start TIMESTAMPTZ NOT NULL,threshold INTEGER NOT NULL CHECK(threshold BETWEEN 1 AND 100),committed_units BIGINT NOT NULL,budget_units BIGINT NOT NULL,basis TEXT NOT NULL CHECK(basis IN('reservation','settlement')),request_id TEXT NOT NULL,trace_id TEXT NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),acknowledged_at TIMESTAMPTZ,acknowledged_by TEXT,UNIQUE(policy_id,subject,subject_id,dimension,window_start,threshold))`,
		`CREATE INDEX gateway_quota_alerts_time ON gateway_quota_alerts(created_at DESC,id)`,
		`ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_reservations_charges_check`,
		`ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_reservations_charges_check CHECK(jsonb_typeof(charges)='array' AND jsonb_array_length(charges)<=18 AND octet_length(charges::text)<=16384)`,
		`ALTER TABLE gateway_quota_reservations ADD COLUMN attribution JSONB NOT NULL DEFAULT '{}'::jsonb CHECK(jsonb_typeof(attribution)='object' AND octet_length(attribution::text)<=2048)`,
		`ALTER TABLE gateway_quota_reservations ADD COLUMN alert_policies JSONB NOT NULL DEFAULT '[]'::jsonb CHECK(jsonb_typeof(alert_policies)='array' AND jsonb_array_length(alert_policies)<=128 AND octet_length(alert_policies::text)<=65536)`,
		`INSERT INTO gateway_schema_migrations(version)VALUES(30)`,
	} {
		if _, e := tx.Exec(ctx, q); e != nil {
			return e
		}
	}
	return nil
}
