package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"sort"

	"github.com/jackc/pgx/v5"
)

// SCIM Groups. The IdP pushes groups and their members; a group
// grants nothing until a console administrator binds it to a team. A bound
// group adds team membership with the member role, never admin, and the
// effective teams of a user are the manual memberships plus the teams of
// the bound groups they are in (the gateway_effective_user_teams view, which
// every membership read uses), so removing someone
// from the group in the IdP revokes it without touching a manual grant.

type SCIMGroup = identityrepo.SCIMGroup

// SCIMTeamSync is the team sync a SCIM group change runs in its own
// transaction (syncSCIMGroupTeams).
type SCIMTeamSync = identityrepo.SCIMTeamSync

// scimGroupIdentity is the name a group's idp: memberships carry: its
// externalId, or its displayName when the IdP sent none.
func scimGroupIdentity(externalID, displayName string) string {
	if externalID != "" {
		return externalID
	}
	return displayName
}

var (
	ErrSCIMGroupConflict = identityrepo.ErrSCIMGroupConflict
	ErrSCIMGroupNotFound = identityrepo.ErrSCIMGroupNotFound
	// ErrSCIMMemberUnknown refuses members that are not SCIM-provisioned
	// users: a group cannot pull a manually created console user into a
	// team the IdP does not own.
	ErrSCIMMemberUnknown = identityrepo.ErrSCIMMemberUnknown
)

func migrateSCIMGroups(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=64)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_scim_groups(id TEXT PRIMARY KEY DEFAULT ('grp_' || replace(gen_random_uuid()::text,'-','')),display_name TEXT NOT NULL UNIQUE CHECK(char_length(display_name) BETWEEN 1 AND 255),external_id TEXT UNIQUE,team_id TEXT REFERENCES gateway_teams(id),created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
CREATE TABLE gateway_scim_group_members(group_id TEXT NOT NULL REFERENCES gateway_scim_groups(id) ON DELETE CASCADE,user_id TEXT NOT NULL REFERENCES gateway_console_users(id),PRIMARY KEY(group_id,user_id));
CREATE INDEX gateway_scim_group_members_user_idx ON gateway_scim_group_members(user_id);
CREATE VIEW gateway_effective_user_teams AS
 SELECT user_id,team_id,role FROM gateway_console_user_teams
 UNION ALL
 SELECT DISTINCT gm.user_id,g.team_id,'member' FROM gateway_scim_group_members gm JOIN gateway_scim_groups g ON g.id=gm.group_id
 WHERE g.team_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM gateway_console_user_teams m WHERE m.user_id=gm.user_id AND m.team_id=g.team_id);
INSERT INTO gateway_schema_migrations(version) VALUES(64)`)
	return e
}

const scimGroupColumns = `g.id,g.display_name,COALESCE(g.external_id,''),COALESCE(g.team_id,''),g.created_at,g.updated_at,COALESCE((SELECT array_agg(m.user_id ORDER BY m.user_id) FROM gateway_scim_group_members m WHERE m.group_id=g.id),ARRAY[]::text[])`

func scanSCIMGroup(row pgx.Row) (SCIMGroup, error) {
	var g SCIMGroup
	err := row.Scan(&g.ID, &g.DisplayName, &g.ExternalID, &g.TeamID, &g.CreatedAt, &g.UpdatedAt, &g.Members)
	if errors.Is(err, pgx.ErrNoRows) {
		return g, ErrSCIMGroupNotFound
	}
	return g, err
}

func (s *Store) SCIMGroupByID(ctx context.Context, id string) (SCIMGroup, error) {
	return scanSCIMGroup(s.pool.QueryRow(ctx, `SELECT `+scimGroupColumns+` FROM gateway_scim_groups g WHERE g.id=$1`, id))
}

func (s *Store) ListSCIMGroups(ctx context.Context, displayName, externalID string, offset, limit int) ([]SCIMGroup, int, error) {
	const where = ` WHERE ($1='' OR g.display_name=$1) AND ($2='' OR g.external_id=$2)`
	var total int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_scim_groups g`+where, displayName, externalID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+scimGroupColumns+` FROM gateway_scim_groups g`+where+` ORDER BY g.display_name OFFSET $3 LIMIT $4`, displayName, externalID, offset, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []SCIMGroup{}
	for rows.Next() {
		g, err := scanSCIMGroup(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, g)
	}
	return out, total, rows.Err()
}

