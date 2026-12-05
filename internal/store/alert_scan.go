package store

import (
	"context"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/querylang"
)

// Alert scans: the bounded aggregate a scheduled alert rule, its
// backtest and the built-in rules run over the request log or the stored
// spans. One builder writes the statement for both engines from fixed
// tables of fields and metrics chosen by validated names; every value is a
// bind parameter. Authorization is AlertScan.Teams, resolved before the
// store and applied in WHERE, so it precedes every aggregate.

// AlertScan is one validated scan.
type AlertScan struct {
	Signal   string
	From, To time.Time
	Filters  []config.AlertRuleFilter
	// Query is the rule's parsed query, its evaluation and
	// request-span terms already resolved to sets; nil for none.
	Query *querylang.Expr
	// Teams restricts every row to these teams; nil is every team (a
	// global rule) and an empty list matches nothing.
	Teams []string
	// Current is the current organization of each of Teams, read from the
	// team catalogue for the scan: a team's rows are those recorded in
	// the organization it is in now, so a rule does
	// not judge what a team did under its former organization. A team
	// missing from it counts only rows that record no organization.
	Current TeamOrganizations
	// Organization is set for an organization's rule: the rows recorded
	// in that organization, whichever team recorded them, and the rows of
	// Teams (its teams now) that record none.
	Organization string
	Metric       string
	GroupBy      string
	// BucketSeconds splits the range into tumbling buckets counted from
	// From (the backtest); zero is one bucket.
	BucketSeconds int64
	// Ascending returns the lowest values first (a "below" rule); the
	// default is the highest first.
	Ascending bool
	// Limit bounds the rows returned (groups times buckets).
	Limit   int
	Timeout time.Duration
	// MaxBuckets raises the bucket bound of an ungrouped scan (a
	// monitor's backtest reads one count per step of several days); zero
	// keeps AlertScanMaxBuckets.
	MaxBuckets int
}

// AlertScanRow is one group of one bucket. Value is nil when the metric is
// unknown there (no rows for a rate or a percentile, no priced row for
// spend): unknown is never zero.
type AlertScanRow struct {
	Bucket int64    `json:"bucket"`
	Group  string   `json:"group"`
	Value  *float64 `json:"value"`
	Rows   int64    `json:"rows"`
}

// AlertSample is one matching request or span, for the links of an alert.
type AlertSample struct {
	At         time.Time `json:"at"`
	RequestID  string    `json:"request_id,omitempty"`
	TraceID    string    `json:"trace_id,omitempty"`
	SpanID     string    `json:"span_id,omitempty"`
	Team       string    `json:"team,omitempty"`
	Name       string    `json:"name,omitempty"`
	Model      string    `json:"model,omitempty"`
	Provider   string    `json:"provider,omitempty"`
	Status     int       `json:"status,omitempty"`
	ErrorCode  string    `json:"error_code,omitempty"`
	DurationMS int64     `json:"duration_ms"`
}

// Bounds of a scan.
const (
	AlertScanMaxRows    = 2000
	AlertScanMaxBuckets = 300
	AlertScanMaxSamples = 20
	// AlertScanMaxBacktestBuckets is the most buckets MaxBuckets may ask
	// for: seven days of one-minute steps and one day of window.
	AlertScanMaxBacktestBuckets = 8 * 24 * 60
	AlertScanTimeout            = 10 * time.Second
)

