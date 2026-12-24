package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Budget charge beside the estimate (budget_charge_reports).
// A usage event linked to its quota reservation carries the
// charge its budget took: the settled amount at the approved rate captured
// at admission, the invoice amount after a provider-charge reconciliation,
// zero for a released reservation, or the reserved amount still held. The
// valuation estimate is priced from the price book with discounts and
// margins; the two are different numbers by design, and the reports show
// both, with the cause of a difference.

// budgetChargeJoin joins each event's linked reservation and its
// provider-charge reconciliation (at most one per reservation).
const budgetChargeJoin = ` LEFT JOIN gateway_quota_reservations bq ON bq.id=e.quota_reservation_id LEFT JOIN gateway_quota_charge_reconciliation bcr ON bcr.reservation_id=bq.id `

// budgetChargeUnits is an event's known budget charge in 1e-12 USD, NULL
// when none is known: unlinked, archived, tokens only or still held. A
// reservation an administrator released by hand is not a known zero:
// the provider may have charged, so its charge stays unknown until a
// provider charge is attested for it, which then is the charge.
const budgetChargeUnits = `(CASE WHEN bq.id IS NULL OR bq.rate IS NULL THEN NULL WHEN bcr.amount_units IS NOT NULL THEN bcr.amount_units WHEN bq.state='settled' THEN bq.actual_units WHEN bq.state='released' AND NOT EXISTS(SELECT 1 FROM gateway_quota_manual_releases bmr WHERE bmr.reservation_id=bq.id) THEN 0 WHEN bq.state='released' THEN (SELECT brc.amount_units FROM gateway_quota_release_charges brc WHERE brc.reservation_id=bq.id) END)`

// budgetHeldUnits is the reserved amount a held reservation keeps charged.
const budgetHeldUnits = `(CASE WHEN bq.rate IS NOT NULL AND bcr.amount_units IS NULL AND bq.state IN ('reserved','unknown') THEN bq.reserved_units END)`

// budgetChargeState names the budget side of one event.
const estimatedBudgetCharge = `(bq.state='settled' AND bcr.amount_units IS NULL AND bq.rate IS NOT NULL AND (coalesce(bq.rate->>'estimated','false')='true' OR (bq.input_tokens IS NULL AND bq.output_tokens IS NULL)))`

const budgetChargeState = `(CASE WHEN e.quota_reservation_id IS NULL THEN 'unlinked' WHEN bq.id IS NULL THEN 'archived' WHEN bq.rate IS NULL THEN 'tokens_only' WHEN bcr.amount_units IS NOT NULL THEN 'reconciled' WHEN bq.state IN ('reserved','unknown') THEN 'held' ELSE bq.state END)`

// BudgetCharge is the budget side of one usage event.
type BudgetCharge struct {
	// State is settled, reconciled, released, held (reserved or unknown:
	// the reserved amount stays charged), tokens_only (a token ceiling
	// without a USD rate), archived (its ledger row was archived) or
	// unlinked (no reservation linked: not protected, or recorded without
	// single_charge_settlement).
	State string `json:"state"`
	// AmountUSD is the charge when it is known (settled, reconciled,
	// released because the provider was never called); it is null for a
	// reservation released by hand, whose provider charge is unknown.
	// HeldUSD is what a held reservation keeps charged.
	AmountUSD *string `json:"amount_usd"`
	HeldUSD   *string `json:"held_usd,omitempty"`
	Estimated bool    `json:"estimated,omitempty"`
}

func budgetChargeOf(state string, known, held *int64) *BudgetCharge {
	c := &BudgetCharge{State: state}
	if known != nil {
		v := financeDecimalInt(*known)
		c.AmountUSD = &v
	}
	if held != nil {
		v := financeDecimalInt(*held)
		c.HeldUSD = &v
	}
	return c
}

