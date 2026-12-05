package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

// migrateQuotaHierarchy (136) widens the reservation charge bound so
// one reservation can carry the per-child template counters next to the
// existing subject and scope charges. It only loosens a CHECK: every
// existing row already satisfies it, and no counter or history changes.
// An older binary keeps writing at most 68 charges, which the wider bound
// still admits.
func migrateQuotaHierarchy(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=136)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, fmt.Sprintf(`ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_reservations_charges_check;
ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_reservations_charges_check CHECK(jsonb_typeof(charges)='array' AND jsonb_array_length(charges)<=%d AND octet_length(charges::text)<=%d);
INSERT INTO gateway_schema_migrations(version) VALUES(136)`, quotarepo.MaxHierarchicalCharges, quotarepo.MaxHierarchicalChargeBytes))
	return e
}
