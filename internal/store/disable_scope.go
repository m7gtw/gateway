package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// Disable scope. A disable records the scope of the actor who made
// it: global (a global administrator or the shared bearer), organization
// (an organization admin) or team (a team administrator or a member with
// the delegated key action). Enable needs an actor of at least that scope,
// so a team administrator cannot undo a disable that a global or
// organization administrator made. Rows disabled before this migration have
// no recorded scope and count as global.

var ErrDisableScope = errors.New("the object was disabled by a wider administrative scope")

const (
	DisableScopeTeam         = "team"
	DisableScopeOrganization = "organization"
	DisableScopeGlobal       = "global"
)

func disableScopeRank(scope string) int {
	switch scope {
	case DisableScopeTeam:
		return 1
	case DisableScopeOrganization:
		return 2
	}
	return 3
}

func migrateDisableScope(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=186)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_managed_keys ADD COLUMN disabled_scope TEXT CHECK (disabled_scope IN ('team','organization','global'));
ALTER TABLE gateway_teams ADD COLUMN disabled_scope TEXT CHECK (disabled_scope IN ('team','organization','global'));
INSERT INTO gateway_schema_migrations(version) VALUES(186)`)
	return e
}

// actorDisableScope is the scope of the acting administrator: an
// organization scope on the context, else the stored console role (no user
// is the shared bearer or a YAML operator, both global).
func actorDisableScope(ctx context.Context, tx pgx.Tx, userID string) (string, error) {
	if organizationScope(ctx) != "" {
		return DisableScopeOrganization, nil
	}
	if userID == "" {
		return DisableScopeGlobal, nil
	}
	var role string
	if err := tx.QueryRow(ctx, `SELECT role FROM gateway_console_users WHERE id=$1 AND disabled_at IS NULL`, userID).Scan(&role); errors.Is(err, pgx.ErrNoRows) {
		return "", ErrTeamForbidden
	} else if err != nil {
		return "", err
	}
	switch role {
	case "team_admin", "user", "team_viewer":
		return DisableScopeTeam, nil
	}
	return DisableScopeGlobal, nil
}

// checkEnableScope refuses an enable by an actor narrower than the scope
// recorded with the disable.
func checkEnableScope(actor string, recorded *string) error {
	scope := DisableScopeGlobal
	if recorded != nil {
		scope = *recorded
	}
	if disableScopeRank(actor) < disableScopeRank(scope) {
		return ErrDisableScope
	}
	return nil
}