// Validate refuses anything outside the fixed tables.
func (q AlertScan) Validate() error {
	if !q.From.Before(q.To) || q.To.Sub(q.From) > config.MaxAlertRuleWindow+time.Hour || q.BucketSeconds < 0 {
		return ErrConflict
	}
	if q.Signal != config.AlertSignalRequests && q.Signal != config.AlertSignalSpans {
		return ErrConflict
	}
	if q.Metric != "" && !slices.Contains(config.AlertMetrics(q.Signal), q.Metric) {
		return ErrConflict
	}
	buckets := AlertScanMaxBuckets
	if q.MaxBuckets > 0 {
		if q.GroupBy != "" || q.MaxBuckets > AlertScanMaxBacktestBuckets {
			return ErrConflict
		}
		buckets = q.MaxBuckets
	}
	if q.BucketSeconds > 0 && q.To.Sub(q.From) > time.Duration(q.BucketSeconds)*time.Second*time.Duration(buckets) {
		return ErrConflict
	}
	probe := config.AlertRule{ID: "scan", Name: "scan", Scope: config.AlertScopeGlobal, Mode: config.AlertModeScheduled, Signal: q.Signal, Filters: q.Filters, GroupBy: q.GroupBy}
	if probe.Validate() != nil {
		return ErrConflict
	}
	return nil
}

// AlertScanDialect is what differs between the engines.
type AlertScanDialect struct {
	// Table is the FROM clause of a signal (with its alias and joins).
	Table func(signal string, valuation bool) string
	// Time, Team and Organization are the timestamp, team and
	// organization columns of a signal.
	Time, Team, Organization func(signal string) string
	// NoOrganization tests that a row records no organization;
	// CurrentOrganization that it records none or the one its team is in
	// now, from two parallel lists.
	NoOrganization      func(column string) string
	CurrentOrganization func(args *[]any, team, column string, teams, organizations []string) string
	// Fields maps signal and field to its expression; a numeric field
	// compares as an integer, any other as text.
	Fields map[string]map[string]string
	// Metrics maps signal and metric to a nullable float aggregate.
	Metrics map[string]map[string]string
	// GroupText renders a field expression as text for GROUP BY.
	GroupText func(expr string, numeric bool) string
	// Param binds a value and returns its placeholder; AnyOf tests
	// membership of expr in a bound list; After and Before bound time.
	Param  func(args *[]any, v any) string
	AnyOf  func(args *[]any, expr string, values any) string
	Since  func(args *[]any, column string, t time.Time) string
	Until  func(args *[]any, column string, t time.Time) string
	Bucket func(args *[]any, column string, from time.Time, seconds int64) string
	// Query writes the scan's parsed query as one predicate over the
	// signal's rows.
	Query func(q AlertScan, args *[]any) (string, error)
	// Rows is the count of matching rows as a 64-bit integer.
	Rows string
	// Empty is the constant text '' and Zero the constant integer 0.
	Empty, Zero string
	// Samples are the columns of a sample row per signal, in the order of
	// AlertSample's scan.
	Samples map[string]string
}

func alertNumeric(signal, field string) bool {
	for _, f := range config.AlertFields(signal) {
		if f.Name == field {
			return f.Numeric
		}
	}
	return false
}

