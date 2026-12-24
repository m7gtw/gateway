package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

// JourneyEventLimit bounds the persisted records of one request ID (the newest
// are kept) and the related requests of its trace (the earliest are kept).
const JourneyEventLimit = 20

// JourneyEvent is one persisted usage record plus the savings and valuation
// columns the request log list does not read. Valuation fields are empty when
// the record was never valued (legacy rows or valuation off).
type JourneyEvent struct {
	UsageEvent
	RequestLogDetails
	ValuationState  string       `json:"valuation_state,omitempty"`
	ValuationReason string       `json:"valuation_reason,omitempty"`
	AmountUSD       *string      `json:"amount_usd,omitempty"`
	Revaluation     *Revaluation `json:"revaluation,omitempty"`
	// ChargeLines are the record's provider sends, read only when
	// the caller asks for them (journey_attempt_lines).
	ChargeLines   []ChargeLine `json:"-"`
	usageID       int64
	tagSourcesRaw []byte
}

// JourneyRelated is the safe summary of another request of the same trace:
// identifiers and outcome only, never tags, principals or keys.
type JourneyRelated struct {
	At         time.Time `json:"at"`
	RequestID  string    `json:"request_id"`
	Operation  string    `json:"operation"`
	Model      string    `json:"model"`
	Status     int       `json:"status"`
	DurationMS int64     `json:"duration_ms"`
}

// RequestJourneyRecords is what storage knows about one request ID inside the
// authorized team set. Teams nil means unscoped (global console roles); an
// empty, non-nil slice matches nothing. The team predicate runs in SQL before
// every LIMIT, so another team's rows can neither appear nor consume the bound.
type RequestJourneyRecords struct {
	Events          []JourneyEvent   `json:"events"`
	EventsTruncated bool             `json:"events_truncated"`
	Related         []JourneyRelated `json:"related"`
	RelatedTrunc    bool             `json:"related_truncated"`
	// Reservations and Receipts of the request, only those of the
	// same organization, team and trace as an authorized record.
	Reservations []JourneyReservation `json:"reservations"`
	Receipts     []JourneyReceipt     `json:"receipts"`
}

// JourneyReservation is a budget or token reservation of the request: its
// state, what it held and settled at, and whether it was charged later
// for a period budgets were off (a backfill).
type JourneyReservation struct {
	ID          string     `json:"id"`
	State       string     `json:"state"`
	ReservedUSD string     `json:"reserved_usd,omitempty"`
	SettledUSD  *string    `json:"settled_usd,omitempty"`
	Backfill    bool       `json:"backfill"`
	CreatedAt   time.Time  `json:"created_at"`
	SettledAt   *time.Time `json:"settled_at,omitempty"`
}

// JourneyReceipt is the durable usage receipt of the request: pending while
// it runs, completed with its observation, or indeterminate when the process
// stopped before one.
type JourneyReceipt struct {
	State       string     `json:"state"`
	Reason      string     `json:"reason"`
	AcceptedAt  time.Time  `json:"accepted_at"`
	FinalizedAt *time.Time `json:"finalized_at,omitempty"`
}

// journeyTeamScope: the reader's teams, and of each only the requests
// recorded in its current organization.
var journeyTeamScope = teamScopeRows("e.team", "e.organization_id", "$2")

