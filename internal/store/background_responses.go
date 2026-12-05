package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"time"

	"github.com/jackc/pgx/v5"
)

// BackgroundResponse is a Responses background-mode request admitted under
// a quota reservation (quota_background_responses). The reservation
// made at create stays open after the create answer; this row binds it to
// the provider's response so that whichever replica observes the terminal
// response (a client GET or cancel, or the background worker) settles it,
// once.
type BackgroundResponse struct {
	ReservationID string    `json:"reservation_id"`
	KeyID         string    `json:"key_id"`
	TeamID        string    `json:"team_id"`
	ProviderID    string    `json:"provider_id"`
	Connection    string    `json:"-"`
	UpstreamID    string    `json:"-"`
	Images        bool      `json:"-"`
	RequestedTier string    `json:"-"`
	State         string    `json:"state"`
	RequestID     string    `json:"request_id"`
	TraceID       string    `json:"trace_id"`
	CreatedAt     time.Time `json:"created_at"`
	ExpiresAt     time.Time `json:"expires_at"`
	Polls         int       `json:"polls"`
	// LastStatus is the provider status last seen while open: queued or
	// in_progress. Lease is the claim of the worker pass holding it.
	LastStatus string `json:"-"`
	Lease      string `json:"-"`
	// ReservedTokens is the reservation's token hold, for overrun logs.
	ReservedTokens int64 `json:"-"`
	// UpstreamModel and Rate are the reservation's, read with the row: the
	// terminal response is measured against them, as at create.
	UpstreamModel string            `json:"-"`
	Rate          *config.QuotaRate `json:"-"`
	// ResponseModels are the reservation's declared response models.
	ResponseModels []string `json:"-"`
}

// BackgroundOutcome is what an observation of the provider's response
// proved. Kind "settle" carries the exact measured tokens; "release" is a
// response the provider ended with no output and no usage; "unknown" is a
// terminal response that proves no measurement, and "expired" one tracked
// past its maximum age without a terminal observation: both hold the
// reservation as unknown for reconciliation.
type BackgroundOutcome struct {
	Kind          string
	Tokens        *config.QuotaTokens
	ResponseModel string
}

// BackgroundResponseSummary counts tracked background responses by state.
type BackgroundResponseSummary struct {
	Pending  int64 `json:"pending"`
	Settled  int64 `json:"settled"`
	Released int64 `json:"released"`
	Unknown  int64 `json:"unknown"`
	Expired  int64 `json:"expired"`
}

var ErrBackgroundResponseNotFound = errors.New("background response not found")

func migrateBackgroundResponses(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=179)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_background_responses(
 reservation_id TEXT PRIMARY KEY,
 key_id TEXT NOT NULL,
 team_id TEXT NOT NULL,
 provider_id TEXT NOT NULL,
 connection TEXT NOT NULL CHECK(connection ~ '^[a-f0-9]{64}$'),
 upstream_id TEXT NOT NULL CHECK(char_length(upstream_id) BETWEEN 1 AND 256),
 images BOOLEAN NOT NULL DEFAULT false,
 requested_tier TEXT NOT NULL DEFAULT '' CHECK(char_length(requested_tier)<=32),
 state TEXT NOT NULL DEFAULT 'pending' CHECK(state IN('pending','settled','released','unknown','expired')),
 request_id TEXT NOT NULL,
 trace_id TEXT NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 expires_at TIMESTAMPTZ NOT NULL,
 next_poll_at TIMESTAMPTZ NOT NULL,
 lease TEXT NOT NULL DEFAULT '',
 lease_until TIMESTAMPTZ,
 last_status TEXT NOT NULL DEFAULT 'queued' CHECK(last_status IN('queued','in_progress')),
 polls INTEGER NOT NULL DEFAULT 0,
 finished_at TIMESTAMPTZ,
 UNIQUE(connection,upstream_id));