// where builds the shared predicate; its args follow the statement's order.
func (d AlertScanDialect) where(q AlertScan, args *[]any) (string, error) {
	parts := []string{d.Since(args, d.Time(q.Signal), q.From), d.Until(args, d.Time(q.Signal), q.To)}
	if scope := d.teamScope(q, args); scope != "" {
		parts = append(parts, scope)
	}
	for _, f := range q.Filters {
		expr := d.Fields[q.Signal][f.Field]
		numeric := alertNumeric(q.Signal, f.Field)
		op := f.Op
		if op == "" {
			op = "eq"
		}
		if !numeric {
			test := d.AnyOf(args, expr, append([]string{}, f.Values...))
			if op == "neq" {
				test = "NOT (" + test + ")"
			}
			parts = append(parts, test)
			continue
		}
		numbers := make([]int64, 0, len(f.Values))
		for _, v := range f.Values {
			n, _ := strconv.ParseInt(v, 10, 64)
			numbers = append(numbers, n)
		}
		switch op {
		case "eq":
			parts = append(parts, d.AnyOf(args, expr, numbers))
		case "neq":
			parts = append(parts, "NOT ("+d.AnyOf(args, expr, numbers)+")")
		default:
			sign := map[string]string{"gt": ">", "gte": ">=", "lt": "<", "lte": "<="}[op]
			parts = append(parts, expr+" "+sign+" "+d.Param(args, numbers[0]))
		}
	}
	if q.Query != nil {
		if d.Query == nil {
			return "", ErrTraceQuery
		}
		p, err := d.Query(q, args)
		if err != nil {
			return "", err
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, " AND "), nil
}

// teamScope is the scan's team restriction with the organization rule of
// recorded data; empty for a global scan. Each value is bound in the order
// it appears in the text (the analytics store binds by position).
func (d AlertScanDialect) teamScope(q AlertScan, args *[]any) string {
	if q.Teams == nil {
		return ""
	}
	team, organization := d.Team(q.Signal), d.Organization(q.Signal)
	teams := append([]string{}, q.Teams...)
	if q.Organization != "" {
		recorded := organization + " = " + d.Param(args, q.Organization)
		return "(" + recorded + " OR (" + d.NoOrganization(organization) + " AND " + d.AnyOf(args, team, teams) + "))"
	}
	member := d.AnyOf(args, team, teams)
	current, organizations := q.Current.Lists()
	if len(current) == 0 {
		return member + " AND " + d.NoOrganization(organization)
	}
	return member + " AND " + d.CurrentOrganization(args, team, organization, current, organizations)
}

// Statement writes the aggregate of a valid scan.
func (d AlertScanDialect) Statement(q AlertScan) (string, []any, error) {
	args := []any{}
	metric := q.Metric
	if metric == "" {
		metric = "count"
	}
	bucket, group := d.Zero, d.Empty
	groups := []string{}
	if q.BucketSeconds > 0 {
		bucket = d.Bucket(&args, d.Time(q.Signal), q.From, q.BucketSeconds)
		groups = append(groups, "b")
	}
	if q.GroupBy != "" {
		group = d.GroupText(d.Fields[q.Signal][q.GroupBy], alertNumeric(q.Signal, q.GroupBy))
		groups = append(groups, "g")
	}
	where, err := d.where(q, &args)
	if err != nil {
		return "", nil, err
	}
	sql := "SELECT " + bucket + " AS b, " + group + " AS g, " + d.Metrics[q.Signal][metric] + " AS v, " + d.Rows + " AS n FROM " + d.Table(q.Signal, metric == "spend_usd") + " WHERE " + where
	if len(groups) > 0 {
		sql += " GROUP BY " + strings.Join(groups, ", ")
	}
	limit := q.Limit
	if limit < 1 || limit > max(AlertScanMaxRows, q.MaxBuckets) {
		limit = max(AlertScanMaxRows, q.MaxBuckets)
	}
	// Newest bucket first: a truncated result loses the oldest history,
	// never the window being judged.
	direction := "DESC"
	if q.Ascending {
		direction = "ASC"
	}
	sql += " ORDER BY b DESC, v " + direction + " NULLS LAST, g ASC LIMIT " + strconv.Itoa(limit)
	return sql, args, nil
}

// SampleStatement writes the newest matching rows of a valid scan.
func (d AlertScanDialect) SampleStatement(q AlertScan, limit int) (string, []any, error) {
	args := []any{}
	if limit < 1 || limit > AlertScanMaxSamples {
		limit = AlertScanMaxSamples
	}
	where, err := d.where(q, &args)
	if err != nil {
		return "", nil, err
	}
	return "SELECT " + d.Samples[q.Signal] + " FROM " + d.Table(q.Signal, false) + " WHERE " + where + " ORDER BY " + d.Time(q.Signal) + " DESC LIMIT " + strconv.Itoa(limit), args, nil
}

// FiniteValue drops a NaN or infinite aggregate (an average of no rows).
func FiniteValue(v *float64) *float64 {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
		return nil
	}
	return v
}

