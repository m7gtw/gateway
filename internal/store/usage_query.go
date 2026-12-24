package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/usagerepo"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The structured usage query groups the usage history by any
// combination of the stored dimensions and a calendar bucket. Every SQL
// fragment below is chosen from these fixed tables by validated names;
// every value travels as a bind parameter. The caller has already applied
// authorization: Scope.Teams is the session's team membership for scoped
// roles and is never widened here.

// UsageQueryDimensions maps a dimension name to its SQL expression.
var UsageQueryDimensions = map[string]string{
	"team":            "e.team",
	"organization":    usageQueryOrganization,
	"model":           "e.model",
	"requested_model": "coalesce(e.requested_model,e.model)",
	"provider":        "e.provider",
	"key_id":          "e.key_id",
	"principal":       "e.principal",
	"operation":       "e.operation",
	"status":          "e.status::text",
	"status_class":    "((e.status/100)::text||'xx')",
	"error_code":      "coalesce(e.error_code,'')",
	"guardrail":       "coalesce(e.guardrail_blocked,'')",
	"timeout_kind":    "coalesce(e.timeout_kind,'')",
	"cache_kind":      "coalesce(e.cache_kind,'')",
	"service_tier":    "coalesce(e.service_tier,'')",
	"auto_route":      "coalesce(e.auto_route,'')",
	"end_user":        "coalesce(e.end_user,'')",
	// client is the coding agent or IDE assistant agent_recognition named
	// for the request (ai_tool_budgets): a rule's name or
	// "user-agent:<product>"; empty for a request that named none or was
	// recorded with the flag off.
	"client":     "coalesce(e.client,'')",
	"session_id": "coalesce(e.session_id,'')",
	"owner":      "coalesce(e.owner_kind||':'||e.owner_id,'')",
	// owner_kind is user, workload or empty (no owner), so the Analytics
	// screen can narrow the owner breakdown to people or workloads.
	"owner_kind": "coalesce(e.owner_kind,'')",
	"project_id": "coalesce(e.team||'/'||e.project_id,'')",
	"created_by": "coalesce(e.key_created_by,'')",
	// origin is how the request entered: app for a row without
	// one. The gateway offers it with evaluation_tracing on.
	"origin": "coalesce(e.origin,'app')",
	// helper_kind is a helper call's sub-kind; empty on every
	// other row.
	"helper_kind": "coalesce(e.helper_kind,'')",
	// The customer the request named (customer_portal), resolved
	// from a trusted key's headers. A customer team
	// and member are unique within their customer organization, so they
	// read "org/team" and "org/member"; empty when the request named none
	// or the member was erased.
	"customer_org":    "coalesce(e.customer_org,'')",
	"customer_team":   "coalesce(e.customer_org||'/'||e.customer_team,'')",
	"customer_member": "coalesce(e.customer_org||'/'||e.customer_member,'')",
	// Whether an answered call's cost could be computed
	// (pricing_coverage), from its stored valuation; empty for a call that
	// was not answered (a failure has nothing to price).
	"pricing_status": pricingStatusExpr,
	// The prompt revision the request was built from and how the gateway
	// knows it (prompt_tracking); empty for a request without.
	"prompt_id":       "coalesce(e.prompt_id,'')",
	"prompt_revision": "coalesce(e.prompt_revision::text,'')",
	"prompt_source":   "coalesce(e.prompt_source,'')",
	"prompt_label":    "coalesce(e.prompt_label,'')",
}

// pricingStatusExpr classifies a stored valuation as
// usagerepo.PricingCoverage does: known is complete, partial or a missing
// final usage or cached-token price is partial, counters that do not add
// up are inconsistent, a call a person's own plan paid for is covered,
// and anything else (no price, no valuation row) is unavailable. The lists are the package's own constants.
var pricingStatusExpr = "(CASE WHEN e.status < 200 OR e.status >= 300 THEN '' WHEN v.state='known' THEN 'complete' WHEN v.state='estimated' THEN 'estimated' WHEN v.state='covered' THEN 'covered' WHEN v.state='partial' OR v.reason IN (" + sqlTextList(usagerepo.PricingPartialReasons) + ") THEN 'partial' WHEN v.reason IN (" + sqlTextList(usagerepo.PricingInconsistentReasons) + ") THEN 'inconsistent' ELSE 'unavailable' END)"

// sqlTextList writes fixed identifiers as SQL text literals.
func sqlTextList(values []string) string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = "'" + strings.ReplaceAll(v, "'", "''") + "'"
	}
	return strings.Join(out, ",")
}

