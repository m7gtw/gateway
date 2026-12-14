package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"sort"

	"github.com/jackc/pgx/v5"
)

// ConsoleUser is a named control-plane principal. Its credential hash never
// leaves storage and is intentionally absent from JSON responses.
var ErrConsoleUserNotFound = identityrepo.ErrConsoleUserNotFound

type ConsoleUser = identityrepo.ConsoleUser

func (s *Store) ListConsoleUsers(ctx context.Context) ([]ConsoleUser, error) {
	items := []ConsoleUser{}
	rows, err := s.pool.Query(ctx, `SELECT id,name,CASE WHEN organization_admin THEN 'org_admin' ELSE role END,version,created_at,disabled_at,COALESCE(organization_id,''),CASE WHEN EXISTS(SELECT 1 FROM gateway_scim_users s WHERE s.user_id=gateway_console_users.id) THEN 'scim' WHEN EXISTS(SELECT 1 FROM gateway_federated_identities f WHERE f.user_id=gateway_console_users.id) THEN 'jit' ELSE '' END,COALESCE((SELECT f.state FROM gateway_federated_identities f WHERE f.user_id=gateway_console_users.id),''),COALESCE((SELECT f.protocol FROM gateway_federated_identities f WHERE f.user_id=gateway_console_users.id),'') FROM gateway_console_users WHERE ($1='' OR organization_id=$1) ORDER BY created_at DESC,id DESC LIMIT 500`, organizationScope(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var u ConsoleUser
		if err := rows.Scan(&u.ID, &u.Name, &u.Role, &u.Version, &u.CreatedAt, &u.DisabledAt, &u.OrganizationID, &u.Provisioning, &u.Approval, &u.Federation); err != nil {
			return nil, err
		}
		items = append(items, u)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if len(items) == 0 {
		return items, nil
	}
	ids := make([]string, len(items))
	index := make(map[string]int, len(items))
	for i := range items {
		ids[i], index[items[i].ID] = items[i].ID, i
		items[i].TeamIDs, items[i].AdminTeamIDs, items[i].Memberships = []string{}, []string{}, []Membership{}
	}
	memberships, err := s.pool.Query(ctx, `SELECT m.user_id,m.team_id,m.role,m.source FROM gateway_effective_user_teams m JOIN gateway_teams t ON t.id=m.team_id WHERE m.user_id=ANY($1) AND t.deleted_at IS NULL ORDER BY m.user_id,m.team_id`, ids)
	if err != nil {
		return nil, err
	}
	defer memberships.Close()
	for memberships.Next() {
		var userID, teamID, role, source string
		if err := memberships.Scan(&userID, &teamID, &role, &source); err != nil {
			return nil, err
		}
		u := &items[index[userID]]
		u.TeamIDs = append(u.TeamIDs, teamID)
		u.Memberships = append(u.Memberships, Membership{TeamID: teamID, Role: role, Source: source})
		if role == "admin" {
			u.AdminTeamIDs = append(u.AdminTeamIDs, teamID)
		}
	}
	return items, memberships.Err()
}

func (s *Store) CreateConsoleUser(ctx context.Context, name, role string, teamIDs []string, digest []byte, actor, requestID string) (ConsoleUser, error) {
	return s.CreateConsoleUserWithRoles(ctx, name, role, teamIDs, nil, digest, actor, requestID)
}

// CreateConsoleUserWithRoles stores an explicit role per membership; teams
// missing from roles get the legacy default for the user's role.
func (s *Store) CreateConsoleUserWithRoles(ctx context.Context, name, role string, teamIDs []string, roles map[string]string, digest []byte, actor, requestID string) (ConsoleUser, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ConsoleUser{}, err
	}
	defer tx.Rollback(ctx)
	u, err := createConsoleUserTx(ctx, tx, name, role, teamIDs, roles, digest, actor, requestID)
	if err != nil {
		return u, err
	}
	return u, tx.Commit(ctx)
}

// createConsoleUserTx is shared by direct creation and invitation acceptance so
// both paths validate teams and audit identically inside the caller's tx.
func createConsoleUserTx(ctx context.Context, tx pgx.Tx, name, role string, teamIDs []string, roles map[string]string, digest []byte, actor, requestID string) (ConsoleUser, error) {
	orderedTeams := append([]string{}, teamIDs...)
	sort.Strings(orderedTeams)
	u := ConsoleUser{Name: name, Role: role, TeamIDs: orderedTeams}
	// Organization admins: the organization the user belongs to, with
	// its teams locked like the membership loop below locks them.
	org, err := checkUserOrganization(ctx, tx, true, "", "", role, orderedTeams)
	if err != nil {
		return u, err
	}
	u.OrganizationID = org
	dbRole, orgAdmin := storedConsoleRole(role)
	if err := tx.QueryRow(ctx, `INSERT INTO gateway_console_users (name,role,token_sha256,organization_id,organization_admin) VALUES ($1,$2,$3,NULLIF($4,''),$5) RETURNING id,created_at`, name, dbRole, digest, org, orgAdmin).Scan(&u.ID, &u.CreatedAt); err != nil {
		return u, duplicate(err)
	}
	for _, teamID := range orderedTeams {
		var active bool
		if err := tx.QueryRow(ctx, `SELECT deleted_at IS NULL FROM gateway_teams WHERE id=$1 FOR UPDATE`, teamID).Scan(&active); errors.Is(err, pgx.ErrNoRows) || !active {
			return u, ErrIdentityNotFound
		} else if err != nil {
			return u, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO gateway_console_user_teams (user_id,team_id,role) VALUES ($1,$2,$3)`, u.ID, teamID, membershipRole(role, roles, teamID)); err != nil {
			return u, duplicate(err)
		}
	}
	u.FillMemberships(role, roles)
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('console_user.create',$1,$2,$3)`, u.ID, actor, requestID); err != nil {
		return u, err
	}
	return u, nil
}

func (s *Store) GetActiveConsoleUser(ctx context.Context, id string) (*ConsoleUser, error) {
	u := &ConsoleUser{}
	custom := customRoleUserData{}
	err := s.pool.QueryRow(ctx, `SELECT u.id,u.name,`+presentedRole+`,u.version,u.created_at,u.sessions_not_before,COALESCE(u.organization_id,''),`+membershipColumns+customRoleUserColumns+` FROM gateway_console_users u`+customRoleUserJoins+` WHERE u.id=$1 AND u.disabled_at IS NULL`+activeOrganizationAdmin, id).Scan(append([]any{&u.ID, &u.Name, &u.Role, &u.Version, &u.CreatedAt, &u.SessionsNotBefore, &u.OrganizationID, &u.TeamIDs, &u.AdminTeamIDs}, custom.targets()...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrIdentityNotFound
	}
	if err != nil {
		return nil, err
	}
	applyCustomRoleUser(ctx, u, custom)
	return u, nil
}

func (s *Store) LookupConsoleUserByToken(ctx context.Context, digest []byte) (*ConsoleUser, error) {
	u := &ConsoleUser{}
	custom := customRoleUserData{}
	err := s.pool.QueryRow(ctx, `SELECT u.id,u.name,`+presentedRole+`,u.version,u.created_at,COALESCE(u.organization_id,''),`+membershipColumns+customRoleUserColumns+` FROM gateway_console_users u`+customRoleUserJoins+` WHERE u.token_sha256=$1 AND u.disabled_at IS NULL`+activeOrganizationAdmin, digest).Scan(append([]any{&u.ID, &u.Name, &u.Role, &u.Version, &u.CreatedAt, &u.OrganizationID, &u.TeamIDs, &u.AdminTeamIDs}, custom.targets()...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrIdentityNotFound
	}
	if err != nil {
		return nil, err
	}
	applyCustomRoleUser(ctx, u, custom)
	return u, nil
}

// UpdateConsoleUser atomically changes role and memberships. Session reads use
// one database statement so they cannot observe a role from one version and
// memberships from another.
func (s *Store) UpdateConsoleUser(ctx context.Context, id, name, role string, teamIDs []string, expectedVersion int64, actor, requestID string) (ConsoleUser, error) {
	return s.UpdateConsoleUserWithRoles(ctx, id, name, role, teamIDs, nil, expectedVersion, actor, requestID)
}

func (s *Store) UpdateConsoleUserWithRoles(ctx context.Context, id, name, role string, teamIDs []string, roles map[string]string, expectedVersion int64, actor, requestID string) (ConsoleUser, error) {
	orderedTeams := append([]string{}, teamIDs...)
	sort.Strings(orderedTeams)
	u := ConsoleUser{ID: id, Name: name, Role: role, TeamIDs: orderedTeams}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return u, err
	}
	defer tx.Rollback(ctx)
	if err := guardLastAdministrator(ctx, tx, id, role == "admin"); err != nil {
		return u, err
	}
	var version int64
	var storedRole, storedOrg string
	if err := tx.QueryRow(ctx, `SELECT u.version,u.created_at,`+presentedRole+`,COALESCE(u.organization_id,'') FROM gateway_console_users u WHERE u.id=$1 AND u.disabled_at IS NULL FOR UPDATE`, id).Scan(&version, &u.CreatedAt, &storedRole, &storedOrg); errors.Is(err, pgx.ErrNoRows) {
		return u, ErrConsoleUserNotFound
	} else if err != nil {
		return u, err
	}
	// An organization admin sees no user outside its organization.
	if scope := organizationScope(ctx); scope != "" && (storedOrg != scope || !scopedUserRole(storedRole)) {
		return u, ErrConsoleUserNotFound
	}
	if version != expectedVersion {
		return u, ErrConflict
	}
	if _, err := tx.Exec(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR SHARE`); err != nil {
		return u, err
	}
	if err := checkCustomRoleUserBase(ctx, tx, id, role); err != nil {
		return u, err
	}
	for _, teamID := range orderedTeams {
		var active bool
		if err := tx.QueryRow(ctx, `SELECT deleted_at IS NULL FROM gateway_teams WHERE id=$1 FOR UPDATE`, teamID).Scan(&active); errors.Is(err, pgx.ErrNoRows) || !active {
			return u, ErrIdentityNotFound
		} else if err != nil {
			return u, err
		}
	}
	org, err := checkUserOrganization(ctx, tx, false, storedOrg, storedRole, role, orderedTeams)
	if err != nil {
		return u, err
	}
	u.OrganizationID = org
	dbRole, orgAdmin := storedConsoleRole(role)
	if _, err := tx.Exec(ctx, `UPDATE gateway_console_users SET name=$2,role=$3,organization_id=NULLIF($4,''),organization_admin=$5,version=version+1 WHERE id=$1`, id, name, dbRole, org, orgAdmin); err != nil {
		return u, err
	}
	// An invitation to a page reaches its invitee only inside the page's
	// organization (artifactInviteeSQL): a user who leaves it keeps none,
	// so a later return does not revive one.
	if _, err := tx.Exec(ctx, `DELETE FROM gateway_artifact_invites ai USING gateway_artifacts a WHERE ai.artifact_id=a.id AND ai.user_id=$1 AND a.organization_id<>$2`, id, org); err != nil {
		return u, err
	}
	// Memberships synced from IdP groups (idp_team_sync) belong to the
	// sync while it is on and the role is one it manages: an edit then
	// replaces only manual rows. Otherwise (flag off, team admin, global
	// role) the edit replaces every membership.
	keepSynced := idpTeamSyncOn(ctx) && syncedMembershipRole(role)
	if _, err := tx.Exec(ctx, `DELETE FROM gateway_console_user_teams WHERE user_id=$1 AND (source='manual' OR NOT $2)`, id, keepSynced); err != nil {
		return u, err
	}
	synced := map[string]bool{}
	if keepSynced {
		var syncedTeams []string
		if err := tx.QueryRow(ctx, `SELECT COALESCE(array_agg(team_id),ARRAY[]::text[]) FROM gateway_console_user_teams WHERE user_id=$1`, id).Scan(&syncedTeams); err != nil {
			return u, err
		}
		for _, t := range syncedTeams {
			synced[t] = true
		}
	}
	// The editor shows effective teams; a team the user already gets from a
	// bound SCIM group stays owned by the IdP instead of being
	// frozen as a manual membership, unless it is an admin membership,
	// which groups never grant.
	var groupTeams []string
	if err := tx.QueryRow(ctx, `SELECT COALESCE(array_agg(DISTINCT g.team_id),ARRAY[]::text[]) FROM gateway_scim_group_members gm JOIN gateway_scim_groups g ON g.id=gm.group_id WHERE gm.user_id=$1 AND g.team_id IS NOT NULL`, id).Scan(&groupTeams); err != nil {
		return u, err
	}
	fromGroup := map[string]bool{}
	for _, t := range groupTeams {
		fromGroup[t] = true
	}
	for _, teamID := range orderedTeams {
		if synced[teamID] {
			// A synced row stays synced, with the member role.
			continue
		}
		if fromGroup[teamID] && membershipRole(role, roles, teamID) != "admin" {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO gateway_console_user_teams (user_id,team_id,role) VALUES ($1,$2,$3)`, id, teamID, membershipRole(role, roles, teamID)); err != nil {
			return u, duplicate(err)
		}
	}
	// A synced row kept above may lie in another organization:
	// a user placed in an organization holds only that organization's teams.
	if err := foreignMembershipCheck(ctx, tx, id, org); err != nil {
		return u, err
	}
	u.FillMemberships(role, roles)
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('console_user.update',$1,$2,$3)`, id, actor, requestID); err != nil {
		return u, err
	}
	u.Version = version + 1
	return u, tx.Commit(ctx)
}

func (s *Store) DisableConsoleUser(ctx context.Context, id, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := guardLastAdministrator(ctx, tx, id, false); err != nil {
		return err
	}
	// The origin decides who may reactivate: only an identity provider undoes
	// its own disable, never one made by a console administrator.
	origin := "console"
	if actor == "scim" {
		origin = "scim"
	}
	tag, err := tx.Exec(ctx, `UPDATE gateway_console_users SET disabled_at=now(),disabled_by=$2,sessions_not_before=clock_timestamp() WHERE id=$1 AND disabled_at IS NULL AND ($3='' OR (organization_id=$3 AND NOT organization_admin AND role IN('user','team_viewer','team_admin')))`, id, origin, organizationScope(ctx))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIdentityNotFound
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('console_user.disable',$1,$2,$3)`, id, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Both session lookups read role and memberships in one statement so a session
// never mixes a role from one version with memberships from another.
// Effective teams come from gateway_effective_user_teams: manual
// memberships plus the teams bound to the user's SCIM groups.
// Groups never grant admin, so the admin column reads manual rows only.
const membershipColumns = `COALESCE(` + effectiveTeamsSQL + `,ARRAY[]::text[]),COALESCE(` + effectiveAdminTeamsSQL + `,ARRAY[]::text[])`

// effectiveTeamsSQL aggregates the live teams of the outer row u from
// gateway_effective_user_teams. The user's rows are materialized before the
// team join: with stale planner statistics (right after a bulk import) a
// plain join let the planner rescan the view's organization branch once per
// team, 78 s for a 505-user inventory page instead of milliseconds.
const effectiveTeamsSQL = `(WITH m AS MATERIALIZED (SELECT v.team_id FROM gateway_effective_user_teams v WHERE v.user_id=u.id) SELECT array_agg(m.team_id ORDER BY m.team_id) FROM m JOIN gateway_teams t ON t.id=m.team_id AND t.deleted_at IS NULL)`

// effectiveAdminTeamsSQL is effectiveTeamsSQL for admin memberships only.
const effectiveAdminTeamsSQL = `(WITH m AS MATERIALIZED (SELECT v.team_id FROM gateway_effective_user_teams v WHERE v.user_id=u.id AND v.role='admin') SELECT array_agg(m.team_id ORDER BY m.team_id) FROM m JOIN gateway_teams t ON t.id=m.team_id AND t.deleted_at IS NULL)`

// presentedRole names an organization admin org_admin. It is stored
// as team_admin with organization_admin, so every team-admin check in the
// store applies to it, over the memberships the effective view derives from
// its organization.
const presentedRole = `CASE WHEN u.organization_admin THEN 'org_admin' ELSE u.role END`

func storedConsoleRole(role string) (string, bool) {
	if role == "org_admin" {
		return "team_admin", true
	}
	return role, false
}

// activeOrganizationAdmin refuses an organization admin whose organization
// was deleted.
const activeOrganizationAdmin = ` AND (NOT u.organization_admin OR EXISTS(SELECT 1 FROM gateway_organizations o WHERE o.id=u.organization_id AND o.deleted_at IS NULL))`
