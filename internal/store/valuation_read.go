package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type ValuationCoverage struct {
	Estimated          int64   `json:"estimated"`
	EstimatedAmountUSD *string `json:"estimated_amount_usd"`
	EstimatedShare     *string `json:"estimated_share"`
	Events             int64   `json:"events"`
	Known              int64   `json:"known"`
	Partial            int64   `json:"partial"`
	Unknown            int64   `json:"unknown"`
	Unvalued           int64   `json:"unvalued"`
	// Covered counts the events a person's own provider plan paid for:
	// valued, with tokens and no amount.
	Covered int64 `json:"covered"`
	// CoveredListPriceUSD is the sum of the list prices of the covered
	// events that have one: what the plans saved, never a spend.
	CoveredListPriceUSD *string `json:"covered_list_price_usd"`
}
type ValuationRow struct {
	EventID string `json:"event_id"`
	UsageEvent
	UsageValuation
	RateSnapshotID *string      `json:"rate_snapshot_id"`
	Revaluation    *Revaluation `json:"revaluation,omitempty"`
	// BudgetCharge is the budget side of the event.
	BudgetCharge *BudgetCharge `json:"budget_charge,omitempty"`
}
type ValuationReport struct {
	TagDimension   string               `json:"tag_dimension,omitempty"`
	ByTag          []ValuationBreakdown `json:"by_tag,omitempty"`
	BucketSeconds  int                  `json:"bucket_seconds"`
	Currency       string               `json:"currency"`
	Unit           string               `json:"unit"`
	Coverage       ValuationCoverage    `json:"coverage"`
	KnownAmountUSD *string              `json:"known_amount_usd"`
	Items          []ValuationRow       `json:"items"`
	HasMore        bool                 `json:"has_more"`
	NextOffset     int                  `json:"next_offset"`
	Timeline       []ValuationPoint     `json:"timeline"`
	ByModel        []ValuationBreakdown `json:"by_model"`
	ByTeam         []ValuationBreakdown `json:"by_team"`
	ByProvider     []ValuationBreakdown `json:"by_provider"`
	// ByOrigin splits the spend by how requests entered
	// (evaluation_tracing): evaluation, experiment and playground spend
	// beside the application's.
	ByOrigin []ValuationBreakdown `json:"by_origin,omitempty"`
	// ByHelperKind splits the helper spend by sub-kind: each
	// feature's own cost line, billed to the team that caused it.
	ByHelperKind        []ValuationBreakdown `json:"by_helper_kind,omitempty"`
	DimensionLimit      int                  `json:"dimension_limit"`
	TruncatedDimensions []string             `json:"truncated_dimensions"`
	// BudgetCharge is what the budgets took for the filtered events
	// (budget_charge_reports).
	BudgetCharge *BudgetChargeSummary `json:"budget_charge,omitempty"`
	// PerRequest and MostExpensive are the cost of one request and the
	// costliest requests of the selection (cost_request_insights).
	PerRequest    *ValuationPerRequest  `json:"per_request,omitempty"`
	MostExpensive []ValuationTopRequest `json:"most_expensive,omitempty"`
	// PerRequestUnavailable: the cost per request ran past its own time
	// limit on this selection and was left out; narrow the range.
	PerRequestUnavailable bool `json:"per_request_unavailable,omitempty"`
}

// ValuationPerRequest is the distribution of the known cost of one
// request (one request log row) over the selection: exact decimals in USD,
// the percentiles taken from the requests' own amounts (never
// interpolated). Unknown and partial valuations are left out and counted
// apart, never as zero; every amount is null when no request has a known
// cost.
type ValuationPerRequest struct {
	Priced   int64   `json:"priced"`
	Unpriced int64   `json:"unpriced"`
	P50USD   *string `json:"p50_usd"`
	P95USD   *string `json:"p95_usd"`
	P99USD   *string `json:"p99_usd"`
	MaxUSD   *string `json:"max_usd"`
	AvgUSD   *string `json:"avg_usd"`
}

