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

// Saved views (trace_query): a named query of the trace explorer
// or the request log with its columns, sort, lens and time range. A view
// stores no telemetry: whoever opens it runs its query with their own live
// authorization, so sharing a view never widens what a reader sees.
//
// A view is private to its owner, or belongs to one team or to one
// organization. A team's view is seen by the members of the team, an
// organization's by the members of its teams. A shared view is the team's
// or the organization's, not its author's: whoever may share with that team
// or organization edits and removes it, and the author keeps no special
// right over it once it is shared, except to remove it.
//
// The organization is the tenant. A team's view records the organization
// the team was in when the view was shared; a team that moves to another
// organization no longer sees it (the rule of organization_scope.go), and
// an organization's view never leaves its organization.

// Saved view visibilities.
const (
	SavedViewPrivate      = "private"
	SavedViewTeam         = "team"
	SavedViewOrganization = "organization"
)

// Saved view surfaces: the screens a view belongs to.
const (
	SavedViewSurfaceTraces = "traces"
	SavedViewSurfaceLogs   = "logs"
)

const (
	// MaxSavedViewDefinitionBytes bounds the canonical definition JSON.
	MaxSavedViewDefinitionBytes = 16384
	// MaxSavedViewList bounds one list response.
	MaxSavedViewList = 500
	// savedViewLockSpace keys the advisory lock that serializes creates.
	savedViewLockSpace int32 = 714662215
)

var (
	ErrSavedViewNotFound = errors.New("saved view not found")
	ErrSavedViewCapacity = errors.New("saved view capacity reached")
	// ErrSavedViewForbidden: the caller sees the view but may not make
	// this change to it, or may not share with the target.
	ErrSavedViewForbidden = errors.New("saved view change not allowed")
)

// v215: saved views of the trace explorer and the request log, private, of
// a team or of an organization, and each person's default per surface.
func migrateSavedViews(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=215)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_saved_views(
 id TEXT PRIMARY KEY CHECK(id ~ '^sv_[a-f0-9]{24}$'),
 owner TEXT NOT NULL CHECK(char_length(owner) BETWEEN 1 AND 256),
 surface TEXT NOT NULL CHECK(surface IN('traces','logs')),
 name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 120),
 description TEXT NOT NULL DEFAULT '' CHECK(char_length(description)<=500),
 visibility TEXT NOT NULL CHECK(visibility IN('private','team','organization')),
 team TEXT CHECK(char_length(team) BETWEEN 1 AND 256),
 organization_id TEXT CHECK(char_length(organization_id)<=256),
 definition JSONB NOT NULL CHECK(jsonb_typeof(definition)='object' AND octet_length(definition::text)<=32768),
 shared_default BOOLEAN NOT NULL DEFAULT false,
 version BIGINT NOT NULL CHECK(version>0),
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_by TEXT NOT NULL,
 request_id TEXT NOT NULL,
 CHECK(NOT shared_default OR visibility<>'private'),
 CHECK((visibility='private' AND team IS NULL AND organization_id IS NULL)
  OR (visibility='team' AND team IS NOT NULL)
  OR (visibility='organization' AND team IS NULL AND coalesce(organization_id,'')<>'')));
CREATE INDEX gateway_saved_views_owner_idx ON gateway_saved_views(owner,surface,updated_at DESC);
CREATE INDEX gateway_saved_views_team_idx ON gateway_saved_views(team,surface) WHERE team IS NOT NULL;
CREATE INDEX gateway_saved_views_organization_idx ON gateway_saved_views(organization_id,surface) WHERE visibility='organization';
CREATE UNIQUE INDEX gateway_saved_views_team_default_idx ON gateway_saved_views(team,surface) WHERE shared_default AND visibility='team';
CREATE UNIQUE INDEX gateway_saved_views_organization_default_idx ON gateway_saved_views(organization_id,surface) WHERE shared_default AND visibility='organization';
CREATE TABLE gateway_saved_view_defaults(
 owner TEXT NOT NULL CHECK(char_length(owner) BETWEEN 1 AND 256),
 surface TEXT NOT NULL CHECK(surface IN('traces','logs')),
 view_id TEXT NOT NULL REFERENCES gateway_saved_views(id) ON DELETE CASCADE,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(owner,surface));
