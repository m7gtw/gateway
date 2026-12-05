package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/m7gtw/gateway/internal/querylang"
)

// The evaluation query groups evaluation results by any
// combination of their own dimensions, the identity they copied from the
// judged traffic and the usage dimensions of the judged request, with an
// optional calendar bucket or fixed step. It returns additive counts, never
// rates: results live in two engines (evaluation_engine.go in the
// gateway), so the caller adds the groups of both and only then divides.
// Every SQL fragment is chosen from fixed tables by validated names; every
// value travels as a bind parameter.

// EvaluationQueryDimensions maps a dimension a result carries itself to
// its SQL expression over gateway_eval_scores r. Any other dimension of
// UsageQueryDimensions is read from the judged request's log row.
var EvaluationQueryDimensions = map[string]string{
	"evaluation":        "r.name",
	"evaluator_id":      "coalesce(r.evaluator_id,'')",
	"assessment":        "r.assessment",
	"evaluation_value":  evaluationValueExpr,
	"evaluation_source": "r.source",
	"evaluator_version": "coalesce(r.evaluator_version::text,'')",
	"evaluation_scope":  "coalesce(r.scope,'')",
	"metric_type":       "coalesce(r.metric_type,'')",
	// The experiment run a result belongs to; empty for a result
	// of live traffic. Naming it keeps experiment results in the query.
	"experiment_run": "coalesce(r.run_id::text,'')",
	"origin":         evaluationOriginExpr,
	"team":           "r.team_id",
	"organization":   "coalesce(nullif(r.organization_id,''),t.organization_id,'')",
	"model":          "coalesce(r.model,'')",
	"key_id":         "coalesce(r.key_id,'')",
	"principal":      "coalesce(r.principal,'')",
	"end_user":       "coalesce(r.end_user,'')",
	"session_id":     "coalesce(r.session_id,'')",
}

// EvaluationOnlyDimensions are the dimensions that exist only for
// evaluation results: naming one makes a query an evaluation query.
var EvaluationOnlyDimensions = []string{"evaluation", "evaluator_id", "assessment", "evaluation_value", "evaluation_source", "evaluator_version", "evaluation_scope", "metric_type", "experiment_run"}

// EvaluationQueryMetrics are the metrics of an evaluation query, in the
// order the documentation lists them.
var EvaluationQueryMetrics = []string{"evaluations", "evaluation_pass", "evaluation_fail", "pass_rate", "mean_score", "feedback_count", "judge_cost_usd", "evaluation_errors", "evaluation_skipped"}

const (
	// evaluationOriginExpr is a result's origin: experiment for a result of
	// an experiment run (also one written before the column), else app.
	evaluationOriginExpr = "(CASE WHEN r.origin='experiment' OR r.run_id IS NOT NULL THEN 'experiment' ELSE 'app' END)"
	// evaluationValueExpr is the label of a categorical or boolean result;
	// empty for a score, JSON or text.
	evaluationValueExpr = "(CASE WHEN coalesce(r.metric_type,r.data_type) IN ('categorical','boolean') THEN coalesce(nullif(r.string_value,''),CASE WHEN r.value=1 THEN 'true' WHEN r.value=0 THEN 'false' ELSE '' END) ELSE '' END)"
	// evaluationScored is a result that carries a number to average.
	evaluationScored = "(r.status='ok' AND r.value IS NOT NULL AND coalesce(r.metric_type,r.data_type) IN ('score','numeric'))"
)

// EvaluationQuery is a validated evaluation query.
type EvaluationQuery struct {
	From, To time.Time
	// GroupBy holds names of EvaluationQueryDimensions or
	// UsageQueryDimensions; TagGroups usage tag names (tag:<name>).
	GroupBy   []string
	TagGroups []string
	// Bucket is a calendar unit in TimeZone; StepSeconds, instead, fixed
	// steps counted from the Unix epoch (a monitor's steps).
	Bucket      string
	TimeZone    string
	StepSeconds int64
	Filters     map[string][]string
	TagFilters  map[string][]string
	NonEmpty    []string
	// ScopeTeams, when non-nil, restricts every row to these teams and,
	// of each, to the results recorded in its current organization.
	ScopeTeams []string
	// Experiments keeps the results of experiment runs, which production
	// figures leave out.
	Experiments bool
	// Population narrows the results by the judged traffic's model, key,
	// session and end user (a monitor's query, the rules scope).
	Population *querylang.Expr
	// Limit bounds the groups read.
	Limit   int
	Timeout time.Duration
}

