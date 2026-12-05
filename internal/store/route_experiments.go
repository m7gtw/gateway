package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Route experiments (route_experiments): a team scores the two
// sides of a canary alias by one of its evaluators. The row is the
// experiment's definition and its state; the readout is computed from the
// team's own spans and results on each read, never stored, so it cannot
// drift from the telemetry it summarizes.
//
// Insight triage (failure_insights): the status a team gave a
// failure group, keyed by the group's fingerprint. A group is computed on
// read; only the human decision about it is stored.

// RouteExperiment is one experiment.
type RouteExperiment struct {
	ID             string `json:"id"`
	TeamID         string `json:"team_id"`
	OrganizationID string `json:"-"`
	Name           string `json:"name"`
	Alias          string `json:"alias"`
	EvaluatorID    string `json:"evaluator_id"`
	// MinSamples is the fewest ok results per side before a decision.
	MinSamples int `json:"min_samples"`
	// MaxDrop is the pass-rate drop (canary below stable, in percentage
	// points) that rolls the canary back with GuardedRollback.
	MaxDrop         float64 `json:"max_drop"`
	WindowMinutes   int     `json:"window_minutes"`
	GuardedRollback bool    `json:"guarded_rollback"`
	// Status is running, stopped or rolled_back.
	Status       string     `json:"status"`
	StatusReason string     `json:"status_reason,omitempty"`
	StartedAt    time.Time  `json:"started_at"`
	EndedAt      *time.Time `json:"ended_at,omitempty"`
	Version      int64      `json:"version"`
	CreatedBy    string     `json:"created_by"`
	UpdatedBy    string     `json:"updated_by"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// Route experiment states.
const (
	RouteExperimentRunning    = "running"
	RouteExperimentStopped    = "stopped"
	RouteExperimentRolledBack = "rolled_back"
)

// MaxRouteExperimentsPerTeam bounds a team's experiments.
const MaxRouteExperimentsPerTeam = 50

// ErrRouteExperimentLimit: the team holds MaxRouteExperimentsPerTeam.
var ErrRouteExperimentLimit = errors.New("the team holds the most route experiments it may")

// migrateRouteExperiments (v290) adds the experiments table.
func migrateRouteExperiments(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=290)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_route_experiments(
 id TEXT PRIMARY KEY CHECK(id ~ '^rx_[a-f0-9]{24}$'),
 team_id TEXT NOT NULL REFERENCES gateway_teams(id) ON DELETE CASCADE,
 organization_id TEXT CHECK(organization_id IS NULL OR char_length(organization_id) BETWEEN 1 AND 256),
 name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 120),
 alias TEXT NOT NULL CHECK(char_length(alias) BETWEEN 1 AND 256),
 evaluator_id TEXT NOT NULL CHECK(evaluator_id ~ '^[A-Za-z0-9_-]{1,64}$'),
 min_samples INTEGER NOT NULL CHECK(min_samples BETWEEN 5 AND 100000),
 max_drop DOUBLE PRECISION NOT NULL CHECK(max_drop > 0 AND max_drop <= 100),
 window_minutes INTEGER NOT NULL CHECK(window_minutes BETWEEN 5 AND 10080),
 guarded_rollback BOOLEAN NOT NULL DEFAULT false,
 status TEXT NOT NULL CHECK(status IN ('running','stopped','rolled_back')),
 status_reason TEXT CHECK(status_reason IS NULL OR char_length(status_reason) BETWEEN 1 AND 300),
 started_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 ended_at TIMESTAMPTZ,
 version BIGINT NOT NULL DEFAULT 1 CHECK(version > 0),
 created_by TEXT NOT NULL DEFAULT '' CHECK(char_length(created_by) <= 256),
 updated_by TEXT NOT NULL DEFAULT '' CHECK(char_length(updated_by) <= 256),
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
CREATE INDEX gateway_route_experiments_team_idx ON gateway_route_experiments(team_id, created_at DESC);
CREATE INDEX gateway_route_experiments_running_idx ON gateway_route_experiments(alias) WHERE status='running';
INSERT INTO gateway_schema_migrations(version) VALUES(290)`)
	return e
}

