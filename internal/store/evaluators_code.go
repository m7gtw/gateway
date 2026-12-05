package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5"
)

// Evaluators, part two: the source of JavaScript code
// evaluators, and on-demand runs (Evaluate selection, a query over past
// traffic, a run on one trace) that queue jobs of kind on_demand, report
// their progress and can be cancelled.

// migrateCodeEvaluators is v260.
//
// An on-demand run judges again a target that a live run, a backfill or an
// earlier on-demand run already judged: its jobs are kept apart from the
// one-job-per-target rule of the other kinds and are unique per run.
func migrateCodeEvaluators(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=260)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_eval_evaluators ADD COLUMN code TEXT CHECK(code IS NULL OR (octet_length(code) BETWEEN 1 AND 262144));
ALTER TABLE gateway_eval_jobs ADD COLUMN run_id TEXT CHECK(run_id IS NULL OR char_length(run_id) BETWEEN 1 AND 64);
DROP INDEX IF EXISTS gateway_eval_jobs_target_idx;
CREATE UNIQUE INDEX gateway_eval_jobs_target_idx ON gateway_eval_jobs(evaluator_id,evaluator_version,scope,target) WHERE evaluator_id IS NOT NULL AND kind<>'on_demand';
CREATE UNIQUE INDEX gateway_eval_jobs_run_target_idx ON gateway_eval_jobs(run_id,target) WHERE run_id IS NOT NULL;
CREATE TABLE gateway_eval_on_demand_runs(
 id TEXT PRIMARY KEY CHECK(char_length(id) BETWEEN 1 AND 64),
 evaluator_id TEXT NOT NULL,
 evaluator_version BIGINT NOT NULL CHECK(evaluator_version>0),
 team_id TEXT NOT NULL,
 organization_id TEXT,
 source TEXT NOT NULL CHECK(source IN('selection','query','trace')),
 query TEXT CHECK(query IS NULL OR octet_length(query)<=4096),
 targets INT NOT NULL CHECK(targets BETWEEN 0 AND 1000),
 queued INT NOT NULL CHECK(queued BETWEEN 0 AND 1000),
 status TEXT NOT NULL DEFAULT 'running' CHECK(status IN('running','cancelled')),
 created_by TEXT NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 cancelled_by TEXT,
 cancelled_at TIMESTAMPTZ);
