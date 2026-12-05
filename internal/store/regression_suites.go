package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Regression suites (flag regression_suites, tenant). A suite is
// a team's dataset run against a target (an alias, optionally a prompt
// revision) with assertions: evaluators of the team and natural-language
// assertions judged by the suite's judge alias. Each item runs a number of
// trials; an item passes when at least pass_threshold trials pass every
// assertion that applies to it (the suite's and the item's own), and the
// suite passes when the share of passing items reaches min_pass_rate. A
// suite run is an ordinary experiment run that names the suite and keeps a
// snapshot of the suite as it ran.

// v286: the suites and the snapshot a suite run keeps.
func migrateRegressionSuites(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=286)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_eval_suites(
 id TEXT PRIMARY KEY CHECK(char_length(id)<=64),
 team_id TEXT NOT NULL,
 name TEXT NOT NULL CHECK(char_length(name) BETWEEN 1 AND 120),
 description TEXT CHECK(char_length(description)<=1000),
 dataset_id TEXT NOT NULL REFERENCES gateway_eval_datasets(id),
 model TEXT NOT NULL CHECK(char_length(model) BETWEEN 1 AND 256),
 prompt_id TEXT,
 prompt_revision INT,
 judge_model TEXT CHECK(char_length(judge_model)<=256),
 assertions JSONB NOT NULL CHECK(jsonb_typeof(assertions)='array' AND octet_length(assertions::text)<=65536),
 runs_per_item INT NOT NULL DEFAULT 1 CHECK(runs_per_item BETWEEN 1 AND 5),
 pass_threshold INT NOT NULL DEFAULT 1 CHECK(pass_threshold BETWEEN 1 AND runs_per_item),
 min_pass_rate DOUBLE PRECISION NOT NULL DEFAULT 1 CHECK(min_pass_rate BETWEEN 0 AND 1),
 version BIGINT NOT NULL DEFAULT 1,
 created_by TEXT NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 deleted_at TIMESTAMPTZ);
CREATE UNIQUE INDEX gateway_eval_suites_name_idx ON gateway_eval_suites(team_id,name) WHERE deleted_at IS NULL;
ALTER TABLE gateway_eval_runs ADD COLUMN suite_snapshot JSONB,
 ADD COLUMN caller_traceparent TEXT CHECK(char_length(caller_traceparent)<=55);
CREATE INDEX gateway_eval_runs_suite_idx ON gateway_eval_runs(suite_id,created_at DESC) WHERE suite_id IS NOT NULL;
INSERT INTO gateway_schema_migrations(version) VALUES(286)`)
	return e
}

// SuiteAssertion is one assertion of a suite or of an item: an evaluator
// of the team (passes when its result's assessment is pass) or a sentence
// the judge alias decides true or false.
type SuiteAssertion struct {
	Name        string `json:"name"`
	EvaluatorID string `json:"evaluator_id,omitempty"`
	Text        string `json:"text,omitempty"`
}

// EvalSuite is a regression suite.
type EvalSuite struct {
	ID             string           `json:"id"`
	TeamID         string           `json:"team_id"`
	Name           string           `json:"name"`
	Description    string           `json:"description,omitempty"`
	DatasetID      string           `json:"dataset_id"`
	Model          string           `json:"model"`
	PromptID       string           `json:"prompt_id,omitempty"`
	PromptRevision int              `json:"prompt_revision,omitempty"`
	JudgeModel     string           `json:"judge_model,omitempty"`
	Assertions     []SuiteAssertion `json:"assertions"`
	RunsPerItem    int              `json:"runs_per_item"`
	PassThreshold  int              `json:"pass_threshold"`
	MinPassRate    float64          `json:"min_pass_rate"`
	Version        int64            `json:"version"`
	CreatedBy      string           `json:"created_by"`
	CreatedAt      time.Time        `json:"created_at"`
	UpdatedAt      time.Time        `json:"updated_at"`
}

const suiteColumns = `id,team_id,name,COALESCE(description,''),dataset_id,model,COALESCE(prompt_id,''),COALESCE(prompt_revision,0),COALESCE(judge_model,''),assertions,runs_per_item,pass_threshold,min_pass_rate,version,created_by,created_at,updated_at`

func scanSuite(row pgx.Row) (EvalSuite, error) {
	var v EvalSuite
	var assertions []byte
	err := row.Scan(&v.ID, &v.TeamID, &v.Name, &v.Description, &v.DatasetID, &v.Model, &v.PromptID, &v.PromptRevision, &v.JudgeModel, &assertions, &v.RunsPerItem, &v.PassThreshold, &v.MinPassRate, &v.Version, &v.CreatedBy, &v.CreatedAt, &v.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrIdentityNotFound
	}
	if err == nil {
		err = json.Unmarshal(assertions, &v.Assertions)
	}
	return v, err
}

// CreateSuite stores a suite; audited.
func (s *Store) CreateSuite(ctx context.Context, v EvalSuite, actor, requestID string) (EvalSuite, error) {
	assertions, err := json.Marshal(v.Assertions)
	if err != nil {
		return v, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return v, err
	}
	defer tx.Rollback(ctx)
	out, err := scanSuite(tx.QueryRow(ctx, `INSERT INTO gateway_eval_suites(id,team_id,name,description,dataset_id,model,prompt_id,prompt_revision,judge_model,assertions,runs_per_item,pass_threshold,min_pass_rate,created_by)
