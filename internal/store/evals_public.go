package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Public datasets and experiments API: reads of one team's
// datasets and runs for a key, and runs whose items a client links from
// outside the gateway runner.

var (
	// ErrEvalAmbiguous means a run name matches more than one run of the
	// dataset (console runs do not have unique names); the caller uses the ID.
	ErrEvalAmbiguous = errors.New("evaluation object name is ambiguous")
	// ErrEvalFull means a run reached its item limit.
	ErrEvalFull = errors.New("evaluation run is full")
)

// v69. Runs record where they come from: the gateway runner ("gateway") or
// a client of the public API ("api"). API run names are unique per dataset,
// so a client can address and reuse a run by name; console
// runs keep non-unique names, which existing rows already use.
func migrateEvalsPublicAPI(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=69)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_eval_runs ADD COLUMN origin TEXT NOT NULL DEFAULT 'gateway' CHECK(origin IN('gateway','api')),ADD COLUMN description TEXT CHECK(description IS NULL OR char_length(description)<=1000),ADD COLUMN metadata JSONB;
CREATE UNIQUE INDEX gateway_eval_runs_api_name_idx ON gateway_eval_runs(dataset_id,name) WHERE origin='api';
INSERT INTO gateway_schema_migrations(version) VALUES(69)`)
	return e
}

// v70. An evaluator maps prompt variables to sources, and a run
// item keeps the dataset item's metadata so a judge can read it.
func migrateJudgeVariables(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=70)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_eval_evaluators ADD COLUMN variables JSONB;
ALTER TABLE gateway_eval_run_items ADD COLUMN metadata JSONB;
INSERT INTO gateway_schema_migrations(version) VALUES(70)`)
	return e
}

// DatabaseNow is the database clock: reads "as of now" use it, never the
// gateway clock.
func (s *Store) DatabaseNow(ctx context.Context) (time.Time, error) {
	var now time.Time
	err := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now)
	return now, err
}

// DatasetByName finds a live dataset of one team by its name.
func (s *Store) DatasetByName(ctx context.Context, team, name string) (EvalDataset, error) {
	return scanDataset(s.pool.QueryRow(ctx, `SELECT `+datasetColumns+` FROM gateway_eval_datasets d WHERE d.team_id=$1 AND d.name=$2 AND d.deleted_at IS NULL`, team, name))
}

// DatasetsPage lists the live datasets of one team, newest first.
func (s *Store) DatasetsPage(ctx context.Context, team string, limit, offset int) ([]EvalDataset, int, error) {
	var total int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_eval_datasets WHERE team_id=$1 AND deleted_at IS NULL`, team).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+datasetColumns+` FROM gateway_eval_datasets d WHERE d.team_id=$1 AND d.deleted_at IS NULL ORDER BY lower(d.name),d.id LIMIT $2 OFFSET $3`, team, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []EvalDataset{}
	for rows.Next() {
		d, err := scanDataset(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, d)
	}
	return out, total, rows.Err()
}

const itemAt = `dataset_id=$1 AND valid_from<=$2 AND (valid_to IS NULL OR valid_to>$2)`

// DatasetItemsPage reads one page of the items valid at asOf, by ID: with a
// fixed instant the set never changes, so pages never skip or repeat.
func (s *Store) DatasetItemsPage(ctx context.Context, datasetID string, asOf time.Time, limit, offset int) ([]EvalDatasetItem, int, error) {
	var total int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_eval_dataset_items WHERE `+itemAt, datasetID, asOf).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.pool.Query(ctx, `SELECT id,dataset_id,input,expected_output,metadata,valid_from FROM gateway_eval_dataset_items WHERE `+itemAt+` ORDER BY id LIMIT $3 OFFSET $4`, datasetID, asOf, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []EvalDatasetItem{}
	for rows.Next() {
		var it EvalDatasetItem
		var in, exp, meta []byte
		if err := rows.Scan(&it.ID, &it.DatasetID, &in, &exp, &meta, &it.ValidFrom); err != nil {
			return nil, 0, err
		}
		it.Input, it.ExpectedOutput, it.Metadata = in, exp, meta
		out = append(out, it)
	}
	return out, total, rows.Err()
}

