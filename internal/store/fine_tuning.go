package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Fine-tuning jobs. The job runs at the provider; this table is
// the ownership record that makes a provider job visible to one team, pins
// the connection it was created on and keeps the last object the provider
// returned, so the console and the list never ask the provider for jobs a
// team does not own.

type FineTuningJob struct {
	ID                string          `json:"id"`
	TeamID            string          `json:"team_id"`
	KeyID             string          `json:"key_id"`
	ProviderID        string          `json:"provider_id"`
	Model             string          `json:"model"`
	UpstreamModel     string          `json:"upstream_model"`
	TrainingFileID    string          `json:"training_file_id"`
	ValidationFileID  string          `json:"validation_file_id,omitempty"`
	ProviderFileIDs   []string        `json:"-"`
	Status            string          `json:"status"`
	FineTunedModel    string          `json:"fine_tuned_model,omitempty"`
	TrainedTokens     *int64          `json:"trained_tokens,omitempty"`
	Error             string          `json:"error,omitempty"`
	Metadata          json.RawMessage `json:"metadata,omitempty"`
	Snapshot          json.RawMessage `json:"-"`
	RequestID         string          `json:"request_id"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
	ProviderFilesGone bool            `json:"provider_files_deleted"`
}

// FineTuningJobQuery selects jobs of the listed teams (or all) newest first.
// After is a job ID: the page starts below it, and an ID outside the scope
// yields an empty page, so a cursor cannot probe other teams.
type FineTuningJobQuery struct {
	All      bool
	Teams    []string
	After    string
	Limit    int
	Metadata map[string]string
}

// v66: fine-tuning job ownership, and the fine-tune file purpose.
func migrateFineTuning(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=66)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_files DROP CONSTRAINT gateway_files_purpose_check;
ALTER TABLE gateway_files ADD CONSTRAINT gateway_files_purpose_check CHECK(purpose IN('batch','batch_output','evals','user_data','assistants','fine-tune'));
CREATE TABLE gateway_fine_tuning_jobs(id TEXT PRIMARY KEY,team_id TEXT NOT NULL,key_id TEXT NOT NULL,provider_id TEXT NOT NULL,model TEXT NOT NULL,upstream_model TEXT NOT NULL,training_file_id TEXT NOT NULL REFERENCES gateway_files(id),validation_file_id TEXT REFERENCES gateway_files(id),provider_file_ids TEXT[] NOT NULL DEFAULT '{}',status TEXT NOT NULL,fine_tuned_model TEXT,trained_tokens BIGINT,error TEXT,metadata JSONB,snapshot JSONB NOT NULL CHECK(jsonb_typeof(snapshot)='object'),request_id TEXT NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT now(),updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),provider_files_deleted_at TIMESTAMPTZ);
CREATE INDEX gateway_fine_tuning_jobs_team_idx ON gateway_fine_tuning_jobs(team_id,created_at DESC,id DESC);
INSERT INTO gateway_schema_migrations(version) VALUES(66)`)
	return e
}

const fineTuningColumns = `id,team_id,key_id,provider_id,model,upstream_model,training_file_id,COALESCE(validation_file_id,''),provider_file_ids,status,COALESCE(fine_tuned_model,''),trained_tokens,COALESCE(error,''),metadata,snapshot,request_id,created_at,updated_at,provider_files_deleted_at IS NOT NULL`

func scanFineTuningJob(row pgx.Row) (FineTuningJob, error) {
	var j FineTuningJob
	var metadata, snapshot []byte
	err := row.Scan(&j.ID, &j.TeamID, &j.KeyID, &j.ProviderID, &j.Model, &j.UpstreamModel, &j.TrainingFileID, &j.ValidationFileID, &j.ProviderFileIDs, &j.Status, &j.FineTunedModel, &j.TrainedTokens, &j.Error, &metadata, &snapshot, &j.RequestID, &j.CreatedAt, &j.UpdatedAt, &j.ProviderFilesGone)
	if errors.Is(err, pgx.ErrNoRows) {
		return j, ErrIdentityNotFound
	}
	j.Metadata, j.Snapshot = metadata, snapshot
	return j, err
}

