package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Custom dashboards (custom_dashboards): a named page of widgets
// (time series, single figure, Markdown note) with a time range. A
// dashboard stores no telemetry: whoever opens it has each widget answered
// with their own live authorization, so sharing a dashboard never widens
// what a reader sees.
//
// A dashboard is private to its owner, or belongs to one team or to one
// organization, with the rules of saved views (saved_views.go): a team's
// dashboard is seen by the members of the team, an organization's by the
// members of its teams; a shared dashboard is the team's or the
// organization's, edited and removed by whoever may share with it, and the
// author keeps only the right to remove it.
//
// The organization is the tenant. A team's dashboard records the
// organization the team was in when it was shared; a team that moves to
// another organization no longer sees it, and an organization's dashboard
// never leaves its organization.
//
// Every save writes a version (name, description and definition as saved),
// kept up to the configured number; a version can be read and restored,
// which is a new save. Versions belong to the place the dashboard was in
// when they were saved: a save that moves it (private to a team, one team
// to another, to an organization) drops the earlier ones, so what was
// written for one audience is never read by the next.

// Dashboard visibilities.
const (
	DashboardPrivate      = "private"
	DashboardTeam         = "team"
	DashboardOrganization = "organization"
)

const (
	// MaxDashboardDefinitionBytes bounds the canonical definition JSON.
	MaxDashboardDefinitionBytes = 262144
	// MaxDashboardList bounds one list response.
	MaxDashboardList = 500
	// dashboardLockSpace keys the advisory lock that serializes creates.
	dashboardLockSpace int32 = 714662320
)

var (
	ErrDashboardNotFound = errors.New("dashboard not found")
	ErrDashboardCapacity = errors.New("dashboard capacity reached")
	// ErrDashboardForbidden: the caller sees the dashboard but may not
	// make this change to it, or may not share with the target.
	ErrDashboardForbidden = errors.New("dashboard change not allowed")
)

// v320: custom dashboards, private, of a team or of an organization, and
// the versions each save leaves.
func migrateDashboards(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=320)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_dashboards(
 id TEXT PRIMARY KEY CHECK(id ~ '^db_[a-f0-9]{24}$'),
 owner TEXT NOT NULL CHECK(char_length(owner) BETWEEN 1 AND 256),
 name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 120),
 description TEXT NOT NULL DEFAULT '' CHECK(char_length(description)<=500),
 visibility TEXT NOT NULL CHECK(visibility IN('private','team','organization')),
 team TEXT CHECK(char_length(team) BETWEEN 1 AND 256),
 organization_id TEXT CHECK(char_length(organization_id)<=256),
 definition JSONB NOT NULL CHECK(jsonb_typeof(definition)='object' AND octet_length(definition::text)<=524288),
 widget_count INTEGER NOT NULL DEFAULT 0 CHECK(widget_count>=0),
 version BIGINT NOT NULL CHECK(version>0),
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_by TEXT NOT NULL,
 request_id TEXT NOT NULL,
 CHECK((visibility='private' AND team IS NULL AND organization_id IS NULL)
  OR (visibility='team' AND team IS NOT NULL)
  OR (visibility='organization' AND team IS NULL AND coalesce(organization_id,'')<>'')));
CREATE INDEX gateway_dashboards_owner_idx ON gateway_dashboards(owner,updated_at DESC);
CREATE INDEX gateway_dashboards_team_idx ON gateway_dashboards(team) WHERE team IS NOT NULL;
CREATE INDEX gateway_dashboards_organization_idx ON gateway_dashboards(organization_id) WHERE visibility='organization';
CREATE TABLE gateway_dashboard_versions(
 dashboard_id TEXT NOT NULL REFERENCES gateway_dashboards(id) ON DELETE CASCADE,
 version BIGINT NOT NULL CHECK(version>0),
 name TEXT NOT NULL,
 description TEXT NOT NULL DEFAULT '',
 definition JSONB NOT NULL CHECK(jsonb_typeof(definition)='object'),
 widget_count INTEGER NOT NULL DEFAULT 0,
 restored_from BIGINT,
 saved_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 saved_by TEXT NOT NULL,
 request_id TEXT NOT NULL,
 PRIMARY KEY(dashboard_id,version));
