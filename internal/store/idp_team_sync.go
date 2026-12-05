package store

import (
	"context"
	"errors"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// IdP groups to team membership (idp_team_sync). Each membership row
// records its source: manual (the console, the API, an invitation) or
// idp:<group>. A sync reconciles only the idp: rows of one user against the
// groups the identity provider asserts now; manual rows are never added,
// changed or removed by it. The console override of the mapping is one
// versioned row whose body is NULL while the mapping follows YAML.

// IdPTeamSyncRecord is the console override of the mapping.
type IdPTeamSyncRecord struct {
	Body      []byte
	Version   int64
	UpdatedBy string
	UpdatedAt time.Time
}

// IdPTeamChange is one membership a sync added or removed.
type IdPTeamChange struct {
	TeamID string `json:"team_id"`
	Group  string `json:"group"`
}

const maxSyncedMemberships = 20

type idpTeamSyncKey struct{}

// WithIdPTeamSync marks a console user edit made while idp_team_sync is on:
// the edit then keeps synced memberships. Without it an edit replaces every
// membership, as before the feature, so turning the flag off never freezes
// a synced membership.
func WithIdPTeamSync(ctx context.Context) context.Context {
	return context.WithValue(ctx, idpTeamSyncKey{}, true)
}

func idpTeamSyncOn(ctx context.Context) bool {
	v, _ := ctx.Value(idpTeamSyncKey{}).(bool)
	return v
}

func migrateIdPTeamSync(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=173)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_console_user_teams ADD COLUMN source TEXT NOT NULL DEFAULT 'manual' CHECK(source='manual' OR (left(source,4)='idp:' AND octet_length(source) BETWEEN 5 AND 260));
CREATE OR REPLACE VIEW gateway_effective_user_teams AS
 SELECT user_id,team_id,role,source FROM gateway_console_user_teams
 UNION ALL
 SELECT DISTINCT gm.user_id,g.team_id,'member','scim_group' FROM gateway_scim_group_members gm JOIN gateway_scim_groups g ON g.id=gm.group_id
 WHERE g.team_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM gateway_console_user_teams m WHERE m.user_id=gm.user_id AND m.team_id=g.team_id);
CREATE TABLE gateway_idp_team_sync_settings(
 id SMALLINT PRIMARY KEY CHECK(id=1),
 body JSONB CHECK(body IS NULL OR (jsonb_typeof(body)='object' AND octet_length(body::text)<=131072)),
 version BIGINT NOT NULL CHECK(version>0),
 updated_by TEXT NOT NULL,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
INSERT INTO gateway_schema_migrations(version) VALUES(173)`)
	return e
}

func (s *Store) IdPTeamSyncSettings(ctx context.Context) (*IdPTeamSyncRecord, error) {
	r := &IdPTeamSyncRecord{}
	err := s.pool.QueryRow(ctx, `SELECT body,version,updated_by,updated_at FROM gateway_idp_team_sync_settings WHERE id=1`).Scan(&r.Body, &r.Version, &r.UpdatedBy, &r.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return &IdPTeamSyncRecord{}, nil
	}
	return r, err
}

// SetIdPTeamSyncSettings replaces the override when version matches (0
// before the first write); a nil body reverts to YAML. teams must all be
// active now; they are locked so a concurrent deletion cannot slip in.
func (s *Store) SetIdPTeamSyncSettings(ctx context.Context, body []byte, teams []string, version int64, actor, requestID string) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var current int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_idp_team_sync_settings WHERE id=1 FOR UPDATE`).Scan(&current); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	if current != version {
		return 0, ErrConflict
	}
	if body == nil && current == 0 {
		return 0, ErrIdentityNotFound
	}
	ordered := append([]string{}, teams...)
	sort.Strings(ordered)
	for _, team := range ordered {
		if err = lockActiveTeam(ctx, tx, team); err != nil {
			return 0, err
		}
	}
	next := current + 1
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_idp_team_sync_settings(id,body,version,updated_by) VALUES(1,$1,$2,$3) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body,version=EXCLUDED.version,updated_by=EXCLUDED.updated_by,updated_at=clock_timestamp()`, body, next, actor); err != nil {
		return 0, err
	}
	action := "idp_team_sync.update"
	if body == nil {
		action = "idp_team_sync.revert"
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ($1,'idp_team_sync',$2,$3)`, action, actor, requestID); err != nil {
		return 0, err
	}
	return next, tx.Commit(ctx)
}

