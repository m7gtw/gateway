package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/durability"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

var ErrDurableUsageUnavailable = durability.ErrUnavailable
var ErrDurableReceiptNotFound = usagerepo.ErrReceiptNotFound

// DurableUsageLease matches the existing receipt schema default. Renewal keeps
// a live operation pending; this interval bounds abandonment after owner loss.
const DurableUsageLease = usagerepo.DurableUsageLease

// A receipt may contain a recovery estimate with no request content or credentials.
// A new ingress always uses a new internal ID, even if X-Request-Id is reused.
func (s *Store) BeginDurableUsage(ctx context.Context, eventID string, e UsageEvent, estimate *UsageValuation) error {
	tags, tagErr := usageTagsJSON(e.Tags)
	if tagErr != nil {
		return ErrConflict
	}
	if !validDurableIdentity(eventID, e) || e.QuotaReservationID != "" && !valuationEventID.MatchString(e.QuotaReservationID) {
		return ErrConflict
	}
	var recoveryEstimate []byte
	if estimate != nil {
		if (!durableEstimate(estimate) && !durablePlanCovered(estimate)) || nonfiniteValuation(estimate) {
			return ErrConflict
		}
		var err error
		var rateID string
		if estimate.Rate != nil {
			body, err := json.Marshal(estimate.Rate)
			if err != nil {
				return err
			}
			hash := sha256.Sum256(body)
			rateID = hex.EncodeToString(hash[:])
		}
		recoveryEstimate, err = json.Marshal(struct {
			*UsageValuation
			RateID string `json:"rate_id,omitempty"`
		}{estimate, rateID})
		if err != nil || len(recoveryEstimate) > 32768 {
			return ErrConflict
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = durableCommitPolicy(ctx, tx); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO gateway_durable_usage(internal_event_id,request_id,trace_id,principal,key_id,team,operation,model,tags,owner_kind,owner_id,end_user,attribution_group,attribution_rule,attribution_version,attribution_source,customer_org,customer_team,customer_member,quota_reservation_id,organization_id,project_id,key_created_by,recovery_estimate) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb,NULLIF($10,''),NULLIF($11,''),NULLIF($12,''),NULLIF($13,''),NULLIF($14,''),NULLIF($15,0),NULLIF($16,''),NULLIF($17,''),NULLIF($18,''),NULLIF($19,''),NULLIF($20,''),NULLIF($21,''),NULLIF($22,''),NULLIF($23,''),$24::jsonb) ON CONFLICT(internal_event_id) DO NOTHING`, eventID, e.RequestID, e.TraceID, e.Principal, e.KeyID, e.Team, e.Operation, e.Model, tags, e.OwnerKind, e.OwnerID, e.EndUser, e.AttributionGroup, e.AttributionRule, e.AttributionVersion, e.AttributionSource, e.CustomerOrg, e.CustomerTeam, e.CustomerMember, e.QuotaReservationID, e.Organization, e.ProjectID, e.KeyCreatedBy, recoveryEstimate)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrConflict
	}
	return tx.Commit(ctx)
}

func validDurableIdentity(id string, e UsageEvent) bool { return usagerepo.ValidDurableIdentity(id, e) }

// synchronous_commit=on overrides an unsafe session default. fsync/storage and
// any replication/storage guarantees still belong to the PostgreSQL operator.
func durableCommitPolicy(ctx context.Context, tx pgx.Tx) error {
	var fsync string
	if err := tx.QueryRow(ctx, `SELECT current_setting('fsync')`).Scan(&fsync); err != nil {
		return err
	}
	if fsync != "on" {
		return ErrDurableUsageUnavailable
	}
	_, err := tx.Exec(ctx, `SET LOCAL synchronous_commit='on'`)
	return err
}

// FinalizeDurableUsage commits observation and receipt state together. Recovery
// may mark an expired receipt indeterminate, but a late original owner can still
// supply its observation. A final fingerprint prevents divergent second writes.
func (s *Store) FinalizeDurableUsage(ctx context.Context, id string, e UsageEvent, v *UsageValuation, uncertain bool) error {
	clearUsageObserver(ctx)
	fingerprint, err := durableFinalPrecheck(id, e, v, uncertain)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = durableCommitPolicy(ctx, tx); err != nil {
		return err
	}
	final, err := lockDurableReceiptTx(ctx, tx, id, e, fingerprint)
	if err != nil {
		return err
	}
	if !final {
		if err = writeDurableFinalTx(ctx, tx, id, e, v, uncertain, fingerprint, ""); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// durableFinalPrecheck refuses a final observation before any I/O and
// returns its fingerprint.
func durableFinalPrecheck(id string, e UsageEvent, v *UsageValuation, uncertain bool) (string, error) {
	if nonfiniteValuation(v) {
		return "", ErrConflict
	}
	if !validDurableIdentity(id, e) || e.Status < 100 || e.Status > 599 || e.DurationMS < 0 {
		return "", ErrConflict
	}
	if e.QuotaReservationID != "" && !valuationEventID.MatchString(e.QuotaReservationID) {
		return "", ErrConflict
	}
	if uncertain && !durableEstimate(v) && !durablePlanCovered(v) && !durableKnownZero(v) {
		return "", ErrConflict
	}
	return usagerepo.FinalFingerprint(e, v, uncertain)
}

func durableKnownZero(v *UsageValuation) bool {
	if v == nil || v.State != "known" || v.AmountUSD == nil ||
		(v.Reason != "provider_error_not_billed" && v.Reason != "cache_hit") {
		return false
	}
	amount, ok := new(big.Rat).SetString(*v.AmountUSD)
	return ok && amount.Sign() == 0
}

func durableEstimate(v *UsageValuation) bool {
	return v != nil && v.State == usagerepo.ValuationEstimated && v.AmountUSD != nil && len(v.Basis) > 0
}

func durablePlanCovered(v *UsageValuation) bool {
	return v != nil && v.State == usagerepo.ValuationCovered && v.Reason == usagerepo.ReasonCoveredBySubscription &&
		v.AmountUSD == nil && v.ListPriceUSD == nil && len(v.Basis) > 0
}

// lockDurableReceiptTx locks the receipt and checks that the final event
// keeps every identity captured with it. final reports a receipt already
// finalized with this same fingerprint (an idempotent repeat).
func lockDurableReceiptTx(ctx context.Context, tx pgx.Tx, id string, e UsageEvent, fingerprint string) (bool, error) {
	var requestID, traceID, principal, keyID, team, operation, model, ownerKind, ownerID, endUser string
	var attrGroup, attrRule, attrSource, customerOrg, customerTeam, customerMember, reservation string
	var organization, project, createdBy string
	var attrVersion int64
	var receiptTags map[string]string
	var final *string
	err := tx.QueryRow(ctx, `SELECT request_id,trace_id,principal,key_id,team,operation,model,final_fingerprint,tags,coalesce(owner_kind,''),coalesce(owner_id,''),coalesce(end_user,''),coalesce(attribution_group,''),coalesce(attribution_rule,''),coalesce(attribution_version,0),coalesce(attribution_source,''),coalesce(customer_org,''),coalesce(customer_team,''),coalesce(customer_member,''),coalesce(quota_reservation_id,''),coalesce(organization_id,''),coalesce(project_id,''),coalesce(key_created_by,'') FROM gateway_durable_usage WHERE internal_event_id=$1 FOR UPDATE`, id).Scan(&requestID, &traceID, &principal, &keyID, &team, &operation, &model, &final, &receiptTags, &ownerKind, &ownerID, &endUser, &attrGroup, &attrRule, &attrVersion, &attrSource, &customerOrg, &customerTeam, &customerMember, &reservation, &organization, &project, &createdBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrDurableReceiptNotFound
	}
	if err != nil {
		return false, err
	}
	if !usageTagsEqual(receiptTags, e.Tags) {
		return false, ErrConflict
	}
	if requestID != e.RequestID || traceID != e.TraceID || principal != e.Principal || keyID != e.KeyID || team != e.Team || operation != e.Operation || model != e.Model || ownerKind != e.OwnerKind || ownerID != e.OwnerID || endUser != e.EndUser || organization != e.Organization || project != e.ProjectID || createdBy != e.KeyCreatedBy {
		return false, ErrConflict
	}
	// The attribution is captured once with the receipt; the
	// final event can never move the request to another group.
	if attrGroup != e.AttributionGroup || attrRule != e.AttributionRule || attrVersion != e.AttributionVersion || attrSource != e.AttributionSource {
		return false, ErrConflict
	}
	// So is the customer: the final event cannot bill another one.
	if customerOrg != e.CustomerOrg || customerTeam != e.CustomerTeam || customerMember != e.CustomerMember {
		return false, ErrConflict
	}
	// And the reservation it was admitted under: the event
	// cannot claim another request's budget charge.
	if reservation != e.QuotaReservationID {
		return false, ErrConflict
	}
	if final != nil {
		if *final != fingerprint {
			return false, ErrConflict
		}
		return true, nil
	}
	return false, nil
}

// writeDurableFinalTx records the event and its valuation and finalizes
// the locked receipt. resolution, when set, records how the linked budget
// charge was decided; a decision recorded earlier is kept.
func writeDurableFinalTx(ctx context.Context, tx pgx.Tx, id string, e UsageEvent, v *UsageValuation, uncertain bool, fingerprint, resolution string) error {
	if err := insertDurableEvent(ctx, tx, id, e, v); err != nil {
		return err
	}
	state, reason := "completed", "observation_recorded"
	if uncertain {
		state, reason = "indeterminate", "execution_or_delivery_uncertain"
	}
	_, err := tx.Exec(ctx, `UPDATE gateway_durable_usage SET state=$2,reason=$3,updated_at=clock_timestamp(),finalized_at=clock_timestamp(),provider=$4,status=$5,duration_ms=$6,input_tokens=$7,output_tokens=$8,final_fingerprint=$9,charge_resolution=COALESCE(charge_resolution,NULLIF($10,'')) WHERE internal_event_id=$1`, id, state, reason, e.Provider, e.Status, e.DurationMS, e.InputTokens, e.OutputTokens, fingerprint, resolution)
	return err
}

func insertDurableEvent(ctx context.Context, tx pgx.Tx, id string, e UsageEvent, v *UsageValuation) error {
	tags, tagErr := usageTagsJSON(e.Tags)
	if tagErr != nil {
		return ErrConflict
	}
	// Match the existing valuation-event identity representation for compatibility.
	fingerprint, err := usagerepo.EventFingerprint(e, v)
	if err != nil {
		return err
	}
	var usageID int64
	splitInput, splitRead, splitWrite, splitWrite1h := usageTokenSplit(e, v)
	savedCost, savedLatency, saving := cacheSavingColumns(e)
	// A late original owner: recovery may have recorded the request
	// as indeterminate; the real observation replaces that placeholder (its
	// valuation and lines go with it), under the receipt lock taken above.
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_usage_events WHERE internal_event_id=$1 AND event_fingerprint IS NULL AND error_code='outcome_indeterminate' AND input_tokens IS NULL`, id); err != nil {
		return err
	}
	err = tx.QueryRow(ctx, `INSERT INTO gateway_usage_events(internal_event_id,event_fingerprint,occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens,tags,owner_kind,owner_id,end_user,ttfb_ms,session_id,attempts,cache_kind,avoided_input_tokens,avoided_output_tokens,cached_input_tokens,auto_route,auto_route_baseline,timeout_kind,requested_model,service_tier,error_code,guardrail_blocked,attribution_group,attribution_rule,attribution_version,attribution_source,measured_input_tokens,cache_read_tokens,cache_write_tokens,cache_write_1h_tokens,customer_org,customer_team,customer_member,quota_reservation_id,tag_sources,organization_id,feedback_key,origin,helper_kind,parent_request_id,batch_id,auto_route_choice,auto_route_reason,auto_route_transition,prompt_id,prompt_revision,prompt_source,prompt_label,stream_settle,model_parts,client,saved_cost_usd,saved_latency_ms,cache_saving,project_id,key_created_by) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16::jsonb,NULLIF($17,''),NULLIF($18,''),NULLIF($19,''),$20,NULLIF($21,''),$22,NULLIF($23,''),$24,$25,$26,NULLIF($27,''),NULLIF($28,''),NULLIF($29,''),NULLIF($30,''),NULLIF($31,''),NULLIF($32,''),NULLIF($33,''),NULLIF($34,''),NULLIF($35,''),NULLIF($36,0),NULLIF($37,''),$38,$39,$40,$41,NULLIF($42,''),NULLIF($43,''),NULLIF($44,''),NULLIF($45,''),$46::jsonb,NULLIF($47,''),NULLIF($48,''),NULLIF($49,''),NULLIF($50,''),NULLIF($51,''),NULLIF($52,''),NULLIF($53,''),NULLIF($54,''),NULLIF($55,''),NULLIF($56,''),NULLIF($57,0),NULLIF($58,''),NULLIF($59,''),NULLIF($60,''),$61::jsonb,NULLIF($62,''),$63::numeric,$64,$65::jsonb,NULLIF($66,''),NULLIF($67,'')) RETURNING id`, id, fingerprint, e.At, e.RequestID, e.TraceID, e.Principal, e.KeyID, e.Team, e.Operation, e.Model, e.Provider, e.Status, e.DurationMS, e.InputTokens, e.OutputTokens, tags, e.OwnerKind, e.OwnerID, e.EndUser, e.TTFBMS, e.SessionID, e.Attempts, e.CacheKind, e.AvoidedInputTokens, e.AvoidedOutputTokens, e.CachedInputTokens, e.AutoRoute, e.AutoRouteBaseline, e.TimeoutKind, e.RequestedModel, e.ServiceTier, e.ErrorCode, e.GuardrailBlocked, e.AttributionGroup, e.AttributionRule, e.AttributionVersion, e.AttributionSource, splitInput, splitRead, splitWrite, splitWrite1h, e.CustomerOrg, e.CustomerTeam, e.CustomerMember, e.QuotaReservationID, tagSourcesJSON(e.TagSources), e.Organization, e.FeedbackKey, e.Origin, e.HelperKind, e.ParentRequestID, e.BatchID, e.AutoRouteChoice, e.AutoRouteReason, e.AutoRouteTransition, e.PromptID, e.PromptRevision, e.PromptSource, e.PromptLabel, e.StreamSettle, modelPartsJSON(durableModelParts(v)), e.Client, savedCost, savedLatency, saving, e.ProjectID, e.KeyCreatedBy).Scan(&usageID)
	if err != nil {
		return err
	}
	// The caller's transaction may still roll back: the gateway reads the
	// observation only once the whole write returned without error.
	observeUsageRecord(ctx, usageID, v)
	if v == nil {
		return nil
	}
	var rateID *string
	if v.Rate != nil {
		body, err := json.Marshal(v.Rate)
		if err != nil {
			return err
		}
		if len(body) > 32768 {
			return ErrConflict
		}
		hash := sha256.Sum256(body)
		value := hex.EncodeToString(hash[:])
		rateID = &value
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_usage_rate_snapshots(id,body) VALUES($1,$2) ON CONFLICT(id) DO NOTHING`, value, body); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO gateway_usage_valuations(usage_id,rate_snapshot_id,state,reason,amount_usd,input_amount_usd,output_amount_usd,list_price_usd,revaluation_proof,basis) VALUES($1,$2,$3,$4,$5::numeric,$6::numeric,$7::numeric,$8::numeric,$9,$10)`, usageID, rateID, v.State, v.Reason, v.AmountUSD, v.InputAmountUSD, v.OutputAmountUSD, v.ListPriceUSD, v.RevaluationProof, v.Basis)
	if err != nil {
		return err
	}
	return insertChargeLinesTx(ctx, tx, usageID, v)
}

