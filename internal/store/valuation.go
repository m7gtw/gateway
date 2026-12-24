package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

type RateSnapshot = usagerepo.RateSnapshot

// PartRateSnapshot and ModelPartValuation price and record the tool models
// of a request.
type PartRateSnapshot = usagerepo.PartRateSnapshot
type ModelPartValuation = usagerepo.ModelPartValuation
type RateSnapshotLongTier = usagerepo.RateSnapshotLongTier
type RateSnapshotServiceTier = usagerepo.RateSnapshotServiceTier
type UsageValuation = usagerepo.UsageValuation

var MediaUnits = usagerepo.MediaUnits

// ImageTokenUnit and ImageTokens price GPT Image answers by token.
const ImageTokenUnit = usagerepo.ImageTokenUnit

type ImageTokens = usagerepo.ImageTokens

var valuationEventID = lazyregexp.New(`^[a-f0-9]{32}$`)

func EvaluateUsage(e UsageEvent, rate *RateSnapshot, ineligible string) UsageValuation {
	return usagerepo.EvaluateUsage(e, rate, ineligible)
}

// RecordValuedUsage commits the event and valuation together. Retrying the same
// internal event is idempotent; a reused ID with different contents is rejected.
// Callers generate this ID independently of X-Request-Id, which may be repeated.
func (s *Store) RecordValuedUsage(ctx context.Context, eventID string, e UsageEvent, v UsageValuation) error {
	clearUsageObserver(ctx)
	if nonfiniteValuation(&v) {
		return ErrConflict
	}
	tags, tagErr := usageTagsJSON(e.Tags)
	if tagErr != nil {
		return ErrConflict
	}

	if !valuationEventID.MatchString(eventID) {
		return errors.New("invalid internal usage ID")
	}
	fp, err := usagerepo.EventFingerprint(e, &v)
	if err != nil {
		return err
	}
	var rateID *string
	var rateJSON []byte
	if v.Rate != nil {
		rateJSON, err = json.Marshal(v.Rate)
		if err != nil {
			return err
		}
		if len(rateJSON) > 32768 {
			return errors.New("rate snapshot too large")
		}
		digest := sha256.Sum256(rateJSON)
		id := hex.EncodeToString(digest[:])
		rateID = &id
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var usageID int64
	splitInput, splitRead, splitWrite, splitWrite1h := usageTokenSplit(e, &v)
	savedCost, savedLatency, saving := cacheSavingColumns(e)
	err = tx.QueryRow(ctx, `INSERT INTO gateway_usage_events (internal_event_id,event_fingerprint,occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens,tags,owner_kind,owner_id,end_user,ttfb_ms,session_id,attempts,cache_kind,avoided_input_tokens,avoided_output_tokens,cached_input_tokens,auto_route,auto_route_baseline,timeout_kind,requested_model,service_tier,error_code,guardrail_blocked,attribution_group,attribution_rule,attribution_version,attribution_source,measured_input_tokens,cache_read_tokens,cache_write_tokens,cache_write_1h_tokens,customer_org,customer_team,customer_member,tag_sources,organization_id,feedback_key,origin,helper_kind,parent_request_id,batch_id,auto_route_choice,auto_route_reason,auto_route_transition,prompt_id,prompt_revision,prompt_source,prompt_label,stream_settle,model_parts,client,saved_cost_usd,saved_latency_ms,cache_saving,project_id,key_created_by) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16::jsonb,NULLIF($17,''),NULLIF($18,''),NULLIF($19,''),$20,NULLIF($21,''),$22,NULLIF($23,''),$24,$25,$26,NULLIF($27,''),NULLIF($28,''),NULLIF($29,''),NULLIF($30,''),NULLIF($31,''),NULLIF($32,''),NULLIF($33,''),NULLIF($34,''),NULLIF($35,''),NULLIF($36,0),NULLIF($37,''),$38,$39,$40,$41,NULLIF($42,''),NULLIF($43,''),NULLIF($44,''),$45::jsonb,NULLIF($46,''),NULLIF($47,''),NULLIF($48,''),NULLIF($49,''),NULLIF($50,''),NULLIF($51,''),NULLIF($52,''),NULLIF($53,''),NULLIF($54,''),NULLIF($55,''),NULLIF($56,0),NULLIF($57,''),NULLIF($58,''),NULLIF($59,''),$60::jsonb,NULLIF($61,''),$62::numeric,$63,$64::jsonb,NULLIF($65,''),NULLIF($66,'')) ON CONFLICT(internal_event_id) DO NOTHING RETURNING id`, eventID, fp, e.At, e.RequestID, e.TraceID, e.Principal, e.KeyID, e.Team, e.Operation, e.Model, e.Provider, e.Status, e.DurationMS, e.InputTokens, e.OutputTokens, tags, e.OwnerKind, e.OwnerID, e.EndUser, e.TTFBMS, e.SessionID, e.Attempts, e.CacheKind, e.AvoidedInputTokens, e.AvoidedOutputTokens, e.CachedInputTokens, e.AutoRoute, e.AutoRouteBaseline, e.TimeoutKind, e.RequestedModel, e.ServiceTier, e.ErrorCode, e.GuardrailBlocked, e.AttributionGroup, e.AttributionRule, e.AttributionVersion, e.AttributionSource, splitInput, splitRead, splitWrite, splitWrite1h, e.CustomerOrg, e.CustomerTeam, e.CustomerMember, tagSourcesJSON(e.TagSources), e.Organization, e.FeedbackKey, e.Origin, e.HelperKind, e.ParentRequestID, e.BatchID, e.AutoRouteChoice, e.AutoRouteReason, e.AutoRouteTransition, e.PromptID, e.PromptRevision, e.PromptSource, e.PromptLabel, e.StreamSettle, modelPartsJSON(v.ModelParts), e.Client, savedCost, savedLatency, saving, e.ProjectID, e.KeyCreatedBy).Scan(&usageID)
	if errors.Is(err, pgx.ErrNoRows) {
		var existing string
		if err = tx.QueryRow(ctx, `SELECT event_fingerprint FROM gateway_usage_events WHERE internal_event_id=$1`, eventID).Scan(&existing); err != nil {
			return err
		}
		if existing != fp {
			return ErrConflict
		}
		return tx.Commit(ctx)
	}
	if err != nil {
		return err
	}
	if rateID != nil {
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_usage_rate_snapshots(id,body) VALUES($1,$2) ON CONFLICT(id) DO NOTHING`, *rateID, rateJSON); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_usage_valuations(usage_id,rate_snapshot_id,state,reason,amount_usd,input_amount_usd,output_amount_usd,list_price_usd,revaluation_proof,basis) VALUES($1,$2,$3,$4,$5::numeric,$6::numeric,$7::numeric,$8::numeric,$9,$10)`, usageID, rateID, v.State, v.Reason, v.AmountUSD, v.InputAmountUSD, v.OutputAmountUSD, v.ListPriceUSD, v.RevaluationProof, v.Basis); err != nil {
		return err
	}
	if err = insertChargeLinesTx(ctx, tx, usageID, &v); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	observeUsageRecord(ctx, usageID, &v)
	return nil
}