// ValuationTopRequest is one of the most expensive requests, with what
// links it to its trace.
type ValuationTopRequest struct {
	RequestID    string    `json:"request_id"`
	TraceID      string    `json:"trace_id"`
	At           time.Time `json:"at"`
	Team         string    `json:"team"`
	KeyID        string    `json:"key_id"`
	Model        string    `json:"model"`
	Provider     string    `json:"provider"`
	Operation    string    `json:"operation"`
	Origin       string    `json:"origin"`
	AmountUSD    string    `json:"amount_usd"`
	InputTokens  *int64    `json:"input_tokens"`
	OutputTokens *int64    `json:"output_tokens"`
}

// The time limit of the cost per request, the margin it leaves the
// report's commit, and the least worth trying.
const (
	perRequestTimeout = 2 * time.Second
	perRequestMargin  = 500 * time.Millisecond
	perRequestMinimum = 200 * time.Millisecond
)

// MaxValuationTopRequests bounds the most expensive requests one report
// lists.
const MaxValuationTopRequests = 50

type ValuationPoint struct {
	Time           time.Time         `json:"time"`
	Coverage       ValuationCoverage `json:"coverage"`
	KnownAmountUSD *string           `json:"known_amount_usd"`
}

type ValuationBreakdown struct {
	Name           string            `json:"name"`
	Coverage       ValuationCoverage `json:"coverage"`
	KnownAmountUSD *string           `json:"known_amount_usd"`
}

var whereValuation = `e.occurred_at >= $1 AND e.occurred_at < $2 AND ($3='' OR e.principal=$3) AND ($4='' OR e.model=$4) AND ` + teamPredicate("e.team", "e.organization_id", "$5") + ` AND ($6='' OR e.provider=$6) AND ($7='' OR e.key_id=$7) AND ($8='' OR e.operation=$8) AND ($9::jsonb='{}'::jsonb OR e.tags @> $9::jsonb) AND ($10='' OR e.end_user=$10)`

func whereValuationOf(f Filter) string {
	return whereValuation + originClause("e.origin", f.Origin) + helperKindClause("e.helper_kind", f.HelperKind)
}

const valuationAggregate = `count(*),count(*) FILTER(WHERE v.state='known'),count(*) FILTER(WHERE v.state='partial'),count(*) FILTER(WHERE v.state='unknown'),count(*) FILTER(WHERE v.usage_id IS NULL),(sum(v.amount_usd) FILTER(WHERE v.state IN ('known','estimated')))::text,count(*) FILTER(WHERE v.state='covered'),sum(v.list_price_usd)::text,count(*) FILTER(WHERE v.state='estimated'),(sum(v.amount_usd) FILTER(WHERE v.state='estimated'))::text,(coalesce(sum(v.amount_usd) FILTER(WHERE v.state='estimated'),0)/nullif(sum(v.amount_usd),0))::text`
const valuationJoin = ` FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id `