VALUES($1,$2,$3,NULLIF($4,''),$5,$6,NULLIF($7,''),NULLIF($8,0),NULLIF($9,''),$10,$11,$12,$13,$14) RETURNING `+suiteColumns,
		v.ID, v.TeamID, v.Name, v.Description, v.DatasetID, v.Model, v.PromptID, v.PromptRevision, v.JudgeModel, assertions, v.RunsPerItem, v.PassThreshold, v.MinPassRate, v.CreatedBy))
	if err != nil {
		return v, duplicate(err)
	}
	if err = evalAudit(ctx, tx, "suite.create", out.ID, actor, requestID); err != nil {
		return v, err
	}
	return out, tx.Commit(ctx)
}

// UpdateSuite replaces what a suite runs and asserts (not its team or
// dataset) and bumps its version; audited.
func (s *Store) UpdateSuite(ctx context.Context, v EvalSuite, all bool, teams []string, actor, requestID string) (EvalSuite, error) {
	assertions, err := json.Marshal(v.Assertions)
	if err != nil {
		return v, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return v, err
	}
	defer tx.Rollback(ctx)
	out, err := scanSuite(tx.QueryRow(ctx, `UPDATE gateway_eval_suites SET name=$4,description=NULLIF($5,''),model=$6,prompt_id=NULLIF($7,''),prompt_revision=NULLIF($8,0),judge_model=NULLIF($9,''),assertions=$10,runs_per_item=$11,pass_threshold=$12,min_pass_rate=$13,version=version+1,updated_at=now()
WHERE id=$1 AND `+evalTeams+` AND deleted_at IS NULL RETURNING `+suiteColumns,
		v.ID, all, teamsArg(teams), v.Name, v.Description, v.Model, v.PromptID, v.PromptRevision, v.JudgeModel, assertions, v.RunsPerItem, v.PassThreshold, v.MinPassRate))
	if err != nil {
		return v, duplicate(err)
	}
	if err = evalAudit(ctx, tx, "suite.update", out.ID, actor, requestID); err != nil {
		return v, err
	}
	return out, tx.Commit(ctx)
}

// ListSuites lists the suites of the reader's teams.
func (s *Store) ListSuites(ctx context.Context, all bool, teams []string) ([]EvalSuite, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+suiteColumns+` FROM gateway_eval_suites WHERE $1::bool IS NOT NULL AND `+evalTeams+` AND deleted_at IS NULL ORDER BY lower(name),id LIMIT 500`, true, all, teamsArg(teams))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvalSuite{}
	for rows.Next() {
		v, err := scanSuite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// GetSuite reads a suite of the reader's teams.
func (s *Store) GetSuite(ctx context.Context, id string, all bool, teams []string) (EvalSuite, error) {
	return scanSuite(s.pool.QueryRow(ctx, `SELECT `+suiteColumns+` FROM gateway_eval_suites WHERE id=$1 AND `+evalTeams+` AND deleted_at IS NULL`, id, all, teamsArg(teams)))
}

// DeleteSuite removes a suite; its runs stay, with their snapshot.
func (s *Store) DeleteSuite(ctx context.Context, id string, all bool, teams []string, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE gateway_eval_suites SET deleted_at=now() WHERE id=$1 AND `+evalTeams+` AND deleted_at IS NULL`, id, all, teamsArg(teams))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIdentityNotFound
	}
	if err = evalAudit(ctx, tx, "suite.delete", id, actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RunSuiteSnapshot reads the suite snapshot of a run (nil for none).
func (s *Store) RunSuiteSnapshot(ctx context.Context, runID string) (json.RawMessage, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT suite_snapshot FROM gateway_eval_runs WHERE id=$1`, runID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrIdentityNotFound
	}
	return raw, err
}

// SuiteRuns lists a suite's runs in the reader's teams, newest first.
func (s *Store) SuiteRuns(ctx context.Context, suiteID string, all bool, teams []string, limit int) ([]EvalRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `SELECT `+runColumns+` FROM gateway_eval_runs r WHERE $1::bool IS NOT NULL AND `+evalTeamRows("r.")+` AND r.suite_id=$4 ORDER BY r.created_at DESC LIMIT $5`, true, all, teamsArg(teams), suiteID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvalRun{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
