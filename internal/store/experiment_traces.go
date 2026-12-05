package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

// Experiments as traces (flag
// experiment_traces, tenant). A traced run records, per item, the item's
// trace and request span and the version of the dataset item it ran; its
// judges are spans of that trace. A dataset write is one version of the
// dataset, with who made it, how and an optional note; versions are listed,
// compared and restored. A past run can be judged again by more
// evaluators (a run evaluation, leased like the run). Nothing here is
// written with the flag off: the columns stay NULL and the tables empty.

// v285: dataset item provenance, the item's trace on run items, the
// dataset's version notes, run evaluations and the run's traced mark and
// suite.
func migrateExperimentTraces(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=285)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_eval_dataset_items ADD COLUMN source TEXT CHECK(source IN('manual','csv','capture','span','restore')),
 ADD COLUMN source_trace_id TEXT CHECK(char_length(source_trace_id)=32),
 ADD COLUMN source_span_id TEXT CHECK(char_length(source_span_id)=16),
 ADD COLUMN created_by TEXT CHECK(char_length(created_by)<=256);
ALTER TABLE gateway_eval_run_items ADD COLUMN trace_id TEXT CHECK(char_length(trace_id)=32),
 ADD COLUMN span_id TEXT CHECK(char_length(span_id)=16),
 ADD COLUMN item_version TIMESTAMPTZ;
CREATE INDEX gateway_eval_run_items_trace_idx ON gateway_eval_run_items(trace_id) WHERE trace_id IS NOT NULL;
ALTER TABLE gateway_eval_runs ADD COLUMN traced BOOLEAN NOT NULL DEFAULT false,
 ADD COLUMN suite_id TEXT CHECK(char_length(suite_id)<=64);
CREATE INDEX gateway_eval_runs_dataset_idx ON gateway_eval_runs(dataset_id,created_at DESC);
CREATE TABLE gateway_eval_dataset_versions(
 dataset_id TEXT NOT NULL REFERENCES gateway_eval_datasets(id) ON DELETE CASCADE,
 version_at TIMESTAMPTZ NOT NULL,
 actor TEXT CHECK(char_length(actor)<=256),
 source TEXT CHECK(char_length(source)<=32),
 note TEXT CHECK(char_length(note)<=500),
 PRIMARY KEY(dataset_id,version_at));
CREATE TABLE gateway_eval_run_evaluations(
 id TEXT PRIMARY KEY,
 run_id TEXT NOT NULL REFERENCES gateway_eval_runs(id) ON DELETE CASCADE,
 team_id TEXT NOT NULL,
 organization_id TEXT CHECK(char_length(organization_id)<=256),
 evaluators JSONB NOT NULL,
 items TEXT[],
 status TEXT NOT NULL CHECK(status IN('queued','running','completed','failed','canceled')),
 total INT NOT NULL DEFAULT 0,
 done INT NOT NULL DEFAULT 0,
 failed INT NOT NULL DEFAULT 0,
 error TEXT,
 created_by TEXT NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 finished_at TIMESTAMPTZ,
 lease_owner TEXT,
 lease_until TIMESTAMPTZ);