func (s *Store) CreateFineTuningJob(ctx context.Context, j FineTuningJob) (FineTuningJob, error) {
	if j.ProviderFileIDs == nil {
		j.ProviderFileIDs = []string{}
	}
	err := s.pool.QueryRow(ctx, `INSERT INTO gateway_fine_tuning_jobs(id,team_id,key_id,provider_id,model,upstream_model,training_file_id,validation_file_id,provider_file_ids,status,fine_tuned_model,trained_tokens,error,metadata,snapshot,request_id) VALUES($1,$2,$3,$4,$5,$6,$7,NULLIF($8,''),$9,$10,NULLIF($11,''),$12,NULLIF($13,''),$14,$15,$16) RETURNING created_at,updated_at`,
		j.ID, j.TeamID, j.KeyID, j.ProviderID, j.Model, j.UpstreamModel, j.TrainingFileID, j.ValidationFileID, j.ProviderFileIDs, j.Status, j.FineTunedModel, j.TrainedTokens, j.Error, nullJSON(j.Metadata), []byte(j.Snapshot), j.RequestID).Scan(&j.CreatedAt, &j.UpdatedAt)
	return j, duplicate(err)
}

// GetFineTuningJob reads a job of a team; an empty team reads any (admins
// check the scope themselves).
func (s *Store) GetFineTuningJob(ctx context.Context, id, team string) (FineTuningJob, error) {
	return scanFineTuningJob(s.pool.QueryRow(ctx, `SELECT `+fineTuningColumns+` FROM gateway_fine_tuning_jobs WHERE id=$1 AND ($2='' OR team_id=$2)`, id, team))
}

// ListFineTuningJobs returns one page and whether more rows follow. The
// team predicate is in the same query as the cursor and the limit, so a
// page is never filtered after it is cut.
func (s *Store) ListFineTuningJobs(ctx context.Context, q FineTuningJobQuery) ([]FineTuningJob, bool, error) {
	if q.Limit <= 0 || q.Limit > 100 {
		q.Limit = 20
	}
	var metadata []byte
	if len(q.Metadata) > 0 {
		metadata, _ = json.Marshal(q.Metadata)
	}
	rows, err := s.pool.Query(ctx, `SELECT `+fineTuningColumns+` FROM gateway_fine_tuning_jobs WHERE ($1 OR team_id=ANY($2))
AND ($4='' OR (created_at,id) < (SELECT c.created_at,c.id FROM gateway_fine_tuning_jobs c WHERE c.id=$4 AND ($1 OR c.team_id=ANY($2))))
AND ($5::jsonb IS NULL OR metadata @> $5::jsonb)
ORDER BY created_at DESC,id DESC LIMIT $3`, q.All, teamsArg(q.Teams), q.Limit+1, q.After, metadata)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := []FineTuningJob{}
	for rows.Next() {
		j, err := scanFineTuningJob(rows)
		if err != nil {
			return nil, false, err
		}
		out = append(out, j)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(out) > q.Limit
	if more {
		out = out[:q.Limit]
	}
	return out, more, nil
}

// RecordFineTuningSnapshot stores the latest object the provider returned
// for a job.
func (s *Store) RecordFineTuningSnapshot(ctx context.Context, j FineTuningJob) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_fine_tuning_jobs SET status=$2,fine_tuned_model=NULLIF($3,''),trained_tokens=$4,error=NULLIF($5,''),snapshot=$6,updated_at=now() WHERE id=$1`, j.ID, j.Status, j.FineTunedModel, j.TrainedTokens, j.Error, []byte(j.Snapshot))
	return err
}

// MarkFineTuningFilesDeleted records that the provider copies of the
// training files were removed once the job ended.
func (s *Store) MarkFineTuningFilesDeleted(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_fine_tuning_jobs SET provider_files_deleted_at=now() WHERE id=$1 AND provider_files_deleted_at IS NULL`, id)
	return err
}
