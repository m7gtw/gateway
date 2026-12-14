package store

import (
	"context"
	"errors"
	"slices"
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

// migrateSCIMGroupTeamSyncMapping (migration 457) records on each SCIM
// group the mapping its members' teams were last synced under
// (SCIMTeamSync.Mapping), so the group's next change after the mapping
// changed syncs every member and not only who it moves. The column is
// nullable without a default, so no row is rewritten: a group from before
// was synced under no recorded mapping, and its next change syncs every
// member once.
func migrateSCIMGroupTeamSyncMapping(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=457)`).Scan(&exists); e != nil || exists {
		return e
	}
	// The column is new and NULL on every row, so its check is added NOT
	// VALID: it guards every later write without reading the table.
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_scim_groups ADD COLUMN team_sync_mapping TEXT;
ALTER TABLE gateway_scim_groups ADD CONSTRAINT gateway_scim_groups_team_sync_mapping_check CHECK(team_sync_mapping IS NULL OR team_sync_mapping ~ '^[0-9a-f]{64}$') NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(457)`)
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
	if added, removed, err = syncIdPTeamsTx(ctx, tx, userID, desired, origin, requestID); err != nil {
		return nil, nil, err
	}
	return added, removed, tx.Commit(ctx)
}

// syncIdPTeamsTx is SyncIdPTeams inside the caller's transaction.
func syncIdPTeamsTx(ctx context.Context, tx pgx.Tx, userID string, desired map[string]string, origin, requestID string) (added, removed []IdPTeamChange, err error) {
	return syncIdPTeamsBatch(ctx, tx, []string{userID}, func(string) map[string]string { return desired }, origin, requestID)
}