// EvaluationCounts are the additive figures of one group. Only results
// with status ok count as evaluations; errors and skips are counted apart,
// and the judge cost covers every run, failed ones included.
type EvaluationCounts struct {
	Results  int64 `json:"results"`
	Pass     int64 `json:"pass"`
	Fail     int64 `json:"fail"`
	Feedback int64 `json:"feedback"`
	// Scored and ScoreSum are the count and sum of numeric values.
	Scored   int64   `json:"scored"`
	ScoreSum float64 `json:"score_sum"`
	Errors   int64   `json:"errors"`
	Skipped  int64   `json:"skipped"`
	// JudgeCostUSD is the exact decimal sum of the judge costs the ledger
	// knows; JudgeCostIncomplete counts runs whose cost is partial or
	// unknown, which the sum does not cover: unknown is never zero.
	JudgeCostUSD        string `json:"judge_cost_usd"`
	JudgeCostIncomplete int64  `json:"judge_cost_incomplete"`
}

// EvaluationGroup is one group: its bucket (the instant it starts at, zero
// without one), its dimension values in the query's order, and its counts.
type EvaluationGroup struct {
	Bucket time.Time
	Keys   []string
	EvaluationCounts
}

// EvaluationQueryMaxGroups bounds the groups one engine returns.
const EvaluationQueryMaxGroups = 20000

// UsesUsage reports whether the query reads the judged request's log row.
func (q EvaluationQuery) UsesUsage() bool {
	if len(q.TagGroups) > 0 || len(q.TagFilters) > 0 {
		return true
	}
	usage := func(d string) bool { _, own := EvaluationQueryDimensions[d]; return !own }
	for _, d := range q.GroupBy {
		if usage(d) {
			return true
		}
	}
	for _, d := range q.NonEmpty {
		if usage(d) {
			return true
		}
	}
	for d := range q.Filters {
		if usage(d) {
			return true
		}
	}
	return false
}

func (q EvaluationQuery) needsTeams() bool {
	if containsString(q.GroupBy, "organization") || containsString(q.NonEmpty, "organization") {
		return true
	}
	return len(q.Filters["organization"]) > 0
}

// EvaluationDimensionExpr is the expression of a dimension, and whether it
// is known.
func EvaluationDimensionExpr(name string) (string, bool) {
	if expr, ok := EvaluationQueryDimensions[name]; ok {
		return expr, true
	}
	if name == "pricing_status" {
		// A result does not join its request's valuation.
		return "", false
	}
	expr, ok := UsageQueryDimensions[name]
	return expr, ok
}

// Validate refuses anything outside the fixed tables.
func (q EvaluationQuery) Validate() error {
	if !q.From.Before(q.To) || q.Limit < 1 || q.Limit > EvaluationQueryMaxGroups || q.StepSeconds < 0 {
		return ErrConflict
	}
	if q.Bucket != "" && (!UsageQueryBuckets[q.Bucket] || q.StepSeconds > 0) {
		return ErrConflict
	}
	for _, d := range q.GroupBy {
		if _, ok := EvaluationDimensionExpr(d); !ok {
			return ErrConflict
		}
	}
	for d := range q.Filters {
		if _, ok := EvaluationDimensionExpr(d); !ok {
			return ErrConflict
		}
	}
	for _, d := range q.NonEmpty {
		if _, ok := EvaluationDimensionExpr(d); !ok {
			return ErrConflict
		}
	}
	return nil
}

// evaluationPopulationColumns are the fields a monitor's query may name,
// read from the result's own copy of the judged traffic's identity.
var evaluationPopulationColumns = map[string]TraceColumn{
	"model":    {Expr: "coalesce(r.model,'')"},
	"key":      {Expr: "coalesce(r.key_id,'')"},
	"session":  {Expr: "coalesce(r.session_id,'')"},
	"end_user": {Expr: "coalesce(r.end_user,'')"},
}