INSERT INTO gateway_schema_migrations(version) VALUES(320)`)
	return err
}

// DashboardAccess is what the caller may do, resolved by the gateway from
// the session's effective permissions and live memberships. The store
// applies it in each statement.
type DashboardAccess struct {
	// Actor owns the dashboards it creates.
	Actor string
	// All reads the shared dashboards of every team and organization (a
	// gateway-wide role); otherwise Teams are the reader's teams.
	All   bool
	Teams []string
	// Save: the caller may keep private dashboards (dashboards:save).
	Save bool
	// ShareAll shares with, and manages the dashboards of, any team or
	// organization. Otherwise ShareTeams are the teams, and
	// ShareOrganization the organization, the caller may share with and
	// whose dashboards it manages (dashboards:share within its own scope).
	ShareAll          bool
	ShareTeams        []string
	ShareOrganization string
	// Organizations: organizations are in use, so a team's dashboard
	// records the team's organization and a dashboard can belong to an
	// organization.
	Organizations bool
	// PerOwner and Total bound the stored dashboards; Versions the saved
	// versions kept of each.
	PerOwner, Total, Versions int
}

// DashboardInput is the writable part of a dashboard. Definition is the
// canonical JSON the gateway validated and Widgets its widget count.
type DashboardInput struct {
	Name         string
	Description  string
	Visibility   string
	Team         string
	Organization string
	Definition   json.RawMessage
	Widgets      int
}

// Dashboard is a dashboard as one reader sees it. A list leaves Definition
// out.
type Dashboard struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	Owner        string          `json:"owner"`
	Own          bool            `json:"own"`
	Visibility   string          `json:"visibility"`
	Team         string          `json:"team,omitempty"`
	Organization string          `json:"organization,omitempty"`
	Definition   json.RawMessage `json:"definition,omitempty"`
	Widgets      int             `json:"widgets"`
	Version      int64           `json:"version"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
	UpdatedBy    string          `json:"updated_by"`
	CanEdit      bool            `json:"can_edit"`
	CanDelete    bool            `json:"can_delete"`
	// Builtin marks a dashboard the product maintains: read-only, and
	// copied to be changed.
	Builtin bool `json:"builtin,omitempty"`
	// Library holds the widgets of the library the definition links, as
	// this dashboard's audience reads them; the gateway fills it.
	Library map[string]LibraryWidget `json:"library,omitempty"`
}

// DashboardVersion is one saved version of a dashboard.
type DashboardVersion struct {
	Version      int64           `json:"version"`
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	Definition   json.RawMessage `json:"definition,omitempty"`
	Widgets      int             `json:"widgets"`
	RestoredFrom int64           `json:"restored_from,omitempty"`
	SavedAt      time.Time       `json:"saved_at"`
	SavedBy      string          `json:"saved_by"`
	Current      bool            `json:"current"`
}

// DashboardPage is a list of dashboards with the reader's bounds.
type DashboardPage struct {
	Items     []Dashboard `json:"items"`
	Truncated bool        `json:"truncated"`
	OwnCount  int         `json:"own_count"`
	OwnLimit  int         `json:"own_limit"`
	Total     int         `json:"total_limit"`
}

func newDashboardID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "db_" + hex.EncodeToString(b[:]), nil
}

// dashboardTeamLive: the team of a team's dashboard exists and is still in
// the organization the dashboard was shared in (or it records none).
const dashboardTeamLive = `EXISTS(SELECT 1 FROM gateway_teams t WHERE t.id=d.team AND t.deleted_at IS NULL AND (coalesce(d.organization_id,'')='' OR d.organization_id=coalesce(t.organization_id,'')))`

// dashboardVisible: $1 the actor, $2 all, $3 the reader's teams. An
// organization's dashboard is seen through a live team of that
// organization.
const dashboardVisible = `(d.owner=$1
 OR (d.visibility='team' AND ` + dashboardTeamLive + ` AND ($2 OR d.team=ANY($3::text[])))
 OR (d.visibility='organization' AND ($2 OR d.organization_id IN (SELECT t.organization_id FROM gateway_teams t WHERE t.id=ANY($3::text[]) AND t.deleted_at IS NULL AND coalesce(t.organization_id,'')<>''))))`

const dashboardColumns = `d.id,d.name,d.description,d.owner,d.visibility,coalesce(d.team,''),coalesce(d.organization_id,''),d.widget_count,d.version,d.created_at,d.updated_at,d.updated_by`

