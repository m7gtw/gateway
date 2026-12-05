package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"sort"
)

type QuotaReconcileInput = quotarepo.QuotaReconcileInput
type QuotaReconcileResult = quotarepo.QuotaReconcileResult

// ReconcileQuotaReservation trusts only an immutable validated quota-profile
// measurement with the internal identity and captured connection/model. A statement, client Request ID, timeout,
// elapsed window or zero invoice charge cannot prove absence of provider work.
func (s *Store) ReconcileQuotaReservation(ctx context.Context, in QuotaReconcileInput, requestID string) (QuotaReconcileResult, error) {
	out := QuotaReconcileResult{ID: in.ID, ReservationID: in.ReservationID, State: "settled"}
	if !financeID(in.ID) || !valuationEventID.MatchString(in.ReservationID) || len(in.MeasurementFingerprint) != 64 || in.Version < 0 {
		return out, ErrQuotaFinanceInvalid
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if e = durableCommitPolicy(ctx, tx); e != nil {
		return out, e
	}
	if e = quotaAdminTx(ctx, tx); e != nil {
		return out, e
	}
	out.Version, e = financeVersionTx(ctx, tx)
	if e != nil {
		return out, e
	}
	var previousID, previousFP string
	e = tx.QueryRow(ctx, `SELECT id,receipt_fingerprint,evidence_fingerprint FROM gateway_quota_reconciliation WHERE reservation_id=$1`, in.ReservationID).Scan(&previousID, &previousFP, &out.EvidenceFingerprint)
	if e == nil {
		if previousID != in.ID || previousFP != in.MeasurementFingerprint {
			return out, ErrConflict
		}
		out.Idempotent = true
		return out, tx.Commit(ctx)
	}
	if !errors.Is(e, pgx.ErrNoRows) {
		return out, e
	}
	if out.Version != in.Version {
		return out, ErrConflict
	}
	var measurement QuotaMeasurement
	var measurementRaw []byte
	var measurementFP string
	e = tx.QueryRow(ctx, `SELECT body,fingerprint FROM gateway_quota_measurements WHERE id=$1 FOR SHARE`, in.ReservationID).Scan(&measurementRaw, &measurementFP)
	if errors.Is(e, pgx.ErrNoRows) {
		return out, ErrQuotaFinanceProof
	}
	if e != nil {
		return out, e
	}
	if e = json.Unmarshal(measurementRaw, &measurement); e != nil {
		return out, ErrQuotaFinanceProof
	}
	canonical, e := json.Marshal(measurement)
	if e != nil {
		return out, e
	}
	digest := sha256.Sum256(canonical)
	if measurementFP != in.MeasurementFingerprint || measurementFP != hex.EncodeToString(digest[:]) || measurement.ID != in.ReservationID || measurement.InputTokens < 0 || measurement.OutputTokens < 0 || measurement.InputTokens > 100000000 || measurement.OutputTokens > 100000000 || measurement.UnitCount < 0 || measurement.UnitCount > 1000000000000 {
		return out, ErrQuotaFinanceProof
	}
	input, output := &measurement.InputTokens, &measurement.OutputTokens
	var reservationModel, reservationProvider, state, measurementUnit, measurementVariant string
	var chargeRaw, rateRaw, alertsRaw, partRatesRaw []byte
	e = tx.QueryRow(ctx, `SELECT upstream_model,provider_id,state,charges,rate,alert_policies,measurement_unit,measurement_variant,part_rates FROM gateway_quota_reservations WHERE id=$1 FOR UPDATE`, in.ReservationID).Scan(&reservationModel, &reservationProvider, &state, &chargeRaw, &rateRaw, &alertsRaw, &measurementUnit, &measurementVariant, &partRatesRaw)
	if errors.Is(e, pgx.ErrNoRows) {
		return out, ErrQuotaFinanceProof
	}
	if e != nil {
		return out, e
	}
	if measurement.UpstreamModel != reservationModel || measurement.ProviderID != reservationProvider || measurement.Unit != measurementUnit || measurement.Variant != measurementVariant || (state != "unknown" && state != "reserved") {
		return out, ErrQuotaFinanceProof
	}
	var charges []quotaCharge
	if e = json.Unmarshal(chargeRaw, &charges); e != nil {
		return out, e
	}
	var units int64
	var capturedRate *config.QuotaRate
	if len(rateRaw) > 0 && string(rateRaw) != "null" {
		var rate config.QuotaRate
		if e = json.Unmarshal(rateRaw, &rate); e != nil {
			return out, e
		}
		if rate.Connection != measurement.Connection || rate.Unit != measurement.Unit || rate.Variant != measurement.Variant {
			return out, ErrQuotaFinanceProof
		}
		capturedRate = &rate
		units, e = config.QuotaMeasuredCost(rate, measurement.Tokens(), measurement.Unit, measurement.UnitCount)
		if e != nil {
			return out, ErrQuotaFinanceProof
		}
	}
	if !financeMeasurementValid(measurement, capturedRate) {
		return out, ErrQuotaFinanceProof
	}
	// The other models the request reached, each at the rate the
	// reservation captured for it, as the request path settles them
	//; a part no captured rate prices cannot be reconciled.
	measured := measurement.Tokens()
	var partTokens int64
	if len(measured.ModelParts()) > 0 {
		captured, err := decodeQuotaPartRates(partRatesRaw)
		if err != nil {
			return out, err
		}
		extraTokens, extraUnits, priced := quotaPartsCost(&measured, captured, capturedRate != nil)
		if !priced || measurement.Unit != "" {
			return out, ErrQuotaFinanceProof
		}
		partTokens, units = extraTokens, units+extraUnits
	}
	var billed *int64
	var billedUnits int64
	be := tx.QueryRow(ctx, `SELECT amount_units FROM gateway_quota_charge_reconciliation WHERE reservation_id=$1`, in.ReservationID).Scan(&billedUnits)
	if be == nil {
		billed = &billedUnits
	} else if !errors.Is(be, pgx.ErrNoRows) {
		return out, be
	}
	sort.Slice(charges, func(i, j int) bool { return quotaCounterKey(charges[i]) < quotaCounterKey(charges[j]) })
	for _, c := range charges {
		actual := units
		baseline := c.Reserved
		if billed != nil && !quotaTokenDimension(c.Dimension) {
			actual = *billed
			baseline = *billed
		}
		if quotaTokenDimension(c.Dimension) {
			actual = *input + *output + partTokens
		}
		tag, e := tx.Exec(ctx, `UPDATE gateway_quota_counters SET used=used-$1+$2 WHERE subject=$3 AND subject_id=$4 AND dimension=$5 AND window_start=$6 AND used >=$1 AND used-$1<=9223372036854775807-$2`, baseline, actual, c.Subject, c.SubjectID, c.Dimension, c.Window)
		if e != nil {
			return out, e
		}
		if tag.RowsAffected() != 1 {
			return out, ErrConflict
		}
	}
	evidence := map[string]any{"reservation_id": in.ReservationID, "measurement_fingerprint": measurementFP, "input_tokens": *input, "output_tokens": *output, "rate": json.RawMessage(rateRaw), "charges": charges, "estimated_units": units, "proof": "server_validated_quota_measurement"}
	if measurement.ServiceTier != "" {
		// The tier that priced the measurement; absent otherwise, so
		// earlier evidence keeps its fingerprint.
		evidence["service_tier"] = measurement.ServiceTier
	}
	if len(measurement.ModelParts) > 0 {
		// The other models it charged; absent otherwise.
		evidence["model_parts"] = measurement.ModelParts
	}
	raw, e := json.Marshal(evidence)
	if e != nil {
		return out, e
	}
	fp := sha256.Sum256(raw)
	out.EvidenceFingerprint = hex.EncodeToString(fp[:])
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_quota_reconciliation(id,reservation_id,evidence_fingerprint,receipt_fingerprint,body,actor,request_id)VALUES($1,$2,$3,$4,$5,$6,$7)`, in.ID, in.ReservationID, out.EvidenceFingerprint, measurementFP, raw, auditActor(ctx), requestID); e != nil {
		return out, e
	}
	// The ledger's actual amount must agree with the counters. An earlier
	// provider-charge attestation owns USD even after token/unit proof arrives;
	// the measured estimate remains in the immutable reconciliation evidence.
	committedUnits := units
	if billed != nil {
		committedUnits = *billed
	}
	var actualMeasurement *int64
	if measurement.Unit != "" {
		actualMeasurement = &measurement.UnitCount
	}
	if _, e = tx.Exec(ctx, `UPDATE gateway_quota_reservations SET state='settled',input_tokens=$2,output_tokens=$3,actual_units=$4,actual_measurement=$5,settled_at=clock_timestamp() WHERE id=$1`, in.ReservationID, *input, *output, committedUnits, actualMeasurement); e != nil {
		return out, e
	}
	out.Version++
	if _, e = tx.Exec(ctx, `UPDATE gateway_quota_finance_state SET version=$1 WHERE id=1`, out.Version); e != nil {
		return out, e
	}
	if e = financeAuditTx(ctx, tx, "quota.reservation.reconcile", in.ReservationID, requestID, out.Version); e != nil {
		return out, e
	}
	// Alert emission uses the immutable policy snapshot captured at admission.
	if len(alertsRaw) > 0 {
		policies, decodeErr := decodeQuotaCapturedPolicies(alertsRaw)
		if decodeErr != nil {
			e = decodeErr
			return out, e
		}
		if e = quotaAlertsTx(ctx, tx, policies, charges, "settlement", requestID, ""); e != nil {
			return out, e
		}
	}
	return out, tx.Commit(ctx)
}
func financeID(id string) bool { return quotarepo.FinanceID(id) }
