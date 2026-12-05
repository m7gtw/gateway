package store

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"regexp"
	"time"
)

// RecordQuotaProviderReceipt is called only from validated upstream response
// headers, never from an administrative/client supplied Request ID. A conflicting
// second native ID is rejected and cannot silently rewrite matching evidence.
func (s *Store) RecordQuotaProviderReceipt(ctx context.Context, id, native string) error {
	if !valuationEventID.MatchString(id) || !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`).MatchString(native) {
		return ErrQuotaFinanceInvalid
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = durableCommitPolicy(ctx, tx); e != nil {
		return e
	}
	var exists bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_quota_reservations WHERE id=$1)`, id).Scan(&exists); e != nil {
		return e
	}
	if !exists {
		return ErrQuotaFinanceProof
	}
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_quota_provider_receipts(inference_id,provider_request_id)VALUES($1,$2)ON CONFLICT DO NOTHING`, id, native); e != nil {
		return e
	}
	var previous string
	if e = tx.QueryRow(ctx, `SELECT provider_request_id FROM gateway_quota_provider_receipts WHERE inference_id=$1`, id).Scan(&previous); e != nil && e != pgx.ErrNoRows {
		return e
	}
	if previous != native {
		return ErrConflict
	}
	return tx.Commit(ctx)
}

func (s *Store) QuotaFinanceEvidence(ctx context.Context, id string) (map[string]any, error) {
	if !valuationEventID.MatchString(id) {
		return nil, ErrQuotaFinanceInvalid
	}
	out := map[string]any{"reservation_id": id, "measurement_available": false, "tokens_proven": false}
	var state string
	var rate []byte
	var provider, upstream, unit, variant string
	var archived bool
	e := s.pool.QueryRow(ctx, `SELECT state,rate,provider_id,upstream_model,measurement_unit,measurement_variant,false FROM gateway_quota_reservations WHERE id=$1 UNION ALL SELECT body->>'state',body->'rate',body->>'provider_id',body->>'upstream_model',body->>'measurement_unit',body->>'measurement_variant',true FROM gateway_quota_ledger_archive WHERE id=$1 LIMIT 1`, id).Scan(&state, &rate, &provider, &upstream, &unit, &variant, &archived)
	if e == pgx.ErrNoRows {
		return nil, ErrQuotaFinanceProof
	}
	if e != nil {
		return nil, e
	}
	out["state"] = state
	out["archived"] = archived
	m, fp, e := s.QuotaMeasurement(ctx, id)
	if e != nil && e != pgx.ErrNoRows {
		return nil, e
	}
	if e == nil {
		var capturedRate *config.QuotaRate
		if len(rate) > 0 && string(rate) != "null" {
			capturedRate = &config.QuotaRate{}
			if json.Unmarshal(rate, capturedRate) != nil {
				return nil, ErrQuotaFinanceProof
			}
		}
		if m.ID != id || m.ProviderID != provider || m.UpstreamModel != upstream || m.Unit != unit || m.Variant != variant || !financeMeasurementValid(m, capturedRate) {
			return nil, ErrQuotaFinanceProof
		}
		out["measurement_available"] = true
		out["measurement_fingerprint"] = fp
		out["measurement"] = m
		out["tokens_proven"] = m.Unit == ""
	}
	var native string
	if e = s.pool.QueryRow(ctx, `SELECT provider_request_id FROM gateway_quota_provider_receipts WHERE inference_id=$1`, id).Scan(&native); e != nil && e != pgx.ErrNoRows {
		return nil, e
	}
	if e == nil {
		out["provider_request_id"] = native
	}
	var amount int64
	if e = s.pool.QueryRow(ctx, `SELECT amount_units FROM gateway_quota_charge_reconciliation WHERE reservation_id=$1`, id).Scan(&amount); e != nil && e != pgx.ErrNoRows {
		return nil, e
	}
	if e == nil {
		out["reconciled_charge_usd"] = financeDecimalInt(amount)
		out["budget_basis"] = "operator_attested_provider_charge"
	} else {
		out["budget_basis"] = "reservation_or_measured_estimate"
	}
	// A manual release proves nothing about the provider: the
	// evidence names it, so "released" is never read as "not charged".
	var releasedBy, releaseReason string
	var releasedAt time.Time
	if e = s.pool.QueryRow(ctx, `SELECT actor,reason,released_at FROM gateway_quota_manual_releases WHERE reservation_id=$1`, id).Scan(&releasedBy, &releaseReason, &releasedAt); e != nil && e != pgx.ErrNoRows {
		return nil, e
	}
	if e == nil {
		out["budget_basis"] = "manual_release_unproven"
		out["manual_release"] = map[string]any{"actor": releasedBy, "reason": releaseReason, "released_at": releasedAt, "provider_may_have_charged": true}
		charge, ce := scanQuotaReleaseCharge(s.pool.QueryRow(ctx, `SELECT `+quotaReleaseChargeColumns+` FROM gateway_quota_release_charges WHERE reservation_id=$1`, id))
		if ce != nil && ce != pgx.ErrNoRows {
			return nil, ce
		}
		if ce == nil {
			// The provider's charge arrived and was attested: the release
			// is no longer unproven, and the charge is its budget.
			out["budget_basis"] = "manual_release_charge_attested"
			out["reconciled_charge_usd"] = charge.ChargedUSD
			out["released_charge"] = charge
		}
	}
	return out, nil
}
