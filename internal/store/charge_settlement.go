package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Single charge (single_charge_settlement): the quota settlement
// of a request and the finalization of its durable receipt commit in one
// PostgreSQL transaction, so a budget charge never exists without its
// usage event or the other way round. The receipt carries the reservation
// it was admitted under; a receipt whose linked reservation is still open
// after its owner is gone is resumed by the durable usage recovery worker,
// from the recorded quota measurement when there is one, and held as
// unknown otherwise.

// Charge resolutions recorded on a linked receipt.
const (
	// ChargeFinalized: settled in the receipt's finalization transaction.
	ChargeFinalized = "finalized"
	// ChargeDecidedElsewhere: the reservation was already terminal (a
	// reconciliation or an earlier settlement decided it) or is gone.
	ChargeDecidedElsewhere = "decided_elsewhere"
	// ChargeRecoveredMeasurement: the worker settled it from the recorded
	// quota measurement.
	ChargeRecoveredMeasurement = "recovered_measurement"
	// ChargeRecoveredHeld: no measurement proves the usage; the worker
	// held the reservation as unknown, which keeps its reserved amount
	// charged until a reconciliation.
	ChargeRecoveredHeld = "recovered_held"
)

func migrateSingleCharge(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=166)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_durable_usage ADD COLUMN quota_reservation_id TEXT CHECK(quota_reservation_id IS NULL OR quota_reservation_id ~ '^[a-f0-9]{32}$'),
 ADD COLUMN charge_resolution TEXT CHECK(charge_resolution IS NULL OR charge_resolution IN('finalized','decided_elsewhere','recovered_measurement','recovered_held')),
 ADD CONSTRAINT gateway_durable_usage_charge_link CHECK(charge_resolution IS NULL OR quota_reservation_id IS NOT NULL);