// The same authorized predicate precedes both aggregation and pagination. Legacy
// events remain visible in coverage as unvalued; NULL totals never mean zero.
func (s *Store) UsageValuations(ctx context.Context, f Filter, offset, limit int) (ValuationReport, error) {
	r := ValuationReport{BucketSeconds: 3600, Currency: "USD", Unit: "estimated_text_token_cost", Items: []ValuationRow{}, Timeline: []ValuationPoint{}, ByModel: []ValuationBreakdown{}, ByTeam: []ValuationBreakdown{}, ByProvider: []ValuationBreakdown{}, DimensionLimit: 20, TruncatedDimensions: []string{}}
	if analyticsGranularity(f) == "day" {
		r.BucketSeconds = 86400
	}
	if config.ValidateUsageTags(f.Tags, config.MaxUsageTagFilters) != nil || f.TagDimension != "" && !config.ValidUsageTagToken(f.TagDimension) {
		return r, ErrConflict
	}
	if offset < 0 || offset > 100000 || limit < 1 || limit > 100 || f.TopRequests < 0 || f.TopRequests > MaxValuationTopRequests {
		return r, ErrConflict
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return r, err
	}
	defer tx.Rollback(ctx)
	args := usageArgs(f)
	err = tx.QueryRow(ctx, `SELECT `+valuationAggregate+valuationJoin+` WHERE `+whereValuationOf(f), args...).Scan(&r.Coverage.Events, &r.Coverage.Known, &r.Coverage.Partial, &r.Coverage.Unknown, &r.Coverage.Unvalued, &r.KnownAmountUSD, &r.Coverage.Covered, &r.Coverage.CoveredListPriceUSD, &r.Coverage.Estimated, &r.Coverage.EstimatedAmountUSD, &r.Coverage.EstimatedShare)
	if err != nil {
		return r, err
	}
	if r.Coverage.Events == 0 {
		zero := "0"
		r.KnownAmountUSD = &zero
	}
	if err = valuationSeries(ctx, tx, f, &r); err != nil {
		return r, err
	}
	if f.TagDimension != "" {
		r.TagDimension = f.TagDimension
		r.ByTag, err = valuationTagBreakdown(ctx, tx, f)
		if err != nil {
			return r, err
		}
		if len(r.ByTag) > 20 {
			r.ByTag = r.ByTag[:20]
			r.TruncatedDimensions = append(r.TruncatedDimensions, "by_tag")
		}
	}
	rows, err := tx.Query(ctx, `SELECT coalesce(e.internal_event_id,''),e.occurred_at,e.request_id,e.trace_id,e.principal,e.key_id,e.team,e.operation,e.model,e.provider,e.status,e.duration_ms,e.input_tokens,e.output_tokens,e.tags,coalesce(v.state,'unvalued'),coalesce(v.reason,'valuation_not_recorded'),v.amount_usd::text,v.input_amount_usd::text,v.output_amount_usd::text,v.rate_snapshot_id,p.body,coalesce(e.service_tier,''),v.list_price_usd::text,v.revaluation,v.basis FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id LEFT JOIN gateway_usage_rate_snapshots p ON p.id=v.rate_snapshot_id WHERE `+whereValuationOf(f)+` ORDER BY e.occurred_at DESC,e.id DESC LIMIT $11 OFFSET $12`, append(args, limit+1, offset)...)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var item ValuationRow
		var raw []byte
		if err = rows.Scan(&item.EventID, &item.At, &item.RequestID, &item.TraceID, &item.Principal, &item.KeyID, &item.Team, &item.Operation, &item.Model, &item.Provider, &item.Status, &item.DurationMS, &item.InputTokens, &item.OutputTokens, &item.Tags, &item.State, &item.Reason, &item.AmountUSD, &item.InputAmountUSD, &item.OutputAmountUSD, &item.RateSnapshotID, &raw, &item.ServiceTier, &item.ListPriceUSD, &item.Revaluation, &item.Basis); err != nil {
			return r, err
		}
		if len(raw) > 0 {
			if err = json.Unmarshal(raw, &item.Rate); err != nil {
				return r, err
			}
		}
		item.UsageValuation.FillNative()
		r.Items = append(r.Items, item)
	}
	if err = rows.Err(); err != nil {
		return r, err
	}
	if len(r.Items) > limit {
		r.HasMore = true
		r.Items = r.Items[:limit]
		r.NextOffset = offset + limit
	}
	rows.Close()
	if err = valuationChargeLines(ctx, tx, r.Items); err != nil {
		return r, err
	}
	if f.BudgetCharges {
		if err = valuationBudgetCharges(ctx, tx, f, &r); err != nil {
			return r, err
		}
	}
	if f.TopRequests > 0 {
		// The cost per request sorts the known amounts: on a selection
		// too large for its own time limit the report is still answered,
		// without it (per_request_unavailable), instead of failing whole.
		// Its limit is 2 s, or what the request has left less a margin
		// for the commit; with too little left it is not run at all.
		limit := perRequestTimeout
		if deadline, ok := ctx.Deadline(); ok {
			limit = min(limit, time.Until(deadline)-perRequestMargin)
		}
		if limit < perRequestMinimum {
			r.PerRequestUnavailable = true
		} else {
			if _, err = tx.Exec(ctx, `SAVEPOINT per_request`); err != nil {
				return r, err
			}
			if _, err = tx.Exec(ctx, `SELECT set_config('statement_timeout',$1,true)`, strconv.FormatInt(limit.Milliseconds(), 10)); err != nil {
				return r, err
			}
			perr := valuationPerRequest(ctx, tx, f, &r)
			if perr != nil {
				// Only the statement time limit degrades; any other
				// failure is a defect and fails the report.
				var pg *pgconn.PgError
				if ctx.Err() != nil || !errors.As(perr, &pg) || pg.Code != "57014" {
					return r, perr
				}
				if _, err = tx.Exec(ctx, `ROLLBACK TO SAVEPOINT per_request`); err != nil {
					return r, err
				}
				r.PerRequest, r.MostExpensive, r.PerRequestUnavailable = nil, nil, true
			}
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return r, err
	}
	return r, nil
}

