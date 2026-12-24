package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func migrateValuationEstimated(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=462)`).Scan(&exists); err != nil || exists {
		return err
	}
	_, err := tx.Exec(ctx, `DO $$
DECLARE item record;
BEGIN
 FOR item IN SELECT conrelid::regclass AS relation, conname FROM pg_constraint
  WHERE conrelid IN ('gateway_usage_valuations'::regclass,'gateway_usage_charge_lines'::regclass)
    AND contype='c' AND pg_get_constraintdef(oid) LIKE '%state%' AND pg_get_constraintdef(oid) LIKE '%known%'
 LOOP
  EXECUTE format('ALTER TABLE %s DROP CONSTRAINT %I', item.relation, item.conname);
 END LOOP;
END $$;
ALTER TABLE gateway_usage_valuations ADD COLUMN basis TEXT[],
 ADD CONSTRAINT gateway_usage_valuations_state_check CHECK(state IN ('known','estimated','partial','unknown','covered')) NOT VALID,
 ADD CONSTRAINT gateway_usage_valuations_amount_check CHECK((state IN ('known','estimated'))=(amount_usd IS NOT NULL)) NOT VALID,
 ADD CONSTRAINT gateway_usage_valuations_basis_check CHECK(state<>'estimated' OR coalesce(cardinality(basis),0)>0) NOT VALID;
ALTER TABLE gateway_usage_charge_lines ADD COLUMN basis TEXT[],
 ADD CONSTRAINT gateway_usage_charge_lines_state_check CHECK(state IN ('known','estimated','unknown')) NOT VALID,
 ADD CONSTRAINT gateway_usage_charge_lines_priced_check CHECK((state IN ('known','estimated'))=(amount_usd IS NOT NULL)) NOT VALID,
 ADD CONSTRAINT gateway_usage_charge_lines_basis_check CHECK(state<>'estimated' OR coalesce(cardinality(basis),0)>0) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(462)`)
	return err
}

// Validate while concurrent readers and writers can continue.
func migrateValuationEstimatedValidate(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=463)`).Scan(&exists); err != nil || exists {
		return err
	}
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_usage_valuations VALIDATE CONSTRAINT gateway_usage_valuations_state_check,
 VALIDATE CONSTRAINT gateway_usage_valuations_amount_check, VALIDATE CONSTRAINT gateway_usage_valuations_basis_check;
ALTER TABLE gateway_usage_charge_lines VALIDATE CONSTRAINT gateway_usage_charge_lines_state_check,
 VALIDATE CONSTRAINT gateway_usage_charge_lines_priced_check, VALIDATE CONSTRAINT gateway_usage_charge_lines_basis_check;
INSERT INTO gateway_schema_migrations(version) VALUES(463)`)
	return err
}