INSERT INTO gateway_schema_migrations(version) VALUES(215)`)
	return err
}

// SavedViewAccess is what the caller may do, resolved by the gateway from
// the session's effective permissions and live memberships. The store
// applies it in each statement.
type SavedViewAccess struct {
	// Actor owns the views it creates.
	Actor string
	// All reads the shared views of every team and organization (a
	// gateway-wide role); otherwise Teams are the reader's teams.
	All   bool
	Teams []string
	// Save: the caller may keep private views (saved_views:save).
	Save bool
	// ShareAll shares with, and manages the views of, any team or
	// organization. Otherwise ShareTeams are the teams, and
	// ShareOrganization the organization, the caller may share with and
	// whose views it manages (saved_views:share within its own scope).
	ShareAll          bool
	ShareTeams        []string
	ShareOrganization string
	// Organizations: organizations are in use, so a team's view records
	// the team's organization and a view can belong to an organization.
	Organizations bool
	// PerOwner and Total bound the stored views.
	PerOwner, Total int
}

// SavedViewInput is the writable part of a view. Definition is the
// canonical JSON the gateway validated.
type SavedViewInput struct {
	Surface      string
	Name         string
	Description  string
	Visibility   string
	Team         string
	Organization string
	// SharedDefault makes a team's or an organization's view the one its
	// members' screens open with, unless a member chose their own default.
	SharedDefault bool
	Definition    json.RawMessage
}

// SavedView is a view as one reader sees it.
type SavedView struct {
	ID           string          `json:"id"`
	Surface      string          `json:"surface"`
	Name         string          `json:"name"`
	Description  string          `json:"description"`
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
	// Default: the reader's default view of the surface.
	Default bool `json:"default"`
	// SharedDefault: the default of the view's team or organization.
	SharedDefault bool `json:"shared_default"`
	CanEdit       bool `json:"can_edit"`
	CanDelete     bool `json:"can_delete"`
}

// SavedViewPage is a list of views with the reader's bounds.
type SavedViewPage struct {
	Items     []SavedView `json:"items"`
	Truncated bool        `json:"truncated"`
	OwnCount  int         `json:"own_count"`
	OwnLimit  int         `json:"own_limit"`
	Total     int         `json:"total_limit"`
}

func newSavedViewID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "sv_" + hex.EncodeToString(b[:]), nil
}

// savedViewTeamLive: the team of a team's view exists and is still in the
// organization the view was shared in (or the view records none).
const savedViewTeamLive = `EXISTS(SELECT 1 FROM gateway_teams t WHERE t.id=v.team AND t.deleted_at IS NULL AND (coalesce(v.organization_id,'')='' OR v.organization_id=coalesce(t.organization_id,'')))`

// savedViewVisible: $1 the actor, $2 all, $3 the reader's teams. An
// organization's view is seen through a live team of that organization.
const savedViewVisible = `(v.owner=$1
 OR (v.visibility='team' AND ` + savedViewTeamLive + ` AND ($2 OR v.team=ANY($3::text[])))
 OR (v.visibility='organization' AND ($2 OR v.organization_id IN (SELECT t.organization_id FROM gateway_teams t WHERE t.id=ANY($3::text[]) AND t.deleted_at IS NULL AND coalesce(t.organization_id,'')<>''))))`

const savedViewColumns = `v.id,v.surface,v.name,v.description,v.owner,v.visibility,coalesce(v.team,''),coalesce(v.organization_id,''),v.definition,v.version,v.created_at,v.updated_at,v.updated_by,v.shared_default,
 EXISTS(SELECT 1 FROM gateway_saved_view_defaults d WHERE d.owner=$1 AND d.surface=v.surface AND d.view_id=v.id)`

// manages reports whether the access manages the shared views of the
// row's team or organization.
func (a SavedViewAccess) manages(visibility, team, organization string) bool {
	switch {
	case visibility == SavedViewPrivate:
		return false
	case a.ShareAll:
		return true
	case visibility == SavedViewTeam:
		return containsText(a.ShareTeams, team)
	}
	return organization != "" && organization == a.ShareOrganization
}

func scanSavedView(row pgx.Row, a SavedViewAccess) (SavedView, error) {
	v := SavedView{}
	var definition []byte
	if err := row.Scan(&v.ID, &v.Surface, &v.Name, &v.Description, &v.Owner, &v.Visibility, &v.Team, &v.Organization, &definition, &v.Version, &v.CreatedAt, &v.UpdatedAt, &v.UpdatedBy, &v.SharedDefault, &v.Default); err != nil {
		return v, err
	}
	v.Definition = json.RawMessage(definition)
	v.Own = v.Owner == a.Actor
	manages := a.manages(v.Visibility, v.Team, v.Organization)
	// A private view is its owner's; a shared one is its team's or its
	// organization's. The author may still remove what they shared.
	v.CanEdit = v.Visibility == SavedViewPrivate && v.Own && a.Save || manages
	v.CanDelete = v.Own && a.Save || manages
	return v, nil
}

func auditSavedView(ctx context.Context, tx pgx.Tx, id, action, request string, version int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,$2,$3,$4,$5)`, action, "saved_view:"+id, auditActor(ctx), request, version)
	return err
}

