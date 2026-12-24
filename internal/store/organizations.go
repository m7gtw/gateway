package store

import (
	"context"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"slices"
	"sort"
	"time"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

var (
	ErrOrganizationInUse     = identityrepo.ErrOrganizationInUse
	ErrOrganizationProtected = identityrepo.ErrOrganizationProtected
)

// Organization is the tenant above teams. A nil AllowedModels with
// Restricted false means no ceiling; Restricted with an empty list allows
// nothing, which is a valid way to freeze an organization.
type Organization = identityrepo.Organization

// v53 creates organizations with an undeletable org_default that receives
// every existing team, so no team is left outside an organization.
func migrateOrganizations(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=53)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_organizations(id TEXT PRIMARY KEY DEFAULT ('org_'||replace(gen_random_uuid()::text,'-','')),name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 80),source TEXT NOT NULL CHECK(source IN('default','yaml','console')),allowed_models TEXT[],version BIGINT NOT NULL DEFAULT 0,created_at TIMESTAMPTZ NOT NULL DEFAULT now(),deleted_at TIMESTAMPTZ);
CREATE UNIQUE INDEX gateway_organizations_name_idx ON gateway_organizations(lower(name)) WHERE deleted_at IS NULL;
INSERT INTO gateway_organizations(id,name,source) VALUES('org_default','Default','default');
ALTER TABLE gateway_teams ADD COLUMN organization_id TEXT NOT NULL DEFAULT 'org_default' REFERENCES gateway_organizations(id);
CREATE INDEX gateway_teams_organization_idx ON gateway_teams(organization_id) WHERE deleted_at IS NULL;
INSERT INTO gateway_schema_migrations(version) VALUES(53)`)
	return e
}

const organizationColumns = `o.id,o.name,o.source,o.allowed_models IS NOT NULL,COALESCE(o.allowed_models,ARRAY[]::text[]),o.version,o.created_at,(SELECT count(*) FROM gateway_teams t WHERE t.organization_id=o.id AND t.deleted_at IS NULL),o.jit_email_domains`

func scanOrganization(row pgx.Row) (Organization, error) {
	var o Organization
	err := row.Scan(&o.ID, &o.Name, &o.Source, &o.Restricted, &o.AllowedModels, &o.Version, &o.CreatedAt, &o.Teams, &o.JITEmailDomains)
	return o, err
}

func (s *Store) ListOrganizations(ctx context.Context) ([]Organization, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+organizationColumns+` FROM gateway_organizations o WHERE o.deleted_at IS NULL ORDER BY o.source='default' DESC,lower(o.name),o.id LIMIT 500`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Organization{}
	for rows.Next() {
		o, err := scanOrganization(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (s *Store) GetOrganization(ctx context.Context, id string) (Organization, error) {
	o, err := scanOrganization(s.pool.QueryRow(ctx, `SELECT `+organizationColumns+` FROM gateway_organizations o WHERE o.id=$1 AND o.deleted_at IS NULL`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return o, ErrIdentityNotFound
	}
	return o, err
}

func ceiling(restricted bool, models []string) []string {
	if !restricted {
		return nil
	}
	if models == nil {
		return []string{}
	}
	return models
}

func (s *Store) CreateOrganization(ctx context.Context, name string, restricted bool, models []string, requestID string) (Organization, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Organization{}, err
	}
	defer tx.Rollback(ctx)
	var id string
	domains, _ := organizationJITDomains(ctx)
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_organizations(name,source,allowed_models,jit_email_domains) VALUES($1,'console',$2,$3) RETURNING id`, name, ceiling(restricted, models), domains).Scan(&id); err != nil {
		return Organization{}, duplicate(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('organization.create',$1,$2,$3)`, id, auditActor(ctx), requestID); err != nil {
		return Organization{}, err
	}
	o, err := scanOrganization(tx.QueryRow(ctx, `SELECT `+organizationColumns+` FROM gateway_organizations o WHERE o.id=$1`, id))
	if err != nil {
		return o, err
	}
	return o, tx.Commit(ctx)
}

// UpdateOrganization renames an organization and sets its model ceiling. Only
// global administrators reach it: an organization never raises its own limits.
// Declared (YAML) organizations change in YAML; org_default can be renamed and
// restricted, never deleted.
func (s *Store) UpdateOrganization(ctx context.Context, id, name string, restricted bool, models []string, version int64, requestID string) (Organization, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Organization{}, err
	}
	defer tx.Rollback(ctx)
	var source string
	var current int64
	if err = tx.QueryRow(ctx, `SELECT source,version FROM gateway_organizations WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, id).Scan(&source, &current); errors.Is(err, pgx.ErrNoRows) {
		return Organization{}, ErrIdentityNotFound
	} else if err != nil {
		return Organization{}, err
	}
	if source == "yaml" {
		return Organization{}, ErrIdentityDeclared
	}
	if current != version {
		return Organization{}, ErrConflict
	}
	domains, set := organizationJITDomains(ctx)
	if _, err = tx.Exec(ctx, `UPDATE gateway_organizations SET name=$2,allowed_models=$3,jit_email_domains=CASE WHEN $5 THEN $4::text[] ELSE jit_email_domains END,version=version+1 WHERE id=$1`, id, name, ceiling(restricted, models), domains, set); err != nil {
		return Organization{}, duplicate(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('organization.update',$1,$2,$3)`, id, auditActor(ctx), requestID); err != nil {
		return Organization{}, err
	}
	o, err := scanOrganization(tx.QueryRow(ctx, `SELECT `+organizationColumns+` FROM gateway_organizations o WHERE o.id=$1`, id))
	if err != nil {
		return o, err
	}
	return o, tx.Commit(ctx)
}

// DeleteOrganization is logical and refused while active teams remain, so a
// team is never silently moved or orphaned.
func (s *Store) DeleteOrganization(ctx context.Context, id string, version int64, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var source string
	var current int64
	if err = tx.QueryRow(ctx, `SELECT source,version FROM gateway_organizations WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, id).Scan(&source, &current); errors.Is(err, pgx.ErrNoRows) {
		return ErrIdentityNotFound
	} else if err != nil {
		return err
	}
	switch {
	case source == "default":
		return ErrOrganizationProtected
	case source == "yaml":
		return ErrIdentityDeclared
	case current != version:
		return ErrConflict
	}
	var teams int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_teams WHERE organization_id=$1 AND deleted_at IS NULL`, id).Scan(&teams); err != nil {
		return err
	}
	if teams > 0 {
		return ErrOrganizationInUse
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_organizations SET deleted_at=now(),version=version+1 WHERE id=$1`, id); err != nil {
		return err
	}
	// Its model aliases go with it, so none comes back with the ID.
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_organization_model_aliases WHERE organization_id=$1`, id); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('organization.delete',$1,$2,$3)`, id, auditActor(ctx), requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// MoveTeam reassigns a team under the team's optimistic version. The next
// request of any key of that team already sees the new ceiling.
func (s *Store) MoveTeam(ctx context.Context, teamID, organizationID string, version int64, requestID string) (Team, error) {
	var t Team
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return t, err
	}
	defer tx.Rollback(ctx)
	if err = tx.QueryRow(ctx, `SELECT id,name,source,version,created_at FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, teamID).Scan(&t.ID, &t.Name, &t.Source, &t.Version, &t.CreatedAt); errors.Is(err, pgx.ErrNoRows) {
		return t, ErrIdentityNotFound
	} else if err != nil {
		return t, err
	}
	if t.Version != version {
		return t, ErrConflict
	}
	// A team listed by a YAML organization is reassigned at every boot, so a
	// console move would silently revert; refuse it like other declared state.
	var declared bool
	var former string
	if err = tx.QueryRow(ctx, `SELECT o.source='yaml',o.id FROM gateway_teams t JOIN gateway_organizations o ON o.id=t.organization_id WHERE t.id=$1`, teamID).Scan(&declared, &former); err != nil {
		return t, err
	}
	if declared {
		return t, ErrIdentityDeclared
	}
	var targetOrganization string
	if err = tx.QueryRow(ctx, `SELECT id FROM gateway_organizations WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, organizationID).Scan(&targetOrganization); errors.Is(err, pgx.ErrNoRows) {
		return t, ErrIdentityNotFound
	} else if err != nil {
		return t, err
	}
	// A member that belongs to another organization (organization
	// admins) would keep reading the team in its new tenant, unseen by that
	// tenant's organization admin: the move is refused until those
	// memberships are removed. Gateway-wide users (no organization) stay.
	// The team row lock above serializes this with user writes, which lock
	// each team they add.
	var foreign bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_console_users u WHERE u.organization_id IS NOT NULL AND u.organization_id<>$2 AND NOT u.organization_admin AND (EXISTS(SELECT 1 FROM gateway_console_user_teams m WHERE m.user_id=u.id AND m.team_id=$1) OR EXISTS(SELECT 1 FROM gateway_scim_group_members gm JOIN gateway_scim_groups g ON g.id=gm.group_id WHERE gm.user_id=u.id AND g.team_id=$1)
		OR EXISTS(SELECT 1 FROM gateway_managed_keys k WHERE k.team_id=$1 AND k.owner_kind='user' AND k.owner_id=u.id)))`, teamID, organizationID).Scan(&foreign); err != nil {
		return t, err
	}
	if foreign {
		return t, ErrTeamForeignMembers
	}
	if err = tx.QueryRow(ctx, `UPDATE gateway_teams SET organization_id=$2,version=version+1 WHERE id=$1 RETURNING version,organization_id`, teamID, organizationID).Scan(&t.Version, &t.OrganizationID); err != nil {
		return t, err
	}
	if err = auditTeamMove(ctx, tx, teamID, former, organizationID, auditActor(ctx), requestID); err != nil {
		return t, err
	}
	return t, tx.Commit(ctx)
}

// auditTeamMove records a team's move between organizations. Three rows,
// because an audit row has one organization and no detail column, and its
// target is part of the audit chain:
//   - team.organization, recorded for the destination (as before): its
//     administrators see the team arrive;
//   - team.organization_leave, recorded for the former organization: its
//     administrators see why the team is gone, without the other tenant's
//     ID;
//   - team.organization_move, with the move itself as its target
//     ("team/from/to"), recorded for no organization: only the global
//     audit view names both ends.
//
// A move to the organization the team is already in changes nothing and
// records only the first.
func auditTeamMove(ctx context.Context, tx pgx.Tx, team, from, to, actor, requestID string) error {
	b := &pgx.Batch{}
	queueTeamMoveAudit(b, team, from, to, actor, requestID)
	return sendBatch(ctx, tx, b, nil)
}

// queueTeamMoveAudit queues auditTeamMove's statements, to run after the
// move itself in the same transaction.
func queueTeamMoveAudit(b *pgx.Batch, team, from, to, actor, requestID string) {
	b.Queue(`INSERT INTO gateway_identity_audit (action,target_id,actor,request_id,organization_id) VALUES ('team.organization',$1,$2,$3,$4)`, team, actor, requestID, to)
	if from == to {
		return
	}
	b.Queue(`INSERT INTO gateway_identity_audit (action,target_id,actor,request_id,organization_id) VALUES ('team.organization_leave',$1,$2,$3,$4),('team.organization_move',$1||'/'||$4||'/'||$5,$2,$3,'')`, team, actor, requestID, from, to)
	// The former organization keeps a record of the team that left, with
	// the name it had then: its administrators still read what the team
	// recorded there, and must be able to name it.
	b.Queue(`INSERT INTO gateway_team_departures(team_id,organization_id,team_name,left_at) SELECT id,$2,name,clock_timestamp() FROM gateway_teams WHERE id=$1 ON CONFLICT DO NOTHING`, team, from)
}

// sendBatch runs the queued statements in one round trip, in order, and
// returns the first error; mapErr, when not nil, sees it with the index of
// the statement that raised it. A batch with nothing queued sends nothing.
func sendBatch(ctx context.Context, tx pgx.Tx, b *pgx.Batch, mapErr func(int, error) error) error {
	if b.Len() == 0 {
		return nil
	}
	results := tx.SendBatch(ctx, b)
	for i := range b.Len() {
		if _, err := results.Exec(); err != nil {
			results.Close()
			if mapErr != nil {
				err = mapErr(i, err)
			}
			return err
		}
	}
	return results.Close()
}

// migrateTeamDepartures (v237): the teams that left an
// organization, each with the name it had and when it left. An
// organization administrator reads what was recorded in its organization
// through the organization on the row; this table is how it names a team
// that is no longer one of its teams (the console lists it as having left
// on that date), without reading the team catalogue of another tenant.
// Moves made before this migration are rebuilt from the audit log: the
// departures it records as such (team.organization_leave, written since
// the release before), and for earlier ones a team's creation and each of
// its moves, which name the organization it entered. A creation recorded
// before audit rows named their organization, or events audit retention
// removed, leave a departure out; the name is the one the team has at the
// migration.
func migrateTeamDepartures(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=237)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_team_departures(
 team_id TEXT NOT NULL CHECK(char_length(team_id) BETWEEN 1 AND 64),
 organization_id TEXT NOT NULL CHECK(char_length(organization_id) BETWEEN 1 AND 64),
 team_name TEXT NOT NULL CHECK(char_length(team_name)<=256),
 left_at TIMESTAMPTZ NOT NULL,
 PRIMARY KEY(organization_id,team_id,left_at));
WITH placed AS (
 SELECT target_id AS team_id,organization_id,occurred_at,id FROM gateway_identity_audit
 WHERE action IN ('team.create','team.organization') AND coalesce(organization_id,'')<>''
), steps AS (
 SELECT team_id,organization_id,lead(organization_id) OVER w AS next_organization,lead(occurred_at) OVER w AS left_at
 FROM placed WINDOW w AS (PARTITION BY team_id ORDER BY occurred_at,id)
)
INSERT INTO gateway_team_departures(team_id,organization_id,team_name,left_at)
 SELECT s.team_id,s.organization_id,left(coalesce(t.name,s.team_id),256),s.left_at FROM steps s LEFT JOIN gateway_teams t ON t.id=s.team_id
 WHERE s.next_organization IS NOT NULL AND s.next_organization<>s.organization_id AND char_length(s.team_id) BETWEEN 1 AND 64 AND char_length(s.organization_id)<=64
 ON CONFLICT DO NOTHING;
INSERT INTO gateway_team_departures(team_id,organization_id,team_name,left_at)
 SELECT a.target_id,a.organization_id,left(coalesce(t.name,a.target_id),256),a.occurred_at FROM gateway_identity_audit a LEFT JOIN gateway_teams t ON t.id=a.target_id
 WHERE a.action='team.organization_leave' AND coalesce(a.organization_id,'')<>'' AND char_length(a.target_id) BETWEEN 1 AND 64 AND char_length(a.organization_id)<=64
 ON CONFLICT DO NOTHING;
INSERT INTO gateway_schema_migrations(version) VALUES(237)`)
	return e
}