CREATE INDEX gateway_background_responses_due ON gateway_background_responses(next_poll_at) WHERE state='pending';
CREATE INDEX gateway_background_responses_owner ON gateway_background_responses(key_id,provider_id,upstream_id);
CREATE INDEX gateway_background_responses_finished ON gateway_background_responses(finished_at) WHERE state<>'pending';
INSERT INTO gateway_schema_migrations(version) VALUES(179)`)
	return e
}

const backgroundResponseColumns = `b.reservation_id,b.key_id,b.team_id,b.provider_id,b.connection,b.upstream_id,b.images,b.requested_tier,b.state,b.request_id,b.trace_id,b.created_at,b.expires_at,b.polls,b.last_status,b.lease,r.upstream_model,r.rate,r.reserved_tokens,coalesce(r.response_models,'{}')`

func scanBackgroundResponse(row pgx.Row) (BackgroundResponse, error) {
	var b BackgroundResponse
	var rateRaw []byte
	err := row.Scan(&b.ReservationID, &b.KeyID, &b.TeamID, &b.ProviderID, &b.Connection, &b.UpstreamID, &b.Images, &b.RequestedTier, &b.State, &b.RequestID, &b.TraceID, &b.CreatedAt, &b.ExpiresAt, &b.Polls, &b.LastStatus, &b.Lease, &b.UpstreamModel, &rateRaw, &b.ReservedTokens, &b.ResponseModels)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrBackgroundResponseNotFound
	}
	if err != nil {
		return b, err
	}
	if len(rateRaw) > 0 && string(rateRaw) != "null" {
		b.Rate = &config.QuotaRate{}
		if err = json.Unmarshal(rateRaw, b.Rate); err != nil {
			return b, err
		}
	}
	return b, nil
}

// TrackBackgroundResponse binds an open reservation to the provider's
// background response. Only an open reservation of the same key and team
// can be bound, once; a second binding of the same provider response, or of
// the same reservation, is refused.
func (s *Store) TrackBackgroundResponse(ctx context.Context, b BackgroundResponse, poll, maxAge time.Duration) error {
	if !valuationEventID.MatchString(b.ReservationID) || b.KeyID == "" || b.ProviderID == "" || len(b.Connection) != 64 || b.UpstreamID == "" || len(b.UpstreamID) > 256 || len(b.RequestedTier) > 32 || poll < time.Second || maxAge < poll {
		return ErrQuotaProfile
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = durableCommitPolicy(ctx, tx); err != nil {
		return err
	}
	if b.LastStatus != "in_progress" {
		b.LastStatus = "queued"
	}
	tag, err := tx.Exec(ctx, `INSERT INTO gateway_background_responses(reservation_id,key_id,team_id,provider_id,connection,upstream_id,images,requested_tier,request_id,trace_id,expires_at,next_poll_at,last_status)
SELECT r.id,$2,$3,$4,$5,$6,$7,$8,$9,$10,clock_timestamp()+make_interval(secs=>$11),clock_timestamp()+make_interval(secs=>$12),$13
FROM gateway_quota_reservations r WHERE r.id=$1 AND r.key_id=$2 AND r.team_id=$3 AND r.provider_id=$4 AND r.state='reserved'
ON CONFLICT DO NOTHING`, b.ReservationID, b.KeyID, b.TeamID, b.ProviderID, b.Connection, b.UpstreamID, b.Images, b.RequestedTier, b.RequestID, b.TraceID, maxAge.Seconds(), poll.Seconds(), b.LastStatus)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return tx.Commit(ctx)
}

// BackgroundResponseFor is the tracked response a key created at a
// provider, with its reservation's model and rate.
func (s *Store) BackgroundResponseFor(ctx context.Context, key, provider, upstream string) (BackgroundResponse, error) {
	return scanBackgroundResponse(s.pool.QueryRow(ctx, `SELECT `+backgroundResponseColumns+` FROM gateway_background_responses b JOIN gateway_quota_reservations r ON r.id=b.reservation_id WHERE b.key_id=$1 AND b.provider_id=$2 AND b.upstream_id=$3`, key, provider, upstream))
}

// ClaimBackgroundResponses leases up to limit pending responses whose next
// poll is due, for one worker pass; another replica skips them until the
// lease ends. Each claim moves the next poll one interval ahead, so a
// response the provider keeps reporting in progress is asked again later.
func (s *Store) ClaimBackgroundResponses(ctx context.Context, limit int, poll, lease time.Duration) ([]BackgroundResponse, error) {
	if limit < 1 || limit > 500 || poll < time.Second || lease < time.Second {
		return nil, ErrQuotaProfile
	}
	rows, err := s.pool.Query(ctx, `WITH due AS (SELECT reservation_id FROM gateway_background_responses WHERE state='pending' AND next_poll_at<=clock_timestamp() AND expires_at>clock_timestamp() AND (lease_until IS NULL OR lease_until<clock_timestamp()) ORDER BY next_poll_at,reservation_id LIMIT $1 FOR UPDATE SKIP LOCKED),
