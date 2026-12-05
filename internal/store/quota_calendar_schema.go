package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

var errCalendarHistory = errors.New("calendar budget history is invalid or exceeds the supported accounting bounds")

const calendarHistoryPage = 128
const calendarHistoryRowBytes = 1 << 20

// This checks each monetary subject independently; token-only subjects do not
// acquire a monetary obligation. Existing rows are explicitly legacy, while a
// new old-binary INSERT receives true and fails before provider submission.
const calendarChargeShapeSQL = `CREATE FUNCTION gateway_calendar_charge_shape(charges JSONB) RETURNS BOOLEAN LANGUAGE SQL IMMUTABLE AS $$
 SELECT jsonb_typeof(charges)='array'
 AND EXISTS(SELECT 1 FROM jsonb_array_elements(charges) c WHERE c->>'dimension'='day')
 AND NOT EXISTS(
   SELECT c->>'subject',c->>'subject_id' FROM jsonb_array_elements(charges) c
   WHERE c->>'dimension' NOT IN('tokens','tokens_day')
   GROUP BY c->>'subject',c->>'subject_id'
   HAVING count(*)<>5
     OR count(*) FILTER(WHERE c->>'dimension'='day')<>1
     OR count(*) FILTER(WHERE c->>'dimension'='week')<>1
     OR count(*) FILTER(WHERE c->>'dimension'='month')<>1
     OR count(*) FILTER(WHERE c->>'dimension'='quarter')<>1
     OR count(*) FILTER(WHERE c->>'dimension'='year')<>1)
$$`

func migrateCalendarBudgets(ctx context.Context, tx pgx.Tx) error {
	// Operational quiescence is mandatory. These locks additionally provide one
	// consistent adoption snapshot; they do not fence an old writer's UPDATE
	// after this transaction commits.
	if _, err := tx.Exec(ctx, `LOCK TABLE gateway_quota_reservations,gateway_quota_ledger_archive,gateway_quota_charge_reconciliation,gateway_quota_counters IN ACCESS EXCLUSIVE MODE`); err != nil {
		return err
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return err
	}
	return migrateCalendarBudgetsAt(ctx, tx, now)
}

