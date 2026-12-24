package store

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

func migrateValuationBackfill(ctx context.Context, tx pgx.Tx) error {
	var applied bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=466)`).Scan(&applied); err != nil || applied {
		return err
	}
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_valuation_backfill (
 id integer PRIMARY KEY CHECK (id=1), usage_cursor bigint NOT NULL CHECK (usage_cursor>=0));
 INSERT INTO gateway_valuation_backfill VALUES(1,0);
 INSERT INTO gateway_schema_migrations(version) VALUES(466)`)
	return err
}

type ValuationBackfillRow struct {
	Event                             UsageEvent
	CapturedRate                      *RateSnapshot
	ProviderModel, Connection, Reason string
	ReservedProvider                  string
	ReservedRate                      *config.QuotaRate
	Proof                             *RevaluationProof
	ReservedAmount                    *string
}

// BackfillValuations scans a fixed number of primary keys in each transaction.
// The shared cursor moves with the valuation, audit and analytics notifications.
func (s *Store) BackfillValuations(ctx context.Context, includeOrdinaryUsage bool, resolve func(ValuationBackfillRow) (UsageValuation, string)) (RevalueResult, error) {
	var result RevalueResult
	ctx = WithAuditActor(ctx, valuationBackfillActor)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	// timeout-policy:fixed yield to live valuation writes on contention even when the background step has time left
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '500ms'`); err != nil {
		return result, err
	}
	var cursor int64
	err = tx.QueryRow(ctx, `SELECT usage_cursor FROM gateway_valuation_backfill WHERE id=1 FOR UPDATE SKIP LOCKED`).Scan(&cursor)
	if err == pgx.ErrNoRows {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	rows, err := tx.Query(ctx, `WITH page AS MATERIALIZED (
 SELECT id,occurred_at,team,organization_id,operation,model,provider,status,input_tokens,output_tokens,
 cached_input_tokens,service_tier,quota_reservation_id,attempts,cache_kind,error_code
 FROM gateway_usage_events WHERE id>$1 ORDER BY id LIMIT 200)
 SELECT p.id,p.occurred_at,p.team,coalesce(p.organization_id,''),p.operation,p.model,p.provider,p.status,
 p.input_tokens,p.output_tokens,p.cached_input_tokens,coalesce(p.service_tier,''),coalesce(p.error_code,''),
 coalesce(v.state,'unvalued'),coalesce(v.reason,'valuation_not_recorded'),sn.body,v.revaluation_proof,
 coalesce(q.provider_id,''),coalesce(q.upstream_model,''),coalesce(q.rate->>'connection',''),q.rate,
 (coalesce(q.actual_units,q.reserved_units)::numeric / 1000000000000)::text,
 ((v.amount_usd IS NULL AND coalesce(v.state,'') <> 'covered') OR v.reason='awaiting_approval')
 AND v.revaluation IS NULL AND coalesce(p.attempts,1)=1 AND coalesce(p.cache_kind,'')=''
 AND (($2 AND p.status BETWEEN 200 AND 299 AND p.provider<>''
       AND coalesce(v.state,'')<>'partial'
       AND coalesce(v.reason,'') NOT IN ('response_model_mismatch','cache_price_unavailable','media_token_unpriced'))
      OR p.error_code='outcome_indeterminate')
 AND NOT EXISTS(SELECT 1 FROM gateway_usage_charge_lines l WHERE l.usage_id=p.id)
 FROM page p LEFT JOIN gateway_usage_valuations v ON v.usage_id=p.id
 LEFT JOIN gateway_usage_rate_snapshots sn ON sn.id=v.rate_snapshot_id
 LEFT JOIN gateway_quota_reservations q ON q.id=p.quota_reservation_id AND q.team_id=p.team
 AND q.organization_id IS NOT DISTINCT FROM p.organization_id
 ORDER BY p.id`, cursor, includeOrdinaryUsage)
	if err != nil {
		return result, err
	}
	var changes []revalueChange
	var last int64
	for rows.Next() {
		var row ValuationBackfillRow
		var change revalueChange
		var eligible *bool
		e := &row.Event
		if err := rows.Scan(&change.ID, &e.At, &e.Team, &e.Organization, &e.Operation, &e.Model, &e.Provider, &e.Status,
			&e.InputTokens, &e.OutputTokens, &e.CachedInputTokens, &e.ServiceTier, &e.ErrorCode, &change.State, &row.Reason,
			&row.CapturedRate, &row.Proof, &row.ReservedProvider, &row.ProviderModel, &row.Connection, &row.ReservedRate, &row.ReservedAmount, &eligible); err != nil {
			rows.Close()
			return result, err
		}
		last = change.ID
		if eligible == nil || !*eligible {
			continue
		}
		result.Count++
		value, source := resolve(row)
		if value.Rate == nil || value.AmountUSD == nil {
			result.Skipped++
			continue
		}
		change.Team, change.Organization, change.Reason = e.Team, e.Organization, row.Reason
		change.Value, change.Source = value, source
		changes = append(changes, change)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return result, err
	}
	if len(changes) > 0 {
		if err := writeRevaluations(ctx, tx, changes, &result); err != nil {
			return result, err
		}
		// Audit per owning organization and save proof in the valuation revision.
		counts := make(map[string]int)
		for _, change := range changes {
			counts[change.Organization]++
		}
		for org, count := range counts {
			target, err := json.Marshal(struct {
				After, Through int64
				Changed        int
			}{cursor, last, count})
			if err != nil {
				return result, err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id,organization_id)
 VALUES('valuation.backfill',$1,$2,'valuation-backfill',NULLIF($3,''))`, string(target), auditActor(ctx), org); err != nil {
				return result, err
			}
		}
	}
	// Restart the scan after the high-water mark. An unresolved row can gain
	// evidence later, for example after an operator publishes a price.
	if last != cursor {
		if _, err := tx.Exec(ctx, `UPDATE gateway_valuation_backfill SET usage_cursor=$1 WHERE id=1`, last); err != nil {
			return result, err
		}
	}
	return result, tx.Commit(ctx)
}

