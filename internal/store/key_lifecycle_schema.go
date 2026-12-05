package store

import (
	"context"
	"github.com/jackc/pgx/v5"
)

func migrateKeyLifecycle(ctx context.Context, tx pgx.Tx) error {
	_, e := tx.Exec(ctx, `
ALTER TABLE gateway_managed_keys ADD COLUMN tags JSONB NOT NULL DEFAULT '{}' CHECK(jsonb_typeof(tags)='object' AND octet_length(tags::text)<=4096), ADD COLUMN tags_version BIGINT NOT NULL DEFAULT 0 CHECK(tags_version>=0);
ALTER TABLE gateway_key_credentials ADD COLUMN pending_activation BOOLEAN NOT NULL DEFAULT FALSE,ADD COLUMN origin_trace_id TEXT NOT NULL DEFAULT '',ADD COLUMN origin_span_id TEXT NOT NULL DEFAULT '';
CREATE TABLE gateway_key_security_override(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=16384),base_fingerprint TEXT NOT NULL CHECK(base_fingerprint ~ '^[a-f0-9]{64}$'));
CREATE TABLE gateway_key_rotation_schedules(
 key_id TEXT PRIMARY KEY REFERENCES gateway_managed_keys(id),version BIGINT NOT NULL CHECK(version>0),credential_id TEXT NOT NULL REFERENCES gateway_key_credentials(id),credential_version BIGINT NOT NULL,parent_credential_version BIGINT NOT NULL,
 status TEXT NOT NULL CHECK(status IN('prepared','armed','activated','cancelled','blocked')),activate_at TIMESTAMPTZ NOT NULL,overlap_seconds INTEGER NOT NULL CHECK(overlap_seconds BETWEEN 0 AND 86400),expires_at TIMESTAMPTZ,expires_in TEXT NOT NULL DEFAULT '' CHECK(octet_length(expires_in)<=32),confirmation_sha256 BYTEA NOT NULL CHECK(octet_length(confirmation_sha256)=32),actor_user_id TEXT NOT NULL DEFAULT '',created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),confirmed_at TIMESTAMPTZ,activated_at TIMESTAMPTZ,cancelled_at TIMESTAMPTZ,last_error TEXT NOT NULL DEFAULT '',request_id TEXT NOT NULL DEFAULT '',trace_id TEXT NOT NULL DEFAULT '',span_id TEXT NOT NULL DEFAULT '');
CREATE INDEX gateway_key_rotation_due ON gateway_key_rotation_schedules(activate_at,key_id) WHERE status='armed';
INSERT INTO gateway_schema_migrations(version)VALUES(125);`)
	return e
}