// ChargeConsistencyWindow compares the budget charge and the estimate of
// the events of one UTC window.
type ChargeConsistencyWindow struct {
	Start  *time.Time `json:"start,omitempty"`
	Events int64      `json:"events"`
	// Linked events carry a reservation priced in USD.
	Linked int64 `json:"linked"`
	// Consistent: both sides known and within the tolerance.
	Consistent int64 `json:"consistent"`
	// Differences by cause: reconciliation (the budget took the provider's
	// invoice), margin (discounts or margins changed the estimate), rate
	// (the price book or catalog price is not the approved rate).
	Reconciliation int64 `json:"reconciliation"`
	Margin         int64 `json:"margin"`
	Rate           int64 `json:"rate"`
	// Only one side known, or neither.
	OnlyBudgetKnown   int64 `json:"only_budget_known"`
	OnlyEstimateKnown int64 `json:"only_estimate_known"`
	NeitherKnown      int64 `json:"neither_known"`
	// Not comparable: no reservation linked, its ledger row archived, or a
	// token-only reservation.
	Unlinked   int64 `json:"unlinked"`
	Archived   int64 `json:"archived"`
	TokensOnly int64 `json:"tokens_only"`
	// Sums over the events where both sides are known.
	EstimatedUSD         string  `json:"estimated_usd"`
	BudgetChargedUSD     string  `json:"budget_charged_usd"`
	EstimatedShare       *string `json:"estimated_share"`
	BudgetEstimatedShare *string `json:"budget_estimated_share"`
}

// ChargeConsistencyReason counts a valuation reason of the events whose
// budget charge is known and estimate is not.
type ChargeConsistencyReason struct {
	Reason string `json:"reason"`
	Events int64  `json:"events"`
}

type ChargeConsistencyReport struct {
	From          time.Time `json:"from"`
	To            time.Time `json:"to"`
	BucketSeconds int       `json:"bucket_seconds"`
	// ChargeAccounting carries consistency_tolerance_usd under its YAML name.
	ChargeAccounting ChargeAccountingSettings  `json:"charge_accounting"`
	Totals           ChargeConsistencyWindow   `json:"totals"`
	Windows          []ChargeConsistencyWindow `json:"windows"`
	// EstimateUnknownReasons are the reasons the estimate is unknown where
	// the budget charge is known, most frequent first (at most 10).
	EstimateUnknownReasons []ChargeConsistencyReason `json:"estimate_unknown_reasons"`
}

// chargeConsistencyEvents classifies every authorized event once.
var chargeConsistencyEvents = `WITH c AS (SELECT e.occurred_at AS at,e.quota_reservation_id IS NULL AS unlinked,(e.quota_reservation_id IS NOT NULL AND bq.id IS NULL) AS archived,(bq.id IS NOT NULL AND bq.rate IS NULL) AS tokens_only,(bq.id IS NOT NULL AND bq.rate IS NOT NULL) AS linked,` + budgetChargeUnits + ` AS bu,` + budgetHeldUnits + ` IS NOT NULL AS held,bcr.amount_units IS NOT NULL AS reconciled,coalesce(v.state='estimated',false) AS estimated, ` + estimatedBudgetCharge + ` AS budget_estimated,CASE WHEN v.state IN ('known','estimated') THEN v.amount_usd END AS est,coalesce(v.amount_usd<>coalesce(v.input_amount_usd,0)+coalesce(v.output_amount_usd,0),false) AS adjusted,coalesce(v.reason,'valuation_not_recorded') AS vreason FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id` + budgetChargeJoin + `WHERE ` + whereValuation + `) `

const chargeConsistencyAggregate = `count(*),count(*) FILTER (WHERE linked),
count(*) FILTER (WHERE bu IS NOT NULL AND est IS NOT NULL AND abs(est*1000000000000-bu)<=$11),
count(*) FILTER (WHERE bu IS NOT NULL AND est IS NOT NULL AND abs(est*1000000000000-bu)>$11 AND reconciled),
count(*) FILTER (WHERE bu IS NOT NULL AND est IS NOT NULL AND abs(est*1000000000000-bu)>$11 AND NOT reconciled AND adjusted),
count(*) FILTER (WHERE bu IS NOT NULL AND est IS NOT NULL AND abs(est*1000000000000-bu)>$11 AND NOT reconciled AND NOT adjusted),
count(*) FILTER (WHERE bu IS NOT NULL AND est IS NULL),
count(*) FILTER (WHERE held AND est IS NOT NULL),
count(*) FILTER (WHERE held AND est IS NULL),
count(*) FILTER (WHERE unlinked),count(*) FILTER (WHERE archived),count(*) FILTER (WHERE tokens_only),
coalesce(sum(est) FILTER (WHERE bu IS NOT NULL AND est IS NOT NULL),0)::text,
coalesce(sum(bu) FILTER (WHERE bu IS NOT NULL AND est IS NOT NULL),0)::text,
(coalesce(sum(est) FILTER (WHERE estimated),0)/nullif(sum(est),0))::text,
(coalesce(sum(bu) FILTER (WHERE budget_estimated),0)/nullif(sum(bu),0))::text FROM c`

