package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

// Provider-native batches (provider_batches). A batch in mode
// "provider" moves through phases:
//
//	staging     each line runs the gateway's pipeline up to the provider
//	            call: guardrails and capture run, its worst case is reserved
//	            (reservation_id) and the request the provider would get is
//	            kept (wire_path, wire); a blocked line ends failed here.
//	submitting  the staged lines are being uploaded. A replica that finds a
//	            batch here without a provider_batch_id cannot know whether
//	            the provider created it.
//	submitted   the provider batch exists (provider_batch_id); the leased
//	            job polls it every next_poll_at.
//	collecting  the provider batch ended; each line's result is replayed
//	            through the pipeline, which settles its reservation.
//
// The lease of the batch (work_leases.go) is what makes one replica at a
// time do any of it; the phase and provider_batch_id are what make a replica
// that resumes after a crash never upload twice.

// v305: mode, provider binding and phase of a batch; reservation and wire
// request of each staged line.
func migrateProviderBatches(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=305)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_batches ADD COLUMN mode TEXT NOT NULL DEFAULT 'gateway' CHECK(mode IN('gateway','provider')),
ADD COLUMN provider_id TEXT,
ADD COLUMN provider_connection TEXT,
ADD COLUMN phase TEXT CHECK(phase IN('staging','submitting','submitted','collecting')),
ADD COLUMN provider_batch_id TEXT,
ADD COLUMN provider_state TEXT,
ADD COLUMN provider_meta JSONB,
ADD COLUMN cancel_sent BOOLEAN NOT NULL DEFAULT false,
ADD COLUMN submitted_at TIMESTAMPTZ,
ADD COLUMN next_poll_at TIMESTAMPTZ,
ADD COLUMN polls INT NOT NULL DEFAULT 0;
ALTER TABLE gateway_batch_items ADD COLUMN staged BOOLEAN NOT NULL DEFAULT false,
ADD COLUMN reservation_id TEXT,
ADD COLUMN wire_path TEXT,
ADD COLUMN wire BYTEA;
CREATE UNIQUE INDEX gateway_batches_provider_batch_idx ON gateway_batches(provider_id,provider_batch_id) WHERE provider_batch_id IS NOT NULL;
INSERT INTO gateway_schema_migrations(version) VALUES(305)`)
	return e
}

// StagedBatchItem is a line ready for the provider: the request the
// gateway's pipeline built for it and the reservation holding its worst
// case ("" when no budget or token limit applies).
type StagedBatchItem struct {
	Line          int
	CustomID      string
	Body          json.RawMessage
	ReservationID string
	WirePath      string
	Wire          []byte
}

// UnstagedBatchItems are the pending lines of a provider batch not staged
// yet, in file order.
func (s *Store) UnstagedBatchItems(ctx context.Context, id string) ([]BatchItem, error) {
	rows, err := s.pool.Query(ctx, `SELECT batch_id,line,custom_id,body FROM gateway_batch_items WHERE batch_id=$1 AND status='pending' AND NOT staged ORDER BY line`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BatchItem{}
	for rows.Next() {
		var it BatchItem
		var body []byte
		if err := rows.Scan(&it.BatchID, &it.Line, &it.CustomID, &body); err != nil {
			return nil, err
		}
		it.Body = body
		out = append(out, it)
	}
	return out, rows.Err()
}

// StageBatchItem records a staged line. Only a pending, unstaged line of a
// batch still staging is staged; false means it was not (the batch moved
// on, or the line was already staged by an earlier owner).
func (s *Store) StageBatchItem(ctx context.Context, batch string, it StagedBatchItem) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_batch_items i SET staged=true,reservation_id=NULLIF($3,''),wire_path=$4,wire=$5 FROM gateway_batches b WHERE b.id=i.batch_id AND i.batch_id=$1 AND i.line=$2 AND i.status='pending' AND NOT i.staged AND b.phase='staging'`, batch, it.Line, it.ReservationID, it.WirePath, it.Wire)
	return err == nil && tag.RowsAffected() == 1, err
}

