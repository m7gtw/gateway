package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// QuotaMeasurement is server-observed evidence that the protected protocol
// reached a validated terminal response. A general analytics receipt is not
// evidence of model, pricing category or completion of that quota profile.
type QuotaMeasurement = quotarepo.QuotaMeasurement

// Tokens is the measurement's token split, for pricing.
// RecordQuotaMeasurement commits bounded immutable proof independently before
// settlement. A later settlement commit failure can therefore be reconciled
// from this evidence without guessing from elapsed time or a billing export.
func (s *Store) RecordQuotaMeasurement(ctx context.Context, id string, input, output *int64, unit string, count *int64, responseModel ...string) error {
	if input == nil || output == nil {
		return ErrQuotaProfile
	}
	return s.RecordQuotaTokenMeasurement(ctx, id, config.QuotaTokens{Input: *input, Output: *output}, unit, count, responseModel...)
}

// RecordQuotaTokenMeasurement is RecordQuotaMeasurement with the prompt-cache
// categories of a token measurement.
func (s *Store) RecordQuotaTokenMeasurement(ctx context.Context, id string, t config.QuotaTokens, unit string, count *int64, responseModel ...string) error {
	if !valuationEventID.MatchString(id) || !t.Valid() {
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
	if err = recordQuotaTokenMeasurementTx(ctx, tx, id, t, unit, count, responseModel...); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// recordQuotaTokenMeasurementTx writes the measurement inside a caller's
// transaction with the durable commit policy applied; the single charge of
// a durable finalization records it with its settlement. It
// never commits.
func recordQuotaTokenMeasurementTx(ctx context.Context, tx pgx.Tx, id string, t config.QuotaTokens, unit string, count *int64, responseModel ...string) error {
	if !valuationEventID.MatchString(id) || !t.Valid() {
		return ErrQuotaProfile
	}
	input, output := &t.Input, &t.Output
	var err error
	var rateRaw []byte
	actualModel := ""
	if len(responseModel) > 1 {
		return ErrQuotaProfile
	}
	if len(responseModel) == 1 {
		actualModel = responseModel[0]
	}
	measurement := QuotaMeasurement{ResponseModel: actualModel, ID: id, InputTokens: *input, OutputTokens: *output, Unit: unit, CacheReadTokens: t.CacheRead, CacheWriteTokens: t.CacheWrite, CacheWrite1hTokens: t.CacheWrite1h, ServiceTier: t.ServiceTier, ImageInputTokens: t.Media.InputImage, ImageOutputTokens: t.Media.OutputImage, ModelParts: quotarepo.MeasurementParts(t)}
	var reserved, reservedUnits int64
	var declared []string
	err = tx.QueryRow(ctx, `SELECT provider_id,upstream_model,rate,measurement_unit,measurement_variant,reserved_tokens,reserved_units,coalesce(response_models,'{}') FROM gateway_quota_reservations WHERE id=$1 FOR SHARE`, id).Scan(&measurement.ProviderID, &measurement.UpstreamModel, &rateRaw, &measurement.Unit, &measurement.Variant, &reserved, &reservedUnits, &declared)
	if err != nil {
		return err
	}
	if unit == "" && t.Input+t.Output > reserved {
		measurement.OverrunTokens = t.Input + t.Output - reserved
	}
	if measurement.Unit != unit {
		return ErrQuotaProfile
	}
	if actualModel != "" && (!config.ValidQuotaResponseModelID(actualModel) || unit != "") {
		return ErrQuotaProfile
	}
	if unit != "" {
		if count == nil || *count < 0 || *count > 1000000000000 || *input != 0 || *output != 0 || t.CacheRead != 0 || t.CacheWrite != 0 || t.CacheWrite1h != 0 || t.Media.Any() || len(t.ModelParts()) > 0 {
			return ErrQuotaProfile
		}
		measurement.UnitCount = *count
	}
	if len(rateRaw) > 0 && string(rateRaw) != "null" {
		var rate config.QuotaRate
		if err = json.Unmarshal(rateRaw, &rate); err != nil {
			return err
		}
		if actualModel != "" && !config.QuotaResponseModelAllowed(measurement.UpstreamModel, actualModel, &rate) {
			return ErrQuotaProfile
		}
		measurement.Connection = rate.Connection
		cost, err := config.QuotaMeasuredCost(rate, t, unit, measurement.UnitCount)
		if err != nil {
			return err
		}
		if cost > reservedUnits {
			measurement.OverrunUSD = config.QuotaUSD(cost - reservedUnits)
		}
	}
	// A token-only reservation accepts the response models its target
	// declared at admission, and nothing else.
	if (len(rateRaw) == 0 || string(rateRaw) == "null") && actualModel != "" && !config.QuotaResponseModelAllowed(measurement.UpstreamModel, actualModel, config.QuotaResponseModelRate(nil, measurement.UpstreamModel, declared)) {
		return ErrQuotaProfile
	}
	body, err := json.Marshal(measurement)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(body)
	fp := hex.EncodeToString(sum[:])
	_, err = tx.Exec(ctx, `INSERT INTO gateway_quota_measurements(id,body,fingerprint)VALUES($1,$2,$3)ON CONFLICT DO NOTHING`, id, body, fp)
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23514" {
		// A proof past the table's size bound (many tool-model parts)
		// is refused like any measurement the reservation cannot
		// take: the reservation is held unknown, never charged without
		// the parts that did not fit.
		return ErrQuotaProfile
	}
	if err != nil {
		return err
	}
	var existing string
	if err = tx.QueryRow(ctx, `SELECT fingerprint FROM gateway_quota_measurements WHERE id=$1`, id).Scan(&existing); err != nil {
		return err
	}
	if existing != fp {
		return ErrConflict
	}
	return nil
}
func (s *Store) QuotaMeasurement(ctx context.Context, id string) (QuotaMeasurement, string, error) {
	var m QuotaMeasurement
	var raw []byte
	var fp string
	err := s.pool.QueryRow(ctx, `SELECT body,fingerprint FROM gateway_quota_measurements WHERE id=$1`, id).Scan(&raw, &fp)
	if err != nil {
		return m, "", err
	}
	if err = json.Unmarshal(raw, &m); err != nil {
		return m, "", err
	}
	canonical, err := json.Marshal(m)
	if err != nil {
		return m, "", err
	}
	sum := sha256.Sum256(canonical)
	if fp != hex.EncodeToString(sum[:]) {
		return m, "", ErrConflict
	}
	return m, fp, nil
}