// UsageQueryMetrics maps a metric name to its aggregate. cost_usd is the
// sum of known valuations only; priced_requests and unpriced_requests are
// always returned beside it, because unknown cost is never zero. A sum of
// bigint is numeric in PostgreSQL, which the driver scans as a struct: the
// token sums are cast back to bigint so they reach JSON as integers
// (a review found them printed as "{2786 0 false finite true}").
//
// requests, success, errors, the error rate and latency count client
// requests only (helper calls and fallback attempts are left
// out, so each client request counts once); calls counts every row, and
// token sums and cost cover every row.
var UsageQueryMetrics = map[string]string{
	"requests":            "count(*) FILTER (WHERE " + countedRequest("e.") + ")",
	"calls":               "count(*)",
	"success":             "count(*) FILTER (WHERE " + countedRequest("e.") + " AND " + succeededRequest("e.") + ")",
	"errors":              "count(*) FILTER (WHERE " + countedRequest("e.") + " AND " + failedRequest("e.") + ")",
	"error_rate":          "round((count(*) FILTER (WHERE " + countedRequest("e.") + " AND " + failedRequest("e.") + "))::numeric/greatest(count(*) FILTER (WHERE " + countedRequest("e.") + "),1),4)::float8",
	"input_tokens":        "coalesce(sum(e.input_tokens),0)::bigint",
	"output_tokens":       "coalesce(sum(e.output_tokens),0)::bigint",
	"total_tokens":        "coalesce(sum(coalesce(e.input_tokens,0)+coalesce(e.output_tokens,0)),0)::bigint",
	"cached_input_tokens": "coalesce(sum(e.cached_input_tokens),0)::bigint",
	"token_reports":       "count(*) FILTER (WHERE e.input_tokens IS NOT NULL OR e.output_tokens IS NOT NULL)",
	// The prompt the same on every route: input_tokens is the
	// provider's own count, which leaves the prompt-cache reads and writes
	// out on native Messages and keeps them in elsewhere. These read the
	// measurement split the valuation proved (v149): the whole prompt, cache
	// included, and its cache reads and writes. A request without a proven
	// split is left out of the sums and counted apart by
	// prompt_token_reports, never as zero.
	"prompt_tokens":        "coalesce(sum(e.measured_input_tokens),0)::bigint",
	"cache_read_tokens":    "coalesce(sum(e.cache_read_tokens),0)::bigint",
	"cache_write_tokens":   "coalesce(sum(coalesce(e.cache_write_tokens,0)+coalesce(e.cache_write_1h_tokens,0)) FILTER (WHERE e.measured_input_tokens IS NOT NULL),0)::bigint",
	"prompt_token_reports": "count(*) FILTER (WHERE e.measured_input_tokens IS NOT NULL)",
	"cost_usd":             "sum(v.amount_usd) FILTER (WHERE v.amount_usd IS NOT NULL)",
	// The cost of one request (cost_request_insights):
	// percentiles of the known amounts, each an actual request's amount
	// (percentile_disc), the largest and the mean; unknown is left out.
	"p50_cost_usd":       "percentile_disc(0.5) WITHIN GROUP (ORDER BY v.amount_usd) FILTER (WHERE v.amount_usd IS NOT NULL)",
	"p95_cost_usd":       "percentile_disc(0.95) WITHIN GROUP (ORDER BY v.amount_usd) FILTER (WHERE v.amount_usd IS NOT NULL)",
	"p99_cost_usd":       "percentile_disc(0.99) WITHIN GROUP (ORDER BY v.amount_usd) FILTER (WHERE v.amount_usd IS NOT NULL)",
	"max_cost_usd":       "max(v.amount_usd) FILTER (WHERE v.amount_usd IS NOT NULL)",
	"avg_cost_usd":       "round(avg(v.amount_usd) FILTER (WHERE v.amount_usd IS NOT NULL),12)",
	"priced_requests":    "count(*) FILTER (WHERE v.amount_usd IS NOT NULL)",
	"unpriced_requests":  "count(*) FILTER (WHERE v.amount_usd IS NULL)",
	"estimated_requests": "count(*) FILTER (WHERE v.state='estimated')",
	"estimated_cost_usd": "sum(v.amount_usd) FILTER (WHERE v.state='estimated')",
	"estimated_share":    "coalesce(sum(v.amount_usd) FILTER (WHERE v.state='estimated'),0)/nullif(sum(v.amount_usd),0)",
	"avg_latency_ms":     "round(coalesce(avg(e.duration_ms) FILTER (WHERE " + countedRequest("e.") + "),0)::numeric,1)::float8",
	"p50_latency_ms":     "round(coalesce(percentile_cont(0.5) WITHIN GROUP (ORDER BY e.duration_ms) FILTER (WHERE " + countedRequest("e.") + "),0)::numeric,1)::float8",
	"p95_latency_ms":     "round(coalesce(percentile_cont(0.95) WITHIN GROUP (ORDER BY e.duration_ms) FILTER (WHERE " + countedRequest("e.") + "),0)::numeric,1)::float8",
	"p99_latency_ms":     "round(coalesce(percentile_cont(0.99) WITHIN GROUP (ORDER BY e.duration_ms) FILTER (WHERE " + countedRequest("e.") + "),0)::numeric,1)::float8",
	"avg_ttfb_ms":        "round(avg(e.ttfb_ms) FILTER (WHERE " + countedRequest("e.") + ")::numeric,1)::float8",
	// What the chat answer cache saved (cache_hit_savings): the hits, the
	// tokens their stored answers measured, and the cost and latency
	// recorded on each hit from the call that produced its answer. Nothing
	// here is spend, and nothing is priced by the query. Each sum adds what
	// the hits recorded and is NULL when none recorded it, never zero, and
	// saved_cost_hits and saved_latency_hits count the hits behind the cost
	// and the latency, so a hit with an unknown saving is counted apart.
	"cache_hits":          "count(*) FILTER (WHERE e.cache_kind IS NOT NULL)",
	"saved_input_tokens":  "(sum(e.avoided_input_tokens) FILTER (WHERE e.cache_kind IS NOT NULL))::bigint",
	"saved_output_tokens": "(sum(e.avoided_output_tokens) FILTER (WHERE e.cache_kind IS NOT NULL))::bigint",
	"saved_cost_usd":      "sum(e.saved_cost_usd) FILTER (WHERE e.cache_kind IS NOT NULL)",
	"saved_cost_hits":     "count(*) FILTER (WHERE e.cache_kind IS NOT NULL AND e.saved_cost_usd IS NOT NULL)",
	"saved_latency_ms":    "(sum(e.saved_latency_ms) FILTER (WHERE e.cache_kind IS NOT NULL))::bigint",
	"saved_latency_hits":  "count(*) FILTER (WHERE e.cache_kind IS NOT NULL AND e.saved_latency_ms IS NOT NULL)",
}