// manages reports whether the access manages the shared dashboards of the
// row's team or organization.
func (a DashboardAccess) manages(visibility, team, organization string) bool {
	switch {
	case visibility == DashboardPrivate:
		return false
	case a.ShareAll:
		return true
	case visibility == DashboardTeam:
		return containsText(a.ShareTeams, team)
	}
	return organization != "" && organization == a.ShareOrganization
}

func scanDashboard(row pgx.Row, a DashboardAccess, withDefinition bool) (Dashboard, error) {
	d := Dashboard{}
	dest := []any{&d.ID, &d.Name, &d.Description, &d.Owner, &d.Visibility, &d.Team, &d.Organization, &d.Widgets, &d.Version, &d.CreatedAt, &d.UpdatedAt, &d.UpdatedBy}
	var definition []byte
	if withDefinition {
		dest = append(dest, &definition)
	}
	if err := row.Scan(dest...); err != nil {
		return d, err
	}
	if withDefinition {
		d.Definition = json.RawMessage(definition)
	}
	d.Own = d.Owner == a.Actor
	manages := a.manages(d.Visibility, d.Team, d.Organization)
	// A private dashboard is its owner's; a shared one is its team's or
	// its organization's. The author may still remove what they shared.
	d.CanEdit = d.Visibility == DashboardPrivate && d.Own && a.Save || manages
	d.CanDelete = d.Own && a.Save || manages
	return d, nil
}

func auditDashboard(ctx context.Context, tx pgx.Tx, id, action, request string, version int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,$2,$3,$4,$5)`, action, "dashboard:"+id, auditActor(ctx), request, version)
	return err
}

func readDashboard(ctx context.Context, tx pgx.Tx, a DashboardAccess, id string, lock string) (Dashboard, error) {
	d, err := scanDashboard(tx.QueryRow(ctx, `SELECT `+dashboardColumns+`,d.definition FROM gateway_dashboards d WHERE d.id=$4 AND `+dashboardVisible+lock, a.Actor, a.All, teamsArg(a.Teams), id), a, true)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrDashboardNotFound
	}
	return d, err
}

// dashboardTarget admits where a dashboard is to live and returns the
// columns: the team with its current organization, or the organization.
func dashboardTarget(ctx context.Context, tx pgx.Tx, a DashboardAccess, in DashboardInput) (team, organization any, err error) {
	switch in.Visibility {
	case DashboardPrivate:
		if !a.Save || in.Team != "" || in.Organization != "" {
			return nil, nil, ErrDashboardForbidden
		}
		return nil, nil, nil
	case DashboardTeam:
		if in.Team == "" || in.Organization != "" || !a.manages(DashboardTeam, in.Team, "") {
			return nil, nil, ErrDashboardForbidden
		}
		// The team's organization now: the dashboard is recorded in it.
		var org string
		if e := tx.QueryRow(ctx, `SELECT coalesce(organization_id,'') FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL FOR SHARE`, in.Team).Scan(&org); e != nil {
			if errors.Is(e, pgx.ErrNoRows) {
				return nil, nil, ErrDashboardForbidden
			}
			return nil, nil, e
		}
		if org == "" || !a.Organizations {
			// As the gateway's other rows: no organization is recorded
			// while organizations are off.
			return in.Team, nil, nil
		}
		return in.Team, org, nil
	case DashboardOrganization:
		if !a.Organizations || in.Organization == "" || in.Team != "" || !a.manages(DashboardOrganization, "", in.Organization) {
			return nil, nil, ErrDashboardForbidden
		}
		// An organization exists here when a live team is in it.
		var found bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_teams WHERE organization_id=$1 AND deleted_at IS NULL)`, in.Organization).Scan(&found); e != nil {
			return nil, nil, e
		}
		if !found {
			return nil, nil, ErrDashboardForbidden
		}
		return nil, in.Organization, nil
	}
	return nil, nil, ErrDashboardForbidden
}

