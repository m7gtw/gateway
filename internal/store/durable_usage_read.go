package store

import (
	"context"
	"github.com/m7gtw/gateway/internal/config"
	"time"

	"github.com/jackc/pgx/v5"
)

type DurableUsageFilter struct {
	Filter
	RequestID       string
	InternalEventID string
	State           string
	Offset, Limit   int
	// Charges asks for the single charge status.
	Charges bool
	// Scope is the reader's scope (nil: a gateway-wide reader). A receipt
	// records no organization, so the request log row of its request
	// answers: a team's reader gets the receipts of requests made in the
	// team's current organization, an organization administrator those of
	// requests recorded in its organization (requestRows).
	Scope []string
}
type DurableUsageCoverage struct {
	Events        int64 `json:"events"`
	Pending       int64 `json:"pending"`
	Completed     int64 `json:"completed"`
	Indeterminate int64 `json:"indeterminate"`
}
type DurableUsageReceipt struct {
	Tags            map[string]string `json:"tags,omitempty"`
	InternalEventID string            `json:"internal_event_id"`
	AcceptedAt      time.Time         `json:"accepted_at"`
	LeaseUntil      time.Time         `json:"lease_until"`
	UpdatedAt       time.Time         `json:"updated_at"`
	FinalizedAt     *time.Time        `json:"finalized_at"`
	RequestID       string            `json:"request_id"`
	TraceID         string            `json:"trace_id"`
	Principal       string            `json:"principal"`
	KeyID           string            `json:"key_id"`
	Team            string            `json:"team"`
	Operation       string            `json:"operation"`
	Model           string            `json:"model"`
	Provider        string            `json:"provider"`
	State           string            `json:"state"`
	Reason          string            `json:"reason"`
	Status          *int              `json:"status"`
	DurationMS      *int64            `json:"duration_ms"`
	InputTokens     *int64            `json:"input_tokens"`
	OutputTokens    *int64            `json:"output_tokens"`
	// QuotaReservationID and ChargeResolution are the single charge link:
	// the reservation the request was admitted under, and how
	// its settlement was decided (finalized, decided_elsewhere,
	// recovered_measurement, recovered_held); empty while open or unlinked.
	QuotaReservationID string `json:"quota_reservation_id,omitempty"`
	ChargeResolution   string `json:"charge_resolution,omitempty"`
}

// ChargeAccountingSettings echoes the effective charge_accounting.* boot
// settings under their YAML names, so the console reads
// charge_accounting.recovery_batch, not a copy renamed per report. Each
// report fills the keys it explains and leaves the rest out: the durable
// usage report the recovery and background worker bounds, the consistency
// report its tolerance.
type ChargeAccountingSettings struct {
	RecoveryBatch           int    `json:"recovery_batch,omitempty"`
	RecoveryGraceSeconds    int    `json:"recovery_grace_seconds,omitempty"`
	BackgroundPollSeconds   int    `json:"background_poll_seconds,omitempty"`
	BackgroundMaxAgeSeconds int    `json:"background_max_age_seconds,omitempty"`
	ConsistencyToleranceUSD string `json:"consistency_tolerance_usd,omitempty"`
}

// DurableChargeStatus is the single charge of the filtered
// receipts: how many linked charges each outcome holds (the worker's
// bounds are in the report's charge_accounting). Present only while
// single_charge_settlement is on.
type DurableChargeStatus struct {
	// Linked counts receipts admitted under a reservation; AwaitingRecovery
	// those final without a decided charge, which the worker resumes after
	// the grace; Held those the worker held as unknown.
	Linked           int64 `json:"linked"`
	AwaitingRecovery int64 `json:"awaiting_recovery"`
	Recovered        int64 `json:"recovered"`
	Held             int64 `json:"held"`
}

// BackgroundResponsesStatus is the background response tracking
// (quota_background_responses): how many tracked responses each state holds,
// across the installation, or the team's own for a team-scoped session in
// multi-tenant mode (the worker's bounds are in the report's
// charge_accounting). Present only while the flag is on.
type BackgroundResponsesStatus struct {
	BackgroundResponseSummary
}
type DurableUsageReport struct {
	From     time.Time            `json:"from"`
	To       time.Time            `json:"to"`
	Coverage DurableUsageCoverage `json:"coverage"`
	// ChargeAccounting is filled by the handler from the boot settings.
	ChargeAccounting ChargeAccountingSettings   `json:"charge_accounting"`
	Charges          *DurableChargeStatus       `json:"single_charge,omitempty"`
	Background       *BackgroundResponsesStatus `json:"background_responses,omitempty"`
	Items            []DurableUsageReceipt      `json:"items"`
	HasMore          bool                       `json:"has_more"`
	NextOffset       int                        `json:"next_offset"`
}

