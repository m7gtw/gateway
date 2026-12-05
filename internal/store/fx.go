package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Display currency (fx_display). Reference rates are stored per
// source and date, immutable once written; preferences are per user and
// per organization; a budget entered in another currency keeps the rate
// it was converted with. The ledger and enforcement never read any of it.

func migrateFX(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=184)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_fx_rates(
 source TEXT NOT NULL CHECK(length(source) BETWEEN 1 AND 32),
 rate_date DATE NOT NULL,
 currency TEXT NOT NULL CHECK(currency ~ '^[A-Z]{3}$'),
 per_usd TEXT NOT NULL CHECK(per_usd ~ '^[0-9]{1,12}(\.[0-9]{1,12})?$'),
 fetched_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(source,rate_date,currency));
CREATE TABLE gateway_fx_preferences(
 scope_kind TEXT NOT NULL CHECK(scope_kind IN('user','organization')),
 scope_id TEXT NOT NULL CHECK(length(scope_id) BETWEEN 1 AND 128),
 currency TEXT NOT NULL CHECK(currency ~ '^[A-Z]{3}$'),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 updated_by TEXT NOT NULL,
 request_id TEXT NOT NULL,
 PRIMARY KEY(scope_kind,scope_id));
CREATE TABLE gateway_fx_budget_conversions(
 id BIGSERIAL PRIMARY KEY,
 policy_id TEXT NOT NULL,
 budget_usd TEXT NOT NULL,
 entered_amount TEXT NOT NULL,
 entered_currency TEXT NOT NULL CHECK(entered_currency ~ '^[A-Z]{3}$'),
 per_usd TEXT NOT NULL,
 rate_date DATE NOT NULL,
 source TEXT NOT NULL,
 quota_version BIGINT NOT NULL,
 actor TEXT NOT NULL,
 request_id TEXT NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
CREATE INDEX gateway_fx_budget_conversions_policy ON gateway_fx_budget_conversions(policy_id,id DESC);
INSERT INTO gateway_schema_migrations(version) VALUES(184)`)
	return e
}

// FXRates is one published day of reference rates, as units per USD.
type FXRates struct {
	Source    string            `json:"source"`
	RateDate  string            `json:"rate_date"`
	FetchedAt time.Time         `json:"fetched_at"`
	PerUSD    map[string]string `json:"per_usd"`
}

// StoreFXRates records one day of rates. A day already stored is kept as
// it was: reference rates are published once.
func (s *Store) StoreFXRates(ctx context.Context, rates FXRates) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for currency, perUSD := range rates.PerUSD {
		if _, err := tx.Exec(ctx, `INSERT INTO gateway_fx_rates(source,rate_date,currency,per_usd) VALUES($1,$2::date,$3,$4) ON CONFLICT DO NOTHING`, rates.Source, rates.RateDate, currency, perUSD); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// LatestFXRates reads the newest stored day of a source; ok is false when
// none was ever stored.
func (s *Store) LatestFXRates(ctx context.Context, source string) (FXRates, bool, error) {
	out := FXRates{Source: source, PerUSD: map[string]string{}}
	rows, err := s.pool.Query(ctx, `SELECT to_char(rate_date,'YYYY-MM-DD'),currency,per_usd,fetched_at FROM gateway_fx_rates WHERE source=$1 AND rate_date=(SELECT max(rate_date) FROM gateway_fx_rates WHERE source=$1)`, source)
	if err != nil {
		return out, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var currency, perUSD string
		var fetched time.Time
		if err := rows.Scan(&out.RateDate, &currency, &perUSD, &fetched); err != nil {
			return out, false, err
		}
		out.PerUSD[currency] = perUSD
		if fetched.After(out.FetchedAt) {
			out.FetchedAt = fetched
		}
	}
	return out, len(out.PerUSD) > 0, rows.Err()
}

// FXPreferences reads the user's and the organization's display currency.
func (s *Store) FXPreferences(ctx context.Context, userID, organizationID string) (string, string, error) {
	var user, org string
	err := s.pool.QueryRow(ctx, `SELECT COALESCE((SELECT currency FROM gateway_fx_preferences WHERE scope_kind='user' AND scope_id=$1),''),COALESCE((SELECT currency FROM gateway_fx_preferences WHERE scope_kind='organization' AND scope_id=$2),'')`, userID, organizationID).Scan(&user, &org)
	return user, org, err
}

// ConsoleUserOrganization is the organization a console user belongs to.
func (s *Store) ConsoleUserOrganization(ctx context.Context, userID string) (string, error) {
	var org string
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(organization_id,'') FROM gateway_console_users WHERE id=$1`, userID).Scan(&org)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return org, err
}