CREATE INDEX gateway_eval_on_demand_runs_evaluator_idx ON gateway_eval_on_demand_runs(evaluator_id,created_at DESC);
ALTER TABLE gateway_eval_evaluator_versions DROP CONSTRAINT IF EXISTS gateway_eval_evaluator_versions_source_check;
ALTER TABLE gateway_eval_evaluator_versions ADD CONSTRAINT gateway_eval_evaluator_versions_source_check CHECK(source IN('save','restore','migration','recovered_from_run','rule_fold','yaml'));
INSERT INTO gateway_schema_migrations(version) VALUES(260)`)
	return err
}

// OnDemandRun is one explicit run of an evaluator version over chosen
// targets. Its progress is counted from its jobs.
type OnDemandRun struct {
	ID               string `json:"id"`
	EvaluatorID      string `json:"evaluator_id"`
	EvaluatorVersion int64  `json:"evaluator_version"`
	TeamID           string `json:"team_id"`
	// OrganizationID is where the run is recorded, as its jobs are.
	OrganizationID string     `json:"-"`
	Source         string     `json:"source"`
	Query          string     `json:"query,omitempty"`
	Targets        int        `json:"targets"`
	Queued         int        `json:"queued"`
	Status         string     `json:"status"`
	CreatedBy      string     `json:"created_by"`
	CreatedAt      time.Time  `json:"created_at"`
	CancelledBy    string     `json:"cancelled_by,omitempty"`
	CancelledAt    *time.Time `json:"cancelled_at,omitempty"`
	// Progress counts the run's jobs: pending, running, done, failed,
	// cancelled, and by outcome.
	Progress OnDemandProgress `json:"progress"`
}

// OnDemandProgress is how far a run got.
type OnDemandProgress struct {
	Pending   int64            `json:"pending"`
	Running   int64            `json:"running"`
	Done      int64            `json:"done"`
	Failed    int64            `json:"failed"`
	Cancelled int64            `json:"cancelled"`
	Outcomes  map[string]int64 `json:"outcomes"`
	// Finished is true once no job waits or runs.
	Finished bool `json:"finished"`
}

// ErrRunFinished: the run has no job left to cancel.
var ErrRunFinished = errors.New("the run has finished")

// CreateOnDemandRun records a run and queues its jobs in one transaction,
// with the evaluator's event and the audit row; Queued is set to how many
// jobs were queued.
func (s *Store) CreateOnDemandRun(ctx context.Context, run OnDemandRun, ev EvalEvaluator, jobs []EvaluatorJob, actor, requestID string) (OnDemandRun, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return run, err
	}
	defer tx.Rollback(ctx)
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_eval_on_demand_runs(id,evaluator_id,evaluator_version,team_id,organization_id,source,query,targets,queued,created_by) VALUES($1,$2,$3,$4,NULLIF($5,''),$6,NULLIF($7,''),$8,0,$9) RETURNING created_at,status`,
		run.ID, run.EvaluatorID, run.EvaluatorVersion, run.TeamID, run.OrganizationID, run.Source, run.Query, run.Targets, actor).Scan(&run.CreatedAt, &run.Status); err != nil {
		return run, duplicate(err)
	}
	run.CreatedBy = actor
	queued := int64(0)
	for start := 0; start < len(jobs); start += 500 {
		batch := jobs[start:min(start+500, len(jobs))]
		for i := range batch {
			batch[i].RunID, batch[i].Kind = run.ID, EvaluatorJobOnDemand
		}
		n, err := queueEvaluatorJobsTx(ctx, tx, batch)
		if err != nil {
			return run, err
		}
		queued += n
	}
	run.Queued = int(queued)
	if _, err = tx.Exec(ctx, `UPDATE gateway_eval_on_demand_runs SET queued=$2 WHERE id=$1`, run.ID, run.Queued); err != nil {
		return run, err
	}
	if err = evaluatorEvent(ctx, tx, ev, "run", actor, requestID, ev.Status, ev.Status, ev.PublishedVersion, ev.PublishedVersion, run.Source+" run "+run.ID+": "+itoa(run.Queued)+" targets"); err != nil {
		return run, err
	}
	if err = evalAudit(ctx, tx, "evaluator.run", ev.ID, actor, requestID); err != nil {
		return run, err
	}
	run.Progress = OnDemandProgress{Pending: queued, Outcomes: map[string]int64{}, Finished: queued == 0}
	return run, tx.Commit(ctx)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

const onDemandRunColumns = `r.id,r.evaluator_id,r.evaluator_version,r.team_id,r.source,COALESCE(r.query,''),r.targets,r.queued,r.status,r.created_by,r.created_at,COALESCE(r.cancelled_by,''),r.cancelled_at`

func scanOnDemandRun(row pgx.Row) (OnDemandRun, error) {
	var r OnDemandRun
	err := row.Scan(&r.ID, &r.EvaluatorID, &r.EvaluatorVersion, &r.TeamID, &r.Source, &r.Query, &r.Targets, &r.Queued, &r.Status, &r.CreatedBy, &r.CreatedAt, &r.CancelledBy, &r.CancelledAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrIdentityNotFound
	}
	return r, err
}