// durableUsageScope is DurableUsageFilter.Scope over the receipts ($14).
var durableUsageScope = requestRows("gateway_durable_usage.team", "gateway_durable_usage.request_id", "gateway_durable_usage.accepted_at", "gateway_durable_usage.organization_id", "$14")

func (s *Store) DurableUsage(ctx context.Context, f DurableUsageFilter) (DurableUsageReport, error) {
	r := DurableUsageReport{From: f.From, To: f.To, Items: []DurableUsageReceipt{}}
	if config.ValidateUsageTags(f.Tags, config.MaxUsageTagFilters) != nil {
		return r, ErrConflict
	}
	if f.Limit < 1 || f.Limit > 100 || f.Offset < 0 || f.Offset > 10000 || (f.State != "" && f.State != "pending" && f.State != "completed" && f.State != "indeterminate") {
		return r, ErrConflict
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return r, err
	}
	defer tx.Rollback(ctx)
	where := `accepted_at >= $1 AND accepted_at < $2 AND ($3='' OR principal=$3) AND ($4='' OR model=$4) AND ($5='' OR team=$5) AND ($6='' OR provider=$6) AND ($7='' OR key_id=$7) AND ($8='' OR operation=$8) AND ($9::jsonb='{}'::jsonb OR tags @> $9::jsonb) AND ($10='' OR end_user=$10) AND ($11='' OR state=$11) AND ($12='' OR request_id=$12) AND ($13='' OR internal_event_id=$13) AND ($14::text[] IS NULL OR ` + durableUsageScope + `)`
	args := append(usageArgs(f.Filter), f.State, f.RequestID, f.InternalEventID, f.Scope)
	charges := DurableChargeStatus{}
	err = tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE state='pending'),count(*) FILTER(WHERE state='completed'),count(*) FILTER(WHERE state='indeterminate'),count(*) FILTER(WHERE quota_reservation_id IS NOT NULL),count(*) FILTER(WHERE quota_reservation_id IS NOT NULL AND charge_resolution IS NULL AND state<>'pending'),count(*) FILTER(WHERE charge_resolution IN('recovered_measurement','recovered_estimate')),count(*) FILTER(WHERE charge_resolution='recovered_held') FROM gateway_durable_usage WHERE `+where, args...).Scan(&r.Coverage.Events, &r.Coverage.Pending, &r.Coverage.Completed, &r.Coverage.Indeterminate, &charges.Linked, &charges.AwaitingRecovery, &charges.Recovered, &charges.Held)
	if err != nil {
		return r, err
	}
	if f.Charges {
		r.Charges = &charges
	}
	rows, err := tx.Query(ctx, `SELECT internal_event_id,accepted_at,lease_until,updated_at,finalized_at,request_id,trace_id,principal,key_id,team,operation,model,provider,state,reason,status,duration_ms,input_tokens,output_tokens,tags,coalesce(quota_reservation_id,''),coalesce(charge_resolution,'') FROM gateway_durable_usage WHERE `+where+` ORDER BY accepted_at DESC,internal_event_id LIMIT $15 OFFSET $16`, append(args, f.Limit+1, f.Offset)...)
	if err != nil {
		return r, err
	}
	for rows.Next() {
		var v DurableUsageReceipt
		if err := rows.Scan(&v.InternalEventID, &v.AcceptedAt, &v.LeaseUntil, &v.UpdatedAt, &v.FinalizedAt, &v.RequestID, &v.TraceID, &v.Principal, &v.KeyID, &v.Team, &v.Operation, &v.Model, &v.Provider, &v.State, &v.Reason, &v.Status, &v.DurationMS, &v.InputTokens, &v.OutputTokens, &v.Tags, &v.QuotaReservationID, &v.ChargeResolution); err != nil {
			rows.Close()
			return r, err
		}
		r.Items = append(r.Items, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return r, err
	}
	if len(r.Items) > f.Limit {
		r.Items = r.Items[:f.Limit]
		r.HasMore = true
		r.NextOffset = f.Offset + f.Limit
		if r.NextOffset > 10000 {
			r.HasMore = false
			r.NextOffset = 0
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return r, err
	}
	return r, nil
}
