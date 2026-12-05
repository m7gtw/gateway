package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"time"

	"github.com/jackc/pgx/v5"
)

var errQuotaScopeHistory = errors.New("global/provider budget history is invalid or exceeds supported accounting bounds")
var quotaScopeProviderID = lazyregexp.New(`^[a-z][a-z0-9_-]{1,63}$`)

const quotaScopeShapeSQL = `CREATE FUNCTION gateway_scope_charge_shape(charges JSONB,provider TEXT)RETURNS BOOLEAN LANGUAGE SQL IMMUTABLE AS $$
 SELECT gateway_lifetime_charge_shape(charges)
 AND NOT EXISTS(SELECT 1 FROM jsonb_array_elements(charges)c WHERE (c->>'subject'='global' AND(c->>'subject_id'<>'gateway' OR c->>'dimension' IN('tokens','tokens_day')))OR(c->>'subject'='provider' AND(c->>'subject_id'<>provider OR c->>'dimension' IN('tokens','tokens_day'))))
 AND(SELECT count(*) FROM jsonb_array_elements(charges)c WHERE c->>'subject'='global' AND c->>'subject_id'='gateway')=6
 AND(SELECT count(*) FROM jsonb_array_elements(charges)c WHERE c->>'subject'='provider' AND c->>'subject_id'=provider)=6
$$`