// syncIdPTeamsBatch reconciles the idp: memberships of users, each with
// what desired gives it, by the rules of SyncIdPTeams. It reads and writes
// in sets, a fixed number of statements however many users there are, so
// the sync of a large SCIM group fits the step it runs in.
func syncIdPTeamsBatch(ctx context.Context, tx pgx.Tx, users []string, desired func(user string) map[string]string, origin, requestID string) (added, removed []IdPTeamChange, err error) {
	users = uniqueSorted(users)
	if len(users) == 0 {
		return nil, nil, nil
	}
	type person struct {
		org      string
		disabled bool
		held     map[string]string // team -> source
		foreign  map[string]bool
	}
	// FOR NO KEY UPDATE serializes syncs of one user without waiting on the
	// key-share lock a SCIM group change in the same transaction took when
	// it inserted the user as a member (two such changes would deadlock);
	// the users are locked in the order of their IDs.
	rows, err := tx.Query(ctx, `SELECT id,role,disabled_at IS NOT NULL,COALESCE(organization_id,'') FROM gateway_console_users WHERE id=ANY($1) ORDER BY id FOR NO KEY UPDATE`, users)
	if err != nil {
		return nil, nil, err
	}
	people := map[string]*person{}
	synced := []string{}
	for rows.Next() {
		var id, role string
		p := &person{held: map[string]string{}, foreign: map[string]bool{}}
		if err = rows.Scan(&id, &role, &p.disabled, &p.org); err != nil {
			rows.Close()
			return nil, nil, err
		}
		// Team administrators are never synced: without membership_roles
		// every membership of a team admin administers the team, so an IdP
		// group would grant administration.
		if syncedMembershipRole(role) {
			people[id] = p
			synced = append(synced, id)
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil || len(synced) == 0 {
		return nil, nil, err
	}
	// A synced row in a team of another organization than the user's (the
	// team moved, or the user was placed) is removed like an unasserted
	// group.
	rows, err = tx.Query(ctx, `SELECT m.user_id,m.team_id,m.source,COALESCE(t.organization_id,'') FROM gateway_console_user_teams m LEFT JOIN gateway_teams t ON t.id=m.team_id WHERE m.user_id=ANY($1)`, synced)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var user, team, source, teamOrg string
		if err = rows.Scan(&user, &team, &source, &teamOrg); err != nil {
			rows.Close()
			return nil, nil, err
		}
		p := people[user]
		p.held[team] = source
		p.foreign[team] = p.org != "" && teamOrg != p.org
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, nil, err
	}
	// The statements' rows: memberships to delete, to retag and to add,
	// and the audit rows in the order one user's sync after another's
	// would write them.
	var delUser, delTeam, tagUser, tagTeam, tagSource, addUser, addTeam, addSource, auditAction, auditTarget, auditActor, changed []string
	audits := map[string][][3]string{}
	audit := func(action, user, team, group string) {
		audits[user] = append(audits[user], [3]string{action, user + "/" + team, truncateAuditActor("idp:" + group + "@" + origin)})
	}
	wants := map[string]map[string]string{}
	wanted := map[string][]string{}
	candidates := []string{}
	moved := map[string]bool{}
	for _, user := range synced {
		p, want := people[user], desired(user)
		wants[user] = want
		teams := make([]string, 0, len(p.held))
		for team := range p.held {
			teams = append(teams, team)
		}
		sort.Strings(teams)
		for _, team := range teams {
			source := p.held[team]
			if source == "manual" {
				continue
			}
			group, keep := want[team]
			if !keep || p.foreign[team] {
				delUser, delTeam = append(delUser, user), append(delTeam, team)
				audit("membership.idp_remove", user, team, source[len("idp:"):])
				removed = append(removed, IdPTeamChange{TeamID: team, Group: source[len("idp:"):]})
				delete(p.held, team)
				moved[user] = true
				continue
			}
			if "idp:"+group != source {
				// Another mapped group still grants the team: keep the row
				// and name the group that holds it now.
				tagUser, tagTeam, tagSource = append(tagUser, user), append(tagTeam, team), append(tagSource, "idp:"+group)
				audit("membership.idp_retag", user, team, group)
			}
		}
		// A disabled user loses memberships but gains none, so a removal
		// made while it was disabled is not undone by its reactivation.
		if p.disabled {
			continue
		}
		for team := range want {
			if _, held := p.held[team]; !held {
				wanted[user] = append(wanted[user], team)
				candidates = append(candidates, team)
			}
		}
		sort.Strings(wanted[user])
	}
	// The teams to add are locked against a concurrent deletion, in the
	// order of their IDs. A user of one organization is never synced into
	// another organization's team, and a missing or deleted team is
	// skipped.
	teamOrg := map[string]string{}
	if candidates = uniqueSorted(candidates); len(candidates) > 0 {
		rows, err = tx.Query(ctx, `SELECT id,COALESCE(organization_id,'') FROM gateway_teams WHERE id=ANY($1) AND deleted_at IS NULL ORDER BY id FOR SHARE`, candidates)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			var id, org string
			if err = rows.Scan(&id, &org); err != nil {
				rows.Close()
				return nil, nil, err
			}
			teamOrg[id] = org
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return nil, nil, err
		}
	}
	for _, user := range synced {
		p := people[user]
		for _, team := range wanted[user] {
			// A sync never takes the user above maxSyncedMemberships.
			if len(p.held) >= maxSyncedMemberships {
				break
			}
			org, active := teamOrg[team]
			if !active || p.org != "" && org != p.org {
				continue
			}
			group := wants[user][team]
			addUser, addTeam, addSource = append(addUser, user), append(addTeam, team), append(addSource, "idp:"+group)
			audit("membership.idp_add", user, team, group)
			added = append(added, IdPTeamChange{TeamID: team, Group: group})
			p.held[team] = "idp:" + group
			moved[user] = true
		}
		if moved[user] {
			changed = append(changed, user)
		}
		for _, row := range audits[user] {
			auditAction, auditTarget, auditActor = append(auditAction, row[0]), append(auditTarget, row[1]), append(auditActor, row[2])
		}
	}
	if err = execIfRows(ctx, tx, len(delUser), `DELETE FROM gateway_console_user_teams m USING unnest($1::text[],$2::text[]) AS d(user_id,team_id) WHERE m.user_id=d.user_id AND m.team_id=d.team_id AND m.source<>'manual'`, delUser, delTeam); err != nil {
		return nil, nil, err
	}
	if err = execIfRows(ctx, tx, len(tagUser), `UPDATE gateway_console_user_teams m SET source=d.source FROM unnest($1::text[],$2::text[],$3::text[]) AS d(user_id,team_id,source) WHERE m.user_id=d.user_id AND m.team_id=d.team_id AND m.source<>'manual'`, tagUser, tagTeam, tagSource); err != nil {
		return nil, nil, err
	}
	if err = execIfRows(ctx, tx, len(addUser), `INSERT INTO gateway_console_user_teams (user_id,team_id,role,source) SELECT d.user_id,d.team_id,'member',d.source FROM unnest($1::text[],$2::text[],$3::text[]) AS d(user_id,team_id,source)`, addUser, addTeam, addSource); err != nil {
		return nil, nil, err
	}
	if err = execIfRows(ctx, tx, len(auditAction), `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) SELECT d.action,d.target_id,d.actor,$4 FROM unnest($1::text[],$2::text[],$3::text[]) WITH ORDINALITY AS d(action,target_id,actor,n) ORDER BY d.n`, auditAction, auditTarget, auditActor, requestID); err != nil {
		return nil, nil, err
	}
	if err = execIfRows(ctx, tx, len(changed), `UPDATE gateway_console_users SET version=version+1 WHERE id=ANY($1)`, changed); err != nil {
		return nil, nil, err
	}
	return added, removed, nil
}