// The caller holds the migration's quiesced history locks. Keeping window
// derivation behind one captured clock also permits deterministic boundary
// fixtures without replacing PostgreSQL or exposing an operator clock knob.
func migrateCalendarBudgetsAt(ctx context.Context, tx pgx.Tx, now time.Time) error {
	for _, sql := range []string{
		`ALTER TABLE gateway_quota_state ADD COLUMN base_calendar_periods_present BOOLEAN NOT NULL DEFAULT false`,
		`ALTER TABLE gateway_quota_counters DROP CONSTRAINT gateway_quota_counters_dimension_check; ALTER TABLE gateway_quota_counters ADD CONSTRAINT gateway_quota_counters_dimension_check CHECK(dimension IN('tokens','tokens_day','day','week','month','quarter','year'))`,
		`ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_reservations_charges_check; ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_reservations_charges_check CHECK(jsonb_typeof(charges)='array' AND jsonb_array_length(charges)<=49 AND octet_length(charges::text)<=32768)`,
		`ALTER TABLE gateway_quota_reservations ADD COLUMN calendar_captured BOOLEAN NOT NULL DEFAULT false; ALTER TABLE gateway_quota_reservations ALTER COLUMN calendar_captured SET DEFAULT true`,
		calendarChargeShapeSQL,
		`ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_calendar_shape CHECK(NOT calendar_captured OR rate IS NULL OR rate='null'::jsonb OR gateway_calendar_charge_shape(charges))`,
		`CREATE TEMP TABLE gateway_calendar_seed(subject TEXT NOT NULL,subject_id TEXT NOT NULL,dimension TEXT NOT NULL,window_start TIMESTAMPTZ NOT NULL,amount NUMERIC NOT NULL) ON COMMIT DROP`,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return err
		}
	}
	if err := adoptCalendarHistory(ctx, tx, now); err != nil {
		return err
	}
	// NUMERIC aggregation cannot overflow early or silently saturate. The final
	// cast rejects a history the existing BIGINT accounting cannot represent.
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_quota_counters(subject,subject_id,dimension,window_start,used) SELECT subject,subject_id,dimension,window_start,sum(amount)::bigint FROM gateway_calendar_seed GROUP BY subject,subject_id,dimension,window_start`); err != nil {
		return errCalendarHistory
	}
	_, err := tx.Exec(ctx, `INSERT INTO gateway_schema_migrations(version)VALUES(120)`)
	return err
}

type calendarLedger struct {
	ID            string          `json:"id"`
	State         string          `json:"state"`
	CreatedAt     time.Time       `json:"created_at"`
	ReservedUnits *int64          `json:"reserved_units"`
	ActualUnits   *int64          `json:"actual_units"`
	Rate          json.RawMessage `json:"rate"`
	Charges       []quotaCharge   `json:"charges"`
}
type calendarMoneyPair struct{ day, month *quotaCharge }
type calendarOpenUpdate struct {
	id      string
	charges []byte
}

// Rows stream one bounded body at a time. Only a bounded page of projected
// seeds/open updates is held after decoding; no archive/body collection grows
// with the operator's ledger. Every archived fingerprint is checked before its
// dates/amounts can influence whether it contributes to a current window.
func adoptCalendarHistory(ctx context.Context, tx pgx.Tx, now time.Time) error {
	lastID, lastOrigin, previousID := "", "", ""
	for {
		rows, err := tx.Query(ctx, `WITH ledger AS (
 SELECT 'hot'::text AS origin,id,to_jsonb(r) AS body,''::text AS fingerprint FROM gateway_quota_reservations r
 UNION ALL SELECT 'archive',id,body,fingerprint FROM gateway_quota_ledger_archive)
 SELECT l.origin,l.id,CASE WHEN octet_length(l.body::text)<=$3 THEN l.body ELSE NULL END,l.fingerprint,c.amount_units
 FROM ledger l LEFT JOIN gateway_quota_charge_reconciliation c ON c.reservation_id=l.id
 WHERE(l.id,l.origin)>($1,$2) ORDER BY l.id,l.origin LIMIT $4`, lastID, lastOrigin, calendarHistoryRowBytes, calendarHistoryPage)
		if err != nil {
			return err
		}
		count := 0
		seeds := [][]any{}
		updates := []calendarOpenUpdate{}
		for rows.Next() {
			if err := ctx.Err(); err != nil {
				rows.Close()
				return err
			}
			var origin, id, fingerprint string
			var raw []byte
			var reconciled *int64
			if err = rows.Scan(&origin, &id, &raw, &fingerprint, &reconciled); err != nil {
				rows.Close()
				return err
			}
			if id == previousID || len(raw) == 0 || len(raw) > calendarHistoryRowBytes {
				rows.Close()
				return errCalendarHistory
			}
			previousID, lastID, lastOrigin = id, id, origin
			count++
			if origin == "archive" {
				digest := sha256.Sum256(raw)
				if fingerprint != hex.EncodeToString(digest[:]) {
					rows.Close()
					return errCalendarHistory
				}
			}
			var record calendarLedger
			if json.Unmarshal(raw, &record) != nil || record.ID != id || record.CreatedAt.IsZero() {
				rows.Close()
				return errCalendarHistory
			}
			pairs, amount, e := calendarHistoryMoney(record, reconciled)
			if e != nil {
				rows.Close()
				return e
			}
			if origin == "archive" && record.State != "settled" && record.State != "released" {
				rows.Close()
				return errCalendarHistory
			}
			modern := append([]quotaCharge(nil), record.Charges...)
			keys := make([]string, 0, len(pairs))
			for key := range pairs {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				pair := pairs[key]
				for _, dimension := range []string{"week", "quarter", "year"} {
					window, _ := quotaWindow(pair.day.Window, dimension)
					current, _ := quotaWindow(now, dimension)
					if !window.Equal(current) {
						continue
					}
					seeds = append(seeds, []any{pair.day.Subject, pair.day.SubjectID, dimension, window, amount})
					if origin == "hot" && (record.State == "reserved" || record.State == "unknown") {
						modern = append(modern, quotaCharge{Subject: pair.day.Subject, SubjectID: pair.day.SubjectID, Dimension: dimension, Window: window, Reserved: *record.ReservedUnits})
					}
				}
			}
			if len(modern) != len(record.Charges) {
				body, e := json.Marshal(modern)
				if e != nil || len(modern) > quotarepo.MaxCharges || len(body) > 32768 {
					rows.Close()
					return errCalendarHistory
				}
				updates = append(updates, calendarOpenUpdate{id, body})
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if len(seeds) > 0 {
			if _, err = tx.CopyFrom(ctx, pgx.Identifier{"gateway_calendar_seed"}, []string{"subject", "subject_id", "dimension", "window_start", "amount"}, pgx.CopyFromRows(seeds)); err != nil {
				return err
			}
		}
		for _, update := range updates {
			if _, err = tx.Exec(ctx, `UPDATE gateway_quota_reservations SET charges=$2 WHERE id=$1 AND state IN('reserved','unknown')`, update.id, update.charges); err != nil {
				return err
			}
		}
		if count < calendarHistoryPage {
			return nil
		}
	}
}

func calendarHistoryMoney(record calendarLedger, reconciled *int64) (map[string]*calendarMoneyPair, int64, error) {
	pairs := map[string]*calendarMoneyPair{}
	if len(record.Charges) > 28 {
		return nil, 0, errCalendarHistory
	}
	if len(record.Rate) > 0 && string(record.Rate) != "null" {
		var value map[string]json.RawMessage
		if json.Unmarshal(record.Rate, &value) != nil || value == nil {
			return nil, 0, errCalendarHistory
		}
	}

	for i := range record.Charges {
		charge := &record.Charges[i]
		if quotarepo.TokenDimension(charge.Dimension) {
			continue
		}
		if charge.Dimension != "day" && charge.Dimension != "month" || charge.SubjectID == "" || len(charge.SubjectID) > 257 || strings.ContainsRune(charge.SubjectID, 0) || charge.Reserved < 0 {
			return nil, 0, errCalendarHistory
		}
		switch charge.Subject {
		case "key", "team", "model", "user", "project", "organization", "end_user", "tenant", "membership":
		default:
			return nil, 0, errCalendarHistory
		}
		key := charge.Subject + "\x00" + charge.SubjectID
		pair := pairs[key]
		if pair == nil {
			pair = &calendarMoneyPair{}
			pairs[key] = pair
		}
		if charge.Dimension == "day" {
			if pair.day != nil {
				return nil, 0, errCalendarHistory
			}
			pair.day = charge
		} else {
			if pair.month != nil {
				return nil, 0, errCalendarHistory
			}
			pair.month = charge
		}
	}
	if len(pairs) == 0 {
		if len(record.Rate) > 0 && string(record.Rate) != "null" {
			return nil, 0, errCalendarHistory
		}
		return pairs, 0, nil // no protected USD obligation; never an inferred cost
	}
	if len(pairs) > 7 || record.ReservedUnits == nil || *record.ReservedUnits < 0 || len(record.Rate) == 0 || string(record.Rate) == "null" {
		return nil, 0, errCalendarHistory
	}
	var anchor time.Time
	for _, pair := range pairs {
		if pair.day == nil || pair.month == nil || pair.day.Window.IsZero() || pair.month.Window.IsZero() || pair.day.Reserved != *record.ReservedUnits || pair.month.Reserved != *record.ReservedUnits {
			return nil, 0, errCalendarHistory
		}
		day, _ := quotaWindow(pair.day.Window, "day")
		month, _ := quotaWindow(day, "month")
		if !day.Equal(pair.day.Window) || !month.Equal(pair.month.Window) {
			return nil, 0, errCalendarHistory
		}
		if anchor.IsZero() {
			anchor = day
		} else if !anchor.Equal(day) {
			return nil, 0, errCalendarHistory
		}

	}
	var amount int64
	switch record.State {
	case "released":
		amount = 0
	case "reserved", "unknown":
		amount = *record.ReservedUnits
	case "settled":
		if record.ActualUnits == nil || *record.ActualUnits < 0 {
			return nil, 0, errCalendarHistory
		}
		amount = *record.ActualUnits
	default:
		return nil, 0, errCalendarHistory
	}
	if reconciled != nil {
		if *reconciled <= 0 || record.State == "released" {
			return nil, 0, errCalendarHistory
		}
		amount = *reconciled
	}
	return pairs, amount, nil
}
