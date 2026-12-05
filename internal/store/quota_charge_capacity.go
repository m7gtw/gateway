package store

import (
	"context"
	"github.com/jackc/pgx/v5"
)

// migrateQuotaChargeCapacity preserves accepted history while allowing all
// seven matching quota subjects across their four captured windows.
func migrateQuotaChargeCapacity(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_reservations_charges_check;
ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_reservations_charges_check CHECK(jsonb_typeof(charges)='array' AND jsonb_array_length(charges)<=28 AND octet_length(charges::text)<=16384);
INSERT INTO gateway_schema_migrations(version) VALUES(101)`)
	return err
}
