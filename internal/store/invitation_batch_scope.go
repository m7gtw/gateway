package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// migrateInvitationBatchScope (420) gives each organization its own bulk
// import keys. A batch row was unique by (batch key, row) across the whole
// gateway, so an organization admin who chose a key another organization
// had already used could not import at all: the insert hit the other
// organization's row, which the retry read is not allowed to return. The
// key now carries the organization the invitation is stored with
// (invitationScope: an organization admin's own, the one a global
// administrator assigned, or none), so retries find their row by it.
// Every pair of rows the old key let in differs under the new one too, so
// existing rows satisfy it, and both statements are written to run a second
// time unchanged.
//
// migration-guard:index-lock invitations are people an administrator invites, hundreds to a few thousand rows, and the partial index covers only bulk rows
func migrateInvitationBatchScope(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=420)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_console_invitations DROP CONSTRAINT IF EXISTS gateway_console_invitations_batch_key_batch_row_key;
CREATE UNIQUE INDEX IF NOT EXISTS gateway_console_invitations_batch_idx ON gateway_console_invitations((COALESCE(organization_id,'')),batch_key,batch_row) WHERE batch_key IS NOT NULL;
INSERT INTO gateway_schema_migrations(version) VALUES(420)`)
	return e
}