// UsageQuerySavingMetric reports a metric of what the chat answer cache
// saved. saved_cost_usd is an exact USD amount, as a money metric is, but
// it reads the usage event alone: it is not spend and joins no valuation.
func UsageQuerySavingMetric(m string) bool {
	switch m {
	case "cache_hits", "saved_input_tokens", "saved_output_tokens", "saved_cost_usd", "saved_cost_hits", "saved_latency_ms", "saved_latency_hits":
		return true
	}
	return false
}

// UsageQueryBuckets are the date_trunc units a query may bucket by.
var UsageQueryBuckets = map[string]bool{"minute": true, "hour": true, "day": true, "week": true, "month": true}

// ErrInvalidTimeZone is a time zone PostgreSQL does not know.
var ErrInvalidTimeZone = errors.New("unknown time zone")

// UsageQuery is a validated query. Dimensions, metrics and the bucket are
// names from the tables above; Filters hold exact values per dimension.
type UsageQuery struct {
	From, To   time.Time
	GroupBy    []string
	TagGroups  []string // usage tag names grouped as tag:<name>
	Bucket     string
	TimeZone   string
	Metrics    []string
	Filters    map[string][]string
	TagFilters map[string][]string
	// NonEmpty keeps rows whose dimension is set (not the empty value):
	// "blocked by some guardrail", "with a gateway error code".
	NonEmpty []string
	// ScopeTeams, when non-nil, restricts every row to these teams (the
	// session membership of a team-scoped role). An empty non-nil list
	// matches nothing.
	ScopeTeams []string
	// Organization restricts rows to those recorded in one organization
	// (usageQueryOrganization).
	Organization string
	OrderBy      string
	Descending   bool
	Limit        int
	Timeout      time.Duration
}

// UsageQueryResult is a table: the column names, then one row per group.
type UsageQueryResult struct {
	Columns     []string `json:"columns"`
	Rows        [][]any  `json:"rows"`
	TotalGroups int64    `json:"total_groups"`
	Truncated   bool     `json:"truncated"`
}

// usageQueryOrganization is the organization of a request: the one it was
// recorded in, so a team's past spend stays with the organization it was
// in when the team moves. A row that records none
// (organizations off when it was written, or written before the column)
// stays with its team and counts for the team's organization of now.
const usageQueryOrganization = "coalesce(nullif(e.organization_id,''),t.organization_id,'')"

