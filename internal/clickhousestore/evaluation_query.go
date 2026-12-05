package clickhousestore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/ext"
)

// The evaluation query over the results the analytics store
// holds: the same groups and additive counts as store.EvaluationQuery over
// PostgreSQL, so the gateway adds the two engines group by group. A usage
// dimension is read from the copied request log (the judged request's own
// row, joined by request ID and team). Authorization is the team scope,
// with the organization rule of recorded data, applied before every
// aggregate.

// ErrEvaluationDimension is a dimension the copied request log does not
// hold.
var ErrEvaluationDimension = errors.New("dimension not available in the analytics store")

// evaluationUsageWindow is how far before the query's range the judged
// requests are looked for: a result is written after its request, a human
// one sometimes weeks later.
const evaluationUsageWindow = 35 * 24 * time.Hour

const (
	chEvaluationOrigin = "if(origin = 'experiment' OR run_id != '', 'experiment', 'app')"
	chEvaluationValue  = "if(if(metric_type = '', data_type, metric_type) IN ('categorical','boolean'), if(string_value != '', string_value, multiIf(value = 1, 'true', value = 0, 'false', '')), '')"
	chEvaluationScored = "(status = 'ok' AND value IS NOT NULL AND if(metric_type = '', data_type, metric_type) IN ('score','numeric'))"
)

// chEvaluationDimensions are the dimensions a result carries itself.
var chEvaluationDimensions = map[string]string{
	"evaluation":        "r.name",
	"evaluator_id":      "r.evaluator_id",
	"assessment":        "toString(r.assessment)",
	"evaluation_value":  "r.evaluation_value",
	"evaluation_source": "toString(r.source)",
	"evaluator_version": "if(r.evaluator_version IS NULL, '', toString(r.evaluator_version))",
	"evaluation_scope":  "toString(r.scope)",
	"metric_type":       "toString(r.metric_type)",
	"experiment_run":    "r.run_id",
	"origin":            "r.result_origin",
	"team":              "toString(r.team_id)",
	"organization":      "toString(r.organization_id)",
	"model":             "toString(r.model)",
	"key_id":            "r.key_id",
	"principal":         "r.principal",
	"end_user":          "r.end_user",
	"session_id":        "r.session_id",
	// The judged request's customer, which every result keeps as
	// "org/member", or "org" when the request named no member (a
	// result written before the follow-up kept nothing then);
	// customer_team is not kept here and is read from the database's
	// request log only.
	"customer_org":    "splitByChar('/', r.customer)[1]",
	"customer_member": "if(position(r.customer, '/') > 0, r.customer, '')",
}

// chEvaluationUsageDimensions are the usage dimensions of the judged
// request, over the joined request log row e; empty for a result whose
// request is not in the copy.
var chEvaluationUsageDimensions = map[string]string{
	"requested_model": "if(e.requested_model = '', toString(e.model), toString(e.requested_model))",
	"provider":        "toString(e.provider)",
	"operation":       "toString(e.operation)",
	"status":          "toString(e.status)",
	"status_class":    "concat(toString(intDiv(e.status, 100)), 'xx')",
	"error_code":      "toString(e.error_code)",
	"guardrail":       "e.guardrail_blocked",
	"timeout_kind":    "toString(e.timeout_kind)",
	"service_tier":    "toString(e.service_tier)",
	"owner":           "if(e.owner_kind = '', '', concat(toString(e.owner_kind), ':', e.owner_id))",
	"owner_kind":      "toString(e.owner_kind)",
	"helper_kind":     "toString(e.helper_kind)",
	// The prompt revision of the judged request.
	"prompt_id":       "toString(e.prompt_id)",
	"prompt_revision": "if(e.prompt_revision = 0, '', toString(e.prompt_revision))",
	"prompt_source":   "toString(e.prompt_source)",
	"prompt_label":    "toString(e.prompt_label)",
}

