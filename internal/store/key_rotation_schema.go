package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// migrateKeyRotation runs inside the existing migration transaction/lock. The
// trigger enrolls future managed keys without changing their stable identity.
func migrateKeyRotation(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_schema_migrations WHERE version=18)`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	for _, statement := range []string{
		`ALTER TABLE gateway_managed_keys ADD COLUMN credential_version BIGINT NOT NULL DEFAULT 0 CHECK (credential_version >= 0)`,
		`CREATE TABLE gateway_key_credentials (
   id TEXT PRIMARY KEY DEFAULT ('cr_' || replace(gen_random_uuid()::text,'-','')),
   key_id TEXT NOT NULL REFERENCES gateway_managed_keys(id),
   version BIGINT NOT NULL CHECK (version >= 0),
   secret_sha256 BYTEA NOT NULL UNIQUE CHECK (octet_length(secret_sha256)=32),
   created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
   expires_at TIMESTAMPTZ,
   retire_at TIMESTAMPTZ,
   revoked_at TIMESTAMPTZ,
   replaces_id TEXT,
   request_id TEXT NOT NULL DEFAULT '',
   UNIQUE (key_id,version), UNIQUE (key_id,id),
   FOREIGN KEY (key_id,replaces_id) REFERENCES gateway_key_credentials(key_id,id)
  )`,
		`CREATE INDEX gateway_key_credentials_history_idx ON gateway_key_credentials (key_id,version DESC)`,
		`INSERT INTO gateway_key_credentials (key_id,version,secret_sha256,created_at,expires_at) SELECT id,0,secret_sha256,created_at,expires_at FROM gateway_managed_keys`,
		`CREATE FUNCTION gateway_seed_key_credential() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
    INSERT INTO gateway_key_credentials (key_id,version,secret_sha256,created_at,expires_at)
    VALUES (NEW.id,0,NEW.secret_sha256,NEW.created_at,NEW.expires_at);
    RETURN NEW;
   END $$`,
		`CREATE TRIGGER gateway_managed_key_credential_insert AFTER INSERT ON gateway_managed_keys FOR EACH ROW EXECUTE FUNCTION gateway_seed_key_credential()`,
		`INSERT INTO gateway_schema_migrations (version) VALUES (18)`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}
