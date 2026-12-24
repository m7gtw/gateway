package store

import (
	"context"
	"math/big"
	"time"

	"github.com/jackc/pgx/v5"
)

// Financial reconciliation per UTC day: what a provider's cost
// report charged (from connector imports) beside what the gateway recorded
// for the same provider. The two are never merged: the provider charge is
// imported evidence; the gateway estimate sums the events' valuations,
// priced from the price book (with discounts and margins) frozen in each
// event, and the ledger side is what the quota budgets settled at the
// approved rates captured at admission. Every day carries an explicit
// state, and a difference is shown only where both sides are complete.

type ReconciliationDay struct {
	Day   time.Time `json:"day"`
	State string    `json:"state"`
	// Provider side.
	ProviderCovered    bool    `json:"provider_covered"`
	ProviderFinal      bool    `json:"provider_final"`
	ProviderChargedUSD *string `json:"provider_charged_usd"`
	ProviderRows       int64   `json:"provider_rows"`
	// Gateway side.
	GatewayRequests     int64  `json:"gateway_requests"`
	GatewayEstimatedUSD string `json:"gateway_estimated_usd"`
	GatewayValued       int64  `json:"gateway_valued_known"`
	GatewayUnvalued     int64  `json:"gateway_not_fully_valued"`
	LedgerSettledUSD    string `json:"ledger_settled_usd"`
	LedgerUnknown       int64  `json:"ledger_unknown_reservations"`
	// DifferenceUSD is provider minus gateway estimate, only when the day
	// is comparable.
	DifferenceUSD *string `json:"difference_usd,omitempty"`
}

type Reconciliation struct {
	ProviderID    string              `json:"provider_id"`
	From          time.Time           `json:"from"`
	To            time.Time           `json:"to"`
	Days          []ReconciliationDay `json:"days"`
	Coverage      map[string]int      `json:"coverage"`
	EstimateBasis string              `json:"estimate_basis"`
	ProviderBasis string              `json:"provider_basis"`
	Currency      string              `json:"currency"`
	TimeBasis     string              `json:"time_basis"`
}

// Day states, in the order they are decided.
const (
	ReconNotImported  = "not_imported"
	ReconProvisional  = "provisional"
	ReconIncomplete   = "incomplete"
	ReconProviderOnly = "provider_only"
	ReconGatewayOnly  = "gateway_only"
	ReconNoActivity   = "no_activity"
	ReconComparable   = "comparable"
)