func scanConsistency(row pgx.Row, w *ChargeConsistencyWindow, start bool) error {
	dest := []any{&w.Events, &w.Linked, &w.Consistent, &w.Reconciliation, &w.Margin, &w.Rate, &w.OnlyBudgetKnown, &w.OnlyEstimateKnown, &w.NeitherKnown, &w.Unlinked, &w.Archived, &w.TokensOnly, &w.EstimatedUSD, &w.BudgetChargedUSD, &w.EstimatedShare, &w.BudgetEstimatedShare}
	if start {
		dest = append([]any{&w.Start}, dest...)
	}
	if err := row.Scan(dest...); err != nil {
		return err
	}
	w.EstimatedUSD, w.BudgetChargedUSD = trimDecimal(w.EstimatedUSD), financeDecimal(w.BudgetChargedUSD)
	return nil
}

// ChargeConsistency compares the budget charge and the estimate of the
// filtered events per UTC window (hours through 7 days, days above), in
// one read-only snapshot. The team filter applies to the events before
// any reservation is read.
func (s *Store) ChargeConsistency(ctx context.Context, f Filter, toleranceUnits int64) (ChargeConsistencyReport, error) {
	r := ChargeConsistencyReport{From: f.From, To: f.To, BucketSeconds: 3600, ChargeAccounting: ChargeAccountingSettings{ConsistencyToleranceUSD: financeDecimalInt(toleranceUnits)}, Windows: []ChargeConsistencyWindow{}, EstimateUnknownReasons: []ChargeConsistencyReason{}}
	granularity := analyticsGranularity(f)
	if granularity == "day" {
		r.BucketSeconds = 86400
	}
	if toleranceUnits < 0 {
		return r, ErrConflict
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return r, err
	}
	defer tx.Rollback(ctx)
	args := append(usageArgs(f), toleranceUnits)
	if err = scanConsistency(tx.QueryRow(ctx, chargeConsistencyEvents+`SELECT `+chargeConsistencyAggregate, args...), &r.Totals, false); err != nil {
		return r, err
	}
	rows, err := tx.Query(ctx, chargeConsistencyEvents+fmt.Sprintf(`SELECT date_trunc('%s',at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS bucket,`, granularity)+chargeConsistencyAggregate+` GROUP BY bucket ORDER BY bucket`, args...)
	if err != nil {
		return r, err
	}
	for rows.Next() {
		var w ChargeConsistencyWindow
		if err = scanConsistency(rows, &w, true); err != nil {
			rows.Close()
			return r, err
		}
		r.Windows = append(r.Windows, w)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return r, err
	}
	rows, err = tx.Query(ctx, chargeConsistencyEvents+`SELECT vreason,count(*) FROM c WHERE bu IS NOT NULL AND est IS NULL GROUP BY vreason ORDER BY 2 DESC,1 LIMIT 10`, args[:len(args)-1]...)
	if err != nil {
		return r, err
	}
	for rows.Next() {
		var reason ChargeConsistencyReason
		if err = rows.Scan(&reason.Reason, &reason.Events); err != nil {
			rows.Close()
			return r, err
		}
		r.EstimateUnknownReasons = append(r.EstimateUnknownReasons, reason)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return r, err
	}
	return r, tx.Commit(ctx)
}

// budgetChargeColumns aggregate the budget side of a group of events: the
// known charge in 1e-12 USD and the held reservations.
const budgetChargeColumns = `coalesce(sum(` + budgetChargeUnits + `),0)::text,count(*) FILTER (WHERE ` + budgetHeldUnits + ` IS NOT NULL),count(*) FILTER (WHERE ` + budgetChargeUnits + ` IS NOT NULL)`