CREATE INDEX gateway_eval_run_evaluations_run_idx ON gateway_eval_run_evaluations(run_id,created_at DESC);
CREATE INDEX gateway_eval_run_evaluations_open_idx ON gateway_eval_run_evaluations(created_at) WHERE status IN('queued','running');
INSERT INTO gateway_schema_migrations(version) VALUES(285)`)
	return e
}

// --- dataset versions ---

// DatasetVersion is one instant at which the dataset changed: the items it
// added, changed and removed, the number of items valid after it, and, for
// a write recorded with the flag, who made it, through what and its note.
// Number counts the versions from the oldest (1).
type DatasetVersion struct {
	Number  int       `json:"version"`
	At      time.Time `json:"at"`
	Added   int       `json:"added"`
	Changed int       `json:"changed"`
	Removed int       `json:"removed"`
	Items   int       `json:"items"`
	Actor   string    `json:"actor,omitempty"`
	Source  string    `json:"source,omitempty"`
	Note    string    `json:"note,omitempty"`
}

// MaxDatasetVersions bounds a version list (newest first).
const MaxDatasetVersions = 500

// DatasetVersions lists the dataset's versions, newest first, at most
// limit. Writes made before migration 285 opened one version per item
// they wrote (each row had its own instant), and an edit then is two
// versions, the old row's close (a removal) and the new row's open (an
// addition); later writes are one version each.
func (s *Store) DatasetVersions(ctx context.Context, datasetID string, limit int) ([]DatasetVersion, int, error) {
	if limit <= 0 || limit > MaxDatasetVersions {
		limit = MaxDatasetVersions
	}
	// One pass over the item rows: each row opens at valid_from and closes
	// at valid_to; per instant and item, an open with a close is a change,
	// an open alone an addition, a close alone a removal; the items valid
	// after a version are the running sum of additions minus removals.
	rows, err := s.pool.Query(ctx, `WITH ev AS (
 SELECT id,valid_from AS at,true AS o,false AS c FROM gateway_eval_dataset_items WHERE dataset_id=$1
 UNION ALL SELECT id,valid_to,false,true FROM gateway_eval_dataset_items WHERE dataset_id=$1 AND valid_to IS NOT NULL
), per AS (SELECT at,id,bool_or(o) AS o,bool_or(c) AS c FROM ev GROUP BY at,id
), v AS (SELECT at,count(*) FILTER (WHERE o AND NOT c) AS added,count(*) FILTER (WHERE o AND c) AS changed,count(*) FILTER (WHERE c AND NOT o) AS removed FROM per GROUP BY at
), n AS (SELECT at,added,changed,removed,row_number() OVER (ORDER BY at) AS number,count(*) OVER () AS total,sum(added-removed) OVER (ORDER BY at) AS items FROM v)
SELECT n.number,n.total,n.at,n.added,n.changed,n.removed,n.items::bigint,COALESCE(d.actor,''),COALESCE(d.source,''),COALESCE(d.note,'')
FROM n LEFT JOIN gateway_eval_dataset_versions d ON d.dataset_id=$1 AND d.version_at=n.at
ORDER BY n.at DESC LIMIT $2`, datasetID, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out, total := []DatasetVersion{}, 0
	for rows.Next() {
		var v DatasetVersion
		if err := rows.Scan(&v.Number, &total, &v.At, &v.Added, &v.Changed, &v.Removed, &v.Items, &v.Actor, &v.Source, &v.Note); err != nil {
			return nil, 0, err
		}
		out = append(out, v)
	}
	return out, total, rows.Err()
}

// SetDatasetVersionNote names a version (a tag such as golden-2026-11, or
// what changed); an empty note removes it. The instant must be one of the
// dataset's versions.
func (s *Store) SetDatasetVersionNote(ctx context.Context, datasetID string, at time.Time, note, actor string) error {
	var known bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_eval_dataset_items WHERE dataset_id=$1 AND (valid_from=$2 OR valid_to=$2))`, datasetID, at).Scan(&known); err != nil {
		return err
	}
	if !known {
		return ErrIdentityNotFound
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_eval_dataset_versions(dataset_id,version_at,actor,source,note) VALUES($1,$2,NULLIF($4,''),NULL,NULLIF($3,''))
ON CONFLICT(dataset_id,version_at) DO UPDATE SET note=NULLIF(EXCLUDED.note,'')`, datasetID, at, note, actor)
	return err
}

// DatasetItemChange is one item's difference between two versions: added,
// removed or changed, with the fields that differ and both values.
type DatasetItemChange struct {
	ItemID string           `json:"item_id"`
	Change string           `json:"change"`
	Fields []string         `json:"fields,omitempty"`
	Before *EvalDatasetItem `json:"before,omitempty"`
	After  *EvalDatasetItem `json:"after,omitempty"`
}

// DatasetDiff compares the items valid at from and at to (to after from).
// Values are compared as the database normalises JSON, so key order and
// spacing are not changes.
func (s *Store) DatasetDiff(ctx context.Context, datasetID string, from, to time.Time) ([]DatasetItemChange, error) {
	before, err := s.DatasetItems(ctx, datasetID, from)
	if err != nil {
		return nil, err
	}
	after, err := s.DatasetItems(ctx, datasetID, to)
	if err != nil {
		return nil, err
	}
	old := map[string]EvalDatasetItem{}
	for _, it := range before {
		old[it.ID] = it
	}
	out := []DatasetItemChange{}
	seen := map[string]bool{}
	for _, it := range after {
		seen[it.ID] = true
		was, ok := old[it.ID]
		next := it
		if !ok {
			out = append(out, DatasetItemChange{ItemID: it.ID, Change: "added", After: &next})
			continue
		}
		var fields []string
		for _, f := range []struct {
			name string
			a, b json.RawMessage
		}{{"input", was.Input, it.Input}, {"expected_output", was.ExpectedOutput, it.ExpectedOutput}, {"metadata", was.Metadata, it.Metadata}} {
			if !sameJSON(f.a, f.b) {
				fields = append(fields, f.name)
			}
		}
		if len(fields) > 0 {
			prev := was
			out = append(out, DatasetItemChange{ItemID: it.ID, Change: "changed", Fields: fields, Before: &prev, After: &next})
		}
	}
	for _, it := range before {
		if !seen[it.ID] {
			prev := it
			out = append(out, DatasetItemChange{ItemID: it.ID, Change: "removed", Before: &prev})
		}
	}
	return out, nil
}

func sameJSON(a, b json.RawMessage) bool {
	empty := func(r json.RawMessage) bool { return len(r) == 0 || string(r) == "null" }
	if empty(a) || empty(b) {
		return empty(a) == empty(b)
	}
	return string(a) == string(b)
}

// DatasetItemHistory lists every version of one item, newest first.
func (s *Store) DatasetItemHistory(ctx context.Context, datasetID, itemID string) ([]EvalDatasetItem, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+datasetItemColumns+` FROM gateway_eval_dataset_items WHERE dataset_id=$1 AND id=$2 ORDER BY valid_from DESC LIMIT 500`, datasetID, itemID)
	if err != nil {
		return nil, err
	}
	return scanDatasetItems(rows, true)
}

// DatasetStat is what the datasets list adds with the flag: the number of
// versions, and the experiments that ran the dataset in the reader's
// teams with the newest of them.
type DatasetStat struct {
	Versions    int        `json:"versions"`
	Experiments int        `json:"experiments"`
	LastRunID   string     `json:"last_run_id,omitempty"`
	LastRunName string     `json:"last_run_name,omitempty"`
	LastRunAt   *time.Time `json:"last_run_at,omitempty"`
}

// DatasetStats reads the stats of datasets the caller already authorized;
// runs are counted only within the reader's teams and their current
// organizations (all for a global reader).
func (s *Store) DatasetStats(ctx context.Context, ids []string, all bool, teams []string) (map[string]DatasetStat, error) {
	out := map[string]DatasetStat{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT d.id,
 (SELECT count(DISTINCT at) FROM (SELECT valid_from AS at FROM gateway_eval_dataset_items i WHERE i.dataset_id=d.id UNION ALL SELECT valid_to FROM gateway_eval_dataset_items i WHERE i.dataset_id=d.id AND valid_to IS NOT NULL) t),
 (SELECT count(*) FROM gateway_eval_runs r WHERE r.dataset_id=d.id AND `+evalTeamRows("r.")+`),
 lr.id,lr.name,lr.created_at
FROM gateway_eval_datasets d
LEFT JOIN LATERAL (SELECT r.id,r.name,r.created_at FROM gateway_eval_runs r WHERE r.dataset_id=d.id AND `+evalTeamRows("r.")+` ORDER BY r.created_at DESC LIMIT 1) lr ON true
WHERE d.id=ANY($1)`, ids, all, teamsArg(teams))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var st DatasetStat
		var lastID, lastName *string
		if err := rows.Scan(&id, &st.Versions, &st.Experiments, &lastID, &lastName, &st.LastRunAt); err != nil {
			return nil, err
		}
		if lastID != nil {
			st.LastRunID, st.LastRunName = *lastID, *lastName
		}
		out[id] = st
	}
	return out, rows.Err()
}