// StagedBatchItems are the pending staged lines of a batch, in file order.
func (s *Store) StagedBatchItems(ctx context.Context, id string) ([]StagedBatchItem, error) {
	rows, err := s.pool.Query(ctx, `SELECT line,custom_id,body,COALESCE(reservation_id,''),COALESCE(wire_path,''),COALESCE(wire,''::bytea) FROM gateway_batch_items WHERE batch_id=$1 AND status='pending' AND staged ORDER BY line`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StagedBatchItem{}
	for rows.Next() {
		var it StagedBatchItem
		var body []byte
		if err := rows.Scan(&it.Line, &it.CustomID, &body, &it.ReservationID, &it.WirePath, &it.Wire); err != nil {
			return nil, err
		}
		it.Body = body
		out = append(out, it)
	}
	return out, rows.Err()
}

// SetBatchPhase moves an open provider batch from one phase to the next;
// false means it was not in from (another replica moved it, or it closed).
func (s *Store) SetBatchPhase(ctx context.Context, id, from, to string) (bool, error) {
	// A cancel asked meanwhile stops a batch before its upload.
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_batches SET phase=$3 WHERE id=$1 AND mode='provider' AND phase IS NOT DISTINCT FROM NULLIF($2,'') AND status NOT IN('completed','failed','cancelled','expired') AND ($3<>'submitting' OR status<>'cancelling')`, id, from, to)
	return err == nil && tag.RowsAffected() == 1, err
}

// RecordProviderSubmission binds a submitting batch to the provider batch
// that now exists, in the same statement that leaves the submitting phase.
func (s *Store) RecordProviderSubmission(ctx context.Context, id, providerBatch string, meta json.RawMessage, nextPoll time.Time) error {
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_batches SET phase='submitted',provider_batch_id=$2,provider_meta=$3,submitted_at=now(),next_poll_at=$4,status=CASE WHEN status='validating' THEN 'in_progress' ELSE status END,started_at=COALESCE(started_at,now()) WHERE id=$1 AND mode='provider' AND phase='submitting' AND provider_batch_id IS NULL`, id, providerBatch, nullJSON(meta), nextPoll)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrBatchClosed
	}
	return nil
}

// MarkProviderBatchRunning moves a new provider batch to in_progress; a
// batch already cancelling keeps that state.
func (s *Store) MarkProviderBatchRunning(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_batches SET status='in_progress',started_at=COALESCE(started_at,now()) WHERE id=$1 AND mode='provider' AND status='validating'`, id)
	return err
}

// ScheduleProviderPoll sets when a provider batch is due again; one with a
// cancel not yet sent to the provider stays due at once.
func (s *Store) ScheduleProviderPoll(ctx context.Context, id string, next time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_batches SET next_poll_at=CASE WHEN status='cancelling' AND NOT cancel_sent THEN now() ELSE $2 END WHERE id=$1 AND mode='provider'`, id, next)
	return err
}

// ProviderBatchLineEnds counts the lines of a provider batch the provider
// never ran, by why: batch_cancelled and batch_expired.
func (s *Store) ProviderBatchLineEnds(ctx context.Context, id string) (cancelled, expired int, err error) {
	err = s.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE error='batch_cancelled'),count(*) FILTER (WHERE error='batch_expired') FROM gateway_batch_items WHERE batch_id=$1 AND status='failed' AND error IN('batch_cancelled','batch_expired')`, id).Scan(&cancelled, &expired)
	return cancelled, expired, err
}

// NoteProviderPoll records what the latest poll saw and when to ask again.
func (s *Store) NoteProviderPoll(ctx context.Context, id, state string, meta json.RawMessage, nextPoll time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_batches SET provider_state=$2,provider_meta=COALESCE($3,provider_meta),next_poll_at=CASE WHEN status='cancelling' AND NOT cancel_sent THEN now() ELSE $4 END,polls=polls+1 WHERE id=$1 AND mode='provider'`, id, state, nullJSON(meta), nextPoll)
	return err
}

