package store

import (
	"context"
	"github.com/jackc/pgx/v5"
)

func migrateQuotaFinance(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=31)`).Scan(&exists); e != nil || exists {
		return e
	}
	for _, q := range []string{
		`CREATE TABLE gateway_quota_finance_state(id SMALLINT PRIMARY KEY CHECK(id=1),version BIGINT NOT NULL DEFAULT 0)`,
		`INSERT INTO gateway_quota_finance_state(id)VALUES(1)`,
		`CREATE TABLE gateway_quota_billing_imports(id TEXT PRIMARY KEY,fingerprint TEXT NOT NULL,body JSONB NOT NULL CHECK(octet_length(body::text)<=1048576),source TEXT NOT NULL,account_id TEXT NOT NULL,period_start TIMESTAMPTZ NOT NULL,period_end TIMESTAMPTZ NOT NULL,currency TEXT NOT NULL CHECK(currency='USD'),coverage TEXT NOT NULL,source_sha256 TEXT NOT NULL,actor TEXT NOT NULL,request_id TEXT NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),UNIQUE(source,account_id,source_sha256))`,
		`CREATE TABLE gateway_quota_billing_lines(import_id TEXT NOT NULL REFERENCES gateway_quota_billing_imports(id),id TEXT NOT NULL,provider_id TEXT NOT NULL,connection TEXT NOT NULL,upstream_model TEXT NOT NULL,inference_id TEXT NOT NULL DEFAULT '',provider_request_id TEXT NOT NULL DEFAULT '',kind TEXT NOT NULL,amount_units BIGINT NOT NULL,match_state TEXT NOT NULL CHECK(match_state IN('matched','unmatched','aggregate')),estimated_units BIGINT,PRIMARY KEY(import_id,id))`,
		`CREATE INDEX gateway_quota_billing_lines_inference ON gateway_quota_billing_lines(inference_id) WHERE inference_id<>''`,
		`CREATE TABLE gateway_quota_provider_receipts(inference_id TEXT PRIMARY KEY,provider_request_id TEXT NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp())`,
		`CREATE TABLE gateway_quota_charge_reconciliation(id TEXT PRIMARY KEY,reservation_id TEXT NOT NULL UNIQUE,import_id TEXT NOT NULL,line_id TEXT NOT NULL,amount_units BIGINT NOT NULL CHECK(amount_units>0),evidence_fingerprint TEXT NOT NULL,body JSONB NOT NULL,actor TEXT NOT NULL,request_id TEXT NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),FOREIGN KEY(import_id,line_id)REFERENCES gateway_quota_billing_lines(import_id,id))`,
		`CREATE TABLE gateway_quota_reconciliation(id TEXT PRIMARY KEY,reservation_id TEXT NOT NULL UNIQUE,evidence_fingerprint TEXT NOT NULL,receipt_fingerprint TEXT NOT NULL,body JSONB NOT NULL,actor TEXT NOT NULL,request_id TEXT NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp())`,
		`CREATE TABLE gateway_quota_ledger_archive(id TEXT PRIMARY KEY,body JSONB NOT NULL,fingerprint TEXT NOT NULL,archived_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),actor TEXT NOT NULL,request_id TEXT NOT NULL)`,
		`INSERT INTO gateway_schema_migrations(version)VALUES(31)`,
	} {
		if _, e := tx.Exec(ctx, q); e != nil {
			return e
		}
	}
	return nil
}