// setMembers replaces a group's members, accepting only SCIM users.
func setSCIMGroupMembers(ctx context.Context, tx pgx.Tx, groupID string, members []string) error {
	members = uniqueSorted(members)
	if len(members) > 0 {
		var known int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM gateway_scim_users WHERE user_id = ANY($1)`, members).Scan(&known); err != nil {
			return err
		}
		if known != len(members) {
			return ErrSCIMMemberUnknown
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM gateway_scim_group_members WHERE group_id=$1 AND NOT (user_id = ANY($2))`, groupID, members); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO gateway_scim_group_members(group_id,user_id) SELECT $1, unnest($2::text[]) ON CONFLICT DO NOTHING`, groupID, members)
	return err
}

func uniqueSorted(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, v := range in {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

func (s *Store) CreateSCIMGroup(ctx context.Context, displayName, externalID string, members []string, requestID string, sync *SCIMTeamSync) (SCIMGroup, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SCIMGroup{}, err
	}
	defer tx.Rollback(ctx)
	var taken bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_scim_groups WHERE display_name=$1 OR (external_id IS NOT NULL AND external_id=NULLIF($2,'')))`, displayName, externalID).Scan(&taken); err != nil {
		return SCIMGroup{}, err
	}
	if taken {
		return SCIMGroup{}, ErrSCIMGroupConflict
	}
	var id string
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_scim_groups(display_name,external_id) VALUES($1,NULLIF($2,'')) RETURNING id`, displayName, externalID).Scan(&id); err != nil {
		if uniqueViolation(err) {
			return SCIMGroup{}, ErrSCIMGroupConflict
		}
		return SCIMGroup{}, err
	}
	if err = setSCIMGroupMembers(ctx, tx, id, members); err != nil {
		return SCIMGroup{}, err
	}
	if err = syncSCIMGroupTeams(ctx, tx, sync, id, []string{scimGroupIdentity(externalID, displayName)}, nil, members, requestID); err != nil {
		return SCIMGroup{}, err
	}
	if err = s.auditIdentity(ctx, tx, "scim_group_create", id, requestID); err != nil {
		return SCIMGroup{}, err
	}
	g, err := scanSCIMGroup(tx.QueryRow(ctx, `SELECT `+scimGroupColumns+` FROM gateway_scim_groups g WHERE g.id=$1`, id))
	if err != nil {
		return SCIMGroup{}, err
	}
	return g, tx.Commit(ctx)
}

// UpdateSCIMGroup applies a PUT (members non-nil replaces them) or the
// operations of a PATCH (add and remove), and the team sync, if any, of
// every user it touched in the same transaction.
func (s *Store) UpdateSCIMGroup(ctx context.Context, id string, displayName *string, members []string, add, remove []string, requestID string, sync *SCIMTeamSync) (SCIMGroup, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SCIMGroup{}, err
	}
	defer tx.Rollback(ctx)
	current, err := scanSCIMGroup(tx.QueryRow(ctx, `SELECT `+scimGroupColumns+` FROM gateway_scim_groups g WHERE g.id=$1 FOR UPDATE`, id))
	if err != nil {
		return SCIMGroup{}, err
	}
	if displayName != nil && *displayName != current.DisplayName {
		var taken bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_scim_groups WHERE display_name=$1 AND id<>$2)`, *displayName, id).Scan(&taken); err != nil {
			return SCIMGroup{}, err
		}
		if taken {
			return SCIMGroup{}, ErrSCIMGroupConflict
		}
		if _, err = tx.Exec(ctx, `UPDATE gateway_scim_groups SET display_name=$2 WHERE id=$1`, id, *displayName); err != nil {
			if uniqueViolation(err) {
				return SCIMGroup{}, ErrSCIMGroupConflict
			}
			return SCIMGroup{}, err
		}
	}
	next := members
	if next == nil {
		set := map[string]bool{}
		for _, m := range current.Members {
			set[m] = true
		}
		for _, m := range add {
			set[m] = true
		}
		for _, m := range remove {
			delete(set, m)
		}
		next = []string{}
		for m := range set {
			next = append(next, m)
		}
	}
	if err = setSCIMGroupMembers(ctx, tx, id, next); err != nil {
		return SCIMGroup{}, err
	}
	// A new displayName is a new identity only for a group without an
	// externalId (scimGroupIdentity): its memberships then carry a new tag,
	// and every member is synced.
	identities := []string{scimGroupIdentity(current.ExternalID, current.DisplayName)}
	if displayName != nil {
		identities = append(identities, scimGroupIdentity(current.ExternalID, *displayName))
	}
	if err = syncSCIMGroupTeams(ctx, tx, sync, id, identities, current.Members, next, requestID); err != nil {
		return SCIMGroup{}, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_scim_groups SET updated_at=clock_timestamp() WHERE id=$1`, id); err != nil {
		return SCIMGroup{}, err
	}
	if err = s.auditIdentity(ctx, tx, "scim_group_update", id, requestID); err != nil {
		return SCIMGroup{}, err
	}
	g, err := scanSCIMGroup(tx.QueryRow(ctx, `SELECT `+scimGroupColumns+` FROM gateway_scim_groups g WHERE g.id=$1`, id))
	if err != nil {
		return SCIMGroup{}, err
	}
	return g, tx.Commit(ctx)
}

// DeleteSCIMGroup deletes a group and runs the team sync, if any, of its
// members in the same transaction.
func (s *Store) DeleteSCIMGroup(ctx context.Context, id, requestID string, sync *SCIMTeamSync) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	current, err := scanSCIMGroup(tx.QueryRow(ctx, `SELECT `+scimGroupColumns+` FROM gateway_scim_groups g WHERE g.id=$1 FOR UPDATE`, id))
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_scim_groups WHERE id=$1`, id); err != nil {
		return err
	}
	if err = syncSCIMGroupTeams(ctx, tx, sync, "", []string{scimGroupIdentity(current.ExternalID, current.DisplayName)}, current.Members, nil, requestID); err != nil {
		return err
	}
	if err = s.auditIdentity(ctx, tx, "scim_group_delete", id, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// BindSCIMGroup is the console decision that gives a group its effect: an
// empty teamID unbinds it. Only this call, never the IdP, sets team_id.
func (s *Store) BindSCIMGroup(ctx context.Context, id, teamID, requestID string) (SCIMGroup, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SCIMGroup{}, err
	}
	defer tx.Rollback(ctx)
	if teamID != "" {
		var ok bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL)`, teamID).Scan(&ok); err != nil {
			return SCIMGroup{}, err
		}
		if !ok {
			return SCIMGroup{}, ErrIdentityNotFound
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE gateway_scim_groups SET team_id=NULLIF($2,''),updated_at=clock_timestamp() WHERE id=$1`, id, teamID)
	if err != nil {
		return SCIMGroup{}, err
	}
	if tag.RowsAffected() == 0 {
		return SCIMGroup{}, ErrSCIMGroupNotFound
	}
	if err = s.auditIdentity(ctx, tx, "scim_group_bind", id, requestID); err != nil {
		return SCIMGroup{}, err
	}
	g, err := scanSCIMGroup(tx.QueryRow(ctx, `SELECT `+scimGroupColumns+` FROM gateway_scim_groups g WHERE g.id=$1`, id))
	if err != nil {
		return SCIMGroup{}, err
	}
	return g, tx.Commit(ctx)
}