// EvaluationQuery runs the query in a read-only transaction with a
// statement timeout.
func (s *Store) EvaluationQuery(ctx context.Context, q EvaluationQuery) ([]EvaluationGroup, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	tz := q.TimeZone
	if tz == "" {
		tz = "UTC"
	}
	args := []any{q.From, q.To}
	param := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	selects := []string{"0::bigint"}
	groups := []string{}
	switch {
	case q.Bucket != "":
		// As in the usage query: the transaction's TimeZone is the
		// query's zone, so buckets start at local hours and days.
		selects[0] = fmt.Sprintf("(extract(epoch FROM date_trunc('%s', r.created_at))*1000000)::bigint", q.Bucket)
		groups = append(groups, "1")
	case q.StepSeconds > 0:
		step := param(q.StepSeconds)
		selects[0] = "((floor(extract(epoch FROM r.created_at)/" + step + "::bigint)*" + step + "::bigint)::bigint*1000000)"
		groups = append(groups, "1")
	}
	for _, d := range q.GroupBy {
		// A result whose request has no log row reads an empty value.
		expr, _ := EvaluationDimensionExpr(d)
		selects = append(selects, "coalesce(("+expr+")::text,'')")
		groups = append(groups, strconv.Itoa(len(selects)))
	}
	for _, name := range q.TagGroups {
		selects = append(selects, "coalesce(e.tags->>"+param(name)+",'')")
		groups = append(groups, strconv.Itoa(len(selects)))
	}
	nKeys := len(selects) - 1
	selects = append(selects,
		"count(*) FILTER (WHERE r.status='ok')",
		"count(*) FILTER (WHERE r.status='ok' AND r.assessment='pass')",
		"count(*) FILTER (WHERE r.status='ok' AND r.assessment='fail')",
		"count(*) FILTER (WHERE r.status='ok' AND r.source='feedback')",
		"count(*) FILTER (WHERE "+evaluationScored+")",
		"coalesce(sum(r.value) FILTER (WHERE "+evaluationScored+"),0)::float8",
		"count(*) FILTER (WHERE r.status='error')",
		"count(*) FILTER (WHERE r.status='skipped')",
		"trim_scale(coalesce(sum(r.judge_cost_usd),0))::text",
		"count(*) FILTER (WHERE r.judge_cost_state IN ('partial','unknown'))",
	)
	where := []string{"r.created_at >= $1", "r.created_at < $2", "r.valid", "r.status IN ('ok','error','skipped')"}
	if !q.Experiments {
		where = append(where, evaluationOriginExpr+" = 'app'")
	}
	if q.ScopeTeams != nil {
		teams := param(q.ScopeTeams)
		where = append(where, "r.team_id = ANY("+teams+"::text[])", teamsCurrentOrganization("r.team_id", "r.organization_id", teams))
	}
	for _, d := range sortedKeys(q.Filters) {
		if values := q.Filters[d]; len(values) > 0 {
			expr, _ := EvaluationDimensionExpr(d)
			where = append(where, expr+" = ANY("+param(values)+"::text[])")
		}
	}
	for _, d := range q.NonEmpty {
		expr, _ := EvaluationDimensionExpr(d)
		where = append(where, expr+" <> ''")
	}
	for _, name := range sortedKeys(q.TagFilters) {
		where = append(where, "coalesce(e.tags->>"+param(name)+",'') = ANY("+param(q.TagFilters[name])+"::text[])")
	}
	if q.Population != nil {
		pred, err := CompileTraceExpr(querylang.ScopeRules, q.Population, pgDialect(evaluationPopulationColumns, &args))
		if err != nil {
			return nil, ErrConflict
		}
		where = append(where, pred)
	}
	from := " FROM gateway_eval_scores r"
	if q.UsesUsage() {
		// The judged request's own log row: one row per result, so a
		// request with helper calls or fallback attempts counts once.
		// For a team-scoped reader the row must also have been recorded in
		// the team's current organization, like the result itself: a team
		// that moved never reads its former organization's request log.
		organization := ""
		if q.ScopeTeams != nil {
			organization = " AND " + inOrganizationOf("u.organization_id", "r.team_id")
		}
		from += " LEFT JOIN LATERAL (SELECT u.* FROM gateway_usage_events u WHERE u.request_id=r.request_id AND u.team=r.team_id AND " + countedRequest("u.") + organization + " ORDER BY u.occurred_at DESC LIMIT 1) e ON true"
	}
	if q.needsTeams() {
		from += " LEFT JOIN gateway_teams t ON t.id=r.team_id"
	}
	sql := "SELECT " + strings.Join(selects, ", ") + from + " WHERE " + strings.Join(where, " AND ")
	if len(groups) > 0 {
		sql += " GROUP BY " + strings.Join(groups, ",")
	}
	sql += " ORDER BY 1 DESC, " + strconv.Itoa(nKeys+2) + " DESC LIMIT " + param(q.Limit)
	timeout := q.Timeout
	if timeout <= 0 || timeout > 30*time.Second {
		timeout = 5 * time.Second
	}
	timeout = max(timeout, 100*time.Millisecond)
	ctx, cancel := context.WithTimeout(ctx, timeout+time.Second)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT set_config('statement_timeout', $1, true)", strconv.FormatInt(timeout.Milliseconds(), 10)); err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, "SELECT set_config('TimeZone', $1, true)", tz); err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "22023" {
			return nil, ErrInvalidTimeZone
		}
		return nil, err
	}
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EvaluationGroup{}
	for rows.Next() {
		g := EvaluationGroup{Keys: make([]string, nKeys)}
		var micros int64
		targets := []any{&micros}
		for i := range g.Keys {
			targets = append(targets, &g.Keys[i])
		}
		targets = append(targets, &g.Results, &g.Pass, &g.Fail, &g.Feedback, &g.Scored, &g.ScoreSum, &g.Errors, &g.Skipped, &g.JudgeCostUSD, &g.JudgeCostIncomplete)
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		if q.Bucket != "" || q.StepSeconds > 0 {
			g.Bucket = time.UnixMicro(micros).UTC()
		}
		out = append(out, g)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return out, tx.Commit(ctx)
}

// PendingEvaluationJobs counts the evaluation jobs waiting to run, for the
// gateway_evaluation_pending gauge.
func (s *Store) PendingEvaluationJobs(ctx context.Context) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_eval_jobs WHERE status='pending'`).Scan(&n)
	return n, err
}
