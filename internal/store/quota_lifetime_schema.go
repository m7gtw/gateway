package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

var errLifetimeHistory = errors.New("lifetime budget history is invalid or exceeds the supported accounting bounds")

// Migration120 is immutable. Its five-calendar predicate remains true for
// either its original records or a six-window record with one lifetime view.
const lifetimeCalendarShapeSQL = `CREATE OR REPLACE FUNCTION gateway_calendar_charge_shape(charges JSONB) RETURNS BOOLEAN LANGUAGE SQL IMMUTABLE AS $$
 SELECT jsonb_typeof(charges)='array'
 AND EXISTS(SELECT 1 FROM jsonb_array_elements(charges)c WHERE c->>'dimension'='day')
 AND NOT EXISTS(SELECT 1 FROM jsonb_array_elements(charges)c WHERE c->>'dimension' NOT IN('tokens','tokens_day','day','week','month','quarter','year','lifetime'))
 AND NOT EXISTS(
 SELECT c->>'subject',c->>'subject_id' FROM jsonb_array_elements(charges)c WHERE c->>'dimension' NOT IN('tokens','tokens_day')
 GROUP BY c->>'subject',c->>'subject_id'
 HAVING count(*) FILTER(WHERE c->>'dimension'='day')<>1
 OR count(*) FILTER(WHERE c->>'dimension'='week')<>1
 OR count(*) FILTER(WHERE c->>'dimension'='month')<>1
 OR count(*) FILTER(WHERE c->>'dimension'='quarter')<>1
 OR count(*) FILTER(WHERE c->>'dimension'='year')<>1
 OR count(*) FILTER(WHERE c->>'dimension'='lifetime')>1)
$$`
const lifetimeChargeShapeSQL = `CREATE FUNCTION gateway_lifetime_charge_shape(charges JSONB) RETURNS BOOLEAN LANGUAGE SQL IMMUTABLE AS $$
 SELECT gateway_calendar_charge_shape(charges)
 AND NOT EXISTS(SELECT c->>'subject',c->>'subject_id' FROM jsonb_array_elements(charges)c WHERE c->>'dimension' NOT IN('tokens','tokens_day')
 GROUP BY c->>'subject',c->>'subject_id'
 HAVING count(*) FILTER(WHERE c->>'dimension'='lifetime')<>1
 OR count(*) FILTER(WHERE c->>'dimension'='lifetime' AND (c->>'window')::timestamptz='1970-01-01T00:00:00Z'::timestamptz)<>1)
$$`

