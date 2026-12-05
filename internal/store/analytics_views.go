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

// Saved analytics views: a console user stores a typed view
// definition (filters, time range and dashboard widgets) under its own
// identity and may share it read-only with one team. A view never stores
// usage data: every reader loads the analytics report with its own live
// authorization, so sharing a view cannot widen what the reader sees.
//
// A team share is effective only while the owner can still act for that
// team: a live global role, or a live member of a team that is not deleted.
// Removing the owner from the team, disabling the owner or deleting the team
// therefore hides the view from the team immediately, without rewriting it.

const (
	MaxAnalyticsViewsPerOwner = 50
	MaxAnalyticsViews         = 10000
	// MaxAnalyticsViewDefinitionBytes bounds the canonical definition JSON.
	MaxAnalyticsViewDefinitionBytes = 16384
	// MaxAnalyticsViewList bounds one list response.
	MaxAnalyticsViewList = 200
	// analyticsViewLockSpace keys the advisory lock that serializes creates.
	analyticsViewLockSpace int32 = 714662147
)

var (
	ErrAnalyticsViewNotFound = errors.New("analytics view not found")
	ErrAnalyticsViewCapacity = errors.New("analytics view capacity reached")
)

// v135: saved views with optional single-team sharing.
func migrateAnalyticsViews(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_analytics_views(
 id TEXT PRIMARY KEY CHECK(id ~ '^av_[a-f0-9]{24}$'),
 owner TEXT NOT NULL CHECK(char_length(owner) BETWEEN 1 AND 256),
 name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 120),
 description TEXT NOT NULL CHECK(char_length(description)<=500),
 team TEXT REFERENCES gateway_teams(id) ON DELETE SET NULL,
 definition JSONB NOT NULL CHECK(jsonb_typeof(definition)='object' AND octet_length(definition::text)<=32768),
 version BIGINT NOT NULL CHECK(version>0),
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 request_id TEXT NOT NULL);
CREATE INDEX gateway_analytics_views_owner_idx ON gateway_analytics_views(owner,updated_at DESC);
CREATE INDEX gateway_analytics_views_team_idx ON gateway_analytics_views(team,updated_at DESC) WHERE team IS NOT NULL;
INSERT INTO gateway_schema_migrations(version) VALUES(135)`)
	return err
}

// AnalyticsViewInput is the writable part of a view. Definition is the
// canonical JSON the gateway validated against the typed schema.
type AnalyticsViewInput struct {
	Name        string
	Description string
	Team        string
	Definition  json.RawMessage
}

type AnalyticsView struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Owner       string  `json:"owner"`
	Own         bool    `json:"own"`
	Team        *string `json:"team"`
	// ShareEffective reports whether the team share is currently visible to
	// that team (false while the owner cannot act for it).
	ShareEffective bool            `json:"share_effective"`
	Definition     json.RawMessage `json:"definition"`
	Version        int64           `json:"version"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
	CanEdit        bool            `json:"can_edit"`
	CanDelete      bool            `json:"can_delete"`
}

type AnalyticsViewPage struct {
	Items      []AnalyticsView `json:"items"`
	Truncated  bool            `json:"truncated"`
	OwnCount   int             `json:"own_count"`
	OwnLimit   int             `json:"own_limit"`
	TotalLimit int             `json:"total_limit"`
}

type analyticsViewTeamsKey struct{}

// WithAnalyticsViewTeamCeiling narrows a scoped caller's live teams to the
// given list (the teams whose feature plan admits the operation). Without it
// every live membership counts.
func WithAnalyticsViewTeamCeiling(ctx context.Context, teams []string) context.Context {
	return context.WithValue(ctx, analyticsViewTeamsKey{}, append([]string{}, teams...))
}

type analyticsViewer struct {
	actor  string
	role   string
	global bool
	teams  []string
}

func newAnalyticsViewID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "av_" + hex.EncodeToString(b[:]), nil
}

// analyticsViewActor resolves the live caller. Roles that read analytics
// across teams (admin, viewer and the bootstrap identities) are global;
// scoped roles carry their live, non-deleted team memberships, narrowed by
// any plan ceiling. Writers lock their user row so a concurrent role or
// membership change orders before or after the write; readers do not lock.
// The shared viewer token reads but never writes: it names no person.
func analyticsViewActor(ctx context.Context, tx pgx.Tx, write bool) (analyticsViewer, error) {
	lock := ""
	if write {
		lock = " FOR SHARE"
	}
	actor, role, teams, err := submissionActor(ctx, tx, lock)
	if err != nil {
		return analyticsViewer{}, err
	}
	if write && actor == "bootstrap_viewer" {
		return analyticsViewer{}, ErrTeamForbidden
	}
	v := analyticsViewer{actor: actor, role: role, teams: []string{}}
	switch role {
	case "admin", "viewer":
		v.global = true
	case "user", "team_viewer", "team_admin":
		ceiling, limited := ctx.Value(analyticsViewTeamsKey{}).([]string)
		for id := range teams {
			if limited && !containsString(ceiling, id) {
				continue
			}
			v.teams = append(v.teams, id)
		}
	default:
		return analyticsViewer{}, ErrTeamForbidden
	}
	return v, nil
}