// FormerTeam is a team that left an organization.
type FormerTeam struct {
	ID     string    `json:"id"`
	Name   string    `json:"name"`
	LeftAt time.Time `json:"left_at"`
}

// FormerTeams lists the teams that left organization and are not in it
// now, newest departure first, with the name each had when it left.
func (s *Store) FormerTeams(ctx context.Context, organization string) ([]FormerTeam, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT ON (d.team_id) d.team_id,d.team_name,d.left_at FROM gateway_team_departures d
 WHERE d.organization_id=$1 AND NOT EXISTS(SELECT 1 FROM gateway_teams t WHERE t.id=d.team_id AND t.organization_id=$1 AND t.deleted_at IS NULL)
 ORDER BY d.team_id,d.left_at DESC LIMIT 500`, organization)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FormerTeam{}
	for rows.Next() {
		var v FormerTeam
		if err := rows.Scan(&v.ID, &v.Name, &v.LeftAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LeftAt.After(out[j].LeftAt) })
	return out, rows.Err()
}

// OrganizationCeiling returns the model ceiling of the team's organization.
// A team that is not stored yet (a YAML key's team before the first sync)
// belongs to org_default.
func (s *Store) OrganizationCeiling(ctx context.Context, teamID string) ([]string, bool, error) {
	_, models, restricted, err := s.TeamOrganizationCeiling(ctx, teamID)
	return models, restricted, err
}

// TeamOrganizationCeiling is OrganizationCeiling plus the ID of the
// organization it read, from the same row, for the request event.
// A team not stored yet (a YAML bootstrap team) reads org_default; the ID
// is empty when no active organization applies (an error for a stored
// team, no ceiling for an unknown one).
func (s *Store) TeamOrganizationCeiling(ctx context.Context, teamID string) (string, []string, bool, error) {
	var knownTeam, activeOrganization, restricted bool
	var models []string
	var organization string
	// One snapshot distinguishes an unknown bootstrap team from broken stored
	// authority. Missing authority on an existing team must never remove a ceiling.
	err := s.pool.QueryRow(ctx, `SELECT t.id IS NOT NULL,o.id IS NOT NULL,o.allowed_models IS NOT NULL,COALESCE(o.allowed_models,ARRAY[]::text[]),COALESCE(o.id,'') FROM (VALUES($1::text)) requested(id) LEFT JOIN gateway_teams t ON t.id=requested.id LEFT JOIN gateway_organizations o ON o.id=COALESCE(t.organization_id,'org_default') AND o.deleted_at IS NULL`, teamID).Scan(&knownTeam, &activeOrganization, &restricted, &models, &organization)
	if err != nil {
		return "", nil, false, err
	}
	if !activeOrganization {
		if knownTeam {
			return "", nil, false, ErrIdentityNotFound
		}
		return "", nil, false, nil
	}
	return organization, models, restricted, nil
}

// EnsureDeclaredOrganizations applies YAML organizations at boot: they are
// upserted as read-only rows and their listed teams are moved into them.
// The statements go in two pipelined batches (the organizations, their
// aliases and the teams' current organizations; then the moves and their
// audit), so the round trips do not grow with the declaration.
func (s *Store) EnsureDeclaredOrganizations(ctx context.Context, orgs []config.Organization) error {
	if len(orgs) == 0 {
		return nil
	}
	owner := map[string]string{}
	for _, o := range orgs {
		for _, team := range o.Teams {
			if other, dup := owner[team]; dup && other != o.ID {
				return fmt.Errorf("team %s is declared in organizations %s and %s; a team belongs to one", team, other, o.ID)
			}
			owner[team] = o.ID
		}
	}
	teams := make([]string, 0, len(owner))
	for team := range owner {
		teams = append(teams, team)
	}
	slices.Sort(teams)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = lockDeclaredSeeding(ctx, tx); err != nil {
		return err
	}
	b := &pgx.Batch{}
	upserts := map[int]bool{}
	for _, o := range orgs {
		domains := append([]string{}, o.JITEmailDomains...)
		upserts[b.Len()] = true
		b.Queue(`INSERT INTO gateway_organizations(id,name,source,allowed_models,jit_email_domains) VALUES($1,$2,'yaml',$3,$4)
			ON CONFLICT(id) DO UPDATE SET name=EXCLUDED.name,allowed_models=EXCLUDED.allowed_models,jit_email_domains=EXCLUDED.jit_email_domains,source='yaml',deleted_at=NULL,version=gateway_organizations.version+1
			WHERE gateway_organizations.name IS DISTINCT FROM EXCLUDED.name OR gateway_organizations.allowed_models IS DISTINCT FROM EXCLUDED.allowed_models OR gateway_organizations.jit_email_domains IS DISTINCT FROM EXCLUDED.jit_email_domains OR gateway_organizations.deleted_at IS NOT NULL`, o.ID, o.Name, ceiling(o.AllowedModels != nil, o.AllowedModels), domains)
		queueDeclaredOrganizationAliases(b, o)
	}
	err = sendBatch(ctx, tx, b, func(i int, err error) error {
		if upserts[i] {
			return duplicate(err)
		}
		return err
	})
	if err != nil {
		return err
	}
	// A team the declaration takes from another organization is a move
	// like the console's, and is audited like it. Locked in id order.
	former := map[string]string{}
	rows, err := tx.Query(ctx, `SELECT id,organization_id FROM gateway_teams WHERE id=ANY($1) ORDER BY id FOR UPDATE`, teams)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, organization string
		if err = rows.Scan(&id, &organization); err != nil {
			rows.Close()
			return err
		}
		former[id] = organization
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	b = &pgx.Batch{}
	if len(teams) > 0 {
		organizations := make([]string, len(teams))
		for i, team := range teams {
			organizations[i] = owner[team]
		}
		b.Queue(`INSERT INTO gateway_teams (id,name,source,organization_id) SELECT id,id,'yaml',organization_id FROM unnest($1::text[],$2::text[]) AS declared(id,organization_id) ORDER BY id ON CONFLICT (id) DO UPDATE SET organization_id=EXCLUDED.organization_id WHERE gateway_teams.organization_id<>EXCLUDED.organization_id`, teams, organizations)
	}
	for _, team := range teams {
		if from := former[team]; from != "" && from != owner[team] {
			queueTeamMoveAudit(b, team, from, owner[team], "system:config", "config")
		}
	}
	if err = sendBatch(ctx, tx, b, nil); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