// migrateInsightStatus (v291) adds the triage status of failure groups.
func migrateInsightStatus(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=291)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_insight_status(
 team_id TEXT NOT NULL REFERENCES gateway_teams(id) ON DELETE CASCADE,
 fingerprint TEXT NOT NULL CHECK(fingerprint ~ '^[a-f0-9]{32}$'),
 organization_id TEXT CHECK(organization_id IS NULL OR char_length(organization_id) BETWEEN 1 AND 256),
 status TEXT NOT NULL CHECK(status IN ('open','acknowledged','resolved','ignored')),
 note TEXT CHECK(note IS NULL OR char_length(note) BETWEEN 1 AND 500),
 version BIGINT NOT NULL DEFAULT 1 CHECK(version > 0),
 updated_by TEXT NOT NULL DEFAULT '' CHECK(char_length(updated_by) <= 256),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(team_id, fingerprint));
INSERT INTO gateway_schema_migrations(version) VALUES(291)`)
	return e
}

const routeExperimentColumns = `id,team_id,coalesce(organization_id,''),name,alias,evaluator_id,min_samples,max_drop,window_minutes,guarded_rollback,status,coalesce(status_reason,''),started_at,ended_at,version,created_by,updated_by,created_at,updated_at`

func scanRouteExperiment(row pgx.Row) (RouteExperiment, error) {
	var x RouteExperiment
	err := row.Scan(&x.ID, &x.TeamID, &x.OrganizationID, &x.Name, &x.Alias, &x.EvaluatorID, &x.MinSamples, &x.MaxDrop, &x.WindowMinutes, &x.GuardedRollback, &x.Status, &x.StatusReason, &x.StartedAt, &x.EndedAt, &x.Version, &x.CreatedBy, &x.UpdatedBy, &x.CreatedAt, &x.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return x, ErrIdentityNotFound
	}
	return x, err
}

func routeAudit(ctx context.Context, tx pgx.Tx, action, id, requestID string) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES($1,$2,$3,$4)`, action, id, auditActor(ctx), requestID)
	return err
}

// readerTeams is the scope parameter of a read: NULL for an unscoped
// reader (nil), else the reader's scope entries.
func readerTeams(teams []string) any {
	if teams == nil {
		return nil
	}
	return teams
}