func (q UsageQuery) needsValuation() bool {
	if slices.Contains(q.GroupBy, "pricing_status") || slices.Contains(q.NonEmpty, "pricing_status") || len(q.Filters["pricing_status"]) > 0 {
		return true
	}
	for _, m := range q.Metrics {
		if m == "priced_requests" || m == "unpriced_requests" || m == "estimated_requests" || m == "estimated_share" || UsageQueryMoneyMetric(m) {
			return true
		}
	}
	return false
}

// UsageQueryMoneyMetric reports a metric whose value is an exact USD
// amount: the spend and the cost of one request.
func UsageQueryMoneyMetric(m string) bool {
	switch m {
	case "cost_usd", "estimated_cost_usd", "p50_cost_usd", "p95_cost_usd", "p99_cost_usd", "max_cost_usd", "avg_cost_usd":
		return true
	}
	return false
}

func (q UsageQuery) needsTeams() bool {
	if q.Organization != "" {
		return true
	}
	for _, d := range q.GroupBy {
		if d == "organization" {
			return true
		}
	}
	for _, d := range q.NonEmpty {
		if d == "organization" {
			return true
		}
	}
	return len(q.Filters["organization"]) > 0
}

// Validate refuses anything outside the fixed tables, so the SQL builder
// never sees a name it did not define.
func (q UsageQuery) Validate() error {
	if !q.From.Before(q.To) || q.Limit < 1 || q.Limit > 1000 {
		return ErrConflict
	}
	if q.Bucket != "" && !UsageQueryBuckets[q.Bucket] {
		return ErrConflict
	}
	for _, d := range q.GroupBy {
		if _, ok := UsageQueryDimensions[d]; !ok {
			return ErrConflict
		}
	}
	for d := range q.Filters {
		if _, ok := UsageQueryDimensions[d]; !ok {
			return ErrConflict
		}
	}
	for _, d := range q.NonEmpty {
		if _, ok := UsageQueryDimensions[d]; !ok {
			return ErrConflict
		}
	}
	if len(q.Metrics) == 0 {
		return ErrConflict
	}
	for _, m := range q.Metrics {
		if _, ok := UsageQueryMetrics[m]; !ok {
			return ErrConflict
		}
	}
	return nil
}