// chUsesUsage reports whether the query reads the copied request log: a
// tag, or a dimension the result does not carry itself here (the
// customer is a result's own on this engine, a usage dimension on
// PostgreSQL).
func chUsesUsage(q store.EvaluationQuery) bool {
	if len(q.TagGroups) > 0 || len(q.TagFilters) > 0 {
		return true
	}
	usage := func(d string) bool { _, own := chEvaluationDimensions[d]; return !own }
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

func chEvaluationDimension(name string) (string, error) {
	if expr, ok := chEvaluationDimensions[name]; ok {
		return expr, nil
	}
	if expr, ok := chEvaluationUsageDimensions[name]; ok {
		// A result without its request in the copy has no value.
		return "if(e.request_id = '', '', " + expr + ")", nil
	}
	return "", fmt.Errorf("%w: %s", ErrEvaluationDimension, name)
}

var chEvaluationPopulation = map[string]store.TraceColumn{
	"model":    {Expr: "toString(model)"},
	"key":      {Expr: "key_id"},
	"session":  {Expr: "session_id"},
	"end_user": {Expr: "end_user"},
}

func chEvaluationBucket(q store.EvaluationQuery, args *[]any) string {
	zone := q.TimeZone
	if zone == "" {
		zone = "UTC"
	}
	local := "toTimeZone(r.created_at, ?)"
	switch {
	case q.StepSeconds > 0:
		*args = append(*args, q.StepSeconds, q.StepSeconds)
		return "toInt64(intDiv(toUnixTimestamp(r.created_at), ?) * ?) * 1000000"
	case q.Bucket == "minute":
		*args = append(*args, zone)
		return "toInt64(toUnixTimestamp(toStartOfMinute(" + local + "))) * 1000000"
	case q.Bucket == "hour":
		*args = append(*args, zone)
		return "toInt64(toUnixTimestamp(toStartOfHour(" + local + "))) * 1000000"
	case q.Bucket == "day":
		*args = append(*args, zone)
		return "toInt64(toUnixTimestamp(toStartOfDay(" + local + "))) * 1000000"
	case q.Bucket == "week":
		*args = append(*args, zone, zone)
		return "toInt64(toUnixTimestamp(toDateTime(toMonday(" + local + "), ?))) * 1000000"
	case q.Bucket == "month":
		*args = append(*args, zone, zone)
		return "toInt64(toUnixTimestamp(toDateTime(toStartOfMonth(" + local + "), ?))) * 1000000"
	}
	return "toInt64(0)"
}

// UsageRows reads the request log rows of the given requests in [from, to)
// shaped as the usage copy holds them (store.UsageRowsForRequests).
type UsageRows func(ctx context.Context, from, to time.Time, keys []store.RequestKey) ([]store.AnalyticsRow, error)

// EvaluationQuery runs a valid evaluation query over the results here,
// joining the copied request log for request fields (model, route, ...).
func (k ResultSink) EvaluationQuery(ctx context.Context, q store.EvaluationQuery) ([]store.EvaluationGroup, error) {
	return k.EvaluationQueryWith(ctx, q, nil)
}

// UsesUsage says whether the query reads request fields that only the
// request log (or its copy here) holds.
func UsesUsage(q store.EvaluationQuery) bool { return chUsesUsage(q) }

// EvaluationQueryWith is EvaluationQuery; with usage set, the request
// fields come from those rows instead of the copy (analytics_store_usage
// off): the judged requests' rows are read from the request log and sent
// with the query as an external table, so the same SQL gives the same
// answer the copy would.
func (k ResultSink) EvaluationQueryWith(ctx context.Context, q store.EvaluationQuery, usage UsageRows) ([]store.EvaluationGroup, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	if q.ScopeTeams != nil && len(q.ScopeTeams) == 0 {
		return []store.EvaluationGroup{}, nil
	}
	// Positional parameters: each value is appended where its text is
	// written, in order.
	args := []any{}
	selects := []string{chEvaluationBucket(q, &args)}
	for _, d := range q.GroupBy {
		expr, err := chEvaluationDimension(d)
		if err != nil {
			return nil, err
		}
		selects = append(selects, expr)
	}
	for _, name := range q.TagGroups {
		args = append(args, name)
		selects = append(selects, "e.tags[?]")
	}
	nKeys := len(selects) - 1
	selects = append(selects,
		"toInt64(countIf(r.status = 'ok'))",
		"toInt64(countIf(r.status = 'ok' AND r.assessment = 'pass'))",
		"toInt64(countIf(r.status = 'ok' AND r.assessment = 'fail'))",
		"toInt64(countIf(r.status = 'ok' AND r.source = 'feedback'))",
		"toInt64(countIf(r.scored))",
		"toFloat64(sumIf(ifNull(r.value, 0), r.scored))",
		"toInt64(countIf(r.status = 'error'))",
		"toInt64(countIf(r.status = 'skipped'))",
		"toString(sum(toDecimal128OrZero(ifNull(r.judge_cost_usd, ''), 12)))",
		"toInt64(countIf(r.judge_cost_state IN ('partial','unknown')))",
	)
	// The results the query counts, with their own positional arguments,
	// so the same selection can also list the judged requests.
	rargs := []any{}
	results := "SELECT *, " + chEvaluationOrigin + " AS result_origin, " + chEvaluationValue + " AS evaluation_value, " + chEvaluationScored + " AS scored FROM " + k.results() +
		" FINAL WHERE created_at >= toDateTime64(?, 6, 'UTC') AND created_at < toDateTime64(?, 6, 'UTC') AND valid AND status IN ('ok','error','skipped')"
	rargs = append(rargs, chTime(q.From), chTime(q.To))
	if !q.Experiments {
		results += " AND NOT (origin = 'experiment' OR run_id != '')"
	}
	results += teamScope(q.ScopeTeams, k.orgs, &rargs)
	if q.Population != nil {
		pred, err := store.CompileTraceExpr(querylang.ScopeRules, q.Population, chDialect(chEvaluationPopulation, &rargs))
		if err != nil {
			return nil, store.ErrConflict
		}
		results += " AND " + pred
	}
	sql := "SELECT " + strings.Join(selects, ", ") + " FROM (" + results + ") AS r"
	args = append(args, rargs...)
	timeout := q.Timeout
	if timeout <= 0 || timeout > 30*time.Second {
		timeout = 5 * time.Second
	}
	// One deadline for the whole read: listing the judged requests, the
	// request log read that stands in for the copy, and the query.
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	usageFrom := k.s.qualified()
	var external *ext.Table
	if chUsesUsage(q) && usage != nil {
		var err error
		if external, err = k.usageTable(ctx, q, results, rargs, usage); err != nil {
			return nil, err
		}
		usageFrom = external.Name()
	}
	if chUsesUsage(q) {
		// The judged request's own row of the copied request log, one per
		// request ID and team.
		sql += " LEFT JOIN (SELECT request_id, team, any(model) AS model, any(requested_model) AS requested_model, any(provider) AS provider, any(operation) AS operation, any(status) AS status, any(error_code) AS error_code, any(guardrail_blocked) AS guardrail_blocked, any(timeout_kind) AS timeout_kind, any(service_tier) AS service_tier, any(owner_kind) AS owner_kind, any(owner_id) AS owner_id, any(helper_kind) AS helper_kind, any(prompt_id) AS prompt_id, any(prompt_revision) AS prompt_revision, any(prompt_source) AS prompt_source, any(prompt_label) AS prompt_label, any(tags) AS tags FROM " + usageFrom +
			" WHERE occurred_at >= " + chMicros + " AND occurred_at < " + chMicros + " AND " + counted + " AND request_id != ''"
		args = append(args, micros(q.From.Add(-evaluationUsageWindow)), micros(q.To))
		if q.ScopeTeams != nil {
			// A team-scoped reader joins only the rows recorded in each
			// team's current organization, like the results themselves.
			teams, organizations := k.orgs.Lists()
			if len(teams) == 0 {
				sql += " AND organization_id = ''"
			} else {
				sql += " AND (organization_id = '' OR organization_id = transform(toString(team), ?, ?, ''))"
				args = append(args, teams, organizations)
			}
		}
		sql += " GROUP BY request_id, team) AS e ON e.request_id = r.request_id AND e.team = r.team_id"
	}
	where := []string{}
	for _, d := range slices.Sorted(mapKeys(q.Filters)) {
		values := q.Filters[d]
		if len(values) == 0 {
			continue
		}
		expr, err := chEvaluationDimension(d)
		if err != nil {
			return nil, err
		}
		args = append(args, values)
		where = append(where, "has(?, "+expr+")")
	}
	for _, d := range q.NonEmpty {
		expr, err := chEvaluationDimension(d)
		if err != nil {
			return nil, err
		}
		where = append(where, expr+" != ''")
	}
	for _, name := range slices.Sorted(mapKeys(q.TagFilters)) {
		args = append(args, q.TagFilters[name], name)
		where = append(where, "has(?, e.tags[?])")
	}
	if len(where) > 0 {
		sql += " WHERE " + strings.Join(where, " AND ")
	}
	groups := []string{}
	if q.Bucket != "" || q.StepSeconds > 0 {
		groups = append(groups, "1")
	}
	for i := 0; i < nKeys; i++ {
		groups = append(groups, fmt.Sprint(i+2))
	}
	if len(groups) > 0 {
		sql += " GROUP BY " + strings.Join(groups, ", ")
	}
	sql += fmt.Sprintf(" ORDER BY 1 DESC, %d DESC LIMIT ?", nKeys+2)
	args = append(args, q.Limit)
	if external != nil {
		ctx = clickhouse.Context(ctx, clickhouse.WithExternalTable(external))
	}
	rows, err := k.s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []store.EvaluationGroup{}
	for rows.Next() {
		g := store.EvaluationGroup{Keys: make([]string, nKeys)}
		var bucket int64
		targets := []any{&bucket}
		for i := range g.Keys {
			targets = append(targets, &g.Keys[i])
		}
		targets = append(targets, &g.Results, &g.Pass, &g.Fail, &g.Feedback, &g.Scored, &g.ScoreSum, &g.Errors, &g.Skipped, &g.JudgeCostUSD, &g.JudgeCostIncomplete)
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		if q.Bucket != "" || q.StepSeconds > 0 {
			g.Bucket = time.UnixMicro(bucket).UTC()
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func mapKeys(m map[string][]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// MaxUsageFallbackRequests bounds the judged requests one breakdown reads
// from the request log while the usage copy is off; past it the query
// asks for a narrower range or analytics_store_usage.
const MaxUsageFallbackRequests = 200000

// ErrUsageFallbackTooLarge: the selection judged more requests than the
// request log fallback reads.
var ErrUsageFallbackTooLarge = errors.New("the selected results judged too many requests to read from the request log; narrow the range or turn on analytics_store_usage")

// UsageFallbackError is a failed request log read of the fallback: the
// database's failure, not the analytics store's.
type UsageFallbackError struct{ Err error }

func (e *UsageFallbackError) Error() string { return "request log read: " + e.Err.Error() }
func (e *UsageFallbackError) Unwrap() error { return e.Err }

// usageExternal is the name of the request rows sent with a query when the
// usage copy is off.
const usageExternal = "judged_requests"

// usageTable lists the requests the selected results judged, reads their
// request log rows through usage, and builds the external table that
// stands in for the copy, with the copy's column types.
func (k ResultSink) usageTable(ctx context.Context, q store.EvaluationQuery, results string, rargs []any, usage UsageRows) (*ext.Table, error) {
	// At most MaxUsageFallbackRequests judged requests, one more read to
	// know the bound was passed.
	rows, err := k.s.conn.Query(ctx, "SELECT DISTINCT request_id, toString(team_id) FROM ("+results+") WHERE request_id != '' LIMIT ?", append(append([]any{}, rargs...), MaxUsageFallbackRequests+1)...)
	if err != nil {
		return nil, err
	}
	keys := []store.RequestKey{}
	for rows.Next() {
		var key store.RequestKey
		if err := rows.Scan(&key.RequestID, &key.Team); err != nil {
			rows.Close()
			return nil, err
		}
		keys = append(keys, key)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(keys) > MaxUsageFallbackRequests {
		return nil, ErrUsageFallbackTooLarge
	}
	found := []store.AnalyticsRow{}
	if len(keys) > 0 {
		if found, err = usage(ctx, q.From.Add(-evaluationUsageWindow), q.To, keys); err != nil {
			return nil, &UsageFallbackError{Err: err}
		}
	}
	t, err := ext.NewTable(usageExternal,
		ext.Column("occurred_at", "DateTime64(6, 'UTC')"),
		ext.Column("request_id", "String"),
		ext.Column("team", "String"),
		ext.Column("operation", "String"),
		ext.Column("model", "String"),
		ext.Column("provider", "String"),
		ext.Column("status", "Int32"),
		ext.Column("tags", "Map(String, String)"),
		ext.Column("owner_kind", "String"),
		ext.Column("owner_id", "String"),
		ext.Column("timeout_kind", "String"),
		ext.Column("requested_model", "String"),
		ext.Column("service_tier", "String"),
		ext.Column("error_code", "String"),
		ext.Column("guardrail_blocked", "String"),
		ext.Column("origin", "String"),
		ext.Column("helper_kind", "String"),
		ext.Column("parent_request_id", "String"),
		ext.Column("organization_id", "String"),
		ext.Column("prompt_id", "String"),
		ext.Column("prompt_revision", "Int32"),
		ext.Column("prompt_source", "String"),
		ext.Column("prompt_label", "String"),
	)
	if err != nil {
		return nil, err
	}
	for _, r := range found {
		e := r.UsageEvent
		tags := e.Tags
		if tags == nil {
			tags = map[string]string{}
		}
		if err := t.Append(e.At.UTC(), e.RequestID, e.Team, e.Operation, e.Model, e.Provider, int32(e.Status) /* #nosec G115 -- HTTP status code */, tags, e.OwnerKind, e.OwnerID, e.TimeoutKind, e.RequestedModel, e.ServiceTier, e.ErrorCode, e.GuardrailBlocked, e.Origin, e.HelperKind, e.ParentRequestID, e.Organization, e.PromptID, int32(e.PromptRevision) /* #nosec G115 -- revision 1-100 */, e.PromptSource, e.PromptLabel); err != nil {
			return nil, err
		}
	}
	return t, nil
}