// BudgetChargeSummary is the budget side of a set of events.
type BudgetChargeSummary struct {
	// ChargedUSD sums the known budget charges (settled, reconciled,
	// released); Charged counts them and Held counts the reservations
	// still held (their reserved amount stays charged, not summed here).
	ChargedUSD     string  `json:"charged_usd"`
	Charged        int64   `json:"charged"`
	Held           int64   `json:"held"`
	EstimatedShare *string `json:"estimated_share,omitempty"`
}

func (b *BudgetChargeSummary) finish() { b.ChargedUSD = financeDecimal(b.ChargedUSD) }

// valuationBudgetCharges adds the budget side to a valuation report: the
// summary over the same authorized selection, and each page item's charge.
func valuationBudgetCharges(ctx context.Context, tx pgx.Tx, f Filter, r *ValuationReport) error {
	r.BudgetCharge = &BudgetChargeSummary{}
	if err := tx.QueryRow(ctx, `SELECT `+budgetChargeColumns+`,(coalesce(sum(`+budgetChargeUnits+`) FILTER (WHERE `+estimatedBudgetCharge+`),0)/nullif(sum(`+budgetChargeUnits+`),0))::text FROM gateway_usage_events e`+budgetChargeJoin+`WHERE `+whereValuationOf(f), usageArgs(f)...).Scan(&r.BudgetCharge.ChargedUSD, &r.BudgetCharge.Held, &r.BudgetCharge.Charged, &r.BudgetCharge.EstimatedShare); err != nil {
		return err
	}
	r.BudgetCharge.finish()
	ids := make([]string, 0, len(r.Items))
	at := map[string]int{}
	for i, item := range r.Items {
		if item.EventID != "" {
			ids = append(ids, item.EventID)
			at[item.EventID] = i
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT e.internal_event_id,`+budgetChargeState+`,`+budgetChargeUnits+`,`+budgetHeldUnits+`,coalesce(`+estimatedBudgetCharge+`,false) FROM gateway_usage_events e`+budgetChargeJoin+`WHERE e.internal_event_id=ANY($1)`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, state string
		var known, held *int64
		var estimated bool
		if err = rows.Scan(&id, &state, &known, &held, &estimated); err != nil {
			return err
		}
		r.Items[at[id]].BudgetCharge = budgetChargeOf(state, known, held)
		r.Items[at[id]].BudgetCharge.Estimated = estimated
	}
	return rows.Err()
}

// chargeSink adds each copied event's estimate and budget charge, read in
// the copy pass's own transaction, before the read store inserts it.
type chargeSink struct {
	AnalyticsSink
	tx pgx.Tx
}

func (c chargeSink) Insert(ctx context.Context, rows []AnalyticsRow) error {
	if len(rows) == 0 {
		return c.AnalyticsSink.Insert(ctx, rows)
	}
	ids := make([]int64, len(rows))
	at := map[int64]int{}
	for i, r := range rows {
		ids[i], at[r.ID] = r.ID, i
	}
	q, err := c.tx.Query(ctx, `SELECT e.id,coalesce(e.quota_reservation_id,''),coalesce(v.state,'unvalued'),CASE WHEN v.state IN ('known','estimated') THEN v.amount_usd::text END,`+budgetChargeState+`,`+budgetChargeUnits+` FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id`+budgetChargeJoin+`WHERE e.id=ANY($1::bigint[])`, ids)
	if err != nil {
		return err
	}
	for q.Next() {
		var id int64
		m := &AnalyticsCharge{}
		if err = q.Scan(&id, &m.QuotaReservationID, &m.ValuationState, &m.EstimatedUSD, &m.BudgetChargeState, &m.BudgetChargeUnits); err != nil {
			q.Close()
			return err
		}
		if i, ok := at[id]; ok {
			rows[i].Charge = m
		}
	}
	q.Close()
	if err = q.Err(); err != nil {
		return err
	}
	return c.AnalyticsSink.Insert(ctx, rows)
}
