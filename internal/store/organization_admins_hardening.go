package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// Migration 175 hardens organization admins:
//   - An organization admin's teams come only from its organization: manual,
//     IdP-synced and SCIM-group rows of a user that belongs to an
//     organization count only for that organization's teams, and an
//     organization admin gets no SCIM or manual row at all. Disabled users
//     and deleted teams never appear in the organization branch, which also
//     drops the per-row NOT EXISTS probes of migration 174.
//   - organization_id belongs to team-scoped users only (the CHECK refuses
//     it on a global role; existing rows are cleared first).
//   - Native MFA may require org_admin as its own subject.
//   - Identity audit rows record the organization of their target when they
//     are written, so an organization admin's audit view does not move with
//     a team or a user that changes organization later. Older rows keep NULL
//     and are matched on the target's current organization.
//   - IdP-synced rows held by a role the sync never manages (team admins and
//     global roles) are removed, audited: they would otherwise administer the
//     team without membership_roles.
func migrateOrganizationAdminsHardening(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=175)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE OR REPLACE VIEW gateway_effective_user_teams AS
 SELECT m.user_id,m.team_id,m.role,m.source FROM gateway_console_user_teams m JOIN gateway_console_users u ON u.id=m.user_id
 WHERE NOT u.organization_admin AND (u.organization_id IS NULL OR EXISTS(SELECT 1 FROM gateway_teams t WHERE t.id=m.team_id AND t.organization_id=u.organization_id))
 UNION ALL
 SELECT DISTINCT gm.user_id,g.team_id,'member','scim_group' FROM gateway_scim_group_members gm JOIN gateway_scim_groups g ON g.id=gm.group_id JOIN gateway_console_users u ON u.id=gm.user_id
 WHERE g.team_id IS NOT NULL AND NOT u.organization_admin AND (u.organization_id IS NULL OR EXISTS(SELECT 1 FROM gateway_teams t WHERE t.id=g.team_id AND t.organization_id=u.organization_id))
 AND NOT EXISTS (SELECT 1 FROM gateway_console_user_teams m WHERE m.user_id=gm.user_id AND m.team_id=g.team_id)
 UNION ALL
 SELECT u.id,t.id,'admin','organization' FROM gateway_console_users u JOIN gateway_organizations o ON o.id=u.organization_id AND o.deleted_at IS NULL JOIN gateway_teams t ON t.organization_id=u.organization_id AND t.deleted_at IS NULL
 WHERE u.organization_admin AND u.disabled_at IS NULL;
UPDATE gateway_console_users SET organization_id=NULL WHERE organization_id IS NOT NULL AND NOT organization_admin AND role NOT IN ('user','team_viewer','team_admin');
ALTER TABLE gateway_console_users ADD CONSTRAINT gateway_console_users_organization_role_check CHECK (organization_id IS NULL OR role IN ('user','team_viewer','team_admin'));
ALTER TABLE gateway_native_mfa_requirements DROP CONSTRAINT IF EXISTS gateway_native_mfa_requirements_subject_check;
ALTER TABLE gateway_native_mfa_requirements ADD CONSTRAINT gateway_native_mfa_requirements_subject_check CHECK(subject IN('admin','viewer','operator','user','team_viewer','team_admin','org_admin','shared:admin','shared:viewer'));
ALTER TABLE gateway_identity_audit ADD COLUMN organization_id TEXT;
CREATE FUNCTION gateway_identity_audit_organization() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.organization_id IS NULL THEN
  NEW.organization_id := COALESCE(
   (SELECT organization_id FROM gateway_teams WHERE id=NEW.target_id),
   (SELECT organization_id FROM gateway_console_users WHERE id=NEW.target_id),
   (SELECT t.organization_id FROM gateway_managed_keys k JOIN gateway_teams t ON t.id=k.team_id WHERE k.id=NEW.target_id),
   (SELECT organization_id FROM gateway_teams WHERE id=split_part(NEW.target_id,'/',2)),
   '');
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER gateway_identity_audit_organization BEFORE INSERT ON gateway_identity_audit FOR EACH ROW EXECUTE FUNCTION gateway_identity_audit_organization();
CREATE INDEX gateway_identity_audit_organization_idx ON gateway_identity_audit(organization_id,occurred_at) WHERE organization_id<>'';
INSERT INTO gateway_identity_audit (action,target_id,actor,request_id)
 SELECT 'membership.idp_remove',m.user_id||'/'||m.team_id,'system:migration-175','migration-175' FROM gateway_console_user_teams m JOIN gateway_console_users u ON u.id=m.user_id
 WHERE m.source LIKE 'idp:%' AND (u.organization_admin OR u.role NOT IN ('user','team_viewer'));
DELETE FROM gateway_console_user_teams m USING gateway_console_users u WHERE u.id=m.user_id AND m.source LIKE 'idp:%' AND (u.organization_admin OR u.role NOT IN ('user','team_viewer'));
INSERT INTO gateway_schema_migrations(version) VALUES(175)`)
	return e
}

// ErrTeamForeignMembers refuses moving a team that still has members of
// another organization: they would keep reading the team in
// its new tenant, out of sight of that tenant's organization admin.
var ErrTeamForeignMembers = errors.New("team has members of another organization")

type organizationAdminsKey struct{}

// WithOrganizationAdmins marks a request served while organization_admins is
// on. Without it, an organization admin's past authority is not live: the
// customer credentials and invitations it issued, and JIT routing. A stored
// user placement still binds writes; a global administrator clears it with
// an empty organization_id.
func WithOrganizationAdmins(ctx context.Context) context.Context {
	return context.WithValue(ctx, organizationAdminsKey{}, true)
}

func organizationAdminsOn(ctx context.Context) bool {
	v, _ := ctx.Value(organizationAdminsKey{}).(bool)
	return v
}

// foreignMembershipCheck refuses a user of an organization that still holds
// a stored membership (manual or IdP-synced) in a team of another
// organization after a write.
func foreignMembershipCheck(ctx context.Context, tx pgx.Tx, userID, org string) error {
	if org == "" {
		return nil
	}
	var foreign bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_console_user_teams m JOIN gateway_teams t ON t.id=m.team_id WHERE m.user_id=$1 AND t.deleted_at IS NULL AND t.organization_id<>$2)`, userID, org).Scan(&foreign); err != nil {
		return err
	}
	if foreign {
		return ErrOrganizationScope
	}
	return nil
}