// writeDashboardVersion records a save and drops the versions past the
// number kept.
func writeDashboardVersion(ctx context.Context, tx pgx.Tx, a DashboardAccess, id string, version int64, in DashboardInput, restoredFrom int64, request string) error {
	var from any
	if restoredFrom > 0 {
		from = restoredFrom
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_dashboard_versions(dashboard_id,version,name,description,definition,widget_count,restored_from,saved_by,request_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		id, version, in.Name, in.Description, string(in.Definition), in.Widgets, from, a.Actor, request); err != nil {
		return err
	}
	keep := a.Versions
	if keep < 1 {
		keep = 1
	}
	_, err := tx.Exec(ctx, `DELETE FROM gateway_dashboard_versions WHERE dashboard_id=$1 AND version<=$2`, id, version-int64(keep))
	return err
}

// CreateDashboard stores a dashboard owned by the actor, as version 1.
func (s *Store) CreateDashboard(ctx context.Context, a DashboardAccess, in DashboardInput, request string) (Dashboard, error) {
	out := Dashboard{}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	if a.Actor == "" || !a.Save {
		return out, ErrDashboardForbidden
	}
	team, organization, err := dashboardTarget(ctx, tx, a, in)
	if err != nil {
		return out, err
	}
	// Serialize creates so both bounds hold under concurrent requests;
	// creates are rare, edits and reads do not take the lock.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, 0)`, dashboardLockSpace); err != nil {
		return out, err
	}
	var total, own int
	if err = tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE owner=$1) FROM gateway_dashboards`, a.Actor).Scan(&total, &own); err != nil {
		return out, err
	}
	if total >= a.Total || own >= a.PerOwner {
		return out, ErrDashboardCapacity
	}
	id, err := newDashboardID()
	if err != nil {
		return out, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_dashboards(id,owner,name,description,visibility,team,organization_id,definition,widget_count,version,updated_by,request_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,1,$2,$10)`,
		id, a.Actor, in.Name, in.Description, in.Visibility, team, organization, string(in.Definition), in.Widgets, request); err != nil {
		return out, err
	}
	if err = writeDashboardVersion(ctx, tx, a, id, 1, in, 0, request); err != nil {
		return out, err
	}
	if err = auditDashboard(ctx, tx, id, "dashboard.create", request, 1); err != nil {
		return out, err
	}
	if out, err = readDashboard(ctx, tx, a, id, ""); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

// UpdateDashboard replaces a dashboard when version matches the stored
// one, as a new version. The caller must be allowed to edit the dashboard
// as it is and to place it where the input says.
func (s *Store) UpdateDashboard(ctx context.Context, a DashboardAccess, id string, version int64, in DashboardInput, request string) (Dashboard, error) {
	return s.saveDashboard(ctx, a, id, version, 0, func(Dashboard) (DashboardInput, error) { return in, nil }, "dashboard.update", request)
}

// RestoreDashboard saves the name, description and definition of a kept
// version as a new version; where the dashboard lives does not change.
func (s *Store) RestoreDashboard(ctx context.Context, a DashboardAccess, id string, version, restore int64, request string) (Dashboard, error) {
	return s.saveDashboard(ctx, a, id, version, restore, nil, "dashboard.restore", request)
}

