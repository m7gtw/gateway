package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func migrateManagedKeyUpdatedAt(ctx context.Context, tx pgx.Tx) error {
	var applied bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=460)`).Scan(&applied); err != nil || applied {
		return err
	}
	// Existing keys have no recorded update time. Adding the nullable column
	// without a default leaves it unknown and avoids scanning or rewriting rows.
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_managed_keys ADD COLUMN updated_at TIMESTAMPTZ NULL;
INSERT INTO gateway_schema_migrations(version) VALUES(460)`)
	return err
}