func pgParam(args *[]any, v any) string {
	*args = append(*args, v)
	return "$" + strconv.Itoa(len(*args))
}

const alertFailedSpan = `s.status='error'`

// alertScanPostgres is the PostgreSQL dialect.
var alertScanPostgres = AlertScanDialect{
	// The query reads its signal's table by its own column names, so it
	// is a semi-join on the row's key: the scan's joins and aliases stay
	// out of it. Its window repeats the scan's, so only that range is
	// read.
	Query: func(q AlertScan, args *[]any) (string, error) {
		window := func(column string) string {
			return column + " >= " + pgParam(args, q.From) + " AND " + column + " < " + pgParam(args, q.To)
		}
		if q.Signal == config.AlertSignalSpans {
			w := window("started_at")
			p, err := CompileTraceExpr(querylang.ScopeSpans, q.Query, pgDialect(pgSpanColumns, args))
			if err != nil {
				return "", err
			}
			return "(s.trace_id, s.span_id, s.started_at) IN (SELECT trace_id, span_id, started_at FROM gateway_spans WHERE " + w + " AND " + p + ")", nil
		}
		w := window("occurred_at")
		p, err := CompileTraceExpr(querylang.ScopeLogs, q.Query, pgLogDialect(args))
		if err != nil {
			return "", err
		}
		return "e.id IN (SELECT id FROM gateway_usage_events WHERE " + w + " AND " + p + ")", nil
	},
	Table: func(signal string, valuation bool) string {
		if signal == config.AlertSignalSpans {
			return "gateway_spans s"
		}
		if valuation {
			return "gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id"
		}
		return "gateway_usage_events e"
	},
	Time: func(signal string) string {
		if signal == config.AlertSignalSpans {
			return "s.started_at"
		}
		return "e.occurred_at"
	},
	Team: func(signal string) string {
		if signal == config.AlertSignalSpans {
			return "s.team_id"
		}
		return "e.team"
	},
	Organization: func(signal string) string {
		if signal == config.AlertSignalSpans {
			return "s.organization_id"
		}
		return "e.organization_id"
	},
	NoOrganization: func(column string) string { return "(" + noOrganization(column) + ")" },
	CurrentOrganization: func(args *[]any, team, column string, teams, organizations []string) string {
		return "((" + noOrganization(column) + ") OR (" + team + "," + column + ") IN (SELECT * FROM unnest(" + pgParam(args, teams) + "::text[]," + pgParam(args, organizations) + "::text[])))"
	},
	Fields: map[string]map[string]string{
		config.AlertSignalRequests: {
			"team": "e.team", "model": "e.model", "requested_model": "coalesce(e.requested_model,e.model)", "provider": "e.provider", "operation": "e.operation",
			"status": "e.status", "status_class": "((e.status/100)::text||'xx')", "error_code": "coalesce(e.error_code,'')", "origin": "coalesce(e.origin,'app')",
			"key_id": "e.key_id", "principal": "e.principal", "end_user": "coalesce(e.end_user,'')", "guardrail": "coalesce(e.guardrail_blocked,'')",
			"timeout_kind": "coalesce(e.timeout_kind,'')", "service_tier": "coalesce(e.service_tier,'')", "duration_ms": "e.duration_ms",
			"input_tokens": "coalesce(e.input_tokens,0)", "output_tokens": "coalesce(e.output_tokens,0)", "attempts": "coalesce(e.attempts,1)",
		},
		config.AlertSignalSpans: {
			"team": "s.team_id", "kind": "s.kind", "subkind": "coalesce(s.subkind,'')", "name": "s.name", "origin": "s.origin", "status": "s.status",
			"http_status": "coalesce(s.http_status,0)", "error_code": "coalesce(s.error_code,'')", "model": "coalesce(s.model,'')", "provider": "coalesce(s.provider,'')",
			"key_id": "coalesce(s.key_id,'')", "principal": "coalesce(s.principal,'')", "duration_ms": "(s.duration_us/1000)",
		},
	},
	Metrics: map[string]map[string]string{
		config.AlertSignalRequests: {
			"count":          "count(*)::float8",
			"error_count":    "(count(*) FILTER (WHERE " + failedRequest("e.") + "))::float8",
			"error_rate":     "CASE WHEN count(*)>0 THEN (count(*) FILTER (WHERE " + failedRequest("e.") + "))::float8/count(*) END",
			"avg_latency_ms": "avg(e.duration_ms)::float8",
			"p50_latency_ms": "(percentile_cont(0.5) WITHIN GROUP (ORDER BY e.duration_ms))::float8",
			"p95_latency_ms": "(percentile_cont(0.95) WITHIN GROUP (ORDER BY e.duration_ms))::float8",
			"p99_latency_ms": "(percentile_cont(0.99) WITHIN GROUP (ORDER BY e.duration_ms))::float8",
			"spend_usd":      "(sum(v.amount_usd) FILTER (WHERE v.state='known'))::float8",
			"total_tokens":   "coalesce(sum(coalesce(e.input_tokens,0)+coalesce(e.output_tokens,0)),0)::float8",
			// Over the requests whose measurement split is proven
			// (v149); NULL, never zero, when the window has none.
			"cache_hit_rate":         "CASE WHEN sum(e.measured_input_tokens)>0 THEN (sum(e.cache_read_tokens))::float8/sum(e.measured_input_tokens) END",
			"uncached_prompt_tokens": "coalesce(sum(e.measured_input_tokens-e.cache_read_tokens-e.cache_write_tokens-e.cache_write_1h_tokens),0)::float8",
		},
		config.AlertSignalSpans: {
			"count":          "count(*)::float8",
			"error_count":    "(count(*) FILTER (WHERE " + alertFailedSpan + "))::float8",
			"error_rate":     "CASE WHEN count(*)>0 THEN (count(*) FILTER (WHERE " + alertFailedSpan + "))::float8/count(*) END",
			"avg_latency_ms": "(avg(s.duration_us)/1000)::float8",
			"p50_latency_ms": "((percentile_cont(0.5) WITHIN GROUP (ORDER BY s.duration_us))/1000)::float8",
			"p95_latency_ms": "((percentile_cont(0.95) WITHIN GROUP (ORDER BY s.duration_us))/1000)::float8",
			"p99_latency_ms": "((percentile_cont(0.99) WITHIN GROUP (ORDER BY s.duration_us))/1000)::float8",
		},
	},
	GroupText: func(expr string, numeric bool) string {
		if numeric {
			return "(" + expr + ")::text"
		}
		return expr
	},
	Param: pgParam,
	AnyOf: func(args *[]any, expr string, values any) string {
		cast := "::text[]"
		if _, ok := values.([]int64); ok {
			cast = "::bigint[]"
		}
		return expr + " = ANY(" + pgParam(args, values) + cast + ")"
	},
	Since: func(args *[]any, column string, t time.Time) string { return column + " >= " + pgParam(args, t) },
	Until: func(args *[]any, column string, t time.Time) string { return column + " < " + pgParam(args, t) },
	Bucket: func(args *[]any, column string, from time.Time, seconds int64) string {
		return "floor(extract(epoch FROM (" + column + " - " + pgParam(args, from) + "::timestamptz))/" + pgParam(args, seconds) + "::bigint)::bigint"
	},
	Rows:  "count(*)::bigint",
	Empty: "''::text",
	Zero:  "0::bigint",
	Samples: map[string]string{
		config.AlertSignalRequests: "e.occurred_at,e.request_id,e.trace_id,''::text,e.team,e.operation,e.model,e.provider,e.status,coalesce(e.error_code,''),e.duration_ms",
		config.AlertSignalSpans:    "s.started_at,coalesce(s.request_id,''),s.trace_id,s.span_id,s.team_id,s.name,coalesce(s.model,''),coalesce(s.provider,''),coalesce(s.http_status,0),coalesce(s.error_code,''),(s.duration_us/1000)",
	},
}