func migrateQuotaScopes(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `LOCK TABLE gateway_quota_reservations,gateway_quota_ledger_archive,gateway_quota_charge_reconciliation,gateway_quota_counters IN ACCESS EXCLUSIVE MODE`); err != nil {
		return err
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return err
	}
	for _, sql := range []string{
		`ALTER TABLE gateway_quota_state ADD COLUMN base_global_budgets_present BOOLEAN NOT NULL DEFAULT false;ALTER TABLE gateway_quota_state ADD COLUMN base_provider_budgets_present BOOLEAN NOT NULL DEFAULT false`,
		`ALTER TABLE gateway_quota_reservations DROP CONSTRAINT gateway_quota_reservations_charges_check;ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_reservations_charges_check CHECK(jsonb_typeof(charges)='array' AND jsonb_array_length(charges)<=68 AND octet_length(charges::text)<=32768)`,
		`ALTER TABLE gateway_quota_reservations ADD COLUMN scope_captured BOOLEAN NOT NULL DEFAULT false;ALTER TABLE gateway_quota_reservations ALTER COLUMN scope_captured SET DEFAULT true`,
		quotaScopeShapeSQL,
		`ALTER TABLE gateway_quota_reservations ADD CONSTRAINT gateway_quota_scope_shape CHECK(NOT scope_captured OR rate IS NULL OR rate='null'::jsonb OR gateway_scope_charge_shape(charges,provider_id))`,
		`CREATE TEMP TABLE gateway_scope_seed(subject TEXT NOT NULL,subject_id TEXT NOT NULL,dimension TEXT NOT NULL,window_start TIMESTAMPTZ NOT NULL,amount NUMERIC NOT NULL)ON COMMIT DROP`,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return err
		}
	}
	if err := adoptQuotaScopeHistory(ctx, tx, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_quota_counters(subject,subject_id,dimension,window_start,used)SELECT subject,subject_id,dimension,window_start,sum(amount)::bigint FROM gateway_scope_seed GROUP BY subject,subject_id,dimension,window_start`); err != nil {
		return errQuotaScopeHistory
	}
	_, err := tx.Exec(ctx, `INSERT INTO gateway_schema_migrations(version)VALUES(123)`)
	return err
}

type quotaScopeLedger struct {
	lifetimeLedger
	ProviderID       string          `json:"provider_id"`
	LifetimeCaptured json.RawMessage `json:"lifetime_captured"`
}

func quotaScopeHistoryMoney(record quotaScopeLedger, reconciled *int64) (map[string]*calendarMoneyPair, int64, error) {
	if len(record.Charges) > 56 {
		return nil, 0, errQuotaScopeHistory
	}
	modernLife := false
	if len(record.LifetimeCaptured) > 0 {
		switch string(bytes.TrimSpace(record.LifetimeCaptured)) {
		case "true":
			modernLife = true
		case "false":
		default:
			return nil, 0, errQuotaScopeHistory
		}
	}
	filtered := record.lifetimeLedger
	filtered.Charges = nil
	for _, charge := range record.Charges {
		if charge.Dimension != "lifetime" {
			filtered.Charges = append(filtered.Charges, charge)
		}
	}
	pairs, amount, err := lifetimeHistoryMoney(filtered, reconciled)
	if err != nil {
		return nil, 0, errQuotaScopeHistory
	}
	seen := map[string]bool{}
	for _, charge := range record.Charges {
		if charge.Dimension != "lifetime" {
			continue
		}
		key := charge.Subject + "\x00" + charge.SubjectID
		pair := pairs[key]
		anchor, _ := quotaWindow(time.Time{}, "lifetime")
		if pair == nil || seen[key] || record.ReservedUnits == nil || charge.Reserved != *record.ReservedUnits || !charge.Window.Equal(anchor) {
			return nil, 0, errQuotaScopeHistory
		}
		seen[key] = true
	}
	if modernLife {
		for key := range pairs {
			if !seen[key] {
				return nil, 0, errQuotaScopeHistory
			}
		}
	}
	if len(pairs) > 0 {
		var rate struct {
			ProviderID string `json:"provider_id"`
		}
		if json.Unmarshal(record.Rate, &rate) != nil || !quotaScopeProviderID.MatchString(record.ProviderID) || rate.ProviderID != record.ProviderID {
			return nil, 0, errQuotaScopeHistory
		}
	}
	return pairs, amount, nil
}
func adoptQuotaScopeHistory(ctx context.Context, tx pgx.Tx, now time.Time) error {
	lastID, lastOrigin, previous := "", "", ""
	for {
		rows, err := tx.Query(ctx, `WITH ledger AS(SELECT 'hot'::text AS origin,id,to_jsonb(r) AS body,''::text AS fingerprint FROM gateway_quota_reservations r UNION ALL SELECT 'archive',id,body,fingerprint FROM gateway_quota_ledger_archive)
 SELECT l.origin,l.id,CASE WHEN octet_length(l.body::text)<=$3 THEN l.body ELSE NULL END,l.fingerprint,c.amount_units FROM ledger l LEFT JOIN gateway_quota_charge_reconciliation c ON c.reservation_id=l.id WHERE(l.id,l.origin)>($1,$2)ORDER BY l.id,l.origin LIMIT $4`, lastID, lastOrigin, calendarHistoryRowBytes, calendarHistoryPage)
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
			var origin, id, fp string
			var raw []byte
			var paid *int64
			if err = rows.Scan(&origin, &id, &raw, &fp, &paid); err != nil {
				rows.Close()
				return err
			}
			if id == previous || len(raw) == 0 || len(raw) > calendarHistoryRowBytes {
				rows.Close()
				return errQuotaScopeHistory
			}
			previous, lastID, lastOrigin = id, id, origin
			count++
			if origin == "archive" {
				h := sha256.Sum256(raw)
				if fp != hex.EncodeToString(h[:]) {
					rows.Close()
					return errQuotaScopeHistory
				}
			}
			var record quotaScopeLedger
			if json.Unmarshal(raw, &record) != nil || record.ID != id || record.CreatedAt.IsZero() {
				rows.Close()
				return errQuotaScopeHistory
			}
			pairs, amount, e := quotaScopeHistoryMoney(record, paid)
			if e != nil {
				rows.Close()
				return e
			}
			open := origin == "hot" && (record.State == "reserved" || record.State == "unknown")
			if origin == "archive" && record.State != "settled" && record.State != "released" {
				rows.Close()
				return errQuotaScopeHistory
			}
			modern := append([]quotaCharge(nil), record.Charges...)
			var anchor time.Time
			for _, pair := range pairs {
				anchor = pair.day.Window
				break
			}
			if len(pairs) > 0 {
				for _, scope := range []struct{ subject, id string }{{"global", "gateway"}, {"provider", record.ProviderID}} {
					for _, dimension := range config.MoneyQuotaBudgetPeriods() {
						window, _ := quotaWindow(anchor, dimension)
						current, _ := quotaWindow(now, dimension)
						// Every ancient open obligation gets all six original windows and
						// backing counters. Generic later settlement must never target a hole.
						if !open && dimension != "lifetime" && !window.Equal(current) {
							continue
						}
						seeds = append(seeds, []any{scope.subject, scope.id, dimension, window, amount})
						if open {
							modern = append(modern, quotaCharge{Subject: scope.subject, SubjectID: scope.id, Dimension: dimension, Window: window, Reserved: *record.ReservedUnits})
						}
					}
				}
			}
			if len(modern) != len(record.Charges) {
				body, e := json.Marshal(modern)
				if e != nil || len(modern) > quotarepo.MaxCharges || len(body) > 32768 {
					rows.Close()
					return errQuotaScopeHistory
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
			if _, err = tx.CopyFrom(ctx, pgx.Identifier{"gateway_scope_seed"}, []string{"subject", "subject_id", "dimension", "window_start", "amount"}, pgx.CopyFromRows(seeds)); err != nil {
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
