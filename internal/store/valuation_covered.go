package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// migrateValuationCovered (migration 405) admits the valuation state
// "covered": a request a person's own provider plan paid for
// (subscription_passthrough). It has tokens and no amount: neither a known
// zero nor an unknown cost. The amount rule of the table already holds for
// it (only a known valuation carries an amount). list_price_usd is what
// such a request would have cost per token, kept apart from amount_usd so
// that no sum of amounts can include it; only a covered row may carry it.
func migrateValuationCovered(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=405)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `DO $$
DECLARE name text;
BEGIN
 FOR name IN SELECT conname FROM pg_constraint WHERE conrelid='gateway_usage_valuations'::regclass AND contype='c'
  AND pg_get_constraintdef(oid) LIKE '%partial%' AND pg_get_constraintdef(oid) LIKE '%unknown%' AND pg_get_constraintdef(oid) NOT LIKE '%amount_usd%'
 LOOP
  EXECUTE format('ALTER TABLE gateway_usage_valuations DROP CONSTRAINT %I', name);
 END LOOP;
END $$;
ALTER TABLE gateway_usage_valuations ADD CONSTRAINT gateway_usage_valuations_state_check CHECK(state IN ('known','partial','unknown','covered')) NOT VALID;
ALTER TABLE gateway_usage_valuations ADD COLUMN list_price_usd NUMERIC;
ALTER TABLE gateway_usage_valuations ADD CONSTRAINT gateway_usage_valuations_list_price_usd_check CHECK(list_price_usd IS NULL OR (state='covered' AND list_price_usd>=0)) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(405)`)
	return e
}

// migrateValuationCoveredValidate (migration 415) validates the two checks
// migration 405 adds NOT VALID. Adding them valid would read the whole
// valuation table under the ACCESS EXCLUSIVE lock of ALTER TABLE ... ADD,
// stopping every write for the length of the scan. New rows were checked
// from 405 on; VALIDATE CONSTRAINT reads the old ones under SHARE UPDATE
// EXCLUSIVE, which lets reads and writes go on, in its own step. On a
// database that applied 405 before it added them NOT VALID, both checks
// are already valid and this step changes nothing.
func migrateValuationCoveredValidate(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=415)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_usage_valuations VALIDATE CONSTRAINT gateway_usage_valuations_state_check;
ALTER TABLE gateway_usage_valuations VALIDATE CONSTRAINT gateway_usage_valuations_list_price_usd_check;
INSERT INTO gateway_schema_migrations(version) VALUES(415)`)
	return e
}