func (s *Store) saveDashboard(ctx context.Context, a DashboardAccess, id string, version, restore int64, input func(Dashboard) (DashboardInput, error), action, request string) (Dashboard, error) {
	out := Dashboard{}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	// A dashboard the caller cannot see does not exist for it.
	current, err := readDashboard(ctx, tx, a, id, " FOR UPDATE OF d")
	if err != nil {
		return out, err
	}
	if !current.CanEdit {
		return out, ErrDashboardForbidden
	}
	if current.Version != version {
		return out, ErrConflict
	}
	var in DashboardInput
	if restore > 0 {
		// A restore changes what the dashboard shows, not where it lives.
		in = DashboardInput{Visibility: current.Visibility, Team: current.Team, Organization: current.Organization}
		var definition []byte
		e := tx.QueryRow(ctx, `SELECT name,description,definition,widget_count FROM gateway_dashboard_versions WHERE dashboard_id=$1 AND version=$2`, id, restore).Scan(&in.Name, &in.Description, &definition, &in.Widgets)
		if errors.Is(e, pgx.ErrNoRows) {
			return out, ErrDashboardNotFound
		}
		if e != nil {
			return out, e
		}
		in.Definition = json.RawMessage(definition)
	} else if in, err = input(current); err != nil {
		return out, err
	}
	// A dashboard becomes private only for its own author: nobody takes
	// another person's shared dashboard for themselves, or hides it.
	if in.Visibility == DashboardPrivate && !current.Own {
		return out, ErrDashboardForbidden
	}
	var team, organization any
	if restore > 0 {
		// Unchanged: the columns stay as stored (the editor already
		// manages the dashboard where it is).
		if _, err = tx.Exec(ctx, `UPDATE gateway_dashboards SET name=$2,description=$3,definition=$4,widget_count=$5,version=version+1,updated_at=clock_timestamp(),updated_by=$6,request_id=$7 WHERE id=$1`,
			id, in.Name, in.Description, string(in.Definition), in.Widgets, a.Actor, request); err != nil {
			return out, err
		}
	} else {
		if team, organization, err = dashboardTarget(ctx, tx, a, in); err != nil {
			return out, err
		}
		if in.Visibility != current.Visibility || in.Team != current.Team || in.Visibility == DashboardOrganization && in.Organization != current.Organization {
			// The earlier versions were saved for another audience.
			if _, err = tx.Exec(ctx, `DELETE FROM gateway_dashboard_versions WHERE dashboard_id=$1`, id); err != nil {
				return out, err
			}
		}
		if _, err = tx.Exec(ctx, `UPDATE gateway_dashboards SET name=$2,description=$3,visibility=$4,team=$5,organization_id=$6,definition=$7,widget_count=$8,version=version+1,updated_at=clock_timestamp(),updated_by=$9,request_id=$10 WHERE id=$1`,
			id, in.Name, in.Description, in.Visibility, team, organization, string(in.Definition), in.Widgets, a.Actor, request); err != nil {
			return out, err
		}
	}
	if err = writeDashboardVersion(ctx, tx, a, id, version+1, in, restore, request); err != nil {
		return out, err
	}
	if err = auditDashboard(ctx, tx, id, action, request, version+1); err != nil {
		return out, err
	}
	if out, err = readDashboard(ctx, tx, a, id, ""); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

// DeleteDashboard removes a dashboard at version, with its versions.
func (s *Store) DeleteDashboard(ctx context.Context, a DashboardAccess, id string, version int64, request string) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	current, err := readDashboard(ctx, tx, a, id, " FOR UPDATE OF d")
	if err != nil {
		return err
	}
	if !current.CanDelete {
		return ErrDashboardForbidden
	}
	if current.Version != version {
		return ErrConflict
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_dashboards WHERE id=$1`, id); err != nil {
		return err
	}
	if err = auditDashboard(ctx, tx, id, "dashboard.delete", request, version); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DashboardByID reads one dashboard the caller sees, with its definition.
func (s *Store) DashboardByID(ctx context.Context, a DashboardAccess, id string) (Dashboard, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return Dashboard{}, err
	}
	defer tx.Rollback(ctx)
	return readDashboard(ctx, tx, a, id, "")
}

// Dashboards lists the dashboards the caller sees, without their
// definitions: its own first, then shared ones, each group by name.
func (s *Store) Dashboards(ctx context.Context, a DashboardAccess) (DashboardPage, error) {
	page := DashboardPage{Items: []Dashboard{}, OwnLimit: a.PerOwner, Total: a.Total}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_dashboards WHERE owner=$1`, a.Actor).Scan(&page.OwnCount); err != nil {
		return page, err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+dashboardColumns+` FROM gateway_dashboards d WHERE `+dashboardVisible+` ORDER BY (d.owner=$1) DESC,lower(d.name),d.id LIMIT $4`, a.Actor, a.All, teamsArg(a.Teams), MaxDashboardList+1)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		d, err := scanDashboard(rows, a, false)
		if err != nil {
			return page, err
		}
		if len(page.Items) == MaxDashboardList {
			page.Truncated = true
			break
		}
		page.Items = append(page.Items, d)
	}
	return page, rows.Err()
}

// DashboardVersions lists the kept versions of a dashboard the caller
// sees, newest first, without their definitions.
func (s *Store) DashboardVersions(ctx context.Context, a DashboardAccess, id string) ([]DashboardVersion, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	current, err := readDashboard(ctx, tx, a, id, "")
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT version,name,description,widget_count,coalesce(restored_from,0),saved_at,saved_by FROM gateway_dashboard_versions WHERE dashboard_id=$1 ORDER BY version DESC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DashboardVersion{}
	for rows.Next() {
		v := DashboardVersion{}
		if err := rows.Scan(&v.Version, &v.Name, &v.Description, &v.Widgets, &v.RestoredFrom, &v.SavedAt, &v.SavedBy); err != nil {
			return nil, err
		}
		v.Current = v.Version == current.Version
		out = append(out, v)
	}
	return out, rows.Err()
}