func (s *Store) alertScanTx(ctx context.Context, timeout time.Duration, run func(pgx.Tx) error) error {
	if timeout <= 0 || timeout > 30*time.Second {
		timeout = AlertScanTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout+time.Second)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// The statement ends on the server too, so a costly scan frees its
	// connection instead of running on after the caller gave up.
	if _, err = tx.Exec(ctx, "SELECT set_config('statement_timeout', $1, true)", strconv.FormatInt(timeout.Milliseconds(), 10)); err != nil {
		return err
	}
	if err = run(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AlertScan runs the aggregate on PostgreSQL in a read-only transaction
// with a statement timeout.
func (s *Store) AlertScan(ctx context.Context, q AlertScan) ([]AlertScanRow, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	sql, args, err := alertScanPostgres.Statement(q)
	if err != nil {
		return nil, err
	}
	out := []AlertScanRow{}
	err = s.alertScanTx(ctx, q.Timeout, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r AlertScanRow
			if err := rows.Scan(&r.Bucket, &r.Group, &r.Value, &r.Rows); err != nil {
				return err
			}
			r.Value = FiniteValue(r.Value)
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// AlertScanSamples returns the newest rows a scan matches on PostgreSQL.
func (s *Store) AlertScanSamples(ctx context.Context, q AlertScan, limit int) ([]AlertSample, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	sql, args, err := alertScanPostgres.SampleStatement(q, limit)
	if err != nil {
		return nil, err
	}
	out := []AlertSample{}
	err = s.alertScanTx(ctx, q.Timeout, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a AlertSample
			var status int32
			if err := rows.Scan(&a.At, &a.RequestID, &a.TraceID, &a.SpanID, &a.Team, &a.Name, &a.Model, &a.Provider, &status, &a.ErrorCode, &a.DurationMS); err != nil {
				return err
			}
			a.At, a.Status = a.At.UTC(), int(status)
			out = append(out, a)
		}
		return rows.Err()
	})
	return out, err
}

// DailyRequestCounts returns the requests of each model per UTC day in the
// range, for the given models (the deprecated-model built-in). scope
// restricts the rows as in AlertScan (its Teams, Current and Organization).
func (s *Store) DailyRequestCounts(ctx context.Context, from, to time.Time, models []string, scope AlertScan) (map[string]map[string]int64, map[string]time.Time, error) {
	counts, last := map[string]map[string]int64{}, map[string]time.Time{}
	if len(models) == 0 {
		return counts, last, nil
	}
	args := []any{from, to, models}
	where := "e.occurred_at >= $1 AND e.occurred_at < $2 AND (e.model = ANY($3::text[]) OR coalesce(e.requested_model,'') = ANY($3::text[]))"
	scope.Signal = config.AlertSignalRequests
	if teams := alertScanPostgres.teamScope(scope, &args); teams != "" {
		where += " AND " + teams
	}
	err := s.alertScanTx(ctx, AlertScanTimeout, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT CASE WHEN e.model = ANY($3::text[]) THEN e.model ELSE e.requested_model END AS m, to_char(date_trunc('day', e.occurred_at AT TIME ZONE 'UTC'),'YYYY-MM-DD') AS d, count(*)::bigint, max(e.occurred_at) FROM gateway_usage_events e WHERE `+where+` GROUP BY m, d ORDER BY m, d LIMIT 20000`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var model, day string
			var n int64
			var at time.Time
			if err := rows.Scan(&model, &day, &n, &at); err != nil {
				return err
			}
			if counts[model] == nil {
				counts[model] = map[string]int64{}
			}
			counts[model][day] = n
			if at.After(last[model]) {
				last[model] = at
			}
		}
		return rows.Err()
	})
	return counts, last, err
}