func readSavedView(ctx context.Context, tx pgx.Tx, a SavedViewAccess, id string, lock string) (SavedView, error) {
	v, err := scanSavedView(tx.QueryRow(ctx, `SELECT `+savedViewColumns+` FROM gateway_saved_views v WHERE v.id=$4 AND `+savedViewVisible+lock, a.Actor, a.All, teamsArg(a.Teams), id), a)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrSavedViewNotFound
	}
	return v, err
}

// savedViewTarget admits where a view is to live and returns the columns:
// the team with its current organization, or the organization.
func savedViewTarget(ctx context.Context, tx pgx.Tx, a SavedViewAccess, in SavedViewInput) (team, organization any, err error) {
	switch in.Visibility {
	case SavedViewPrivate:
		if !a.Save || in.Team != "" || in.Organization != "" || in.SharedDefault {
			return nil, nil, ErrSavedViewForbidden
		}
		return nil, nil, nil
	case SavedViewTeam:
		if in.Team == "" || in.Organization != "" || !a.manages(SavedViewTeam, in.Team, "") {
			return nil, nil, ErrSavedViewForbidden
		}
		// The team's organization now: the view is recorded in it.
		var org string
		if e := tx.QueryRow(ctx, `SELECT coalesce(organization_id,'') FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL FOR SHARE`, in.Team).Scan(&org); e != nil {
			if errors.Is(e, pgx.ErrNoRows) {
				return nil, nil, ErrSavedViewForbidden
			}
			return nil, nil, e
		}
		if org == "" || !a.Organizations {
			// As the gateway's other rows: no organization is recorded
			// while organizations are off.
			return in.Team, nil, nil
		}
		return in.Team, org, nil
	case SavedViewOrganization:
		if !a.Organizations || in.Organization == "" || in.Team != "" || !a.manages(SavedViewOrganization, "", in.Organization) {
			return nil, nil, ErrSavedViewForbidden
		}
		// An organization exists here when a live team is in it.
		var found bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_teams WHERE organization_id=$1 AND deleted_at IS NULL)`, in.Organization).Scan(&found); e != nil {
			return nil, nil, e
		}
		if !found {
			return nil, nil, ErrSavedViewForbidden
		}
		return nil, in.Organization, nil
	}
	return nil, nil, ErrSavedViewForbidden
}

// clearSharedDefault makes room for a new shared default: a team or an
// organization has one per surface, so the one it had gives way. Writers
// that set a shared default take the same advisory lock as creates, so
// two of them are ordered and the second clears the first's.
func clearSharedDefault(ctx context.Context, tx pgx.Tx, in SavedViewInput, team, organization any, id string) error {
	if !in.SharedDefault {
		return nil
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, 0)`, savedViewLockSpace); err != nil {
		return err
	}
	var err error
	if in.Visibility == SavedViewTeam {
		_, err = tx.Exec(ctx, `UPDATE gateway_saved_views SET shared_default=false WHERE shared_default AND visibility='team' AND team=$1 AND surface=$2 AND id<>$3`, team, in.Surface, id)
	} else {
		_, err = tx.Exec(ctx, `UPDATE gateway_saved_views SET shared_default=false WHERE shared_default AND visibility='organization' AND organization_id=$1 AND surface=$2 AND id<>$3`, organization, in.Surface, id)
	}
	return err
}

// CreateSavedView stores a view owned by the actor.
func (s *Store) CreateSavedView(ctx context.Context, a SavedViewAccess, in SavedViewInput, request string) (SavedView, error) {
	out := SavedView{}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	if a.Actor == "" || !a.Save {
		return out, ErrSavedViewForbidden
	}
	team, organization, err := savedViewTarget(ctx, tx, a, in)
	if err != nil {
		return out, err
	}
	// Serialize creates so both bounds hold under concurrent requests;
	// creates are rare, edits and reads do not take the lock.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, 0)`, savedViewLockSpace); err != nil {
		return out, err
	}
	var total, own int
	if err = tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE owner=$1) FROM gateway_saved_views`, a.Actor).Scan(&total, &own); err != nil {
		return out, err
	}
	if total >= a.Total || own >= a.PerOwner {
		return out, ErrSavedViewCapacity
	}
	id, err := newSavedViewID()
	if err != nil {
		return out, err
	}
	if err = clearSharedDefault(ctx, tx, in, team, organization, id); err != nil {
		return out, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_saved_views(id,owner,surface,name,description,visibility,team,organization_id,definition,version,updated_by,request_id,shared_default) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,1,$2,$10,$11)`,
		id, a.Actor, in.Surface, in.Name, in.Description, in.Visibility, team, organization, string(in.Definition), request, in.SharedDefault); err != nil {
		return out, err
	}
	if err = auditSavedView(ctx, tx, id, "saved_view.create", request, 1); err != nil {
		return out, err
	}
	if out, err = readSavedView(ctx, tx, a, id, ""); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