// SyncIdPTeams reconciles the idp: memberships of an active, team-scoped
// user with desired (team ID to the group that maps it). Teams that are
// missing or deleted are skipped; a team already held manually stays
// manual; a sync never takes the user above 20 memberships. Every add and
// remove is audited in the same transaction.
func (s *Store) SyncIdPTeams(ctx context.Context, userID string, desired map[string]string, origin, requestID string) (added, removed []IdPTeamChange, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx)
	var role, userOrg string
	var disabled bool
	err = tx.QueryRow(ctx, `SELECT role,disabled_at IS NOT NULL,COALESCE(organization_id,'') FROM gateway_console_users WHERE id=$1 FOR UPDATE`, userID).Scan(&role, &disabled, &userOrg)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	// Team administrators are never synced: without membership_roles every
	// membership of a team admin administers the team, so an IdP group
	// would grant administration.
	if !syncedMembershipRole(role) {
		return nil, nil, nil
	}
	// A synced row in a team of another organization than the user's (the
	// team moved, or the user was placed) is removed like an
	// unasserted group.
	foreign := map[string]bool{}
	rows, err := tx.Query(ctx, `SELECT m.team_id,m.source,$2<>'' AND COALESCE(t.organization_id,'')<>$2 FROM gateway_console_user_teams m LEFT JOIN gateway_teams t ON t.id=m.team_id WHERE m.user_id=$1`, userID, userOrg)
	if err != nil {
		return nil, nil, err
	}
	current := map[string]string{}
	for rows.Next() {
		var team, source string
		var outside bool
		if err = rows.Scan(&team, &source, &outside); err != nil {
			rows.Close()
			return nil, nil, err
		}
		current[team] = source
		foreign[team] = outside
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, nil, err
	}
	audit := func(action, team, group string) error {
		_, e := tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ($1,$2,$3,$4)`, action, userID+"/"+team, truncateAuditActor("idp:"+group+"@"+origin), requestID)
		return e
	}
	teams := make([]string, 0, len(current))
	for team := range current {
		teams = append(teams, team)
	}
	sort.Strings(teams)
	for _, team := range teams {
		source := current[team]
		if source == "manual" {
			continue
		}
		group, keep := desired[team]
		keep = keep && !foreign[team]
		if !keep {
			if _, err = tx.Exec(ctx, `DELETE FROM gateway_console_user_teams WHERE user_id=$1 AND team_id=$2 AND source<>'manual'`, userID, team); err != nil {
				return nil, nil, err
			}
			if err = audit("membership.idp_remove", team, source[len("idp:"):]); err != nil {
				return nil, nil, err
			}
			removed = append(removed, IdPTeamChange{TeamID: team, Group: source[len("idp:"):]})
			delete(current, team)
			continue
		}
		if "idp:"+group != source {
			// Another mapped group still grants the team: keep the row and
			// name the group that holds it now.
			if _, err = tx.Exec(ctx, `UPDATE gateway_console_user_teams SET source=$3 WHERE user_id=$1 AND team_id=$2 AND source<>'manual'`, userID, team, "idp:"+group); err != nil {
				return nil, nil, err
			}
			if err = audit("membership.idp_retag", team, group); err != nil {
				return nil, nil, err
			}
		}
	}
	wanted := make([]string, 0, len(desired))
	for team := range desired {
		if _, held := current[team]; !held {
			wanted = append(wanted, team)
		}
	}
	sort.Strings(wanted)
	for _, team := range wanted {
		// A disabled user loses memberships but gains none, so a removal
		// made while it was disabled is not undone by its reactivation.
		if disabled || len(current) >= maxSyncedMemberships {
			break
		}
		// A user of one organization is never
		// synced into another organization's team.
		var active bool
		var teamOrg string
		if e := tx.QueryRow(ctx, `SELECT deleted_at IS NULL,organization_id FROM gateway_teams WHERE id=$1 FOR SHARE`, team).Scan(&active, &teamOrg); errors.Is(e, pgx.ErrNoRows) || e == nil && (!active || userOrg != "" && teamOrg != userOrg) {
			continue
		} else if e != nil {
			return nil, nil, e
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_console_user_teams (user_id,team_id,role,source) VALUES ($1,$2,'member',$3)`, userID, team, "idp:"+desired[team]); err != nil {
			return nil, nil, err
		}
		if err = audit("membership.idp_add", team, desired[team]); err != nil {
			return nil, nil, err
		}
		added = append(added, IdPTeamChange{TeamID: team, Group: desired[team]})
		current[team] = "idp:" + desired[team]
	}
	if len(added)+len(removed) > 0 {
		if _, err = tx.Exec(ctx, `UPDATE gateway_console_users SET version=version+1 WHERE id=$1`, userID); err != nil {
			return nil, nil, err
		}
	}
	return added, removed, tx.Commit(ctx)
}

// SCIMUserGroupIDs lists the IdP identity of each SCIM group the user is in:
// its externalId, or its displayName when the IdP sent none.
func (s *Store) SCIMUserGroupIDs(ctx context.Context, userID string) ([]string, error) {
	out := []string{}
	rows, err := s.pool.Query(ctx, `SELECT COALESCE(NULLIF(g.external_id,''),g.display_name) FROM gateway_scim_group_members m JOIN gateway_scim_groups g ON g.id=m.group_id WHERE m.user_id=$1 ORDER BY 1`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func scopedMembershipRole(role string) bool {
	return role == "user" || role == "team_viewer" || role == "team_admin"
}

// syncedMembershipRole is a role whose memberships an IdP sync may manage:
// read-only team roles, never a team administrator.
func syncedMembershipRole(role string) bool {
	return role == "user" || role == "team_viewer"
}

func truncateAuditActor(v string) string {
	for len(v) > 300 {
		_, size := utf8.DecodeLastRuneInString(v)
		v = v[:len(v)-size]
	}
	return v
}