func migrateLifetimeBudgets(ctx context.Context, tx pgx.Tx) error {
	// All gateway writers must be stopped before upgrade. Locks provide one
	// atomic retained-history snapshot, not a fence against old binary UPDATEs.
	if _, err := tx.Exec(ctx, `LOCK TABLE gateway_quota_reservations,gateway_quota_ledger_archive,gateway_quota_charge_reconciliation,gateway_quota_counters IN ACCESS EXCLUSIVE MODE`); err != nil {
		return err
	}
	for _, sql := range []string{
		`ALTER TABLE gateway_quota_state ADD COLUMN base_lifetime_periods_present BOOLEAN NOT NULL DEFAULT false`,
		`ALTER TABLE gateway_quota_counters DROP CONSTRAINT gateway_quota_counters_dimension_check;ALTER TABLE gateway_quota_counters ADD CONSTRAINT gateway_quota_counters_dimension_check CHECK(dimension IN('tokens','tokens_day','day','week','month','quarter','year','lifetime'))`,
		`ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_reservations_charges_check;ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_reservations_charges_check CHECK(jsonb_typeof(charges)='array' AND jsonb_array_length(charges)<=56 AND octet_length(charges::text)<=32768)`,
		lifetimeCalendarShapeSQL,
		`ALTER TABLE gateway_quota_reservations ADD COLUMN lifetime_captured BOOLEAN NOT NULL DEFAULT false;ALTER TABLE gateway_quota_reservations ALTER COLUMN lifetime_captured SET DEFAULT true`,
		lifetimeChargeShapeSQL,
		`ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_lifetime_shape CHECK(NOT lifetime_captured OR rate IS NULL OR rate='null'::jsonb OR gateway_lifetime_charge_shape(charges))`,
		`CREATE TEMP TABLE gateway_lifetime_seed(subject TEXT NOT NULL,subject_id TEXT NOT NULL,amount NUMERIC NOT NULL) ON COMMIT DROP`,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return err
		}
	}
	if err := adoptLifetimeHistory(ctx, tx); err != nil {
		return err
	}
	// Fail closed if a retained lifetime total cannot fit existing exact money.
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_quota_counters(subject,subject_id,dimension,window_start,used) SELECT subject,subject_id,'lifetime','1970-01-01T00:00:00Z'::timestamptz,sum(amount)::bigint FROM gateway_lifetime_seed GROUP BY subject,subject_id`); err != nil {
		return errLifetimeHistory
	}
	_, err := tx.Exec(ctx, `INSERT INTO gateway_schema_migrations(version)VALUES(121)`)
	return err
}

type lifetimeLedger struct {
	calendarLedger
	CalendarCaptured json.RawMessage `json:"calendar_captured"`
}

// Reuse the immutable day/month monetary proof, but validate the retained
// calendar views separately. A partial120 OPEN is valid only with false/absent
// calendar_captured; modern records must prove all five per monetary subject.
func lifetimeHistoryMoney(record lifetimeLedger, reconciled *int64) (map[string]*calendarMoneyPair, int64, error) {
	modernCalendar := false
	if len(record.CalendarCaptured) > 0 {
		switch string(bytes.TrimSpace(record.CalendarCaptured)) {
		case "true":
			modernCalendar = true
		case "false":
		default:
			return nil, 0, errLifetimeHistory
		}
	}
	if len(record.Charges) > 49 {
		return nil, 0, errLifetimeHistory
	}
	legacy := record.calendarLedger
	legacy.Charges = nil
	for _, charge := range record.Charges {
		if quotarepo.TokenDimension(charge.Dimension) || charge.Dimension == "day" || charge.Dimension == "month" {
			legacy.Charges = append(legacy.Charges, charge)
		}
	}
	pairs, amount, err := calendarHistoryMoney(legacy, reconciled)
	if err != nil {
		return nil, 0, errLifetimeHistory
	}
	seen := map[string]bool{}
	for _, charge := range record.Charges {
		if quotarepo.TokenDimension(charge.Dimension) || charge.Dimension == "day" || charge.Dimension == "month" {
			continue
		}
		if charge.Dimension != "week" && charge.Dimension != "quarter" && charge.Dimension != "year" {
			return nil, 0, errLifetimeHistory
		}
		key := charge.Subject + "\x00" + charge.SubjectID
		pair := pairs[key]
		view := key + "\x00" + charge.Dimension
		if pair == nil || seen[view] || record.ReservedUnits == nil || charge.Reserved != *record.ReservedUnits {
			return nil, 0, errLifetimeHistory
		}
		expected, _ := quotaWindow(pair.day.Window, charge.Dimension)
		if charge.Window.IsZero() || !charge.Window.Equal(expected) {
			return nil, 0, errLifetimeHistory
		}
		seen[view] = true
	}
	if modernCalendar {
		for key := range pairs {
			for _, dimension := range []string{"week", "quarter", "year"} {
				if !seen[key+"\x00"+dimension] {
					return nil, 0, errLifetimeHistory
				}
			}
		}
	}
	return pairs, amount, nil
}

func adoptLifetimeHistory(ctx context.Context, tx pgx.Tx) error {
	lastID, lastOrigin, previousID := "", "", ""
	for {
		rows, err := tx.Query(ctx, `WITH ledger AS(SELECT 'hot'::text AS origin,id,to_jsonb(r) AS body,''::text AS fingerprint FROM gateway_quota_reservations r UNION ALL SELECT 'archive',id,body,fingerprint FROM gateway_quota_ledger_archive)
 SELECT l.origin,l.id,CASE WHEN octet_length(l.body::text)<=$3 THEN l.body ELSE NULL END,l.fingerprint,c.amount_units
 FROM ledger l LEFT JOIN gateway_quota_charge_reconciliation c ON c.reservation_id=l.id WHERE(l.id,l.origin)>($1,$2) ORDER BY l.id,l.origin LIMIT $4`, lastID, lastOrigin, calendarHistoryRowBytes, calendarHistoryPage)
		if err != nil {
			return err
		}
		count := 0
		seeds := [][]any{}
		updates := []calendarOpenUpdate{}
		for rows.Next() {
			if err = ctx.Err(); err != nil {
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
				return errLifetimeHistory
			}
			previousID, lastID, lastOrigin = id, id, origin
			count++
			if origin == "archive" {
				digest := sha256.Sum256(raw)
				if fingerprint != hex.EncodeToString(digest[:]) {
					rows.Close()
					return errLifetimeHistory
				}
			}
			var record lifetimeLedger
			if json.Unmarshal(raw, &record) != nil || record.ID != id || record.CreatedAt.IsZero() {
				rows.Close()
				return errLifetimeHistory
			}
			pairs, amount, e := lifetimeHistoryMoney(record, reconciled)
			if e != nil {
				rows.Close()
				return e
			}
			if origin == "archive" && record.State != "settled" && record.State != "released" {
				rows.Close()
				return errLifetimeHistory
			}
			modern := append([]quotaCharge(nil), record.Charges...)
			keys := make([]string, 0, len(pairs))
			for key := range pairs {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				pair := pairs[key]
				seeds = append(seeds, []any{pair.day.Subject, pair.day.SubjectID, amount})
				if origin == "hot" && (record.State == "reserved" || record.State == "unknown") {
					anchor, _ := quotaWindow(time.Time{}, "lifetime")
					modern = append(modern, quotaCharge{Subject: pair.day.Subject, SubjectID: pair.day.SubjectID, Dimension: "lifetime", Window: anchor, Reserved: *record.ReservedUnits})
				}
			}
			if len(modern) != len(record.Charges) {
				body, e := json.Marshal(modern)
				if e != nil || len(modern) > quotarepo.MaxCharges || len(body) > 32768 {
					rows.Close()
					return errLifetimeHistory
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
			if _, err = tx.CopyFrom(ctx, pgx.Identifier{"gateway_lifetime_seed"}, []string{"subject", "subject_id", "amount"}, pgx.CopyFromRows(seeds)); err != nil {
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