// ItemRun is a run that ran one dataset item: its outcome and trace.
type ItemRun struct {
	RunID       string     `json:"run_id"`
	RunName     string     `json:"run_name"`
	Status      string     `json:"status"`
	ItemStatus  string     `json:"item_status"`
	TraceID     string     `json:"trace_id,omitempty"`
	RequestID   string     `json:"request_id,omitempty"`
	ItemVersion *time.Time `json:"item_version,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
}

// RunsOfItem lists, newest first, the runs of the reader's teams that ran
// an item of the dataset (trials of a suite run count as the item).
func (s *Store) RunsOfItem(ctx context.Context, datasetID, itemID string, all bool, teams []string) ([]ItemRun, error) {
	rows, err := s.pool.Query(ctx, `SELECT r.id,r.name,r.status,i.status,COALESCE(i.trace_id,''),COALESCE(i.request_id,''),i.item_version,r.created_at
FROM gateway_eval_runs r JOIN gateway_eval_run_items i ON i.run_id=r.id
WHERE $1::bool IS NOT NULL AND `+evalTeamRows("r.")+` AND r.dataset_id=$4 AND (i.item_id=$5 OR starts_with(i.item_id,$5||':t'))
ORDER BY r.created_at DESC,i.item_id LIMIT 200`, true, all, teamsArg(teams), datasetID, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ItemRun{}
	for rows.Next() {
		var v ItemRun
		if err := rows.Scan(&v.RunID, &v.RunName, &v.Status, &v.ItemStatus, &v.TraceID, &v.RequestID, &v.ItemVersion, &v.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ExperimentOfTrace names the run item a trace is, for a trace read: the
// join key between an item's trace and its dataset item.
type ExperimentOfTrace struct {
	RunID       string          `json:"run_id"`
	RunName     string          `json:"run_name"`
	TeamID      string          `json:"team_id"`
	DatasetID   string          `json:"dataset_id"`
	DatasetAsOf time.Time       `json:"dataset_as_of"`
	ItemID      string          `json:"item_id"`
	ItemVersion *time.Time      `json:"item_version,omitempty"`
	Expected    json.RawMessage `json:"expected_output,omitempty"`
	SuiteID     string          `json:"suite_id,omitempty"`
}

// ExperimentOfTrace finds the run item of a trace in the reader's teams.
func (s *Store) ExperimentOfTrace(ctx context.Context, traceID string, all bool, teams []string) (ExperimentOfTrace, error) {
	var v ExperimentOfTrace
	var exp []byte
	err := s.pool.QueryRow(ctx, `SELECT r.id,r.name,r.team_id,r.dataset_id,r.dataset_as_of,i.item_id,i.item_version,i.expected_output,COALESCE(r.suite_id,'')
FROM gateway_eval_run_items i JOIN gateway_eval_runs r ON r.id=i.run_id
WHERE $1::bool IS NOT NULL AND `+evalTeamRows("r.")+` AND i.trace_id=$4 ORDER BY r.created_at,r.id,i.item_id LIMIT 1`, true, all, teamsArg(teams), traceID).Scan(&v.RunID, &v.RunName, &v.TeamID, &v.DatasetID, &v.DatasetAsOf, &v.ItemID, &v.ItemVersion, &exp, &v.SuiteID)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrIdentityNotFound
	}
	v.Expected = exp
	return v, err
}

// RunTraceIDs lists the traces of a run's items (at most 2000).
func (s *Store) RunTraceIDs(ctx context.Context, runID string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT trace_id FROM gateway_eval_run_items WHERE run_id=$1 AND trace_id IS NOT NULL ORDER BY item_id LIMIT 2000`, runID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// --- experiments by alias ---

// AliasExperiment is a run whose model call or one of whose judges uses an
// alias.
type AliasExperiment struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	TeamID    string    `json:"team_id"`
	DatasetID string    `json:"dataset_id"`
	Status    string    `json:"status"`
	Uses      []string  `json:"uses"`
	CreatedAt time.Time `json:"created_at"`
}