// OnDemandRuns lists an evaluator's runs, newest first, with their
// progress, in the reader's scope.
func (s *Store) OnDemandRuns(ctx context.Context, all bool, teams []string, evaluatorID string, limit int) ([]OnDemandRun, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+onDemandRunColumns+` FROM gateway_eval_on_demand_runs r WHERE r.evaluator_id=$1 AND `+evalTeamRows("r.")+` ORDER BY r.created_at DESC,r.id DESC LIMIT $4`, evaluatorID, all, teamsArg(teams), limit)
	if err != nil {
		return nil, err
	}
	out := []OnDemandRun{}
	for rows.Next() {
		r, err := scanOnDemandRun(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Progress, err = s.onDemandProgress(ctx, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// OnDemandRunOf reads one run of the evaluator in the reader's scope.
func (s *Store) OnDemandRunOf(ctx context.Context, all bool, teams []string, evaluatorID, id string) (OnDemandRun, error) {
	r, err := scanOnDemandRun(s.pool.QueryRow(ctx, `SELECT `+onDemandRunColumns+` FROM gateway_eval_on_demand_runs r WHERE r.evaluator_id=$1 AND `+evalTeamRows("r.")+` AND r.id=$4`, evaluatorID, all, teamsArg(teams), id))
	if err != nil {
		return r, err
	}
	r.Progress, err = s.onDemandProgress(ctx, r.ID)
	return r, err
}

func (s *Store) onDemandProgress(ctx context.Context, runID string) (OnDemandProgress, error) {
	p := OnDemandProgress{Outcomes: map[string]int64{}}
	rows, err := s.pool.Query(ctx, `SELECT status,COALESCE(outcome,''),count(*) FROM gateway_eval_jobs WHERE run_id=$1 GROUP BY 1,2`, runID)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var status, outcome string
		var n int64
		if err := rows.Scan(&status, &outcome, &n); err != nil {
			return p, err
		}
		switch {
		case status == "pending":
			p.Pending += n
		case status == "running":
			p.Running += n
		case outcome == "cancelled":
			p.Cancelled += n
		case status == "failed":
			p.Failed += n
		default:
			p.Done += n
		}
		if outcome != "" && outcome != "cancelled" {
			p.Outcomes[outcome] += n
		}
	}
	p.Finished = p.Pending == 0 && p.Running == 0
	return p, rows.Err()
}

// CancelOnDemandRun ends every job of the run that has not started (a
// running job finishes); the run is marked cancelled, with its event and
// audit row. It answers ErrRunFinished when nothing was waiting.
func (s *Store) CancelOnDemandRun(ctx context.Context, all bool, teams []string, ev EvalEvaluator, id, actor, requestID string) (OnDemandRun, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return OnDemandRun{}, err
	}
	defer tx.Rollback(ctx)
	run, err := scanOnDemandRun(tx.QueryRow(ctx, `SELECT `+onDemandRunColumns+` FROM gateway_eval_on_demand_runs r WHERE r.evaluator_id=$1 AND `+evalTeamRows("r.")+` AND r.id=$4 FOR UPDATE`, ev.ID, all, teamsArg(teams), id))
	if err != nil {
		return run, err
	}
	if run.Status == "cancelled" {
		return run, ErrRunFinished
	}
	tag, err := tx.Exec(ctx, `UPDATE gateway_eval_jobs SET status='done',outcome='cancelled',finished_at=now(),lease_owner=NULL,lease_until=NULL WHERE run_id=$1 AND status='pending'`, run.ID)
	if err != nil {
		return run, err
	}
	if tag.RowsAffected() == 0 {
		return run, ErrRunFinished
	}
	if err = tx.QueryRow(ctx, `UPDATE gateway_eval_on_demand_runs SET status='cancelled',cancelled_by=$2,cancelled_at=clock_timestamp() WHERE id=$1 RETURNING status,cancelled_by,cancelled_at`, run.ID, actor).Scan(&run.Status, &run.CancelledBy, &run.CancelledAt); err != nil {
		return run, err
	}
	if err = evaluatorEvent(ctx, tx, ev, "run_cancel", actor, requestID, ev.Status, ev.Status, ev.PublishedVersion, ev.PublishedVersion, "run "+run.ID+": "+itoa(int(tag.RowsAffected()))+" targets not started"); err != nil {
		return run, err
	}
	if err = evalAudit(ctx, tx, "evaluator.run_cancel", ev.ID, actor, requestID); err != nil {
		return run, err
	}
	if err = tx.Commit(ctx); err != nil {
		return run, err
	}
	run.Progress, err = s.onDemandProgress(ctx, run.ID)
	return run, err
}

// ApplyDeclaredEvaluator writes an evaluator the configuration file
// declares (evaluation.evaluators): a new version when its
// definition changed, published at once, with the declared status, and
// managed by the file (the console and the API cannot change it). An ID an
// evaluator of another team or of the console already holds is refused.
// changed reports whether anything was written.
func (s *Store) ApplyDeclaredEvaluator(ctx context.Context, e EvalEvaluator, specText, status string) (out EvalEvaluator, changed bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return e, false, err
	}
	defer tx.Rollback(ctx)
	cur, err := scanEvaluator(tx.QueryRow(ctx, `SELECT `+evaluatorColumns+` FROM gateway_eval_evaluators WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, e.ID))
	switch {
	case errors.Is(err, ErrIdentityNotFound):
	case err != nil:
		return e, false, err
	case cur.TeamID != e.TeamID || cur.ManagedBy != "yaml":
		return cur, false, ErrIdentityExists
	}
	same := err == nil && sameSpec(cur.Spec(), withLiveDefaults(e).Spec())
	if !same {
		if e, err = saveEvaluatorTx(ctx, tx, e, EvaluatorSave{UniqueName: true, SpecText: specText, Source: "yaml", Note: "declared in the configuration file"}, "configuration", ""); err != nil {
			return e, false, err
		}
		if _, err = tx.Exec(ctx, `UPDATE gateway_eval_evaluators SET managed_by='yaml' WHERE id=$1`, e.ID); err != nil {
			return e, false, err
		}
		if _, err = tx.Exec(ctx, `UPDATE gateway_eval_evaluator_versions SET published_at=now(),published_by='configuration' WHERE evaluator_id=$1 AND version=$2`, e.ID, e.Version); err != nil {
			return e, false, err
		}
	} else {
		e = cur
	}
	if same && cur.Status == status && cur.PublishedVersion != nil && *cur.PublishedVersion == cur.Version {
		return cur, false, tx.Commit(ctx)
	}
	reason := ""
	if status == EvaluatorPaused {
		reason = "paused in the configuration file"
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_eval_evaluators SET published_version=version,status=$2,paused_reason=NULLIF($3,''),updated_at=now(),updated_by='configuration' WHERE id=$1`, e.ID, status, reason); err != nil {
		return e, false, err
	}
	v := e.Version
	if err = evaluatorEvent(ctx, tx, e, "yaml_apply", "configuration", "", e.Status, status, e.PublishedVersion, &v, "declared in the configuration file"); err != nil {
		return e, false, err
	}
	if err = evalAudit(ctx, tx, "evaluator.yaml_apply", e.ID, "configuration", ""); err != nil {
		return e, false, err
	}
	e.Status, e.PublishedVersion, e.ManagedBy = status, &v, "yaml"
	return e, true, tx.Commit(ctx)
}

// sameSpec compares two specs as JSON values: the database answers JSON
// with its own spacing and key order.
func sameSpec(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

func withLiveDefaults(e EvalEvaluator) EvalEvaluator {
	liveDefaults(&e)
	return e
}

// RetireDeclaredEvaluators disables the evaluators the configuration file
// declared and no longer does; they stay managed by the file.
func (s *Store) RetireDeclaredEvaluators(ctx context.Context, keep []string) (int64, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_eval_evaluators SET status='disabled',paused_reason='removed from the configuration file',updated_at=now(),updated_by='configuration'
 WHERE managed_by='yaml' AND deleted_at IS NULL AND status<>'disabled' AND NOT (id=ANY($1::text[]))`, teamsArg(keep))
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