// DashboardVersionByNumber reads one kept version, with its definition, of
// a dashboard the caller sees.
func (s *Store) DashboardVersionByNumber(ctx context.Context, a DashboardAccess, id string, version int64) (DashboardVersion, error) {
	v := DashboardVersion{}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return v, err
	}
	defer tx.Rollback(ctx)
	current, err := readDashboard(ctx, tx, a, id, "")
	if err != nil {
		return v, err
	}
	var definition []byte
	err = tx.QueryRow(ctx, `SELECT version,name,description,definition,widget_count,coalesce(restored_from,0),saved_at,saved_by FROM gateway_dashboard_versions WHERE dashboard_id=$1 AND version=$2`, id, version).
		Scan(&v.Version, &v.Name, &v.Description, &definition, &v.Widgets, &v.RestoredFrom, &v.SavedAt, &v.SavedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrDashboardNotFound
	}
	if err != nil {
		return v, err
	}
	v.Definition = json.RawMessage(definition)
	v.Current = v.Version == current.Version
	return v, nil
}

// OrganizationTeamIDs lists the live teams of an organization, by ID, up
// to limit.
func (s *Store) OrganizationTeamIDs(ctx context.Context, organization string, limit int) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT id FROM gateway_teams WHERE organization_id=$1 AND deleted_at IS NULL ORDER BY id LIMIT $2`, organization, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// The widget library: a widget kept by itself, private, of a team
// or of an organization, that dashboards link to instead of copying. A
// dashboard that links one shows the library's widget as it is when the
// dashboard is read, so changing it changes every dashboard that links it.
// Who sees, shares and manages a library widget follows the rules of
// dashboards, with the same access.

const (
	// MaxLibraryWidgetBytes bounds one library widget's JSON.
	MaxLibraryWidgetBytes = 32768
	// libraryLockSpace keys the advisory lock that serializes creates.
	libraryLockSpace int32 = 714662321
)

// ErrLibraryWidgetNotFound: no such widget of the library for the caller.
var ErrLibraryWidgetNotFound = errors.New("library widget not found")

// v321: the widget library.
func migrateDashboardLibrary(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=321)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_dashboard_widgets(
 id TEXT PRIMARY KEY CHECK(id ~ '^lw_[a-f0-9]{24}$'),
 owner TEXT NOT NULL CHECK(char_length(owner) BETWEEN 1 AND 256),
 name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 120),
 visibility TEXT NOT NULL CHECK(visibility IN('private','team','organization')),
 team TEXT CHECK(char_length(team) BETWEEN 1 AND 256),
 organization_id TEXT CHECK(char_length(organization_id)<=256),
 definition JSONB NOT NULL CHECK(jsonb_typeof(definition)='object' AND octet_length(definition::text)<=65536),
 version BIGINT NOT NULL CHECK(version>0),
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_by TEXT NOT NULL,
 request_id TEXT NOT NULL,
 CHECK((visibility='private' AND team IS NULL AND organization_id IS NULL)
  OR (visibility='team' AND team IS NOT NULL)
  OR (visibility='organization' AND team IS NULL AND coalesce(organization_id,'')<>'')));
CREATE INDEX gateway_dashboard_widgets_owner_idx ON gateway_dashboard_widgets(owner,updated_at DESC);
CREATE INDEX gateway_dashboard_widgets_team_idx ON gateway_dashboard_widgets(team) WHERE team IS NOT NULL;
CREATE INDEX gateway_dashboard_widgets_organization_idx ON gateway_dashboard_widgets(organization_id) WHERE visibility='organization';
INSERT INTO gateway_schema_migrations(version) VALUES(321)`)
	return err
}