func migrateTraceEstimatedCost(ctx context.Context, tx pgx.Tx) error {
	var applied bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=467)`).Scan(&applied); err != nil || applied {
		return err
	}
	// The old constraints imply the new constraints for every stored row.
	// NOT VALID avoids scanning traffic tables during the schema upgrade.
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_spans
 DROP CONSTRAINT gateway_spans_cost_state_check,
 ADD CONSTRAINT gateway_spans_cost_state_check CHECK(cost_state IN('known','estimated','partial','unknown','none')) NOT VALID;
 ALTER TABLE gateway_spans_retained
 DROP CONSTRAINT gateway_spans_retained_cost_state_check,
 ADD CONSTRAINT gateway_spans_retained_cost_state_check CHECK(cost_state IN('known','estimated','partial','unknown','none')) NOT VALID;
 ALTER TABLE gateway_trace_summaries
 DROP CONSTRAINT gateway_trace_summaries_cost_state_check,
 ADD CONSTRAINT gateway_trace_summaries_cost_state_check CHECK(cost_state IN('known','estimated','partial','unknown','none')) NOT VALID;
 ALTER TABLE gateway_session_summaries
 DROP CONSTRAINT gateway_session_summaries_cost_state_check,
 ADD CONSTRAINT gateway_session_summaries_cost_state_check CHECK(cost_state IN('known','estimated','partial','unknown','none')) NOT VALID;
 ALTER TABLE gateway_session_org_summaries
 DROP CONSTRAINT gateway_session_org_summaries_cost_state_check,
 ADD CONSTRAINT gateway_session_org_summaries_cost_state_check CHECK(cost_state IN('known','estimated','partial','unknown','none')) NOT VALID;
 ALTER TABLE gateway_durable_usage DROP CONSTRAINT gateway_durable_usage_charge_resolution_check,
 ADD CONSTRAINT gateway_durable_usage_charge_resolution_check
 CHECK(charge_resolution IS NULL OR charge_resolution IN('finalized','decided_elsewhere','recovered_measurement','recovered_held','recovered_estimate')) NOT VALID;
 INSERT INTO gateway_schema_migrations(version) VALUES(467)`)
	return err
}
