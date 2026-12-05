package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// Organization administrators in a multi-tenant mode
// (organization_admins). A console user may belong to one organization
// (organization_id). The org_admin role administers exactly one
// organization: its teams are computed from the organization on every
// session read. Every write an organization admin makes carries its
// organization in the context (WithOrganizationScope) and each store
// transaction checks the organization of the target as stored, never one
// taken from the request.

// ErrOrganizationScope refuses a write whose target lies outside the acting
// organization admin's organization, or a membership outside the user's
// organization.
var ErrOrganizationScope = errors.New("target is outside the organization")

type organizationScopeKey struct{}
type userOrganizationKey struct{}

// WithOrganizationScope binds a request to an organization admin's
// organization: user and team writes then accept only targets stored in it.
func WithOrganizationScope(ctx context.Context, organizationID string) context.Context {
	return context.WithValue(ctx, organizationScopeKey{}, organizationID)
}

func organizationScope(ctx context.Context) string {
	v, _ := ctx.Value(organizationScopeKey{}).(string)
	return v
}

// WithUserOrganization names the organization a global administrator
// assigns to the user a create or update writes; an empty ID clears it.
func WithUserOrganization(ctx context.Context, organizationID string) context.Context {
	return context.WithValue(ctx, userOrganizationKey{}, &organizationID)
}

// userOrganization returns the explicit assignment, if any.
func userOrganization(ctx context.Context) (string, bool) {
	v, _ := ctx.Value(userOrganizationKey{}).(*string)
	if v == nil {
		return "", false
	}
	return *v, true
}

func migrateOrganizationAdmins(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=174)`).Scan(&exists); e != nil || exists {
		return e
	}
	// An organization admin is stored as team_admin with organization_admin,
	// and the effective-membership view gives it every team of its
	// organization as an admin membership, so every existing team-admin
	// check in the store covers it. The view lives in the database: an older
	// binary sees a team admin of every team of the organization, without
	// the flag or the deleted-organization check, so org admins must be
	// disabled or demoted before a rollback (migration 175 refines the view).
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_console_users ADD COLUMN organization_id TEXT REFERENCES gateway_organizations(id),
 ADD COLUMN organization_admin BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE gateway_console_users ADD CONSTRAINT gateway_console_users_org_admin_check CHECK (NOT organization_admin OR (organization_id IS NOT NULL AND role='team_admin'));
CREATE INDEX gateway_console_users_organization_idx ON gateway_console_users(organization_id) WHERE organization_id IS NOT NULL;
CREATE OR REPLACE VIEW gateway_effective_user_teams AS
 SELECT user_id,team_id,role,source FROM gateway_console_user_teams
 UNION ALL
 SELECT DISTINCT gm.user_id,g.team_id,'member','scim_group' FROM gateway_scim_group_members gm JOIN gateway_scim_groups g ON g.id=gm.group_id
 WHERE g.team_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM gateway_console_user_teams m WHERE m.user_id=gm.user_id AND m.team_id=g.team_id)
 UNION ALL
 SELECT u.id,t.id,'admin','organization' FROM gateway_console_users u JOIN gateway_organizations o ON o.id=u.organization_id AND o.deleted_at IS NULL JOIN gateway_teams t ON t.organization_id=u.organization_id
 WHERE u.organization_admin AND NOT EXISTS (SELECT 1 FROM gateway_console_user_teams m WHERE m.user_id=u.id AND m.team_id=t.id)
 AND NOT EXISTS (SELECT 1 FROM gateway_scim_group_members gm JOIN gateway_scim_groups g ON g.id=gm.group_id WHERE gm.user_id=u.id AND g.team_id=t.id);
INSERT INTO gateway_schema_migrations(version) VALUES(174)`)
	return e
}

// scopedUserRole is a role an organization admin may hold over others: a
// team-scoped role, never org_admin or a global role.
func scopedUserRole(role string) bool { return scopedMembershipRole(role) }

// checkUserOrganization enforces, inside a user write transaction, that a
// scoped write targets a user stored in the acting organization with a
// team-scoped role (creating: a new user), that it grants only a
// team-scoped role, that org_admin has an organization and no teams, that
// only team-scoped users and org_admin carry an organization, and that every
// team belongs to the user's organization. It returns the organization to
// store (possibly empty). A global role drops the stored organization, and
// so does a deleted organization for a team-scoped user; a global
// administrator clears it explicitly with an empty assignment.
func checkUserOrganization(ctx context.Context, tx pgx.Tx, creating bool, storedOrg, storedRole, role string, teams []string) (string, error) {
	scope := organizationScope(ctx)
	org := storedOrg
	assigned, explicit := userOrganization(ctx)
	if explicit {
		org = assigned
	}
	if scope != "" {
		if !creating && (storedOrg != scope || !scopedUserRole(storedRole)) || !scopedUserRole(role) || explicit && assigned != scope {
			return "", ErrOrganizationScope
		}
		org = scope
	}
	if role != "org_admin" && !scopedUserRole(role) {
		// Global roles are gateway-wide: assigning an organization is
		// refused, a stored one is dropped.
		if explicit && assigned != "" {
			return "", ErrOrganizationScope
		}
		return "", nil
	}
	if role == "org_admin" && (org == "" || len(teams) != 0) {
		return "", ErrOrganizationScope
	}
	if org == "" {
		return "", nil
	}
	var active bool
	if err := tx.QueryRow(ctx, `SELECT deleted_at IS NULL FROM gateway_organizations WHERE id=$1 FOR SHARE`, org).Scan(&active); errors.Is(err, pgx.ErrNoRows) || err == nil && !active {
		if explicit || scope != "" || role == "org_admin" {
			return "", ErrIdentityNotFound
		}
		// The organization was deleted: it no longer constrains the user.
		org = ""
	} else if err != nil {
		return "", err
	}
	for _, team := range teams {
		var teamOrg string
		if err := tx.QueryRow(ctx, `SELECT organization_id FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, team).Scan(&teamOrg); errors.Is(err, pgx.ErrNoRows) {
			return "", ErrIdentityNotFound
		} else if err != nil {
			return "", err
		}
		if org != "" && teamOrg != org {
			return "", ErrOrganizationScope
		}
	}
	return org, nil
}

// organizationAuditWhere limits audit rows to the identity events recorded
// for $9 when they were written (migration 175); a row written before it
// matches when its target is, now, a team, user or key of $9 (or a synced
// membership of one of its teams). Control-plane events are global and
// excluded.
const organizationAuditWhere = ` AND ($9 = '' OR organization_id=$9 OR organization_id IS NULL AND (target_id IN (SELECT id FROM gateway_teams WHERE organization_id=$9) OR target_id IN (SELECT id FROM gateway_console_users WHERE organization_id=$9) OR target_id IN (SELECT k.id FROM gateway_managed_keys k JOIN gateway_teams t ON t.id=k.team_id WHERE t.organization_id=$9) OR split_part(target_id,'/',2) IN (SELECT id FROM gateway_teams WHERE organization_id=$9)))`
