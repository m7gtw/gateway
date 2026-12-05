package store

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

var ErrQuotaVideoNotFound = quotarepo.ErrQuotaVideoNotFound
var ErrQuotaVideoBusy = quotarepo.ErrQuotaVideoBusy

type QuotaVideoJob = quotarepo.QuotaVideoJob

const quotaVideoColumns = `id,key_id,team_id,model,provider_id,upstream_model,connection,reservation_id,provider_job_id,state,seconds,variant,version,request_id,trace_id,created_at,updated_at,last_polled_at,terminal_proof,coalesce(owner_kind,''),coalesce(owner_id,'')`

func scanQuotaVideo(row pgx.Row) (QuotaVideoJob, error) {
	var j QuotaVideoJob
	e := row.Scan(&j.ID, &j.KeyID, &j.TeamID, &j.Model, &j.ProviderID, &j.UpstreamModel, &j.Connection, &j.ReservationID, &j.ProviderJobID, &j.State, &j.Seconds, &j.Variant, &j.Version, &j.RequestID, &j.TraceID, &j.CreatedAt, &j.UpdatedAt, &j.LastPolledAt, &j.TerminalProof, &j.OwnerKind, &j.OwnerID)
	if errors.Is(e, pgx.ErrNoRows) {
		e = ErrQuotaVideoNotFound
	}
	return j, e
}