// DatasetItemAt reads the version of one item valid at asOf.
func (s *Store) DatasetItemAt(ctx context.Context, datasetID, itemID string, asOf time.Time) (EvalDatasetItem, error) {
	it := EvalDatasetItem{ID: itemID, DatasetID: datasetID}
	var in, exp []byte
	err := s.pool.QueryRow(ctx, `SELECT input,expected_output,valid_from FROM gateway_eval_dataset_items WHERE `+itemAt+` AND id=$3`, datasetID, asOf, itemID).Scan(&in, &exp, &it.ValidFrom)
	if errors.Is(err, pgx.ErrNoRows) {
		return it, ErrIdentityNotFound
	}
	it.Input, it.ExpectedOutput = in, exp
	return it, err
}

// RunsPage lists the runs of one dataset, from both origins. A run always
// belongs to the team of its dataset, so the caller resolves the dataset
// within the key's team and that is the team boundary. Of those runs, the
// ones recorded in the team's current organization: the same count and
// page, so the total never covers a run the page would not show.
func (s *Store) RunsPage(ctx context.Context, datasetID string, limit, offset int) ([]EvalRun, int, error) {
	var total int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_eval_runs r WHERE r.dataset_id=$1 AND `+inOrganizationOf("r.organization_id", "r.team_id"), datasetID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+runColumns+` FROM gateway_eval_runs r WHERE r.dataset_id=$1 AND `+inOrganizationOf("r.organization_id", "r.team_id")+` ORDER BY r.created_at DESC,r.id LIMIT $2 OFFSET $3`, datasetID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []EvalRun{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// RunByRef finds a run of a team's dataset by ID or, failing that, by a
// name only one of its runs has.
func (s *Store) RunByRef(ctx context.Context, team, datasetID, ref string) (EvalRun, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+runColumns+` FROM gateway_eval_runs r WHERE r.team_id=$1`+inCurrentOrganization("r.organization_id")+` AND r.dataset_id=$2 AND (r.id=$3 OR r.name=$3) ORDER BY (r.id=$3) DESC,r.created_at DESC LIMIT 2`, team, datasetID, ref)
	if err != nil {
		return EvalRun{}, err
	}
	defer rows.Close()
	found := []EvalRun{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return EvalRun{}, err
		}
		found = append(found, r)
	}
	if err := rows.Err(); err != nil {
		return EvalRun{}, err
	}
	switch {
	case len(found) == 0:
		return EvalRun{}, ErrIdentityNotFound
	case found[0].ID == ref || len(found) == 1:
		return found[0], nil
	default:
		return EvalRun{}, ErrEvalAmbiguous
	}
}

// CreateAPIRun opens a run whose items a client links. The dataset instant
// comes from the database clock. A name already used by an API run of the
// dataset is a conflict, or, with reuse, that run.
func (s *Store) CreateAPIRun(ctx context.Context, r EvalRun, reuse bool, requestID string) (EvalRun, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return r, false, err
	}
	defer tx.Rollback(ctx)
	var id string
	err = tx.QueryRow(ctx, `INSERT INTO gateway_eval_runs(id,team_id,name,dataset_id,dataset_as_of,model,evaluators,status,total,created_by,origin,description,metadata,organization_id) VALUES($1,$2,$3,$4,clock_timestamp(),$5,'[]','completed',0,$6,'api',NULLIF($7,''),$8,NULLIF($9,''))
ON CONFLICT(dataset_id,name) WHERE origin='api' DO NOTHING RETURNING id`, r.ID, r.TeamID, r.Name, r.DatasetID, r.Model, r.CreatedBy, r.Description, nullJSON(r.Metadata), r.OrganizationID).Scan(&id)
	created := err == nil
	switch {
	case errors.Is(err, pgx.ErrNoRows) && !reuse:
		return r, false, ErrIdentityExists
	case errors.Is(err, pgx.ErrNoRows):
		existing, err := scanRun(tx.QueryRow(ctx, `SELECT `+runColumns+` FROM gateway_eval_runs r WHERE r.dataset_id=$1 AND r.name=$2 AND r.origin='api' AND r.team_id=$3 AND `+inOrganizationOf("r.organization_id", "$3"), r.DatasetID, r.Name, r.TeamID))
		if errors.Is(err, ErrIdentityNotFound) {
			// The name is held by a run the team recorded under its
			// former organization: not one it may add to, and still a
			// name the dataset has used.
			return r, false, ErrIdentityExists
		}
		return existing, false, err
	case err != nil:
		return r, false, err
	}
	if err = evalAudit(ctx, tx, "run.create", id, r.CreatedBy, requestID); err != nil {
		return r, false, err
	}
	out, err := scanRun(tx.QueryRow(ctx, `SELECT `+runColumns+` FROM gateway_eval_runs r WHERE r.id=$1`, id))
	if err != nil {
		return r, false, err
	}
	return out, created, tx.Commit(ctx)
}

// LinkRunItem records the result of one item in an API run. Linking the same
// item again replaces its result (idempotent replays, corrected outputs);
// the run counters are recounted in the same transaction.
func (s *Store) LinkRunItem(ctx context.Context, it EvalRunItem, maxItems int) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	// The run row lock serializes concurrent links, so the limit holds.
	var total int
	var exists bool
	if err = tx.QueryRow(ctx, `SELECT total,EXISTS(SELECT 1 FROM gateway_eval_run_items WHERE run_id=$1 AND item_id=$2) FROM gateway_eval_runs WHERE id=$1 FOR UPDATE`, it.RunID, it.ItemID).Scan(&total, &exists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, ErrIdentityNotFound
		}
		return false, err
	}
	if !exists && total >= maxItems {
		return false, ErrEvalFull
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_eval_run_items(run_id,item_id,status,input,expected_output,output,error,latency_ms,input_tokens,output_tokens,request_id) VALUES($1,$2,$3,$4,$5,NULLIF($6,''),NULLIF($7,''),$8,$9,$10,NULLIF($11,''))
ON CONFLICT(run_id,item_id) DO UPDATE SET status=EXCLUDED.status,input=EXCLUDED.input,expected_output=EXCLUDED.expected_output,output=EXCLUDED.output,error=EXCLUDED.error,latency_ms=EXCLUDED.latency_ms,input_tokens=EXCLUDED.input_tokens,output_tokens=EXCLUDED.output_tokens,request_id=EXCLUDED.request_id`,
		it.RunID, it.ItemID, it.Status, []byte(it.Input), nullJSON(it.Expected), it.Output, it.Error, it.LatencyMS, it.InputTokens, it.OutputTokens, it.RequestID); err != nil {
		return false, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_eval_runs r SET total=c.total,done=c.done,failed=c.failed FROM (SELECT count(*) AS total,count(*) FILTER (WHERE status='completed') AS done,count(*) FILTER (WHERE status='failed') AS failed FROM gateway_eval_run_items WHERE run_id=$1) c WHERE r.id=$1`, it.RunID); err != nil {
		return false, err
	}
	return !exists, tx.Commit(ctx)
}

// LedgerRequest is what the usage ledger knows of one request.
type LedgerRequest struct {
	Team         string
	Status       int
	DurationMS   int64
	InputTokens  int64
	OutputTokens int64
}

// RequestLedger reads the latest ledger row of a request.
func (s *Store) RequestLedger(ctx context.Context, requestID string) (LedgerRequest, error) {
	var l LedgerRequest
	err := s.pool.QueryRow(ctx, `SELECT team,status,duration_ms,COALESCE(input_tokens,0),COALESCE(output_tokens,0) FROM gateway_usage_events WHERE request_id=$1 ORDER BY id DESC LIMIT 1`, requestID).Scan(&l.Team, &l.Status, &l.DurationMS, &l.InputTokens, &l.OutputTokens)
	if errors.Is(err, pgx.ErrNoRows) {
		return l, ErrIdentityNotFound
	}
	return l, err
}