// RenewDurableUsage extends only pending receipts held by a live owner. It
// never revives recovery results or changes final observations/fingerprints.
func (s *Store) RenewDurableUsage(ctx context.Context, ids []string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	if len(ids) > 1000 {
		return 0, ErrConflict
	}
	for _, id := range ids {
		if !valuationEventID.MatchString(id) {
			return 0, ErrConflict
		}
	}
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_durable_usage SET lease_until=clock_timestamp()+make_interval(secs=>$2) WHERE internal_event_id=ANY($1) AND state='pending'`, ids, DurableUsageLease.Seconds())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// Reconciliation never reconstructs or replays a provider request. SKIP LOCKED
// permits bounded concurrent workers on replicas without blocking finalization.
func (s *Store) ReconcileDurableUsage(ctx context.Context, limit int) (int64, error) {
	if limit < 1 || limit > 500 {
		return 0, ErrConflict
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err = durableCommitPolicy(ctx, tx); err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, `WITH stale AS (SELECT internal_event_id FROM gateway_durable_usage WHERE state='pending' AND lease_until<clock_timestamp() ORDER BY lease_until,internal_event_id LIMIT $1 FOR UPDATE SKIP LOCKED) UPDATE gateway_durable_usage d SET state='indeterminate',reason='lease_expired_no_final_observation',updated_at=clock_timestamp() FROM stale WHERE d.internal_event_id=stale.internal_event_id RETURNING d.internal_event_id`, limit)
	if err != nil {
		return 0, err
	}
	marked := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		marked = append(marked, id)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return 0, err
	}
	// The request of an expired receipt stays in the request log: one
	// row from the receipt, keyed on its internal ID (a repeat adds
	// nothing), with the admission estimate and the original request IDs.
	// The status records unconfirmed delivery. Its budget reservation, if
	// any, is held as unknown, the state an operator can release. For a
	// receipt tied to a single charge, the separate charge worker resolves
	// the reservation from the stored measurement.
	if len(marked) > 0 {
		if _, err = tx.Exec(ctx, `WITH ins AS (INSERT INTO gateway_usage_events(internal_event_id,occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens,error_code,organization_id,project_id,key_created_by,owner_kind,owner_id,quota_reservation_id,tags,end_user,attribution_group,attribution_rule,attribution_version,attribution_source,customer_org,customer_team,customer_member)
  SELECT d.internal_event_id,d.accepted_at,d.request_id,d.trace_id,d.principal,d.key_id,d.team,d.operation,d.model,d.provider,502,GREATEST(0,floor(extract(epoch FROM d.updated_at-d.accepted_at)*1000))::bigint,NULL,NULL,'outcome_indeterminate',d.organization_id,d.project_id,d.key_created_by,d.owner_kind,d.owner_id,d.quota_reservation_id,d.tags,d.end_user,d.attribution_group,d.attribution_rule,d.attribution_version,d.attribution_source,d.customer_org,d.customer_team,d.customer_member
  FROM gateway_durable_usage d WHERE d.internal_event_id=ANY($1)
  ON CONFLICT (internal_event_id) DO NOTHING RETURNING id,request_id,trace_id,internal_event_id,organization_id,team,key_id,quota_reservation_id),
 estimates AS (SELECT ins.id, d.recovery_estimate AS value, d.recovery_estimate->'rate' AS rate, d.recovery_estimate->>'rate_id' AS rate_id
  FROM ins JOIN gateway_durable_usage d USING (internal_event_id) WHERE d.recovery_estimate IS NOT NULL),
 snapshots AS (INSERT INTO gateway_usage_rate_snapshots(id,body)
  SELECT DISTINCT rate_id,rate FROM estimates WHERE rate_id IS NOT NULL
  ON CONFLICT DO NOTHING RETURNING id),
 val AS (INSERT INTO gateway_usage_valuations(usage_id,rate_snapshot_id,state,reason,amount_usd,input_amount_usd,output_amount_usd,basis)
  SELECT e.id,coalesce(s.id,e.rate_id),
    value->>'state',value->>'reason',
    (value->>'amount_usd')::numeric,(value->>'input_amount_usd')::numeric,(value->>'output_amount_usd')::numeric,
    ARRAY(SELECT jsonb_array_elements_text(value->'basis'))
  FROM estimates e LEFT JOIN snapshots s ON s.id=e.rate_id ON CONFLICT DO NOTHING)
UPDATE gateway_quota_reservations q SET state='unknown' FROM ins WHERE q.state='reserved' AND ins.quota_reservation_id IS NULL AND q.request_id=ins.request_id AND q.trace_id=ins.trace_id AND q.team_id=ins.team AND q.key_id=ins.key_id
 AND q.organization_id IS NOT DISTINCT FROM ins.organization_id AND NOT EXISTS(SELECT 1 FROM gateway_quota_measurements m WHERE m.id=q.id)`, marked); err != nil {
			return 0, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return 0, err
	}
	return int64(len(marked)), nil
}

func migrateDurableUsageEstimate(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=468)`).Scan(&exists); err != nil || exists {
		return err
	}
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_durable_usage ADD COLUMN recovery_estimate jsonb;
INSERT INTO gateway_schema_migrations(version) VALUES(468)`)
	return err
}