// LibraryWidget is a widget of the library as one reader sees it.
// Definition is what it shows: a widget without an id or a size.
type LibraryWidget struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Owner        string          `json:"owner"`
	Own          bool            `json:"own"`
	Visibility   string          `json:"visibility"`
	Team         string          `json:"team,omitempty"`
	Organization string          `json:"organization,omitempty"`
	Definition   json.RawMessage `json:"definition"`
	Version      int64           `json:"version"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
	UpdatedBy    string          `json:"updated_by"`
	CanEdit      bool            `json:"can_edit"`
	CanDelete    bool            `json:"can_delete"`
}

const libraryColumns = `d.id,d.name,d.owner,d.visibility,coalesce(d.team,''),coalesce(d.organization_id,''),d.definition,d.version,d.created_at,d.updated_at,d.updated_by`

func scanLibraryWidget(row pgx.Row, a DashboardAccess) (LibraryWidget, error) {
	w := LibraryWidget{}
	var definition []byte
	if err := row.Scan(&w.ID, &w.Name, &w.Owner, &w.Visibility, &w.Team, &w.Organization, &definition, &w.Version, &w.CreatedAt, &w.UpdatedAt, &w.UpdatedBy); err != nil {
		return w, err
	}
	w.Definition = json.RawMessage(definition)
	w.Own = w.Owner == a.Actor
	manages := a.manages(w.Visibility, w.Team, w.Organization)
	w.CanEdit = w.Visibility == DashboardPrivate && w.Own && a.Save || manages
	w.CanDelete = w.Own && a.Save || manages
	return w, nil
}

func readLibraryWidget(ctx context.Context, tx pgx.Tx, a DashboardAccess, id, lock string) (LibraryWidget, error) {
	w, err := scanLibraryWidget(tx.QueryRow(ctx, `SELECT `+libraryColumns+` FROM gateway_dashboard_widgets d WHERE d.id=$4 AND `+dashboardVisible+lock, a.Actor, a.All, teamsArg(a.Teams), id), a)
	if errors.Is(err, pgx.ErrNoRows) {
		return w, ErrLibraryWidgetNotFound
	}
	return w, err
}

func newLibraryWidgetID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "lw_" + hex.EncodeToString(b[:]), nil
}

// CreateLibraryWidget stores a widget of the library owned by the actor.
// perOwner and total bound the library.
func (s *Store) CreateLibraryWidget(ctx context.Context, a DashboardAccess, in DashboardInput, perOwner, total int, request string) (LibraryWidget, error) {
	out := LibraryWidget{}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	if a.Actor == "" || !a.Save {
		return out, ErrDashboardForbidden
	}
	team, organization, err := dashboardTarget(ctx, tx, a, in)
	if err != nil {
		return out, err
	}
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, 0)`, libraryLockSpace); err != nil {
		return out, err
	}
	var all, own int
	if err = tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE owner=$1) FROM gateway_dashboard_widgets`, a.Actor).Scan(&all, &own); err != nil {
		return out, err
	}
	if all >= total || own >= perOwner {
		return out, ErrDashboardCapacity
	}
	id, err := newLibraryWidgetID()
	if err != nil {
		return out, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_dashboard_widgets(id,owner,name,visibility,team,organization_id,definition,version,updated_by,request_id) VALUES($1,$2,$3,$4,$5,$6,$7,1,$2,$8)`,
		id, a.Actor, in.Name, in.Visibility, team, organization, string(in.Definition), request); err != nil {
		return out, err
	}
	if err = auditDashboard(ctx, tx, id, "dashboard_widget.create", request, 1); err != nil {
		return out, err
	}
	if out, err = readLibraryWidget(ctx, tx, a, id, ""); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