// RequestJourney returns pgx.ErrNoRows when no authorized record exists, so a
// caller answers the same way for a missing and a foreign request ID.
func (s *Store) RequestJourney(ctx context.Context, requestID string, teams []string, chargeLines bool) (RequestJourneyRecords, error) {
	out := RequestJourneyRecords{Events: []JourneyEvent{}, Related: []JourneyRelated{}, Reservations: []JourneyReservation{}, Receipts: []JourneyReceipt{}}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT e.occurred_at,e.request_id,e.trace_id,e.principal,e.key_id,e.team,e.operation,e.model,e.provider,e.status,e.duration_ms,e.input_tokens,e.output_tokens,e.tags,coalesce(e.owner_kind,''),coalesce(e.owner_id,''),coalesce(e.organization_id,''),coalesce(e.project_id,''),coalesce(e.key_created_by,''),coalesce(e.end_user,''),e.ttfb_ms,coalesce(e.session_id,''),e.attempts,coalesce(e.timeout_kind,''),coalesce(e.requested_model,''),coalesce(e.service_tier,''),coalesce(e.error_code,''),coalesce(e.guardrail_blocked,''),coalesce(e.origin,''),coalesce(e.helper_kind,''),coalesce(e.parent_request_id,''),coalesce(e.batch_id,''),
		coalesce(e.cache_kind,''),e.avoided_input_tokens,e.avoided_output_tokens,e.cached_input_tokens,coalesce(e.auto_route,''),coalesce(e.auto_route_baseline,''),coalesce(e.auto_route_choice,''),coalesce(e.auto_route_reason,''),coalesce(e.auto_route_transition,''),
		coalesce(v.state,''),coalesce(v.reason,''),v.amount_usd::text,e.id,e.tag_sources,e.cache_saving,v.revaluation,v.basis,
		coalesce(v.rate_snapshot_id,''),coalesce(v.revaluation->>'original_rate_snapshot_id',''),coalesce(rate.body->>'confidence','')
		FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id
		LEFT JOIN gateway_usage_rate_snapshots rate ON rate.id=v.rate_snapshot_id
		WHERE e.request_id=$1 AND `+journeyTeamScope+`
		ORDER BY e.occurred_at DESC,e.id DESC LIMIT $3`, requestID, teams, JourneyEventLimit+1)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var j JourneyEvent
		var valuation RequestLogValuation
		e := &j.UsageEvent
		if err := rows.Scan(&e.At, &e.RequestID, &e.TraceID, &e.Principal, &e.KeyID, &e.Team, &e.Operation, &e.Model, &e.Provider, &e.Status, &e.DurationMS, &e.InputTokens, &e.OutputTokens, &e.Tags, &e.OwnerKind, &e.OwnerID, &e.Organization, &e.ProjectID, &e.KeyCreatedBy, &e.EndUser, &e.TTFBMS, &e.SessionID, &e.Attempts, &e.TimeoutKind, &e.RequestedModel, &e.ServiceTier, &e.ErrorCode, &e.GuardrailBlocked, &e.Origin, &e.HelperKind, &e.ParentRequestID, &e.BatchID,
			&e.CacheKind, &e.AvoidedInputTokens, &e.AvoidedOutputTokens, &e.CachedInputTokens, &e.AutoRoute, &e.AutoRouteBaseline, &e.AutoRouteChoice, &e.AutoRouteReason, &e.AutoRouteTransition,
			&j.ValuationState, &j.ValuationReason, &j.AmountUSD, &j.usageID, &j.tagSourcesRaw, &e.CacheSaving, &j.Revaluation, &valuation.Basis,
			&valuation.RateSnapshotID, &valuation.OriginalRateSnapshotID, &valuation.PriceRule); err != nil {
			rows.Close()
			return out, err
		}
		if len(out.Events) == JourneyEventLimit {
			out.EventsTruncated = true
			continue
		}
		if len(j.tagSourcesRaw) > 0 {
			_ = json.Unmarshal(j.tagSourcesRaw, &j.TagSources)
		}
		if j.ValuationState != "" {
			valuation.State, valuation.Reason, valuation.AmountUSD = j.ValuationState, j.ValuationReason, j.AmountUSD
			valuation.Revalued = j.Revaluation != nil
			j.Valuation = &valuation
		}
		out.Events = append(out.Events, j)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
	if len(out.Events) == 0 {
		return out, pgx.ErrNoRows
	}
	// Read newest first so the bound drops the oldest records; answer in
	// chronological order.
	for i, j := 0, len(out.Events)-1; i < j; i, j = i+1, j-1 {
		out.Events[i], out.Events[j] = out.Events[j], out.Events[i]
	}
	if chargeLines {
		// Lines of the records already chosen by the team predicate, in the
		// same snapshot; the frozen rate is never read.
		ids := make([]int64, len(out.Events))
		at := map[int64]int{}
		for i, e := range out.Events {
			ids[i], at[e.usageID] = e.usageID, i
		}
		lines, err := tx.Query(ctx, `SELECT usage_id,attempt,provider,model,outcome,status,final,state,reason,amount_usd::text,input_tokens,output_tokens FROM gateway_usage_charge_lines WHERE usage_id=ANY($1) ORDER BY usage_id,attempt`, ids)
		if err != nil {
			return out, err
		}
		for lines.Next() {
			var id int64
			var l ChargeLine
			if err := lines.Scan(&id, &l.Attempt, &l.Provider, &l.Model, &l.Outcome, &l.Status, &l.Final, &l.State, &l.Reason, &l.AmountUSD, &l.InputTokens, &l.OutputTokens); err != nil {
				lines.Close()
				return out, err
			}
			out.Events[at[id]].ChargeLines = append(out.Events[at[id]].ChargeLines, l)
		}
		lines.Close()
		if err := lines.Err(); err != nil {
			return out, err
		}
	}
	// Match the organization, team and trace together from an authorized
	// record. EXISTS keeps each result unique even when events share a tuple.
	teamsOf := make([]string, len(out.Events))
	tracesOf := make([]string, len(out.Events))
	orgsOf := make([]string, len(out.Events))
	for i, e := range out.Events {
		teamsOf[i], tracesOf[i], orgsOf[i] = e.Team, e.TraceID, e.Organization
	}
	res, err := tx.Query(ctx, `SELECT q.id,q.state,(q.reserved_units::numeric/1e12)::text,CASE WHEN q.actual_units IS NULL THEN NULL ELSE (q.actual_units::numeric/1e12)::text END,coalesce(q.backfill,false),q.created_at,q.settled_at
		FROM gateway_quota_reservations q
		WHERE q.request_id=$1 AND EXISTS (
			SELECT 1 FROM unnest($2::text[],$3::text[],$4::text[]) AS authorized(team_id,trace_id,organization_id)
			WHERE q.team_id=authorized.team_id AND q.trace_id=authorized.trace_id AND coalesce(q.organization_id,'')=authorized.organization_id
		)
		ORDER BY q.created_at LIMIT $5`, requestID, teamsOf, tracesOf, orgsOf, JourneyEventLimit)
	if err != nil {
		return out, err
	}
	for res.Next() {
		var q JourneyReservation
		if err := res.Scan(&q.ID, &q.State, &q.ReservedUSD, &q.SettledUSD, &q.Backfill, &q.CreatedAt, &q.SettledAt); err != nil {
			res.Close()
			return out, err
		}
		out.Reservations = append(out.Reservations, q)
	}
	res.Close()
	if err := res.Err(); err != nil {
		return out, err
	}
	rec, err := tx.Query(ctx, `SELECT d.state,d.reason,d.accepted_at,d.finalized_at FROM gateway_durable_usage d
		WHERE d.request_id=$1 AND EXISTS (
			SELECT 1 FROM unnest($2::text[],$3::text[],$4::text[]) AS authorized(team_id,trace_id,organization_id)
			WHERE d.team=authorized.team_id AND d.trace_id=authorized.trace_id AND coalesce(d.organization_id,'')=authorized.organization_id
		)
		ORDER BY d.accepted_at LIMIT $5`, requestID, teamsOf, tracesOf, orgsOf, JourneyEventLimit)
	if err != nil {
		return out, err
	}
	for rec.Next() {
		var d JourneyReceipt
		if err := rec.Scan(&d.State, &d.Reason, &d.AcceptedAt, &d.FinalizedAt); err != nil {
			rec.Close()
			return out, err
		}
		out.Receipts = append(out.Receipts, d)
	}
	rec.Close()
	if err := rec.Err(); err != nil {
		return out, err
	}
	// The trace of the latest authorized record. Other requests of the trace
	// are read through the same team predicate.
	trace := out.Events[len(out.Events)-1].TraceID
	if trace == "" {
		return out, tx.Commit(ctx)
	}
	related, err := tx.Query(ctx, `SELECT e.occurred_at,e.request_id,e.operation,e.model,e.status,e.duration_ms
		FROM gateway_usage_events e
		WHERE e.trace_id=$1 AND e.request_id<>$3 AND `+journeyTeamScope+`
		ORDER BY e.occurred_at,e.id LIMIT $4`, trace, teams, requestID, JourneyEventLimit+1)
	if err != nil {
		return out, err
	}
	defer related.Close()
	for related.Next() {
		var r JourneyRelated
		if err := related.Scan(&r.At, &r.RequestID, &r.Operation, &r.Model, &r.Status, &r.DurationMS); err != nil {
			return out, err
		}
		if len(out.Related) == JourneyEventLimit {
			out.RelatedTrunc = true
			continue
		}
		out.Related = append(out.Related, r)
	}
	if err := related.Err(); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}