// NoteProviderCancelSent records that the provider was asked to cancel.
func (s *Store) NoteProviderCancelSent(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_batches SET cancel_sent=true,next_poll_at=now() WHERE id=$1 AND mode='provider'`, id)
	return err
}

// CancelProviderBatch asks a provider batch to stop: its worker cancels it
// at the provider, collects what already ran and releases the rest, so the
// batch reads "cancelling" until then. It is due at once.
func (s *Store) CancelProviderBatch(ctx context.Context, id, team string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_batches SET status='cancelling',next_poll_at=now() WHERE id=$1 AND team_id=$2 AND mode='provider' AND status NOT IN('completed','failed','cancelled','expired','cancelling')`, id, team)
	return err == nil && tag.RowsAffected() == 1, err
}

// SwitchBatchToGateway hands a provider batch whose provider job failed as
// a whole to the line-by-line engine (provider_batches.on_failure
// gateway). The caller released the staged reservations first; the lines
// still pending run again through the pipeline, which reserves each one.
func (s *Store) SwitchBatchToGateway(ctx context.Context, id string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE gateway_batches SET mode='gateway',phase=NULL,next_poll_at=NULL WHERE id=$1 AND mode='provider' AND status NOT IN('completed','failed','cancelled','expired')`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrBatchClosed
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_batch_items SET staged=false,reservation_id=NULL,wire_path=NULL,wire=NULL WHERE batch_id=$1 AND status='pending'`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// OpenQuotaReservation reads a reservation still open, with the rate it
// captured, for the request that settles it later: a provider batch line's
// result replayed through the pipeline. ErrIdentityNotFound means it
// is not open any more.
func (s *Store) OpenQuotaReservation(ctx context.Context, id string) (*QuotaReservation, error) {
	var r QuotaReservation
	var rateRaw []byte
	var units int64
	err := s.pool.QueryRow(ctx, `SELECT id,request_id,trace_id,key_id,team_id,model,provider_id,upstream_model,state,reserved_tokens,reserved_units,created_at,rate,measurement_unit,measurement_variant,reserved_measurement FROM gateway_quota_reservations WHERE id=$1 AND state='reserved'`, id).Scan(&r.ID, &r.RequestID, &r.TraceID, &r.KeyID, &r.TeamID, &r.Model, &r.ProviderID, &r.UpstreamModel, &r.State, &r.ReservedTokens, &units, &r.CreatedAt, &rateRaw, &r.Unit, &r.Variant, &r.ReservedMeasurement)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrIdentityNotFound
	}
	if err != nil {
		return nil, err
	}
	r.ReservedUnits = units
	r.ReservedUSD = config.QuotaUSD(units)
	if len(rateRaw) > 0 && string(rateRaw) != "null" {
		r.Rate = &config.QuotaRate{}
		if err = json.Unmarshal(rateRaw, r.Rate); err != nil {
			return nil, err
		}
	}
	return &r, nil
}

// OrphanBatchHolds are the open reservations of a batch's lines (request
// IDs batch.<id>.<line>) that no pending staged line records: holds left by
// a replica that stopped between a line's reservation and its staging row.
func (s *Store) OrphanBatchHolds(ctx context.Context, batch string) ([]string, error) {
	prefix := "batch." + batch + "."
	rows, err := s.pool.Query(ctx, `SELECT r.id FROM gateway_quota_reservations r WHERE r.state='reserved' AND left(r.request_id,length($1))=$1 AND NOT EXISTS(SELECT 1 FROM gateway_batch_items i WHERE i.batch_id=$2 AND i.reservation_id=r.id AND i.status='pending' AND i.staged) ORDER BY r.id`, prefix, batch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