func valuationSeries(ctx context.Context, tx pgx.Tx, f Filter, r *ValuationReport) error {
	rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT date_trunc('%s',e.occurred_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS bucket, `+valuationAggregate+valuationJoin+` WHERE `+whereValuationOf(f)+` GROUP BY bucket ORDER BY bucket`, analyticsGranularity(f)), usageArgs(f)...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var v ValuationPoint
		c := &v.Coverage
		if err := rows.Scan(&v.Time, &c.Events, &c.Known, &c.Partial, &c.Unknown, &c.Unvalued, &v.KnownAmountUSD, &c.Covered, &c.CoveredListPriceUSD, &c.Estimated, &c.EstimatedAmountUSD, &c.EstimatedShare); err != nil {
			rows.Close()
			return err
		}
		r.Timeline = append(r.Timeline, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	type group struct {
		column, name, extra string
		out                 *[]ValuationBreakdown
	}
	groups := []group{{"e.model", "by_model", "", &r.ByModel}, {"e.team", "by_team", "", &r.ByTeam}, {"e.provider", "by_provider", "", &r.ByProvider}}
	if f.OriginBreakdown {
		groups = append(groups, group{originExpr("e.origin"), "by_origin", "", &r.ByOrigin}, group{helperKindExpr("e.helper_kind"), "by_helper_kind", " AND e.origin='helper'", &r.ByHelperKind})
	}
	for _, g := range groups {
		// Fixed internal identifiers only. Read one extra group to disclose truncation.
		rows, err = tx.Query(ctx, `SELECT `+g.column+`, `+valuationAggregate+valuationJoin+` WHERE `+whereValuationOf(f)+g.extra+` GROUP BY 1 ORDER BY 2 DESC,1 LIMIT 21`, usageArgs(f)...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var v ValuationBreakdown
			c := &v.Coverage
			if err := rows.Scan(&v.Name, &c.Events, &c.Known, &c.Partial, &c.Unknown, &c.Unvalued, &v.KnownAmountUSD, &c.Covered, &c.CoveredListPriceUSD, &c.Estimated, &c.EstimatedAmountUSD, &c.EstimatedShare); err != nil {
				rows.Close()
				return err
			}
			*g.out = append(*g.out, v)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if len(*g.out) > 20 {
			*g.out = (*g.out)[:20]
			r.TruncatedDimensions = append(r.TruncatedDimensions, g.name)
		}
	}
	return nil
}

func valuationTagBreakdown(ctx context.Context, tx pgx.Tx, f Filter) ([]ValuationBreakdown, error) {
	result := []ValuationBreakdown{}
	rows, err := tx.Query(ctx, `SELECT coalesce(e.tags->>$11,''),`+valuationAggregate+valuationJoin+` WHERE `+whereValuationOf(f)+` GROUP BY 1 ORDER BY 2 DESC,1 LIMIT 21`, append(usageArgs(f), f.TagDimension)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v ValuationBreakdown
		if err = rows.Scan(&v.Name, &v.Coverage.Events, &v.Coverage.Known, &v.Coverage.Partial, &v.Coverage.Unknown, &v.Coverage.Unvalued, &v.KnownAmountUSD, &v.Coverage.Covered, &v.Coverage.CoveredListPriceUSD, &v.Coverage.Estimated, &v.Coverage.EstimatedAmountUSD, &v.Coverage.EstimatedShare); err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	return result, rows.Err()
}

// valuationPerRequest reads the cost distribution of one request and the
// most expensive requests over the same authorized predicate as the rest
// of the report, in its snapshot. Only known valuations have an amount;
// ties are ordered by time and identifier so pages agree.
func valuationPerRequest(ctx context.Context, tx pgx.Tx, f Filter, r *ValuationReport) error {
	p := &ValuationPerRequest{}
	err := tx.QueryRow(ctx, `SELECT count(*) FILTER(WHERE v.amount_usd IS NOT NULL),count(*) FILTER(WHERE v.amount_usd IS NULL),
 trim_scale(percentile_disc(0.5) WITHIN GROUP (ORDER BY v.amount_usd) FILTER(WHERE v.amount_usd IS NOT NULL))::text,
 trim_scale(percentile_disc(0.95) WITHIN GROUP (ORDER BY v.amount_usd) FILTER(WHERE v.amount_usd IS NOT NULL))::text,
 trim_scale(percentile_disc(0.99) WITHIN GROUP (ORDER BY v.amount_usd) FILTER(WHERE v.amount_usd IS NOT NULL))::text,
 trim_scale(max(v.amount_usd) FILTER(WHERE v.amount_usd IS NOT NULL))::text,
 trim_scale(round(avg(v.amount_usd) FILTER(WHERE v.amount_usd IS NOT NULL),12))::text`+valuationJoin+` WHERE `+whereValuationOf(f), usageArgs(f)...).
		Scan(&p.Priced, &p.Unpriced, &p.P50USD, &p.P95USD, &p.P99USD, &p.MaxUSD, &p.AvgUSD)
	if err != nil {
		return err
	}
	r.PerRequest = p
	rows, err := tx.Query(ctx, `SELECT e.request_id,coalesce(e.trace_id,''),e.occurred_at,e.team,e.key_id,e.model,e.provider,e.operation,coalesce(e.origin,'app'),trim_scale(v.amount_usd)::text,e.input_tokens,e.output_tokens`+valuationJoin+` WHERE `+whereValuationOf(f)+` AND v.amount_usd IS NOT NULL ORDER BY v.amount_usd DESC,e.occurred_at DESC,e.id DESC LIMIT $11`, append(usageArgs(f), f.TopRequests)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	r.MostExpensive = []ValuationTopRequest{}
	for rows.Next() {
		var t ValuationTopRequest
		if err := rows.Scan(&t.RequestID, &t.TraceID, &t.At, &t.Team, &t.KeyID, &t.Model, &t.Provider, &t.Operation, &t.Origin, &t.AmountUSD, &t.InputTokens, &t.OutputTokens); err != nil {
			return err
		}
		r.MostExpensive = append(r.MostExpensive, t)
	}
	return rows.Err()
}

// ValuationSpend returns a CSV export's spend over the same authorized usage
// filter. Valuation records and budgets are read from the transactional store.
func (s *Store) ValuationSpend(ctx context.Context, f Filter) (amount, estimated, share *string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT sum(v.amount_usd)::text,
(sum(v.amount_usd) FILTER(WHERE v.state='estimated'))::text,
(coalesce(sum(v.amount_usd) FILTER(WHERE v.state='estimated'),0)/nullif(sum(v.amount_usd),0))::text`+
		valuationJoin+` WHERE `+whereValuationOf(f), usageArgs(f)...).Scan(&amount, &estimated, &share)
	return
}