// analyticsViewShareLive is the SQL predicate for an effective team share
// of row v: the team exists and the owner is the bootstrap administrator, a
// live global console user, or a live scoped user who is a member of that
// team.
const analyticsViewShareLive = `(v.team IS NOT NULL AND EXISTS(SELECT 1 FROM gateway_teams t WHERE t.id=v.team AND t.deleted_at IS NULL) AND (
 v.owner='bootstrap_admin'
 OR EXISTS(SELECT 1 FROM gateway_console_users u WHERE u.id=v.owner AND u.disabled_at IS NULL AND u.role IN('admin','viewer'))
 OR EXISTS(SELECT 1 FROM gateway_console_users u JOIN gateway_effective_user_teams m ON m.user_id=u.id WHERE u.id=v.owner AND u.disabled_at IS NULL AND u.role IN('user','team_viewer','team_admin') AND m.team_id=v.team)))`

const analyticsViewColumns = `v.id,v.name,v.description,v.owner,v.team,v.definition,v.version,v.created_at,v.updated_at,` + analyticsViewShareLive

// analyticsViewVisible filters rows to the caller's own views plus effective
// shares it may read: every team for a global role, its live teams otherwise.
const analyticsViewVisible = `(v.owner=$1 OR (` + analyticsViewShareLive + ` AND ($2 OR v.team=ANY($3))))`

func scanAnalyticsView(row pgx.Row, viewer analyticsViewer) (AnalyticsView, error) {
	v := AnalyticsView{}
	var team *string
	var definition []byte
	if err := row.Scan(&v.ID, &v.Name, &v.Description, &v.Owner, &team, &definition, &v.Version, &v.CreatedAt, &v.UpdatedAt, &v.ShareEffective); err != nil {
		return v, err
	}
	v.Team = team
	v.Definition = json.RawMessage(definition)
	v.Own = v.Owner == viewer.actor
	v.CanEdit = v.Own
	// Global administrators may remove any view they can read (moderation);
	// only the owner edits it.
	v.CanDelete = v.Own || viewer.role == "admin"
	return v, nil
}

func auditAnalyticsView(ctx context.Context, tx pgx.Tx, id, action, request string, version int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,$2,$3,$4,$5)`, action, "analytics_view:"+id, auditActor(ctx), request, version)
	return err
}

// checkAnalyticsViewTeam admits a share target: an existing team for a
// global role, one of its live teams for a scoped role.
func checkAnalyticsViewTeam(ctx context.Context, tx pgx.Tx, viewer analyticsViewer, team string) error {
	if team == "" {
		return nil
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT true FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL FOR SHARE`, team).Scan(&exists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTeamForbidden
		}
		return err
	}
	if viewer.global {
		return nil
	}
	for _, id := range viewer.teams {
		if id == team {
			return nil
		}
	}
	return ErrTeamForbidden
}

func nullableTeam(team string) any {
	if team == "" {
		return nil
	}
	return team
}

func (s *Store) readAnalyticsView(ctx context.Context, tx pgx.Tx, viewer analyticsViewer, id string) (AnalyticsView, error) {
	v, err := scanAnalyticsView(tx.QueryRow(ctx, `SELECT `+analyticsViewColumns+` FROM gateway_analytics_views v WHERE v.id=$4 AND `+analyticsViewVisible, viewer.actor, viewer.global, viewer.teams, id), viewer)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrAnalyticsViewNotFound
	}
	return v, err
}

// CreateAnalyticsView stores a new view owned by the caller, bounded per
// owner and in total.
func (s *Store) CreateAnalyticsView(ctx context.Context, in AnalyticsViewInput, request string) (AnalyticsView, error) {
	out := AnalyticsView{}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	viewer, err := analyticsViewActor(ctx, tx, true)
	if err != nil {
		return out, err
	}
	if err = checkAnalyticsViewTeam(ctx, tx, viewer, in.Team); err != nil {
		return out, err
	}
	// Serialize creates so both the per-owner and the total cap hold under
	// concurrent requests; creates are rare, edits and reads do not take it.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, 0)`, analyticsViewLockSpace); err != nil {
		return out, err
	}
	var total, own int
	if err = tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE owner=$1) FROM gateway_analytics_views`, viewer.actor).Scan(&total, &own); err != nil {
		return out, err
	}
	if total >= MaxAnalyticsViews || own >= MaxAnalyticsViewsPerOwner {
		return out, ErrAnalyticsViewCapacity
	}
	id, err := newAnalyticsViewID()
	if err != nil {
		return out, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_analytics_views(id,owner,name,description,team,definition,version,request_id) VALUES($1,$2,$3,$4,$5,$6,1,$7)`,
		id, viewer.actor, in.Name, in.Description, nullableTeam(in.Team), string(in.Definition), request); err != nil {
		return out, err
	}
	if err = auditAnalyticsView(ctx, tx, id, "analytics_view.create", request, 1); err != nil {
		return out, err
	}
	if out, err = s.readAnalyticsView(ctx, tx, viewer, id); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