// ListRouteExperiments lists the experiments inside the reader's scope
// (nil: every team), newest first: a team's own rows of its current
// organization, and an organization administrator's organization rows.
func (s *Store) ListRouteExperiments(ctx context.Context, teams []string) ([]RouteExperiment, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+routeExperimentColumns+` FROM gateway_route_experiments WHERE `+teamScopeRows("team_id", "organization_id", "$1")+` ORDER BY created_at DESC,id LIMIT 500`, readerTeams(teams))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RouteExperiment{}
	for rows.Next() {
		x, err := scanRouteExperiment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// RouteExperimentByID reads one experiment inside the reader's scope.
func (s *Store) RouteExperimentByID(ctx context.Context, id string, teams []string) (RouteExperiment, error) {
	return scanRouteExperiment(s.pool.QueryRow(ctx, `SELECT `+routeExperimentColumns+` FROM gateway_route_experiments WHERE id=$2 AND `+teamScopeRows("team_id", "organization_id", "$1"), readerTeams(teams), id))
}

// RunningRouteExperiments lists every running experiment with guarded
// rollback (the watcher's read: no reader scope, the gateway's own).
func (s *Store) RunningRouteExperiments(ctx context.Context) ([]RouteExperiment, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+routeExperimentColumns+` FROM gateway_route_experiments WHERE status='running' AND guarded_rollback ORDER BY id LIMIT 1000`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RouteExperiment{}
	for rows.Next() {
		x, err := scanRouteExperiment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// CreateRouteExperiment stores a new running experiment, audited. The
// organization is the team's current one, read in the same statement.
func (s *Store) CreateRouteExperiment(ctx context.Context, x RouteExperiment, organizations bool, requestID string) (RouteExperiment, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return x, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(720186290)`); err != nil {
		return x, err
	}
	var owned int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_route_experiments WHERE team_id=$1`, x.TeamID).Scan(&owned); err != nil {
		return x, err
	}
	if owned >= MaxRouteExperimentsPerTeam {
		return x, ErrRouteExperimentLimit
	}
	actor := auditActor(ctx)
	out, err := scanRouteExperiment(tx.QueryRow(ctx, `INSERT INTO gateway_route_experiments(id,team_id,organization_id,name,alias,evaluator_id,min_samples,max_drop,window_minutes,guarded_rollback,status,created_by,updated_by)
 SELECT $1,$2,CASE WHEN $11 THEN nullif((SELECT coalesce(organization_id,'') FROM gateway_teams WHERE id=$2),'') END,$3,$4,$5,$6,$7,$8,$9,$10,$12,$12 RETURNING `+routeExperimentColumns,
		x.ID, x.TeamID, x.Name, x.Alias, x.EvaluatorID, x.MinSamples, x.MaxDrop, x.WindowMinutes, x.GuardedRollback, RouteExperimentRunning, organizations, actor))
	if err != nil {
		if uniqueViolation(err) {
			return x, ErrIdentityExists
		}
		return x, err
	}
	if err = routeAudit(ctx, tx, "route_experiment.create", out.ID, requestID); err != nil {
		return x, err
	}
	return out, tx.Commit(ctx)
}

// UpdateRouteExperiment replaces the settings of a running experiment
// inside the writer's scope at the expected version; the team and the
// alias never change.
func (s *Store) UpdateRouteExperiment(ctx context.Context, x RouteExperiment, expected int64, teams []string, requestID string) (RouteExperiment, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return x, err
	}
	defer tx.Rollback(ctx)
	current, err := scanRouteExperiment(tx.QueryRow(ctx, `SELECT `+routeExperimentColumns+` FROM gateway_route_experiments WHERE id=$2 AND `+teamScopeRows("team_id", "organization_id", "$1")+` FOR UPDATE`, readerTeams(teams), x.ID))
	if err != nil {
		return x, err
	}
	if current.Version != expected {
		return current, ErrConflict
	}
	out, err := scanRouteExperiment(tx.QueryRow(ctx, `UPDATE gateway_route_experiments SET name=$2,evaluator_id=$3,min_samples=$4,max_drop=$5,window_minutes=$6,guarded_rollback=$7,version=version+1,updated_by=$8,updated_at=clock_timestamp() WHERE id=$1 RETURNING `+routeExperimentColumns,
		x.ID, x.Name, x.EvaluatorID, x.MinSamples, x.MaxDrop, x.WindowMinutes, x.GuardedRollback, auditActor(ctx)))
	if err != nil {
		return x, err
	}
	if err = routeAudit(ctx, tx, "route_experiment.update", x.ID, requestID); err != nil {
		return x, err
	}
	return out, tx.Commit(ctx)
}

// EndRouteExperiment moves a running experiment to stopped or
// rolled_back with a reason, once: a second end (another replica's
// watcher, a human stop at the same moment) finds it ended and changes
// nothing (ended false). teams nil is the watcher's own write.
func (s *Store) EndRouteExperiment(ctx context.Context, id, status, reason string, teams []string, requestID string) (RouteExperiment, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return RouteExperiment{}, false, err
	}
	defer tx.Rollback(ctx)
	current, err := scanRouteExperiment(tx.QueryRow(ctx, `SELECT `+routeExperimentColumns+` FROM gateway_route_experiments WHERE id=$2 AND `+teamScopeRows("team_id", "organization_id", "$1")+` FOR UPDATE`, readerTeams(teams), id))
	if err != nil {
		return current, false, err
	}
	if current.Status != RouteExperimentRunning {
		return current, false, nil
	}
	out, err := scanRouteExperiment(tx.QueryRow(ctx, `UPDATE gateway_route_experiments SET status=$2,status_reason=nullif($3,''),ended_at=clock_timestamp(),version=version+1,updated_by=$4,updated_at=clock_timestamp() WHERE id=$1 RETURNING `+routeExperimentColumns, id, status, reason, auditActor(ctx)))
	if err != nil {
		return current, false, err
	}
	if err = routeAudit(ctx, tx, "route_experiment."+status, id, requestID); err != nil {
		return current, false, err
	}
	return out, true, tx.Commit(ctx)
}