// UsageQuery runs the query in a read-only transaction with a statement
// timeout, so a costly grouping ends instead of holding a connection.
func (s *Store) UsageQuery(ctx context.Context, q UsageQuery) (UsageQueryResult, error) {
	out := UsageQueryResult{Columns: []string{}, Rows: [][]any{}}
	if err := q.Validate(); err != nil {
		return out, err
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
	selects, groups := []string{}, []string{}
	bucketExpr := ""
	if q.Bucket != "" {
		// The transaction's TimeZone is the query's zone, so date_trunc on a
		// timestamptz starts buckets at the zone's local hours and days, and
		// the label carries the offset: the two 01:30 hours of a DST
		// fall-back stay two buckets (01:30-04:00 and 01:30-05:00). Groups
		// and order use the instant, never the label's text.
		bucketExpr = fmt.Sprintf("date_trunc('%s', e.occurred_at)", q.Bucket)
		selects = append(selects, "to_char("+bucketExpr+`,'YYYY-MM-DD"T"HH24:MITZH:TZM')`)
		out.Columns = append(out.Columns, "bucket")
	}
	for _, d := range q.GroupBy {
		selects = append(selects, UsageQueryDimensions[d])
		out.Columns = append(out.Columns, d)
	}
	for _, name := range q.TagGroups {
		selects = append(selects, "coalesce(e.tags->>"+param(name)+",'')")
		out.Columns = append(out.Columns, "tag:"+name)
	}
	for i := range selects {
		if i == 0 && bucketExpr != "" {
			groups = append(groups, bucketExpr)
			continue
		}
		groups = append(groups, strconv.Itoa(i+1))
	}
	nGroup := len(selects)
	metrics := append([]string{}, q.Metrics...)
	if q.needsValuation() {
		for _, extra := range []string{"priced_requests", "unpriced_requests", "estimated_requests", "estimated_cost_usd", "estimated_share"} {
			if !containsString(metrics, extra) {
				metrics = append(metrics, extra)
			}
		}
	}
	orderBy := map[string]string{}
	if bucketExpr != "" {
		orderBy["bucket"] = bucketExpr
	}
	for _, m := range metrics {
		expr := UsageQueryMetrics[m]
		orderBy[m] = expr
		if UsageQueryMoneyMetric(m) || m == "saved_cost_usd" || m == "estimated_share" {
			// Exact decimal text for the answer; the numeric value orders.
			expr = "trim_scale(" + expr + ")::text"
		}
		selects = append(selects, expr)
		out.Columns = append(out.Columns, m)
	}
	where := []string{"e.occurred_at >= $1", "e.occurred_at < $2"}
	if q.ScopeTeams != nil {
		// The reader's teams, and of each only the requests recorded in
		// its current organization.
		teams := param(q.ScopeTeams)
		where = append(where, teamRows("e.team", "e.organization_id", teams))
	}
	if q.Organization != "" {
		where = append(where, usageQueryOrganization+" = "+param(q.Organization))
	}
	for _, d := range sortedKeys(q.Filters) {
		values := q.Filters[d]
		if len(values) == 0 {
			continue
		}
		where = append(where, UsageQueryDimensions[d]+" = ANY("+param(values)+"::text[])")
		if d == "prompt_id" && !slices.Contains(values, "") {
			// The same rows, written so that the partial prompt indexes
			// (EnsurePromptIndexes) apply: the coalesce above
			// hides the column from the planner.
			where = append(where, "e.prompt_id = ANY("+param(values)+"::text[])")
		}
	}
	for _, d := range q.NonEmpty {
		where = append(where, UsageQueryDimensions[d]+" <> ''")
		if d == "prompt_id" {
			where = append(where, "e.prompt_id IS NOT NULL")
		}
	}
	for _, name := range sortedKeys(q.TagFilters) {
		where = append(where, "coalesce(e.tags->>"+param(name)+",'') = ANY("+param(q.TagFilters[name])+"::text[])")
	}
	from := " FROM gateway_usage_events e"
	if q.needsValuation() {
		from += " LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id"
	}
	if q.needsTeams() {
		from += " LEFT JOIN gateway_teams t ON t.id=e.team"
	}
	order := []string{}
	if q.OrderBy != "" {
		idx := -1
		for i, c := range out.Columns {
			if c == q.OrderBy {
				idx = i
			}
		}
		if idx < 0 {
			return out, ErrConflict
		}
		dir := " ASC"
		if q.Descending {
			dir = " DESC"
		}
		key := strconv.Itoa(idx + 1)
		if expr, ok := orderBy[q.OrderBy]; ok {
			key = expr
		}
		order = append(order, key+dir+" NULLS LAST")
	} else if bucketExpr != "" {
		order = append(order, bucketExpr+" ASC")
	} else {
		order = append(order, UsageQueryMetrics[metrics[0]]+" DESC NULLS LAST")
	}
	for i := 1; i <= nGroup; i++ {
		if i == 1 && bucketExpr != "" {
			order = append(order, bucketExpr)
			continue
		}
		order = append(order, strconv.Itoa(i))
	}
	sql := "SELECT " + strings.Join(selects, ", ") + ", count(*) OVER () " + from + " WHERE " + strings.Join(where, " AND ")
	if nGroup > 0 {
		sql += " GROUP BY " + strings.Join(groups, ",")
	}
	sql += " ORDER BY " + strings.Join(order, ", ") + " LIMIT " + param(q.Limit)
	timeout := queryTimeout(ctx, q.Timeout, usageQueryFallback)
	ctx, cancel := context.WithTimeout(ctx, timeout+serverCancelGrace)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT set_config('statement_timeout', $1, true)", strconv.FormatInt(timeout.Milliseconds(), 10)); err != nil {
		return out, err
	}
	// An unknown zone is the caller's mistake, not a storage failure.
	if _, err = tx.Exec(ctx, "SELECT set_config('TimeZone', $1, true)", tz); err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "22023" {
			return out, ErrInvalidTimeZone
		}
		return out, err
	}
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	width := len(out.Columns)
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			return out, err
		}
		row := make([]any, width)
		for i := 0; i < width; i++ {
			row[i] = usageQueryValue(values[i])
		}
		if total, ok := values[width].(int64); ok {
			out.TotalGroups = total
		}
		out.Rows = append(out.Rows, row)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	out.Truncated = out.TotalGroups > int64(len(out.Rows))
	return out, tx.Commit(ctx)
}

// usageQueryValue passes the scanned value through: cost arrives as exact
// decimal text, counts as integers and latencies as float8, so JSON never
// rounds money through a float.
func usageQueryValue(v any) any {
	switch x := v.(type) {
	case nil, int64, int32, string, float64, bool:
		return x
	default:
		return fmt.Sprint(v)
	}
}

func sortedKeys(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func containsString(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