// UpdateAnalyticsView replaces an owned view when version matches the
// stored version (compare-and-set) and increments it.
func (s *Store) UpdateAnalyticsView(ctx context.Context, id string, version int64, in AnalyticsViewInput, request string) (AnalyticsView, error) {
	out := AnalyticsView{}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	viewer, err := analyticsViewActor(ctx, tx, true)
	if err != nil {
		return out, err
	}
	var owner string
	var current int64
	if err = tx.QueryRow(ctx, `SELECT owner,version FROM gateway_analytics_views WHERE id=$1 FOR UPDATE`, id).Scan(&owner, &current); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			err = ErrAnalyticsViewNotFound
		}
		return out, err
	}
	if owner != viewer.actor {
		// A readable foreign view is forbidden; an unreadable one does not
		// exist for this caller.
		if _, e := s.readAnalyticsView(ctx, tx, viewer, id); e != nil {
			return out, ErrAnalyticsViewNotFound
		}
		return out, ErrTeamForbidden
	}
	if current != version {
		return out, ErrConflict
	}
	if err = checkAnalyticsViewTeam(ctx, tx, viewer, in.Team); err != nil {
		return out, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_analytics_views SET name=$2,description=$3,team=$4,definition=$5,version=version+1,updated_at=clock_timestamp(),request_id=$6 WHERE id=$1`,
		id, in.Name, in.Description, nullableTeam(in.Team), string(in.Definition), request); err != nil {
		return out, err
	}
	if err = auditAnalyticsView(ctx, tx, id, "analytics_view.update", request, version+1); err != nil {
		return out, err
	}
	if out, err = s.readAnalyticsView(ctx, tx, viewer, id); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

// DeleteAnalyticsView removes a view at version: the owner, or a global
// admin for a view it can read.
func (s *Store) DeleteAnalyticsView(ctx context.Context, id string, version int64, request string) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	viewer, err := analyticsViewActor(ctx, tx, true)
	if err != nil {
		return err
	}
	var current int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_analytics_views WHERE id=$1 FOR UPDATE`, id).Scan(&current); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			err = ErrAnalyticsViewNotFound
		}
		return err
	}
	v, err := s.readAnalyticsView(ctx, tx, viewer, id)
	if err != nil {
		return err
	}
	if !v.CanDelete {
		return ErrTeamForbidden
	}
	if current != version {
		return ErrConflict
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_analytics_views WHERE id=$1`, id); err != nil {
		return err
	}
	if err = auditAnalyticsView(ctx, tx, id, "analytics_view.delete", request, version); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AnalyticsView reads one view visible to the caller.
func (s *Store) AnalyticsView(ctx context.Context, id string) (AnalyticsView, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return AnalyticsView{}, err
	}
	defer tx.Rollback(ctx)
	viewer, err := analyticsViewActor(ctx, tx, false)
	if err != nil {
		return AnalyticsView{}, err
	}
	v, err := s.readAnalyticsView(ctx, tx, viewer, id)
	if err != nil {
		return v, err
	}
	return v, tx.Commit(ctx)
}

// AnalyticsViews lists the caller's own views and the effective shares it
// may read, own first, most recently updated first, bounded.
func (s *Store) AnalyticsViews(ctx context.Context) (AnalyticsViewPage, error) {
	page := AnalyticsViewPage{Items: []AnalyticsView{}, OwnLimit: MaxAnalyticsViewsPerOwner, TotalLimit: MaxAnalyticsViews}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return page, err
	}
	defer tx.Rollback(ctx)
	viewer, err := analyticsViewActor(ctx, tx, false)
	if err != nil {
		return page, err
	}
	rows, err := tx.Query(ctx, `SELECT `+analyticsViewColumns+` FROM gateway_analytics_views v WHERE `+analyticsViewVisible+` ORDER BY (v.owner=$1) DESC, v.updated_at DESC, v.id LIMIT $4`, viewer.actor, viewer.global, viewer.teams, MaxAnalyticsViewList+1)
	if err != nil {
		return page, err
	}
	for rows.Next() {
		v, e := scanAnalyticsView(rows, viewer)
		if e != nil {
			rows.Close()
			return page, e
		}
		page.Items = append(page.Items, v)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return page, err
	}
	if len(page.Items) > MaxAnalyticsViewList {
		page.Items, page.Truncated = page.Items[:MaxAnalyticsViewList], true
	}
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_analytics_views WHERE owner=$1`, viewer.actor).Scan(&page.OwnCount); err != nil {
		return page, err
	}
	return page, tx.Commit(ctx)
}
