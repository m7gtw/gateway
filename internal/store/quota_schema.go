package store

import (
	"context"
	"github.com/jackc/pgx/v5"
)

func migrateQuota(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=29)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	for _, sql := range []string{
		`CREATE TABLE gateway_quota_state(id SMALLINT PRIMARY KEY CHECK(id=1),version BIGINT NOT NULL,base_fingerprint TEXT NOT NULL,policy_overrides JSONB NOT NULL DEFAULT '{}'::jsonb CHECK(jsonb_typeof(policy_overrides)='object' AND octet_length(policy_overrides::text)<=262144),rates_override JSONB CHECK(rates_override IS NULL OR (jsonb_typeof(rates_override)='array' AND jsonb_array_length(rates_override)<=256 AND octet_length(rates_override::text)<=262144)))`,
		`CREATE TABLE gateway_quota_approved_rates(provider_id TEXT NOT NULL,model TEXT NOT NULL,revision TEXT NOT NULL,body JSONB NOT NULL CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=4096),PRIMARY KEY(provider_id,model,revision))`,
		`CREATE TABLE gateway_quota_counters(subject TEXT NOT NULL,subject_id TEXT NOT NULL,dimension TEXT NOT NULL CHECK(dimension IN('tokens','day','month')),window_start TIMESTAMPTZ NOT NULL,used BIGINT NOT NULL CHECK(used>=0),PRIMARY KEY(subject,subject_id,dimension,window_start))`,
		`CREATE TABLE gateway_quota_reservations(id TEXT PRIMARY KEY,request_id TEXT NOT NULL,trace_id TEXT NOT NULL,key_id TEXT NOT NULL,team_id TEXT NOT NULL,model TEXT NOT NULL,provider_id TEXT NOT NULL,upstream_model TEXT NOT NULL,state TEXT NOT NULL CHECK(state IN('reserved','settled','released','unknown')),reserved_tokens BIGINT NOT NULL,reserved_units BIGINT NOT NULL,rate JSONB CHECK(rate IS NULL OR (jsonb_typeof(rate)='object' AND octet_length(rate::text)<=4096)),charges JSONB NOT NULL CHECK(jsonb_typeof(charges)='array' AND jsonb_array_length(charges)<=6 AND octet_length(charges::text)<=8192),input_tokens BIGINT,output_tokens BIGINT,actual_units BIGINT,created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),settled_at TIMESTAMPTZ)`,
		`CREATE INDEX gateway_quota_reservations_time ON gateway_quota_reservations(created_at DESC,id)`,
		`INSERT INTO gateway_schema_migrations(version) VALUES(29)`} {
		if _, e := tx.Exec(ctx, sql); e != nil {
			return e
		}
	}
	return nil
}

// v51 admits the UTC-day token dimension (tpd) in the shared counters.
func migrateTokensPerDay(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=51)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_quota_counters DROP CONSTRAINT gateway_quota_counters_dimension_check;
ALTER TABLE gateway_quota_counters ADD CONSTRAINT gateway_quota_counters_dimension_check CHECK(dimension IN('tokens','tokens_day','day','month'));
INSERT INTO gateway_schema_migrations(version) VALUES(51)`)
	return e
}