// UpdateLibraryWidget replaces a widget of the library when version
// matches. Every dashboard that links it shows the new one from then on.
func (s *Store) UpdateLibraryWidget(ctx context.Context, a DashboardAccess, id string, version int64, in DashboardInput, request string) (LibraryWidget, error) {
	out := LibraryWidget{}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	current, err := readLibraryWidget(ctx, tx, a, id, " FOR UPDATE OF d")
	if err != nil {
		return out, err
	}
	if !current.CanEdit || in.Visibility == DashboardPrivate && !current.Own {
		return out, ErrDashboardForbidden
	}
	if current.Version != version {
		return out, ErrConflict
	}
	team, organization, err := dashboardTarget(ctx, tx, a, in)
	if err != nil {
		return out, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_dashboard_widgets SET name=$2,visibility=$3,team=$4,organization_id=$5,definition=$6,version=version+1,updated_at=clock_timestamp(),updated_by=$7,request_id=$8 WHERE id=$1`,
		id, in.Name, in.Visibility, team, organization, string(in.Definition), a.Actor, request); err != nil {
		return out, err
	}
	if err = auditDashboard(ctx, tx, id, "dashboard_widget.update", request, version+1); err != nil {
		return out, err
	}
	if out, err = readLibraryWidget(ctx, tx, a, id, ""); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

// DeleteLibraryWidget removes a widget of the library at version. A
// dashboard that links it says so in the widget's place.
func (s *Store) DeleteLibraryWidget(ctx context.Context, a DashboardAccess, id string, version int64, request string) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	current, err := readLibraryWidget(ctx, tx, a, id, " FOR UPDATE OF d")
	if err != nil {
		return err
	}
	if !current.CanDelete {
		return ErrDashboardForbidden
	}
	if current.Version != version {
		return ErrConflict
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_dashboard_widgets WHERE id=$1`, id); err != nil {
		return err
	}
	if err = auditDashboard(ctx, tx, id, "dashboard_widget.delete", request, version); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// LibraryWidgetByID reads one widget of the library the caller sees.
func (s *Store) LibraryWidgetByID(ctx context.Context, a DashboardAccess, id string) (LibraryWidget, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return LibraryWidget{}, err
	}
	defer tx.Rollback(ctx)
	return readLibraryWidget(ctx, tx, a, id, "")
}

// LibraryWidgets lists the widgets of the library the caller sees: its
// own first, then shared ones, each group by name.
func (s *Store) LibraryWidgets(ctx context.Context, a DashboardAccess) ([]LibraryWidget, bool, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+libraryColumns+` FROM gateway_dashboard_widgets d WHERE `+dashboardVisible+` ORDER BY (d.owner=$1) DESC,lower(d.name),d.id LIMIT $4`, a.Actor, a.All, teamsArg(a.Teams), MaxDashboardList+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := []LibraryWidget{}
	for rows.Next() {
		w, err := scanLibraryWidget(rows, a)
		if err != nil {
			return nil, false, err
		}
		if len(out) == MaxDashboardList {
			return out, true, rows.Err()
		}
		out = append(out, w)
	}
	return out, false, rows.Err()
}

// SharedLibraryWidgets reads widgets of the library by ID for a shared
// dashboard, whatever the reader: the team's own and its organization's
// for a team's dashboard (team set), the organization's for an
// organization's dashboard. A dashboard shows its audience only what was
// shared with that whole audience; a private widget is never returned, nor
// one of a team that left the organization it was shared in, nor an
// organization's widget for a team that is no longer in that organization.
// The caller still keeps of these only what the reader itself sees.
func (s *Store) SharedLibraryWidgets(ctx context.Context, ids []string, team, organization string) (map[string]LibraryWidget, error) {
	out := map[string]LibraryWidget{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT `+libraryColumns+` FROM gateway_dashboard_widgets d WHERE d.id=ANY($1::text[])
 AND (($2<>'' AND d.visibility='team' AND d.team=$2 AND `+dashboardTeamLive+`)
  OR ($3<>'' AND d.visibility='organization' AND d.organization_id=$3
   AND ($2='' OR EXISTS(SELECT 1 FROM gateway_teams t WHERE t.id=$2 AND t.deleted_at IS NULL AND coalesce(t.organization_id,'')=$3))))`, ids, team, organization)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		w, err := scanLibraryWidget(rows, DashboardAccess{})
		if err != nil {
			return nil, err
		}
		out[w.ID] = w
	}
	return out, rows.Err()
}

// LibraryWidgetsByIDs reads the widgets of the library among ids that the
// caller sees, for a private dashboard: its owner's own view of the
// library.
func (s *Store) LibraryWidgetsByIDs(ctx context.Context, a DashboardAccess, ids []string) (map[string]LibraryWidget, error) {
	out := map[string]LibraryWidget{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT `+libraryColumns+` FROM gateway_dashboard_widgets d WHERE d.id=ANY($4::text[]) AND `+dashboardVisible, a.Actor, a.All, teamsArg(a.Teams), ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		w, err := scanLibraryWidget(rows, a)
		if err != nil {
			return nil, err
		}
		out[w.ID] = w
	}
	return out, rows.Err()
}