func (s *Store) FinanceReconciliation(ctx context.Context, providerID string, from, to time.Time) (*Reconciliation, error) {
	from, to = from.UTC().Truncate(24*time.Hour), to.UTC().Truncate(24*time.Hour)
	out := &Reconciliation{ProviderID: providerID, From: from, To: to, Days: []ReconciliationDay{}, Coverage: map[string]int{}, EstimateBasis: "gateway valuation at the approved rate snapshot of each request (estimate)", ProviderBasis: "provider organization cost report imported by a connector (provider-reported, not an invoice)", Currency: "USD", TimeBasis: "UTC day of the provider bucket and of the gateway request"}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	days := map[time.Time]*ReconciliationDay{}
	for d := from; d.Before(to); d = d.Add(24 * time.Hour) {
		day := &ReconciliationDay{Day: d, GatewayEstimatedUSD: "0", LedgerSettledUSD: "0"}
		days[d] = day
		out.Days = append(out.Days, *day)
	}
	// Covered and final days come from connector runs of this provider.
	rows, err := tx.Query(ctx, `SELECT period_start,period_end,final_through FROM gateway_billing_connector_runs WHERE provider_id=$1 AND period_start<$3 AND period_end>$2`, providerID, from, to)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var ps, pe, final time.Time
		if err = rows.Scan(&ps, &pe, &final); err != nil {
			rows.Close()
			return nil, err
		}
		for d, day := range days {
			end := d.Add(24 * time.Hour)
			if !d.Before(ps.UTC()) && !end.After(pe.UTC()) {
				day.ProviderCovered = true
				if !end.After(final.UTC()) {
					day.ProviderFinal = true
				}
			}
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows, err = tx.Query(ctx, `SELECT date_trunc('day',bucket_start AT TIME ZONE 'UTC'),sum(amount_units)::text,count(*) FILTER (WHERE amount_units<>0) FROM gateway_billing_connector_lines WHERE provider_id=$1 AND bucket_start>=$2 AND bucket_start<$3 GROUP BY 1`, providerID, from, to)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var d time.Time
		var sum string
		var n int64
		if err = rows.Scan(&d, &sum, &n); err != nil {
			rows.Close()
			return nil, err
		}
		if day := days[time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)]; day != nil {
			v := financeDecimal(sum)
			day.ProviderChargedUSD, day.ProviderRows = &v, n
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows, err = tx.Query(ctx, `SELECT date_trunc('day',e.occurred_at AT TIME ZONE 'UTC'),count(*),coalesce(sum(v.amount_usd) FILTER (WHERE v.state IN ('known','estimated')),0)::text,count(*) FILTER (WHERE v.state IN ('known','estimated')),count(*) FILTER (WHERE (v.state NOT IN ('known','estimated') OR v.state IS NULL)) FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.provider=$1 AND e.occurred_at>=$2 AND e.occurred_at<$3 GROUP BY 1`, providerID, from, to)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var d time.Time
		var requests, known, other int64
		var sum string
		if err = rows.Scan(&d, &requests, &sum, &known, &other); err != nil {
			rows.Close()
			return nil, err
		}
		if day := days[time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)]; day != nil {
			day.GatewayRequests, day.GatewayEstimatedUSD, day.GatewayValued, day.GatewayUnvalued = requests, trimDecimal(sum), known, other
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows, err = tx.Query(ctx, `SELECT date_trunc('day',created_at AT TIME ZONE 'UTC'),(coalesce(sum(actual_units) FILTER (WHERE state='settled'),0)+coalesce(sum((SELECT rc.amount_units FROM gateway_quota_release_charges rc WHERE rc.reservation_id=gateway_quota_reservations.id)),0))::text,count(*) FILTER (WHERE state='unknown' OR state='released' AND EXISTS(SELECT 1 FROM gateway_quota_manual_releases mr WHERE mr.reservation_id=gateway_quota_reservations.id) AND NOT EXISTS(SELECT 1 FROM gateway_quota_release_charges rc WHERE rc.reservation_id=gateway_quota_reservations.id)) FROM gateway_quota_reservations WHERE provider_id=$1 AND created_at>=$2 AND created_at<$3 GROUP BY 1`, providerID, from, to)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var d time.Time
		var settled string
		var unknown int64
		if err = rows.Scan(&d, &settled, &unknown); err != nil {
			rows.Close()
			return nil, err
		}
		if day := days[time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)]; day != nil {
			day.LedgerSettledUSD, day.LedgerUnknown = financeDecimal(settled), unknown
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}
	for i := range out.Days {
		day := days[out.Days[i].Day]
		day.State = reconciliationState(day)
		if day.State == ReconComparable {
			diff := decimalDifference(*day.ProviderChargedUSD, day.GatewayEstimatedUSD)
			day.DifferenceUSD = &diff
		}
		out.Coverage[day.State]++
		out.Days[i] = *day
	}
	return out, tx.Commit(ctx)
}

func reconciliationState(d *ReconciliationDay) string {
	charged := d.ProviderChargedUSD != nil && *d.ProviderChargedUSD != "0"
	switch {
	case !d.ProviderCovered:
		return ReconNotImported
	case !d.ProviderFinal:
		return ReconProvisional
	case d.GatewayUnvalued > 0 || d.LedgerUnknown > 0:
		return ReconIncomplete
	case charged && d.GatewayRequests == 0:
		return ReconProviderOnly
	case !charged && d.GatewayRequests > 0:
		return ReconGatewayOnly
	case !charged && d.GatewayRequests == 0:
		return ReconNoActivity
	}
	return ReconComparable
}

// decimalDifference subtracts exact decimals (the gateway side is NUMERIC
// and may carry more than twelve places) and prints the result exactly.
func decimalDifference(a, b string) string {
	x, okA := new(big.Rat).SetString(a)
	y, okB := new(big.Rat).SetString(b)
	if !okA || !okB {
		return ""
	}
	return trimDecimal(new(big.Rat).Sub(x, y).FloatString(18))
}