// UpdateSavedView replaces a view when version matches the stored one. The
// caller must be allowed to edit the view as it is and to place it where
// the input says.
func (s *Store) UpdateSavedView(ctx context.Context, a SavedViewAccess, id string, version int64, in SavedViewInput, request string) (SavedView, error) {
	out := SavedView{}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	// A view the caller cannot see does not exist for it.
	current, err := readSavedView(ctx, tx, a, id, " FOR UPDATE OF v")
	if err != nil {
		return out, err
	}
	// A view becomes private only for its own author: nobody takes
	// another person's shared view for themselves, or hides it from them.
	if !current.CanEdit || in.Surface != current.Surface || in.Visibility == SavedViewPrivate && !current.Own {
		return out, ErrSavedViewForbidden
	}
	if current.Version != version {
		return out, ErrConflict
	}
	team, organization, err := savedViewTarget(ctx, tx, a, in)
	if err != nil {
		return out, err
	}
	if err = clearSharedDefault(ctx, tx, in, team, organization, id); err != nil {
		return out, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_saved_views SET name=$2,description=$3,visibility=$4,team=$5,organization_id=$6,definition=$7,version=version+1,updated_at=clock_timestamp(),updated_by=$8,request_id=$9,shared_default=$10 WHERE id=$1`,
		id, in.Name, in.Description, in.Visibility, team, organization, string(in.Definition), a.Actor, request, in.SharedDefault); err != nil {
		return out, err
	}
	if err = auditSavedView(ctx, tx, id, "saved_view.update", request, version+1); err != nil {
		return out, err
	}
	if out, err = readSavedView(ctx, tx, a, id, ""); err != nil {
		// Moved where the editor no longer sees it (a private view of
		// another owner cannot happen: only its owner edits it).
		return out, err
	}
	return out, tx.Commit(ctx)
}

// DeleteSavedView removes a view at version.
func (s *Store) DeleteSavedView(ctx context.Context, a SavedViewAccess, id string, version int64, request string) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	current, err := readSavedView(ctx, tx, a, id, " FOR UPDATE OF v")
	if err != nil {
		return err
	}
	if !current.CanDelete {
		return ErrSavedViewForbidden
	}
	if current.Version != version {
		return ErrConflict
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_saved_views WHERE id=$1`, id); err != nil {
		return err
	}
	if err = auditSavedView(ctx, tx, id, "saved_view.delete", request, version); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SavedViewByID reads one view the caller sees.
func (s *Store) SavedViewByID(ctx context.Context, a SavedViewAccess, id string) (SavedView, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return SavedView{}, err
	}
	defer tx.Rollback(ctx)
	return readSavedView(ctx, tx, a, id, "")
}

// SavedViews lists the views the caller sees of a surface ("" for both):
// its own first, then shared ones, each group by name.
func (s *Store) SavedViews(ctx context.Context, a SavedViewAccess, surface string) (SavedViewPage, error) {
	page := SavedViewPage{Items: []SavedView{}, OwnLimit: a.PerOwner, Total: a.Total}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_saved_views WHERE owner=$1`, a.Actor).Scan(&page.OwnCount); err != nil {
		return page, err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+savedViewColumns+` FROM gateway_saved_views v WHERE `+savedViewVisible+` AND ($4='' OR v.surface=$4) ORDER BY (v.owner=$1) DESC,lower(v.name),v.id LIMIT $5`, a.Actor, a.All, teamsArg(a.Teams), surface, MaxSavedViewList+1)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		v, err := scanSavedView(rows, a)
		if err != nil {
			return page, err
		}
		if len(page.Items) == MaxSavedViewList {
			page.Truncated = true
			break
		}
		page.Items = append(page.Items, v)
	}
	return page, rows.Err()
}

// SetSavedViewDefault makes a view the actor's default of its surface, or
// clears the default of surface when id is empty. The view must be one
// the actor sees.
func (s *Store) SetSavedViewDefault(ctx context.Context, a SavedViewAccess, surface, id string) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if a.Actor == "" {
		return ErrSavedViewForbidden
	}
	if id == "" {
		if _, err = tx.Exec(ctx, `DELETE FROM gateway_saved_view_defaults WHERE owner=$1 AND surface=$2`, a.Actor, surface); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	v, err := readSavedView(ctx, tx, a, id, " FOR SHARE OF v")
	if err != nil {
		return err
	}
	if v.Surface != surface {
		return ErrSavedViewForbidden
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_saved_view_defaults(owner,surface,view_id) VALUES($1,$2,$3) ON CONFLICT(owner,surface) DO UPDATE SET view_id=EXCLUDED.view_id,updated_at=clock_timestamp()`, a.Actor, surface, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