// CreateQuotaVideoIntent wins the idempotency fence before quota reservation or
// paid submission. A crash before binding leaves a non-replayable intent.
func (s *Store) CreateQuotaVideoIntent(ctx context.Context, j QuotaVideoJob, idem, requestHash string) (QuotaVideoJob, bool, error) {
	if !valuationEventID.MatchString(j.ID) || j.KeyID == "" || j.Model == "" || j.Seconds < 2 || j.Seconds > 10 || len(j.Connection) != 64 || len(idem) != 64 || len(requestHash) != 64 {
		return j, false, ErrQuotaProfile
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return j, false, e
	}
	defer tx.Rollback(ctx)
	if e = durableCommitPolicy(ctx, tx); e != nil {
		return j, false, e
	}
	tag, e := tx.Exec(ctx, `INSERT INTO gateway_quota_video_jobs(id,key_id,team_id,model,provider_id,upstream_model,connection,reservation_id,state,seconds,variant,request_id,trace_id,idempotency_hash,request_hash,owner_kind,owner_id)VALUES($1,$2,$3,$4,$5,$6,$7,'','submitting',$8,$9,$10,$11,$12,$13,NULLIF($14,''),NULLIF($15,'')) ON CONFLICT(key_id,idempotency_hash) DO NOTHING`, j.ID, j.KeyID, j.TeamID, j.Model, j.ProviderID, j.UpstreamModel, j.Connection, j.Seconds, j.Variant, j.RequestID, j.TraceID, idem, requestHash, j.OwnerKind, j.OwnerID)
	if e != nil {
		return j, false, e
	}
	created := tag.RowsAffected() == 1
	ownerTeam := j.TeamID
	var previousHash string
	if e = tx.QueryRow(ctx, `SELECT request_hash FROM gateway_quota_video_jobs WHERE key_id=$1 AND idempotency_hash=$2`, j.KeyID, idem).Scan(&previousHash); e != nil {
		return j, false, e
	}
	if previousHash != requestHash {
		return j, false, ErrConflict
	}
	j, e = scanQuotaVideo(tx.QueryRow(ctx, `SELECT `+quotaVideoColumns+` FROM gateway_quota_video_jobs WHERE key_id=$1 AND idempotency_hash=$2`, j.KeyID, idem))
	if e != nil {
		return j, false, e
	}
	if j.TeamID != ownerTeam {
		return QuotaVideoJob{}, false, ErrQuotaVideoNotFound
	}
	return j, created, tx.Commit(ctx)
}
func (s *Store) BindQuotaVideoReservation(ctx context.Context, j QuotaVideoJob, reservation string) (QuotaVideoJob, error) {
	tag, e := s.pool.Exec(ctx, `UPDATE gateway_quota_video_jobs SET reservation_id=$2 WHERE id=$1 AND key_id=$3 AND team_id=$4 AND state='submitting' AND version=$5 AND reservation_id=''`, j.ID, reservation, j.KeyID, j.TeamID, j.Version)
	if e != nil {
		return j, e
	}
	if tag.RowsAffected() != 1 {
		return j, ErrConflict
	}
	j.ReservationID = reservation
	return j, nil
}
func (s *Store) QuotaVideoJob(ctx context.Context, id, key, team string) (QuotaVideoJob, error) {
	return scanQuotaVideo(s.pool.QueryRow(ctx, `SELECT `+quotaVideoColumns+` FROM gateway_quota_video_jobs WHERE id=$1 AND key_id=$2 AND team_id=$3`, id, key, team))
}
func (s *Store) QuotaVideoJobs(ctx context.Context, key, team string, models []string, limit, offset int) ([]QuotaVideoJob, error) {
	if limit < 1 || limit > 50 || offset < 0 || offset > 10000 {
		return nil, ErrQuotaProfile
	}
	rows, e := s.pool.Query(ctx, `SELECT `+quotaVideoColumns+` FROM gateway_quota_video_jobs WHERE key_id=$1 AND team_id=$2 AND model=ANY($3) ORDER BY created_at DESC,id LIMIT $4 OFFSET $5`, key, team, models, limit, offset)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []QuotaVideoJob{}
	for rows.Next() {
		j, e := scanQuotaVideo(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// A durable lease serializes observation/cancellation across replicas. Polling
// never submits a generation and cannot erase the immutable ownership snapshot.
func (s *Store) ClaimQuotaVideo(ctx context.Context, id, key, team, lease string, version int64) (QuotaVideoJob, error) {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return QuotaVideoJob{}, e
	}
	defer tx.Rollback(ctx)
	if e = durableCommitPolicy(ctx, tx); e != nil {
		return QuotaVideoJob{}, e
	}
	j, e := scanQuotaVideo(tx.QueryRow(ctx, `SELECT `+quotaVideoColumns+` FROM gateway_quota_video_jobs WHERE id=$1 AND key_id=$2 AND team_id=$3 FOR UPDATE`, id, key, team))
	if e != nil {
		return j, e
	}
	if version != j.Version {
		return j, ErrConflict
	}
	var ready bool
	if e = tx.QueryRow(ctx, `SELECT (lease_until IS NULL OR lease_until<clock_timestamp()) AND (last_polled_at IS NULL OR last_polled_at<clock_timestamp()-interval '5 seconds') FROM gateway_quota_video_jobs WHERE id=$1`, id).Scan(&ready); e != nil {
		return j, e
	}
	if !ready {
		return j, ErrQuotaVideoBusy
	}
	if j.ProviderJobID == "" {
		return j, ErrQuotaFinanceProof
	}
	if _, e = tx.Exec(ctx, `UPDATE gateway_quota_video_jobs SET lease=$2,lease_until=clock_timestamp()+interval '30 seconds',last_polled_at=clock_timestamp() WHERE id=$1`, id, lease); e != nil {
		return j, e
	}
	j.Lease = lease
	return j, tx.Commit(ctx)
}
func (s *Store) UpdateQuotaVideo(ctx context.Context, j QuotaVideoJob, state, providerID, proof string) (QuotaVideoJob, error) {
	valid := map[string]bool{"queued": true, "running": true, "succeeded": true, "failed": true, "cancelled": true, "deleted": true, "unknown": true}
	if !valid[state] || len(proof) > 64 {
		return j, ErrQuotaProfile
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return j, e
	}
	defer tx.Rollback(ctx)
	if e = durableCommitPolicy(ctx, tx); e != nil {
		return j, e
	}
	current, e := scanQuotaVideo(tx.QueryRow(ctx, `SELECT `+quotaVideoColumns+` FROM gateway_quota_video_jobs WHERE id=$1 AND key_id=$2 AND team_id=$3 FOR UPDATE`, j.ID, j.KeyID, j.TeamID))
	if e != nil {
		return j, e
	}
	var lease string
	if e = tx.QueryRow(ctx, `SELECT lease FROM gateway_quota_video_jobs WHERE id=$1`, j.ID).Scan(&lease); e != nil {
		return j, e
	}
	if current.Version != j.Version || lease != j.Lease || current.ProviderJobID != "" && current.ProviderJobID != providerID {
		return j, ErrConflict
	}
	if (current.State == "succeeded" || current.State == "failed" || current.State == "cancelled" || current.State == "deleted") && state != current.State && state != "deleted" {
		return j, ErrConflict
	}
	if proof == "" && state == "deleted" {
		proof = current.TerminalProof
	}
	updated, e := scanQuotaVideo(tx.QueryRow(ctx, `UPDATE gateway_quota_video_jobs SET state=$2,provider_job_id=$3,terminal_proof=$4,version=version+1,updated_at=clock_timestamp(),lease='',lease_until=NULL WHERE id=$1 RETURNING `+quotaVideoColumns, j.ID, state, providerID, proof))
	if e != nil {
		return j, e
	}
	return updated, tx.Commit(ctx)
}

// migrateVideoJobOwner records the key owner of a video job when it
// is created; nullable, set only with video_job_owner on.
func migrateVideoJobOwner(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=171)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_quota_video_jobs ADD COLUMN owner_kind TEXT CHECK(owner_kind IS NULL OR owner_kind IN('user','workload')),ADD COLUMN owner_id TEXT CHECK(owner_id IS NULL OR char_length(owner_id) BETWEEN 1 AND 128),ADD CONSTRAINT gateway_quota_video_owner_pair CHECK((owner_kind IS NULL)=(owner_id IS NULL));
INSERT INTO gateway_schema_migrations(version) VALUES(171)`)
	return err
}
