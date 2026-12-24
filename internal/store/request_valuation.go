package store

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
)

// RequestValuation is the valuation of the newest usage record of one request
// ID with its charge lines: the direct lookup the Playground uses
// instead of scanning a time window. teamIDs nil is unscoped (global console
// roles); a non-nil slice limits the record to those teams in SQL, so another
// team's request reads as not found. A record that was never valued reads as
// unvalued, as in the valuation listing.
func (s *Store) RequestValuation(ctx context.Context, requestID string, teamIDs []string) (ValuationRow, error) {
	var item ValuationRow
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return item, err
	}
	defer tx.Rollback(ctx)
	scoped := teamIDs != nil
	if teamIDs == nil {
		teamIDs = []string{}
	}
	var raw []byte
	err = tx.QueryRow(ctx, `SELECT coalesce(e.internal_event_id,''),e.occurred_at,e.request_id,e.trace_id,e.principal,e.key_id,e.team,e.operation,e.model,e.provider,e.status,e.duration_ms,e.input_tokens,e.output_tokens,e.tags,coalesce(v.state,'unvalued'),coalesce(v.reason,'valuation_not_recorded'),v.amount_usd::text,v.input_amount_usd::text,v.output_amount_usd::text,v.rate_snapshot_id,p.body,coalesce(e.service_tier,''),v.list_price_usd::text,v.revaluation,v.basis FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id LEFT JOIN gateway_usage_rate_snapshots p ON p.id=v.rate_snapshot_id WHERE e.request_id=$1 AND (NOT $2 OR `+teamRows("e.team", "e.organization_id", "$3")+`) ORDER BY e.occurred_at DESC,e.id DESC LIMIT 1`, requestID, scoped, teamIDs).Scan(&item.EventID, &item.At, &item.RequestID, &item.TraceID, &item.Principal, &item.KeyID, &item.Team, &item.Operation, &item.Model, &item.Provider, &item.Status, &item.DurationMS, &item.InputTokens, &item.OutputTokens, &item.Tags, &item.State, &item.Reason, &item.AmountUSD, &item.InputAmountUSD, &item.OutputAmountUSD, &item.RateSnapshotID, &raw, &item.ServiceTier, &item.ListPriceUSD, &item.Revaluation, &item.Basis)
	if err != nil {
		return item, err
	}
	if len(raw) > 0 {
		if err = json.Unmarshal(raw, &item.Rate); err != nil {
			return item, err
		}
	}
	items := []ValuationRow{item}
	if err = valuationChargeLines(ctx, tx, items); err != nil {
		return item, err
	}
	return items[0], tx.Commit(ctx)
}
