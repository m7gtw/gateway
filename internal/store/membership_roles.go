package store

import (
	"context"
	"github.com/m7gtw/gateway/internal/identityrepo"

	"github.com/jackc/pgx/v5"
)

func WithMembershipRoles(ctx context.Context) context.Context {
	return identityrepo.WithMembershipRoles(ctx)
}
func membershipRolesEnabled(ctx context.Context) bool {
	return identityrepo.MembershipRolesEnabled(ctx)
}

// Membership is one team of a scoped console user with its per-team role.
type Membership = identityrepo.Membership

// v37 backfills existing team administrators as admin in every membership so
// enabling the flag does not change anyone's access until an admin edits it.
func migrateMembershipRoles(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=37)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	for _, q := range []string{
		`ALTER TABLE gateway_console_user_teams ADD COLUMN role TEXT NOT NULL DEFAULT 'member' CHECK(role IN('member','admin'))`,
		`UPDATE gateway_console_user_teams m SET role='admin' FROM gateway_console_users u WHERE u.id=m.user_id AND u.role='team_admin'`,
		`INSERT INTO gateway_schema_migrations(version) VALUES(37)`,
	} {
		if _, e := tx.Exec(ctx, q); e != nil {
			return e
		}
	}
	return nil
}

// membershipRole picks the stored role for a team. Without an explicit choice,
// a team administrator keeps the legacy meaning (admin of every membership).
func membershipRole(role string, roles map[string]string, teamID string) string {
	return identityrepo.MembershipRole(role, roles, teamID)
}