ALTER TABLE gateway_usage_events ADD COLUMN quota_reservation_id TEXT CHECK(quota_reservation_id IS NULL OR quota_reservation_id ~ '^[a-f0-9]{32}$');
CREATE INDEX gateway_durable_usage_open_charge ON gateway_durable_usage(updated_at,internal_event_id) WHERE quota_reservation_id IS NOT NULL AND charge_resolution IS NULL;
CREATE INDEX gateway_usage_events_reservation ON gateway_usage_events(quota_reservation_id) WHERE quota_reservation_id IS NOT NULL;
INSERT INTO gateway_schema_migrations(version) VALUES(166)`)
	return err
}

// ChargeSettlement is the quota decision a durable finalization commits
// with its receipt: the measurement when it is known, or why it is not.
type ChargeSettlement struct {
	ReservationID string
	// Tokens is the token measurement (zero tokens for a unit-priced
	// answer); nil when the answer proved none.
	Tokens *config.QuotaTokens
	// Unit and Units are a unit-priced measurement.
	Unit          string
	Units         *int64
	ResponseModel string
	Known         bool
	NoAttempt     bool
}

// FinalizeDurableCharge is FinalizeDurableUsage with the linked quota
// settlement in the same transaction. Either the event, its
// valuation, the measurement, the settlement and the receipt all commit,
// or none does. A repeat with the same final observation is a no-op. A
// reservation another decision already closed keeps that decision (first
// decision wins), and the receipt still records its observation.
func (s *Store) FinalizeDurableCharge(ctx context.Context, id string, e UsageEvent, v *UsageValuation, uncertain bool, c ChargeSettlement) error {
	clearUsageObserver(ctx)
	err := s.finalizeDurableCharge(ctx, id, e, v, uncertain, c)
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "40P01" && ctx.Err() == nil {
		// A deadlock aborted the whole charge before anything committed;
		// one more try keeps an exact charge from becoming a held one.
		err = s.finalizeDurableCharge(ctx, id, e, v, uncertain, c)
	}
	return err
}

func (s *Store) finalizeDurableCharge(ctx context.Context, id string, e UsageEvent, v *UsageValuation, uncertain bool, c ChargeSettlement) error {
	if c.ReservationID == "" || c.ReservationID != e.QuotaReservationID {
		return ErrConflict
	}
	fingerprint, err := durableFinalPrecheck(id, e, v, uncertain)
	if err != nil {
		return err
	}
	// READ COMMITTED like the separate settlement: alert folding must see
	// deliveries committed while it waited on their event lock.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = durableCommitPolicy(ctx, tx); err != nil {
		return err
	}
	// Lock order: receipt, reservation, counters (the recovery worker
	// takes the same order).
	final, err := lockDurableReceiptTx(ctx, tx, id, e, fingerprint)
	if err != nil {
		return err
	}
	if final {
		return tx.Commit(ctx)
	}
	resolution, err := chargeSettleTx(ctx, tx, c)
	if err != nil {
		return err
	}
	if err = writeDurableFinalTx(ctx, tx, id, e, v, uncertain, fingerprint, resolution); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// lockReservationTx locks the reservation and returns its state, empty
// when it no longer exists (archived).
func lockReservationTx(ctx context.Context, tx pgx.Tx, id string) (string, error) {
	var state string
	err := tx.QueryRow(ctx, `SELECT state FROM gateway_quota_reservations WHERE id=$1 FOR UPDATE`, id).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return state, err
}

// lockOpenReservationTx locks the reservation and says whether it is still
// open for this settlement.
func lockOpenReservationTx(ctx context.Context, tx pgx.Tx, id string) (bool, error) {
	state, err := lockReservationTx(ctx, tx, id)
	return state == "reserved", err
}

// measurementRefused classifies an error of the measurement step: anything
// but a database or context failure is the measurement's own refusal (a
// response model, unit or cost the captured rate does not accept), which
// settles as unknown, as the separate path leaves it unsettled.
func measurementRefused(err error) bool {
	var pg *pgconn.PgError
	return !errors.As(err, &pg) && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

// chargeSettleTx records the measurement and settles the reservation, with
// the separate path's decision. A measurement its reservation refuses
// (another model, an unpriced category) settles as unknown, holding the
// reservation, instead of leaving it open; a settlement another decision
// already closed answers ChargeDecidedElsewhere. Each runs under a
// savepoint, so a refusal never aborts the receipt's finalization.
func chargeSettleTx(ctx context.Context, tx pgx.Tx, c ChargeSettlement) (string, error) {
	state, err := lockReservationTx(ctx, tx, c.ReservationID)
	if err != nil {
		return "", err
	}
	known := c.Known && !c.NoAttempt && c.Tokens != nil
	record := func() (bool, error) {
		return savepointWith(ctx, tx, measurementRefused, func(sp pgx.Tx) error {
			return recordQuotaTokenMeasurementTx(ctx, sp, c.ReservationID, *c.Tokens, c.Unit, c.Units, c.ResponseModel)
		})
	}
	if state != "reserved" {
		// Decided already (the recovery worker held it, a reconciliation
		// closed it): the first decision stands, but a late owner's exact
		// measurement is still the evidence a reconciliation needs.
		if known && state != "" {
			if _, err = record(); err != nil {
				return "", err
			}
		}
		return ChargeDecidedElsewhere, nil
	}
	if known {
		refused, err := record()
		if err != nil {
			return "", err
		}
		known = !refused
	}
	refused, err := savepoint(ctx, tx, func(sp pgx.Tx) error {
		return settleChargeTx(ctx, sp, c.ReservationID, c.Tokens, c.Unit, c.Units, known, c.NoAttempt)
	})
	if err != nil {
		return "", err
	}
	if refused {
		// A refusal that left the reservation open (a reconciled charge
		// with no attempt) leaves the resolution empty: the recovery
		// worker settles it later, as the separate path would leave it.
		if state, err = lockReservationTx(ctx, tx, c.ReservationID); err != nil {
			return "", err
		}
		if state == "reserved" {
			return "", nil
		}
		return ChargeDecidedElsewhere, nil
	}
	return ChargeFinalized, nil
}

// settleChargeTx dispatches to the settlement of a unit or token
// measurement exactly as SettleQuotaUnits and SettleQuotaTokens do.
func settleChargeTx(ctx context.Context, tx pgx.Tx, id string, t *config.QuotaTokens, unit string, units *int64, known, noAttempt bool) error {
	if unit != "" {
		zero := int64(0)
		return settleQuotaTx(ctx, tx, id, &zero, &zero, unit, units, known, noAttempt, nil, nil)
	}
	if t == nil {
		return settleQuotaTx(ctx, tx, id, nil, nil, "", nil, known, noAttempt, nil, nil)
	}
	input, output := t.Input, t.Output
	return settleQuotaTx(ctx, tx, id, &input, &output, "", nil, known, noAttempt, nil, t)
}

// savepoint runs fn under a savepoint. A refusal of the financial contract
// (ErrQuotaProfile, ErrConflict) rolls back only fn's writes and reports
// refused; any other error is returned and aborts the caller.
func savepoint(ctx context.Context, tx pgx.Tx, fn func(pgx.Tx) error) (bool, error) {
	return savepointWith(ctx, tx, func(err error) bool { return errors.Is(err, ErrQuotaProfile) || errors.Is(err, ErrConflict) }, fn)
}

// savepointWith is savepoint with its own classification of a refusal.
func savepointWith(ctx context.Context, tx pgx.Tx, refusal func(error) bool, fn func(pgx.Tx) error) (bool, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return false, err
	}
	if err = fn(sp); err != nil {
		if refusal(err) {
			if rollback := sp.Rollback(ctx); rollback != nil {
				return false, rollback
			}
			return true, nil
		}
		_ = sp.Rollback(ctx)
		return false, err
	}
	return false, sp.Commit(ctx)
}

// ResumeDurableCharges resumes up to limit receipts whose linked
// reservation is still open after their owner finished or was lost: the
// receipt is final (completed or indeterminate) and unchanged for grace.
// It never calls a provider and never replays a request. Each receipt is
// its own transaction, locked with SKIP LOCKED, so replicas can run it at
// once and a late owner is never blocked; a resumed receipt is never
// resumed again.
func (s *Store) ResumeDurableCharges(ctx context.Context, limit int, grace time.Duration) (int64, error) {
	if limit < 1 || limit > 500 || grace < time.Minute {
		return 0, ErrConflict
	}
	rows, err := s.pool.Query(ctx, `SELECT internal_event_id FROM gateway_durable_usage WHERE quota_reservation_id IS NOT NULL AND charge_resolution IS NULL AND state<>'pending' AND updated_at<clock_timestamp()-make_interval(secs=>$2) ORDER BY updated_at,internal_event_id LIMIT $1`, limit, grace.Seconds())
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
	var resumed int64
	var first error
	for _, id := range ids {
		if ctx.Err() != nil {
			return resumed, ctx.Err()
		}
		done, err := s.resumeDurableCharge(ctx, id, grace)
		if err != nil {
			// One receipt that keeps failing must not stop the ones behind
			// it: it waits another grace and the pass goes on. The first
			// error is reported for the log.
			if first == nil {
				first = err
			}
			_, _ = s.pool.Exec(ctx, `UPDATE gateway_durable_usage SET updated_at=clock_timestamp() WHERE internal_event_id=$1 AND charge_resolution IS NULL`, id)
			continue
		}
		if done {
			resumed++
		}
	}
	return resumed, first
}

func (s *Store) resumeDurableCharge(ctx context.Context, id string, grace time.Duration) (bool, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if err = durableCommitPolicy(ctx, tx); err != nil {
		return false, err
	}
	var reservation string
	err = tx.QueryRow(ctx, `SELECT quota_reservation_id FROM gateway_durable_usage WHERE internal_event_id=$1 AND quota_reservation_id IS NOT NULL AND charge_resolution IS NULL AND state<>'pending' AND updated_at<clock_timestamp()-make_interval(secs=>$2) FOR UPDATE SKIP LOCKED`, id, grace.Seconds()).Scan(&reservation)
	if errors.Is(err, pgx.ErrNoRows) {
		// Finalized, resumed or locked by its owner or another replica.
		return false, nil
	}
	if err != nil {
		return false, err
	}
	resolution := ChargeDecidedElsewhere
	open, err := lockOpenReservationTx(ctx, tx, reservation)
	if err != nil {
		return false, err
	}
	if open {
		m, proven, err := chargeMeasurementTx(ctx, tx, reservation)
		if err != nil {
			return false, err
		}
		resolution = ChargeRecoveredHeld
		refused, err := savepoint(ctx, tx, func(sp pgx.Tx) error {
			if !proven {
				return settleChargeTx(ctx, sp, reservation, nil, "", nil, false, false)
			}
			if m.Unit != "" {
				units := m.UnitCount
				return settleChargeTx(ctx, sp, reservation, nil, m.Unit, &units, true, false)
			}
			t := m.Tokens()
			return settleChargeTx(ctx, sp, reservation, &t, "", nil, true, false)
		})
		if err != nil {
			return false, err
		}
		switch {
		case refused:
			resolution = ChargeDecidedElsewhere
		default:
			var state string
			if err := tx.QueryRow(ctx, `SELECT state FROM gateway_quota_reservations WHERE id=$1`, reservation).Scan(&state); err != nil {
				return false, err
			}
			if state == "settled" {
				resolution = ChargeRecoveredMeasurement
			}
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_durable_usage SET charge_resolution=$2 WHERE internal_event_id=$1`, id, resolution); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// chargeMeasurementTx reads the recorded measurement of a reservation and
// verifies its fingerprint; a missing or altered one proves nothing.
func chargeMeasurementTx(ctx context.Context, tx pgx.Tx, id string) (QuotaMeasurement, bool, error) {
	var m QuotaMeasurement
	var raw []byte
	var fp string
	err := tx.QueryRow(ctx, `SELECT body,fingerprint FROM gateway_quota_measurements WHERE id=$1`, id).Scan(&raw, &fp)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, false, nil
	}
	if err != nil {
		return m, false, err
	}
	return checkedChargeMeasurement(raw, fp, id)
}

func checkedChargeMeasurement(raw []byte, fp, id string) (QuotaMeasurement, bool, error) {
	var m QuotaMeasurement
	if json.Unmarshal(raw, &m) != nil {
		return m, false, nil
	}
	canonical, err := json.Marshal(m)
	if err != nil {
		return m, false, err
	}
	sum := sha256.Sum256(canonical)
	if fp != hex.EncodeToString(sum[:]) || m.ID != id {
		return m, false, nil
	}
	return m, true, nil
}