claimed AS (UPDATE gateway_background_responses b SET lease=md5(random()::text||clock_timestamp()::text||b.reservation_id),lease_until=clock_timestamp()+make_interval(secs=>$3),next_poll_at=clock_timestamp()+make_interval(secs=>$2),polls=polls+1 FROM due WHERE b.reservation_id=due.reservation_id RETURNING b.*)
SELECT `+backgroundResponseColumns+` FROM claimed b JOIN gateway_quota_reservations r ON r.id=b.reservation_id ORDER BY b.reservation_id`, limit, poll.Seconds(), lease.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BackgroundResponse{}
	for rows.Next() {
		b, err := scanBackgroundResponse(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// SettleBackgroundResponse records what an observation proved and settles
// the reservation in the same transaction. The first terminal decision
// wins: a response no longer pending answers its current state and writes
// nothing, so two replicas observing the same completion settle it once.
// The lock order is the row, then the reservation, then the counters.
func (s *Store) SettleBackgroundResponse(ctx context.Context, reservation string, o BackgroundOutcome) (string, error) {
	state := map[string]string{"settle": "settled", "release": "released", "unknown": "unknown", "expired": "expired"}[o.Kind]
	if state == "" || o.Kind == "settle" && (o.Tokens == nil || !o.Tokens.Valid()) {
		return "", ErrQuotaProfile
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if err = durableCommitPolicy(ctx, tx); err != nil {
		return "", err
	}
	var current string
	err = tx.QueryRow(ctx, `SELECT state FROM gateway_background_responses WHERE reservation_id=$1 FOR UPDATE`, reservation).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrBackgroundResponseNotFound
	}
	if err != nil {
		return "", err
	}
	if current != "pending" {
		return current, nil
	}
	c := ChargeSettlement{ReservationID: reservation, Tokens: o.Tokens, ResponseModel: o.ResponseModel, Known: o.Kind == "settle", NoAttempt: o.Kind == "release"}
	if o.Kind != "settle" {
		c.Tokens = nil
	}
	if _, err = chargeSettleTx(ctx, tx, c); err != nil {
		return "", err
	}
	// The row records what the reservation ended as: a measurement the
	// captured rate refuses settles as unknown, and a reservation another
	// decision closed first (a reconciliation) keeps that decision.
	var reservationState string
	if err = tx.QueryRow(ctx, `SELECT state FROM gateway_quota_reservations WHERE id=$1`, reservation).Scan(&reservationState); err != nil {
		return "", err
	}
	switch reservationState {
	case "settled", "released":
		state = reservationState
	case "unknown":
		if state != "expired" {
			state = "unknown"
		}
	default:
		// Still open: the settlement was refused (a reconciled charge
		// cannot be released); the row stays pending for the next pass.
		return "pending", ErrConflict
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_background_responses SET state=$2,finished_at=clock_timestamp(),lease_until=NULL WHERE reservation_id=$1`, reservation, state); err != nil {
		return "", err
	}
	return state, tx.Commit(ctx)
}

// ExpireBackgroundResponses holds, as unknown, the reservations of up to
// limit pending responses tracked past their maximum age. It performs no
// provider I/O, so it also runs while the flag is off: a reservation is
// never left open forever.
func (s *Store) ExpireBackgroundResponses(ctx context.Context, limit int) (int64, error) {
	if limit < 1 || limit > 500 {
		return 0, ErrQuotaProfile
	}
	rows, err := s.pool.Query(ctx, `SELECT reservation_id FROM gateway_background_responses WHERE state='pending' AND expires_at<=clock_timestamp() ORDER BY expires_at,reservation_id LIMIT $1`, limit)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return 0, err
	}
	var n int64
	var first error
	for _, id := range ids {
		if ctx.Err() != nil {
			return n, ctx.Err()
		}
		state, err := s.SettleBackgroundResponse(ctx, id, BackgroundOutcome{Kind: "expired"})
		if err != nil {
			// One row that keeps failing must not stop the ones behind it.
			if first == nil {
				first = err
			}
			continue
		}
		if state == "expired" {
			n++
		}
	}
	// Ended rows are kept as long as the ledger's archive window, then
	// removed: nothing refers to them once their reservation is decided.
	if _, err := s.pool.Exec(ctx, `DELETE FROM gateway_background_responses WHERE state<>'pending' AND finished_at<clock_timestamp()-interval '31 days'`); err != nil && first == nil {
		first = err
	}
	return n, first
}

// ReleaseBackgroundLease gives a claimed response back before its lease
// ends, when the pass could not observe it (no provider configured, a
// changed connection, an unreachable provider); the next poll stays due
// one interval later.
func (s *Store) ReleaseBackgroundLease(ctx context.Context, reservation, lease string) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_background_responses SET lease_until=NULL,lease='' WHERE reservation_id=$1 AND state='pending' AND lease=$2 AND lease<>''`, reservation, lease)
	return err
}

// NoteBackgroundStatus records the provider status an observation of an
// open response showed (queued or in_progress); a response once seen in
// progress is never released without usage.
func (s *Store) NoteBackgroundStatus(ctx context.Context, reservation, status string) error {
	if status != "in_progress" {
		return nil
	}
	_, err := s.pool.Exec(ctx, `UPDATE gateway_background_responses SET last_status='in_progress' WHERE reservation_id=$1 AND state='pending'`, reservation)
	return err
}

// BackgroundResponseSummary counts tracked responses by state, across the
// installation when team is empty, otherwise only that team's.
func (s *Store) BackgroundResponseSummary(ctx context.Context, team string) (BackgroundResponseSummary, error) {
	var out BackgroundResponseSummary
	err := s.pool.QueryRow(ctx, `SELECT count(*) FILTER(WHERE state='pending'),count(*) FILTER(WHERE state='settled'),count(*) FILTER(WHERE state='released'),count(*) FILTER(WHERE state='unknown'),count(*) FILTER(WHERE state='expired') FROM gateway_background_responses WHERE $1='' OR team_id=$1`, team).Scan(&out.Pending, &out.Settled, &out.Released, &out.Unknown, &out.Expired)
	return out, err
}