// DeleteRouteExperiment removes an experiment inside the writer's scope,
// audited.
func (s *Store) DeleteRouteExperiment(ctx context.Context, id string, teams []string, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_route_experiments WHERE id=$2 AND `+teamScopeRows("team_id", "organization_id", "$1"), readerTeams(teams), id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIdentityNotFound
	}
	if err = routeAudit(ctx, tx, "route_experiment.delete", id, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// InsightStatus is a team's triage of one failure group.
type InsightStatus struct {
	TeamID      string    `json:"team_id"`
	Fingerprint string    `json:"fingerprint"`
	Status      string    `json:"status"`
	Note        string    `json:"note,omitempty"`
	Version     int64     `json:"version"`
	UpdatedBy   string    `json:"updated_by"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// InsightStatuses reads the statuses of the given teams' groups, within
// the reader's scope.
func (s *Store) InsightStatuses(ctx context.Context, teams []string, fingerprints []string) (map[string]InsightStatus, error) {
	out := map[string]InsightStatus{}
	if len(fingerprints) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT team_id,fingerprint,status,coalesce(note,''),version,updated_by,updated_at FROM gateway_insight_status WHERE fingerprint = ANY($2::text[]) AND `+teamScopeRows("team_id", "organization_id", "$1"), readerTeams(teams), fingerprints)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var x InsightStatus
		if err := rows.Scan(&x.TeamID, &x.Fingerprint, &x.Status, &x.Note, &x.Version, &x.UpdatedBy, &x.UpdatedAt); err != nil {
			return nil, err
		}
		out[x.TeamID+"/"+x.Fingerprint] = x
	}
	return out, rows.Err()
}

// SetInsightStatus records a team's triage of a group, audited, at the
// expected version (0: none recorded yet). The row records the team's
// current organization.
func (s *Store) SetInsightStatus(ctx context.Context, x InsightStatus, expected int64, organizations bool, requestID string) (InsightStatus, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return x, err
	}
	defer tx.Rollback(ctx)
	var current int64
	err = tx.QueryRow(ctx, `SELECT version FROM gateway_insight_status WHERE team_id=$1 AND fingerprint=$2 FOR UPDATE`, x.TeamID, x.Fingerprint).Scan(&current)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return x, err
	}
	if current != expected {
		return x, ErrConflict
	}
	actor := auditActor(ctx)
	// The first status inserts and never updates: two first writes at
	// once leave one, and the other is a conflict (no row was locked).
	conflict := `ON CONFLICT(team_id,fingerprint) DO UPDATE SET status=excluded.status,note=excluded.note,organization_id=excluded.organization_id,version=gateway_insight_status.version+1,updated_by=excluded.updated_by,updated_at=clock_timestamp()`
	if expected == 0 {
		conflict = `ON CONFLICT(team_id,fingerprint) DO NOTHING`
	}
	err = tx.QueryRow(ctx, `INSERT INTO gateway_insight_status(team_id,fingerprint,organization_id,status,note,updated_by)
 VALUES($1,$2,CASE WHEN $6 THEN nullif((SELECT coalesce(organization_id,'') FROM gateway_teams WHERE id=$1),'') END,$3,nullif($4,''),$5)
 `+conflict+`
 RETURNING version,updated_by,updated_at`, x.TeamID, x.Fingerprint, x.Status, x.Note, actor, organizations).Scan(&x.Version, &x.UpdatedBy, &x.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return x, ErrConflict
	}
	if err != nil {
		return x, err
	}
	if err = routeAudit(ctx, tx, "insight.status."+x.Status, x.TeamID+"/"+x.Fingerprint, requestID); err != nil {
		return x, err
	}
	return x, tx.Commit(ctx)
}