// execIfRows runs one set statement of a sync, skipped when it has no rows.
func execIfRows(ctx context.Context, tx pgx.Tx, rows int, sql string, args ...any) error {
	if rows == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, sql, args...)
	return err
}

func queryStrings(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// syncSCIMGroupTeams runs a SCIM group change's team sync inside the
// change's transaction (SCIMTeamSync), for the users whose groups the
// change can change: the members it added or removed, and every user still
// holding a membership in one of the group's names (idp:<identity>) without
// being a member after it, so a membership an earlier failure left behind
// is reconciled at the group's next change too. A member the change left
// as it was keeps what it has, so a large group's change syncs only who it
// moved, unless what its memberships follow changed: the group's identity,
// the name they carry, or the mapping since the group (group, its ID; ""
// for one deleted) was last synced, which is recorded on it. Then every
// member is synced, before and after, so a mapping an administrator removed
// or changed takes the team from the members the identity provider pushes
// again unchanged. Each user's groups are read after the change, in the
// same transaction, and the users are synced in sets (syncIdPTeamsBatch).
func syncSCIMGroupTeams(ctx context.Context, tx pgx.Tx, sync *SCIMTeamSync, group string, identities, before, after []string, requestID string) error {
	if sync == nil {
		// Not synced under any mapping: when the sync is on again, the
		// group's next change syncs every member.
		_, err := tx.Exec(ctx, `UPDATE gateway_scim_groups SET team_sync_mapping=NULL WHERE id=$1 AND team_sync_mapping IS NOT NULL`, group)
		return err
	}
	sync.Added, sync.Removed = 0, 0
	tags := make([]string, 0, len(identities))
	for _, id := range uniqueSorted(identities) {
		tags = append(tags, "idp:"+id)
	}
	after = uniqueSorted(after)
	users, err := queryStrings(ctx, tx, `SELECT DISTINCT user_id FROM gateway_console_user_teams WHERE source=ANY($1) AND NOT(user_id=ANY($2))`, tags, after)
	if err != nil {
		return err
	}
	// The same identity before and after, under the mapping it was last
	// synced with: only the members the change added or removed.
	whole := len(tags) != 1
	if group != "" && !whole {
		var last *string
		if err = tx.QueryRow(ctx, `SELECT team_sync_mapping FROM gateway_scim_groups WHERE id=$1`, group).Scan(&last); err != nil {
			return err
		}
		whole = last == nil || *last != sync.Mapping
	}
	moved := append(append([]string{}, before...), after...)
	if !whole {
		moved = symmetricDifference(uniqueSorted(before), after)
	}
	users = uniqueSorted(append(users, moved...))
	groups := map[string][]string{}
	rows, err := tx.Query(ctx, `SELECT m.user_id,COALESCE(NULLIF(g.external_id,''),g.display_name) FROM gateway_scim_group_members m JOIN gateway_scim_groups g ON g.id=m.group_id WHERE m.user_id=ANY($1) ORDER BY 1,2`, users)
	if err != nil {
		return err
	}
	for rows.Next() {
		var user, identity string
		if err = rows.Scan(&user, &identity); err != nil {
			rows.Close()
			return err
		}
		groups[user] = append(groups[user], identity)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	added, removed, err := syncIdPTeamsBatch(ctx, tx, users, func(user string) map[string]string { return sync.Desired(groups[user]) }, sync.Origin, requestID)
	if err != nil {
		return err
	}
	sync.Added, sync.Removed = len(added), len(removed)
	_, err = tx.Exec(ctx, `UPDATE gateway_scim_groups SET team_sync_mapping=$2 WHERE id=$1 AND team_sync_mapping IS DISTINCT FROM $2`, group, sync.Mapping)
	return err
}

// symmetricDifference is what one sorted, unique list holds that the other
// does not.
func symmetricDifference(a, b []string) []string {
	out := []string{}
	for _, v := range a {
		if _, found := slices.BinarySearch(b, v); !found {
			out = append(out, v)
		}
	}
	for _, v := range b {
		if _, found := slices.BinarySearch(a, v); !found {
			out = append(out, v)
		}
	}
	return out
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