// SetFXPreference sets or, with an empty currency, clears a preference.
func (s *Store) SetFXPreference(ctx context.Context, kind, id, currency, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if currency == "" {
		_, err = tx.Exec(ctx, `DELETE FROM gateway_fx_preferences WHERE scope_kind=$1 AND scope_id=$2`, kind, id)
	} else {
		_, err = tx.Exec(ctx, `INSERT INTO gateway_fx_preferences(scope_kind,scope_id,currency,updated_by,request_id) VALUES($1,$2,$3,$4,$5) ON CONFLICT(scope_kind,scope_id) DO UPDATE SET currency=EXCLUDED.currency,updated_at=clock_timestamp(),updated_by=EXCLUDED.updated_by,request_id=EXCLUDED.request_id`, kind, id, currency, auditActor(ctx), requestID)
	}
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) SELECT 'fx.preference',$1,$2,$3,version FROM gateway_control_state WHERE id=1`, kind+":"+id+"="+currency, auditActor(ctx), requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// FXBudgetConversion is the record of a budget entered in another currency.
type FXBudgetConversion struct {
	ID              int64     `json:"id"`
	PolicyID        string    `json:"policy_id"`
	BudgetUSD       string    `json:"budget_usd"`
	EnteredAmount   string    `json:"entered_amount"`
	EnteredCurrency string    `json:"entered_currency"`
	PerUSD          string    `json:"per_usd"`
	RateDate        string    `json:"rate_date"`
	Source          string    `json:"source"`
	QuotaVersion    int64     `json:"quota_version"`
	Actor           string    `json:"actor"`
	CreatedAt       time.Time `json:"created_at"`
}

func (s *Store) RecordFXBudgetConversion(ctx context.Context, c FXBudgetConversion, requestID string) (FXBudgetConversion, error) {
	c.Actor = auditActor(ctx)
	err := s.pool.QueryRow(ctx, `INSERT INTO gateway_fx_budget_conversions(policy_id,budget_usd,entered_amount,entered_currency,per_usd,rate_date,source,quota_version,actor,request_id) VALUES($1,$2,$3,$4,$5,$6::date,$7,$8,$9,$10) RETURNING id,created_at`,
		c.PolicyID, c.BudgetUSD, c.EnteredAmount, c.EnteredCurrency, c.PerUSD, c.RateDate, c.Source, c.QuotaVersion, c.Actor, requestID).Scan(&c.ID, &c.CreatedAt)
	return c, err
}

// FXBudgetConversions lists a policy's conversions, newest first.
func (s *Store) FXBudgetConversions(ctx context.Context, policyID string, limit int) ([]FXBudgetConversion, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,policy_id,budget_usd,entered_amount,entered_currency,per_usd,to_char(rate_date,'YYYY-MM-DD'),source,quota_version,actor,created_at FROM gateway_fx_budget_conversions WHERE policy_id=$1 ORDER BY id DESC LIMIT $2`, policyID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FXBudgetConversion{}
	for rows.Next() {
		var c FXBudgetConversion
		if err := rows.Scan(&c.ID, &c.PolicyID, &c.BudgetUSD, &c.EnteredAmount, &c.EnteredCurrency, &c.PerUSD, &c.RateDate, &c.Source, &c.QuotaVersion, &c.Actor, &c.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