// ExperimentsByAlias lists, newest first, the runs of the reader's teams
// whose target or a judge in their evaluator snapshot is the alias; at
// most limit+1 rows so the caller can tell a truncated list.
func (s *Store) ExperimentsByAlias(ctx context.Context, all bool, teams []string, alias string, limit int) ([]AliasExperiment, error) {
	rows, err := s.pool.Query(ctx, `SELECT r.id,r.name,r.team_id,r.dataset_id,r.status,r.model=$4,
 EXISTS(SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.evaluators)='array' THEN r.evaluators ELSE '[]'::jsonb END) e WHERE e->>'judge_model'=$4),r.created_at
FROM gateway_eval_runs r WHERE $1::bool IS NOT NULL AND `+evalTeamRows("r.")+` AND (r.model=$4 OR r.evaluators @> jsonb_build_array(jsonb_build_object('judge_model',$4::text)))
ORDER BY r.created_at DESC,r.id LIMIT $5`, true, all, teamsArg(teams), alias, limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AliasExperiment{}
	for rows.Next() {
		var e AliasExperiment
		var target, judge bool
		if err := rows.Scan(&e.ID, &e.Name, &e.TeamID, &e.DatasetID, &e.Status, &target, &judge, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.Uses = []string{}
		if target {
			e.Uses = append(e.Uses, "target")
		}
		if judge {
			e.Uses = append(e.Uses, "judge")
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// --- run evaluations (re-run evaluators on a past run) ---

// RunEvaluation judges the completed items of a past run (or the chosen
// ones) with evaluators, under a lease as the run itself. Its results are
// the run's results: the same deterministic ID per run, item and
// evaluator, so a run evaluation replaces the earlier result of the same
// evaluator instead of adding one.
type RunEvaluation struct {
	ID             string          `json:"id"`
	RunID          string          `json:"run_id"`
	TeamID         string          `json:"team_id"`
	OrganizationID string          `json:"-"`
	Evaluators     json.RawMessage `json:"evaluators"`
	Items          []string        `json:"items,omitempty"`
	Status         string          `json:"status"`
	Total          int             `json:"total"`
	Done           int             `json:"done"`
	Failed         int             `json:"failed"`
	Error          string          `json:"error,omitempty"`
	CreatedBy      string          `json:"created_by"`
	CreatedAt      time.Time       `json:"created_at"`
	FinishedAt     *time.Time      `json:"finished_at,omitempty"`
}

var evalRerunWork = leasedWork{table: "gateway_eval_run_evaluations", open: `status IN('queued','running')`}

// CreateRunEvaluation stores a queued run evaluation; audited.
func (s *Store) CreateRunEvaluation(ctx context.Context, e RunEvaluation, actor, requestID string) (RunEvaluation, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return e, err
	}
	defer tx.Rollback(ctx)
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_eval_run_evaluations(id,run_id,team_id,organization_id,evaluators,items,status,total,created_by) VALUES($1,$2,$3,NULLIF($4,''),$5,$6,'queued',$7,$8) RETURNING created_at`, e.ID, e.RunID, e.TeamID, e.OrganizationID, []byte(e.Evaluators), e.Items, e.Total, e.CreatedBy).Scan(&e.CreatedAt); err != nil {
		return e, err
	}
	if err = evalAudit(ctx, tx, "run.evaluate", e.RunID, actor, requestID); err != nil {
		return e, err
	}
	e.Status = "queued"
	return e, tx.Commit(ctx)
}

const runEvaluationColumns = `e.id,e.run_id,e.team_id,COALESCE(e.organization_id,''),e.evaluators,COALESCE(e.items,'{}'),e.status,e.total,e.done,e.failed,COALESCE(e.error,''),e.created_by,e.created_at,e.finished_at`

func scanRunEvaluation(row pgx.Row) (RunEvaluation, error) {
	var e RunEvaluation
	var evaluators []byte
	err := row.Scan(&e.ID, &e.RunID, &e.TeamID, &e.OrganizationID, &evaluators, &e.Items, &e.Status, &e.Total, &e.Done, &e.Failed, &e.Error, &e.CreatedBy, &e.CreatedAt, &e.FinishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return e, ErrIdentityNotFound
	}
	e.Evaluators = evaluators
	return e, err
}

// GetRunEvaluation reads one run evaluation in the reader's teams.
func (s *Store) GetRunEvaluation(ctx context.Context, id string, all bool, teams []string) (RunEvaluation, error) {
	return scanRunEvaluation(s.pool.QueryRow(ctx, `SELECT `+runEvaluationColumns+` FROM gateway_eval_run_evaluations e WHERE e.id=$1 AND `+evalTeamRows("e."), id, all, teamsArg(teams)))
}

// RunEvaluations lists a run's evaluations, newest first (50).
func (s *Store) RunEvaluations(ctx context.Context, runID string, all bool, teams []string) ([]RunEvaluation, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+runEvaluationColumns+` FROM gateway_eval_run_evaluations e WHERE e.run_id=$4 AND $1::bool IS NOT NULL AND `+evalTeamRows("e.")+` ORDER BY e.created_at DESC LIMIT 50`, true, all, teamsArg(teams), runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RunEvaluation{}
	for rows.Next() {
		e, err := scanRunEvaluation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// SetRunEvaluationStatus moves an open run evaluation to status.
func (s *Store) SetRunEvaluationStatus(ctx context.Context, id, status, errText string) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_eval_run_evaluations SET status=$2,error=NULLIF($3,''),finished_at=CASE WHEN $2 IN('completed','failed','canceled') THEN now() ELSE finished_at END WHERE id=$1 AND status NOT IN('completed','failed','canceled')`, id, status, errText)
	return err
}

// ResetRunEvaluationProgress zeroes the progress of a run evaluation that
// (re)starts: its worker counts every chosen item again, the ones judged
// before the restart as done without judging them twice.
func (s *Store) ResetRunEvaluationProgress(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_eval_run_evaluations SET done=0,failed=0 WHERE id=$1`, id)
	return err
}

// CountRunEvaluationItem counts one judged item of a run evaluation.
func (s *Store) CountRunEvaluationItem(ctx context.Context, id string, failed bool) error {
	column := "done"
	if failed {
		column = "failed"
	}
	_, err := s.pool.Exec(ctx, `UPDATE gateway_eval_run_evaluations SET `+column+`=`+column+`+1 WHERE id=$1`, id)
	return err
}

// MergeRunEvaluators adds evaluator snapshots to a run's evaluators (a
// snapshot of the same evaluator ID is replaced), so the run lists every
// evaluator its results came from.
func (s *Store) MergeRunEvaluators(ctx context.Context, runID string, snapshots []json.RawMessage) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var raw []byte
	if err = tx.QueryRow(ctx, `SELECT evaluators FROM gateway_eval_runs WHERE id=$1 FOR UPDATE`, runID).Scan(&raw); err != nil {
		return err
	}
	var have []json.RawMessage
	_ = json.Unmarshal(raw, &have)
	idOf := func(r json.RawMessage) string {
		var v struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(r, &v)
		return v.ID
	}
	for _, snap := range snapshots {
		replaced := false
		for i := range have {
			if idOf(have[i]) == idOf(snap) {
				have[i], replaced = snap, true
			}
		}
		if !replaced {
			have = append(have, snap)
		}
	}
	merged, err := json.Marshal(have)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_eval_runs SET evaluators=$2 WHERE id=$1`, runID, merged); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) ClaimRunEvaluations(ctx context.Context, owner string, ttl time.Duration, limit int) ([]string, error) {
	return s.claimMany(ctx, evalRerunWork, owner, ttl, limit)
}

func (s *Store) ClaimRunEvaluation(ctx context.Context, id, owner string, ttl time.Duration) (bool, error) {
	return s.claimOne(ctx, evalRerunWork, id, owner, ttl)
}

func (s *Store) RenewRunEvaluationLease(ctx context.Context, id, owner string, ttl time.Duration) (bool, error) {
	return s.renew(ctx, evalRerunWork, id, owner, ttl)
}

func (s *Store) ReleaseRunEvaluationLease(ctx context.Context, id, owner string) error {
	return s.release(ctx, evalRerunWork, id, owner)
}

// --- experiment finished ---

// ExperimentFinishedEvent is the alert event of a finished run.
const ExperimentFinishedEvent = config.ExperimentFinishedEvent

// RecordExperimentFinished stores the experiment_finished event of a run
// once: the dedupe key is the run, so a resumed or replayed finish records
// nothing new. It reports whether this call stored it.
func (s *Store) RecordExperimentFinished(ctx context.Context, runID string, detail map[string]string) (string, bool, error) {
	raw, err := json.Marshal(detail)
	if err != nil {
		return "", false, err
	}
	var id string
	err = s.pool.QueryRow(ctx, `INSERT INTO gateway_alert_events(event,subject,detail,dedupe_key) VALUES($1,$2,$3,$4) ON CONFLICT(dedupe_key) DO NOTHING RETURNING id`, ExperimentFinishedEvent, runID, raw, ExperimentFinishedEvent+":"+runID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}

// DatasetVersionNumber is the number of the dataset version valid at an
// instant (1 for the oldest), 0 when the dataset had no item then.
func (s *Store) DatasetVersionNumber(ctx context.Context, datasetID string, at time.Time) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM (SELECT valid_from AS at FROM gateway_eval_dataset_items WHERE dataset_id=$1 UNION SELECT valid_to FROM gateway_eval_dataset_items WHERE dataset_id=$1 AND valid_to IS NOT NULL) t WHERE at<=$2`, datasetID, at).Scan(&n)
	return n, err
}
