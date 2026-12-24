package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// The structured usage query: GET /api/admin/analytics/query groups
// the usage history by any combination of its dimensions and a calendar
// bucket in a time zone, with chosen metrics, exact filters, an order and a
// row limit. It is the same data and authorization as the Analytics screen
// (analytics:read, usage_analytics, team scope, 90-day range), with the
// optional dimensions behind the flags that record them. Ask AI uses it to
// answer "cost per team per model per hour" in one call; it is equally a
// plain API for dashboards and scripts. The server builds the SQL from the
// fixed store tables, never from text the caller sends.

const (
	usageQueryMaxGroupBy     = 5
	usageQueryMaxValues      = 20
	usageQueryMaxFilterTotal = 100
	usageQueryDefaultLimit   = 100
	usageQueryMaxLimit       = 500
	usageQueryTimeout        = 5 * time.Second
)

// usageQueryDefaultMetrics answer most questions without asking.
var usageQueryDefaultMetrics = []string{"requests", "errors", "input_tokens", "output_tokens", "p95_latency_ms"}

// usageQueryFlags names the flag that records a dimension; without it the
// column is empty or the data is not the operator's to show.
// The HTTP status breakdown and the owner are outputs of their own flags on
// the screens (by_status, the owner column), so they are here too.
var usageQueryFlags = map[string]string{
	"end_user": "end_user_tracking",
	// The recognized client: recorded only with ai_tool_budgets on.
	"client":       config.AIToolBudgetsFlag,
	"session_id":   "session_tracking",
	"organization": "organizations",
	"status":       "analytics_status_breakdown",
	"status_class": "analytics_status_breakdown",
	"owner":        "identity_ownership",
	"owner_kind":   "identity_ownership",
	"origin":       "evaluation_tracing",
	"helper_kind":  "evaluation_tracing",
	// The customer of the request: recorded only with the customer
	// portal on.
	"customer_org":    "customer_portal",
	"customer_team":   "customer_portal",
	"customer_member": "customer_portal",
	// Pricing coverage: requires usage_valuation.
	"pricing_status": "pricing_coverage",
	// The prompt revision of the request.
	"prompt_id":       config.PromptTrackingFlag,
	"prompt_revision": config.PromptTrackingFlag,
	"prompt_source":   config.PromptTrackingFlag,
	"prompt_label":    config.PromptLabelsFlag,
}

// usageQueryMetricFlags names the flag that measures a metric.
var usageQueryMetricFlags = map[string]string{
	"avg_ttfb_ms":        "request_timing",
	"cost_usd":           "usage_valuation",
	"priced_requests":    "usage_valuation",
	"unpriced_requests":  "usage_valuation",
	"estimated_requests": "usage_valuation",
	"estimated_cost_usd": "usage_valuation",
	"estimated_share":    "usage_valuation",
	// The cost of one request; the flag requires
	// usage_valuation.
	"p50_cost_usd": "cost_request_insights",
	"p95_cost_usd": "cost_request_insights",
	"p99_cost_usd": "cost_request_insights",
	"max_cost_usd": "cost_request_insights",
	"avg_cost_usd": "cost_request_insights",
	// What the chat answer cache saved: recorded on a hit only with
	// cache_hit_savings on.
	"cache_hits":          cacheHitSavingsFlag,
	"saved_input_tokens":  cacheHitSavingsFlag,
	"saved_output_tokens": cacheHitSavingsFlag,
	"saved_cost_usd":      cacheHitSavingsFlag,
	"saved_cost_hits":     cacheHitSavingsFlag,
	"saved_latency_ms":    cacheHitSavingsFlag,
	"saved_latency_hits":  cacheHitSavingsFlag,
}

// timeZoneName accepts UTC and Area/Location names. POSIX-style names
// (UTC+3, GMT-5, EST5EDT, Etc/GMT+3) are refused: PostgreSQL reads their
// sign inverted, so "UTC+3" would silently bucket three hours west.
var timeZoneName = lazyregexp.New(`^(UTC|[A-Z][A-Za-z_]+(/[A-Z][A-Za-z_\-]+){1,2})$`)

// usageQueryRequest is the parsed, validated request with its provenance.
type usageQueryRequest struct {
	query store.UsageQuery
	// evaluation makes it a query over evaluation results: it
	// names an evaluation metric or dimension.
	evaluation bool
	// previous also answers the period of equal length just before the
	// range (compare=previous, quality_kpi_cards).
	previous bool
	// Echo is the normalized query, returned with the result so a reader
	// (or Ask AI's steps) sees exactly what ran.
	Echo map[string]any
}

func (s *Server) analyticsQuery(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	c := s.current(r)
	if !c.Features["usage_analytics"] {
		problem(w, 404, "feature_disabled", "Usage analytics is disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Analytics storage unavailable", errNoStorage)
		return
	}
	session, _ := s.readSession(r)
	req, ok := parseUsageQuery(w, r, c, session)
	if !ok {
		return
	}
	if req.evaluation {
		s.evaluationAnalytics(w, r, req.query, req.Echo)
		return
	}
	// Each query is a console step: its statement_timeout is what remains
	// of the step's bound (usageQueryTimeout, or admin_timeout when larger).
	ctx, cancel := s.adminStoreContext(r.Context(), usageQueryTimeout)
	result, err := s.store.UsageQuery(ctx, req.query)
	cancel()
	if !s.usageQueryAnswered(w, r, err) {
		return
	}
	var previous *store.UsageQueryResult
	if req.previous {
		// The same query over the period of equal length just before the
		// range, so a figure and its previous value come from one
		// definition.
		pq := req.query
		span := pq.To.Sub(pq.From)
		pq.From, pq.To = pq.From.Add(-span), pq.From
		ctx, cancel := s.adminStoreContext(r.Context(), usageQueryTimeout)
		prev, err := s.store.UsageQuery(ctx, pq)
		cancel()
		if !s.usageQueryAnswered(w, r, err) {
			return
		}
		previous = &prev
	}
	out := map[string]any{
		"query":        req.Echo,
		"columns":      result.Columns,
		"rows":         result.Rows,
		"total_groups": result.TotalGroups,
		"truncated":    result.Truncated,
		"source":       "usage_events",
	}
	if slices.ContainsFunc(req.query.Metrics, store.UsageQueryMoneyMetric) {
		// Cost is the sum of known valuations; unpriced requests are
		// counted apart, never as zero.
		out["currency"] = "USD"
		out["cost_note"] = "cost_usd sums exact and estimated valuations. estimated_share is the estimated share of spend, from 0 to 1. Unpriced historical events are excluded from amounts."
		// Fx_display: a converted column beside the USD one, labelled
		// by display_currency with the rate date; USD stays authoritative.
		if display := s.fxDisplayFor(r.Context(), r); display != nil {
			out["display_currency"] = display
			if display.Status == "ok" {
				out["columns"], out["rows"] = withDisplayCost(result.Columns, result.Rows, display)
				if previous != nil {
					previous.Columns, previous.Rows = withDisplayCost(previous.Columns, previous.Rows, display)
				}
			}
		}
	}
	if slices.ContainsFunc(req.query.Metrics, store.UsageQuerySavingMetric) {
		// Savings are what the cache hits recorded, never spend and never
		// priced by the query.
		out["currency"] = "USD"
		out["savings_note"] = "saved_cost_usd adds the provider cost each chat cache hit recorded from the call that produced its stored answer, as that call was valued when it ran; it is not spend and no budget counts it. cache_hits minus saved_cost_hits hits have an unknown saved cost and are not counted as zero"
	}
	if previous != nil {
		span := req.query.To.Sub(req.query.From)
		out["previous"] = map[string]any{"from": req.query.From.Add(-span).Format(time.RFC3339), "to": req.query.From.Format(time.RFC3339),
			"columns": previous.Columns, "rows": previous.Rows, "total_groups": previous.TotalGroups, "truncated": previous.Truncated}
	}
	corekit.WriteManagedJSON(w, 200, out)
}

// usageQueryAnswered answers a failed usage query and reports whether it
// succeeded.
func (s *Server) usageQueryAnswered(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case errors.Is(err, store.ErrInvalidTimeZone):
		problem(w, 400, "invalid_timezone", "timezone must be an IANA time zone the database knows, such as UTC or America/Sao_Paulo")
	case errors.Is(err, store.ErrConflict):
		problem(w, 400, "invalid_query", "The query is not valid")
	case errors.Is(err, context.DeadlineExceeded) || corekit.IsStatementTimeout(err):
		problem(w, 422, "query_too_costly", "The query ran past its time limit; narrow the range, filters or grouping")
	case err != nil:
		s.failAs(w, r, "analytics_query_failed", 503, "storage_unavailable", "Analytics temporarily unavailable", err)
	default:
		return true
	}
	return false
}

// parseUsageQuery validates every name against the store tables and the
// flags, then applies the session's team scope. A scoped role names only
// its own teams; with none named it sees all of its teams, never more.
func parseUsageQuery(w http.ResponseWriter, r *http.Request, c *config.Config, session adminSession) (usageQueryRequest, bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		problem(w, 400, "invalid_query", "Invalid query encoding")
		return usageQueryRequest{}, false
	}
	bad := func(code, message string) (usageQueryRequest, bool) {
		problem(w, 400, code, message)
		return usageQueryRequest{}, false
	}
	from, to, err := parseAdminRange(r)
	if err != nil {
		return bad("invalid_range", "Range must be valid and within 90 days")
	}
	uq := store.UsageQuery{From: from, To: to, Filters: map[string][]string{}, TagFilters: map[string][]string{}, Limit: usageQueryDefaultLimit}
	echo := map[string]any{"from": from.Format(time.RFC3339), "to": to.Format(time.RFC3339)}
	flagOn := func(name string) bool { return c.Features[name] }
	// An evaluation metric or dimension anywhere in the query makes it a
	// query over evaluation results, where the usage dimensions are those
	// of the judged request.
	evaluation := evaluationQueryAsked(q)
	if evaluation && !evaltypes.EvaluationMetricsOn(c) {
		return bad("feature_disabled", "Evaluation metrics and dimensions require the evaluation_metrics flag")
	}
	knownDimension := func(name string) bool {
		if _, ok := store.UsageQueryDimensions[name]; ok {
			// A result does not join its request's valuation.
			return !evaluation || name != "pricing_status"
		}
		return evaluation && slices.Contains(store.EvaluationOnlyDimensions, name)
	}
	needFlag := func(name string) bool {
		// A result's origin (app or experiment) is its own, recorded
		// without evaluation_tracing.
		if evaluation && name == "origin" {
			return true
		}
		if flag, ok := usageQueryFlags[name]; ok && !flagOn(flag) {
			return false
		}
		return true
	}
	// Dimensions to group by.
	for _, raw := range corekit.SplitList(q.Get("group_by")) {
		if strings.HasPrefix(raw, "tag:") {
			name := strings.TrimPrefix(raw, "tag:")
			if !flagOn("usage_tags") || !config.ValidUsageTagToken(name) {
				return bad("invalid_group_by", "tag:<name> needs usage_tags and a valid tag name")
			}
			uq.TagGroups = append(uq.TagGroups, name)
			continue
		}
		if !knownDimension(raw) {
			return bad("invalid_group_by", "Unknown dimension "+strconv.Quote(raw))
		}
		if !needFlag(raw) {
			return bad("feature_disabled", "Dimension "+raw+" requires the "+usageQueryFlags[raw]+" flag")
		}
		uq.GroupBy = append(uq.GroupBy, raw)
	}
	if len(uq.GroupBy)+len(uq.TagGroups) > usageQueryMaxGroupBy || hasDuplicate(append(append([]string{}, uq.GroupBy...), corekit.PrefixAll("tag:", uq.TagGroups)...)) {
		return bad("invalid_group_by", "group_by takes up to 5 distinct dimensions")
	}
	echo["group_by"] = append(append([]string{}, uq.GroupBy...), corekit.PrefixAll("tag:", uq.TagGroups)...)
	// Calendar bucket and zone.
	if b := q.Get("bucket"); b != "" {
		if !store.UsageQueryBuckets[b] {
			return bad("invalid_bucket", "bucket is minute, hour, day, week or month")
		}
		// Minute buckets over long ranges are a costly series nobody reads.
		if b == "minute" && to.Sub(from) > 48*time.Hour {
			return bad("invalid_bucket", "minute buckets cover at most 48 hours")
		}
		uq.Bucket = b
		echo["bucket"] = b
	}
	if tz := q.Get("timezone"); tz != "" {
		if len(tz) > 64 || !timeZoneName.MatchString(tz) {
			return bad("invalid_timezone", "timezone must be an IANA time zone such as UTC or America/Sao_Paulo")
		}
		uq.TimeZone = tz
	}
	if uq.TimeZone == "" {
		uq.TimeZone = "UTC"
	}
	echo["timezone"] = uq.TimeZone
	// Metrics.
	metrics := corekit.SplitList(q.Get("metrics"))
	if len(metrics) == 0 && evaluation {
		metrics = append([]string{}, evaluationQueryDefaultMetrics...)
	}
	if len(metrics) == 0 {
		metrics = append([]string{}, usageQueryDefaultMetrics...)
		if flagOn("usage_valuation") {
			metrics = append(metrics, "cost_usd")
		}
	}
	if len(metrics) > len(store.UsageQueryMetrics) || hasDuplicate(metrics) {
		return bad("invalid_metrics", "metrics must be distinct known names")
	}
	for _, m := range metrics {
		if evaluation {
			// Results and requests are counted from different rows: one
			// query reads one of them.
			if !slices.Contains(store.EvaluationQueryMetrics, m) {
				return bad("invalid_metrics", "A query over evaluation results takes the metrics "+strings.Join(store.EvaluationQueryMetrics, ", ")+"; "+strconv.Quote(m)+" is not one of them")
			}
			continue
		}
		if _, ok := store.UsageQueryMetrics[m]; !ok {
			return bad("invalid_metrics", "Unknown metric "+strconv.Quote(m))
		}
		if flag, ok := usageQueryMetricFlags[m]; ok && !flagOn(flag) {
			return bad("feature_disabled", "Metric "+m+" requires the "+flag+" flag")
		}
	}
	uq.Metrics = metrics
	echo["metrics"] = metrics
	for _, d := range corekit.SplitList(q.Get("non_empty")) {
		if !knownDimension(d) || corekit.ContainsString(uq.NonEmpty, d) {
			return bad("invalid_filter", "non_empty takes distinct known dimensions")
		}
		if !needFlag(d) {
			return bad("feature_disabled", "Filter "+d+" requires the "+usageQueryFlags[d]+" flag")
		}
		uq.NonEmpty = append(uq.NonEmpty, d)
	}
	if len(uq.NonEmpty) > 0 {
		echo["non_empty"] = uq.NonEmpty
	}
	// Exact filters: dimension=value, repeated for several values.
	total := 0
	filters := map[string]any{}
	for name, values := range q {
		var tag string
		switch {
		case strings.HasPrefix(name, "tag."):
			tag = strings.TrimPrefix(name, "tag.")
			if !flagOn("usage_tags") || !config.ValidUsageTagToken(tag) {
				return bad("invalid_filter", "tag.<name> filters need usage_tags and a valid tag name")
			}
		case isUsageQueryControl(name):
			continue
		default:
			if !knownDimension(name) {
				return bad("invalid_filter", "Unknown filter "+strconv.Quote(name))
			}
			if !needFlag(name) {
				return bad("feature_disabled", "Filter "+name+" requires the "+usageQueryFlags[name]+" flag")
			}
		}
		if len(values) > usageQueryMaxValues {
			return bad("invalid_filter", "A filter takes up to 20 values")
		}
		for _, v := range values {
			if len(v) > 256 || !utf8.ValidString(v) || strings.IndexFunc(v, unicode.IsControl) >= 0 {
				return bad("invalid_filter", "Filter values are up to 256 bytes without control characters")
			}
		}
		total += len(values)
		if tag != "" {
			uq.TagFilters[tag] = values
		} else {
			uq.Filters[name] = values
		}
		filters[name] = values
	}
	if total > usageQueryMaxFilterTotal {
		return bad("invalid_filter", "At most 100 filter values in all")
	}
	// Team scope: a scoped role sees its membership; a named team outside
	// it is refused, as on every screen.
	if corekit.ScopedConsoleRole(session.Role) {
		uq.ScopeTeams = readerScope(session)
		for _, team := range uq.Filters["team"] {
			// A team outside the session is read by an organization
			// administrator as what the team recorded in its
			// organization, and refused to anyone else.
			named, ok := readerTeamScope(session, team)
			if !ok {
				problem(w, 403, "team_forbidden", "This team is outside the session membership")
				return usageQueryRequest{}, false
			}
			if !corekit.ContainsString(session.TeamIDs, team) {
				uq.ScopeTeams = append(uq.ScopeTeams, named...)
			}
		}
		// With feature plan entitlements, a dimension or metric whose flag
		// is a tenant right covers only the teams whose plan includes it,
		// as the screens' outputs do.
		rights := map[string]bool{}
		for _, d := range append(append(append([]string{}, uq.GroupBy...), uq.NonEmpty...), mapKeys(uq.Filters)...) {
			if flag, ok := usageQueryFlags[d]; ok {
				rights[flag] = true
			}
		}
		for _, m := range metrics {
			if flag, ok := usageQueryMetricFlags[m]; ok {
				rights[flag] = true
			}
		}
		if evaluation {
			// Evaluation results are a tenant right of their own.
			rights[evaltypes.EvaluationResultsFlag] = true
			// A result's own origin needs no evaluation_tracing right;
			// the judged request's helper kind still does.
			if !corekit.ContainsString(uq.GroupBy, "helper_kind") && !corekit.ContainsString(uq.NonEmpty, "helper_kind") && len(uq.Filters["helper_kind"]) == 0 {
				delete(rights, usageQueryFlags["origin"])
			}
		}
		for right := range rights {
			uq.ScopeTeams = teamsWithRight(r, uq.ScopeTeams, right)
		}
		if len(uq.ScopeTeams) == 0 {
			problem(w, 403, "entitlement_forbidden", "No authorized team plan includes this operation")
			return usageQueryRequest{}, false
		}
		echo["scope"] = "teams"
		// The teams only: the entries read through the organization are
		// not team IDs.
		echoed, _, _ := store.SplitReaderScope(uq.ScopeTeams)
		echo["scope_teams"] = echoed
	} else {
		echo["scope"] = "all"
	}
	if len(filters) > 0 {
		echo["filters"] = filters
	}
	// Order and limit. An order without order_by ranks by the first metric,
	// which is what "the 10 most expensive" means; with neither, a series
	// runs by bucket and a breakdown by its first metric, largest first.
	if o := q.Get("order"); o != "" && o != "asc" && o != "desc" {
		return bad("invalid_order", "order is asc or desc")
	}
	ob := q.Get("order_by")
	if ob == "" && q.Get("order") != "" {
		ob = metrics[0]
	}
	if ob == "" {
		if uq.Bucket != "" {
			echo["order_by"], echo["order"] = "bucket", "asc"
		} else {
			echo["order_by"], echo["order"] = metrics[0], "desc"
		}
	}
	if ob != "" {
		known := ob == "bucket" && uq.Bucket != "" || corekit.ContainsString(uq.GroupBy, ob) || corekit.ContainsString(metrics, ob) || strings.HasPrefix(ob, "tag:") && corekit.ContainsString(uq.TagGroups, strings.TrimPrefix(ob, "tag:"))
		if !known {
			return bad("invalid_order", "order_by must be bucket, a grouped dimension or a requested metric")
		}
		uq.OrderBy = ob
		uq.Descending = q.Get("order") != "asc"
		echo["order_by"] = ob
		echo["order"] = map[bool]string{true: "desc", false: "asc"}[uq.Descending]
	}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > usageQueryMaxLimit {
			return bad("invalid_limit", "limit is 1-500")
		}
		uq.Limit = n
	}
	echo["limit"] = uq.Limit
	if evaluation {
		echo["source"] = "evaluation_results"
	}
	previous := false
	switch q.Get("compare") {
	case "":
	case "previous":
		if !flagOn("quality_kpi_cards") {
			return bad("feature_disabled", "compare=previous requires the quality_kpi_cards flag")
		}
		if evaluation {
			return bad("invalid_compare", "compare=previous answers a query over requests, not over evaluation results")
		}
		previous = true
		echo["compare"] = "previous"
	default:
		return bad("invalid_compare", "compare is previous or absent")
	}
	return usageQueryRequest{query: uq, evaluation: evaluation, previous: previous, Echo: echo}, true
}

func isUsageQueryControl(name string) bool {
	switch name {
	case "from", "to", "group_by", "bucket", "timezone", "metrics", "order_by", "order", "limit", "non_empty", "compare":
		return true
	}
	return false
}

// teamsWithRight keeps the teams whose plan includes a tenant feature
// (feature plan entitlements); without plan enforcement it keeps all.
func teamsWithRight(r *http.Request, teams []string, right string) []string {
	access, _ := r.Context().Value(scopedFeatureKey{}).(*scopedFeatureRights)
	if access == nil || !config.TenantPlanFeature(right) {
		return teams
	}
	out, dropped := []string{}, false
	for _, t := range teams {
		// An entry read through the organization (not a team) is under
		// the organization's own plan.
		if access.teams[t][right] || strings.HasPrefix(t, "org:") && access.organization[right] {
			out = append(out, t)
		} else if !strings.HasPrefix(t, "org:") {
			dropped = true
		}
	}
	if !dropped {
		return out
	}
	// A team of now is left out by its own plan: the organization is no
	// longer read whole, or that team's rows would come back through it.
	// One team's rows of the organization (a team that left) stay.
	kept := []string{}
	for _, t := range out {
		if !strings.HasPrefix(t, "org:") || strings.Contains(t, "/") {
			kept = append(kept, t)
		}
	}
	return kept
}

func hasDuplicate(list []string) bool {
	seen := map[string]bool{}
	for _, v := range list {
		if seen[v] {
			return true
		}
		seen[v] = true
	}
	return false
}

func mapKeys(m map[string][]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// withDisplayCost appends cost_display, the cost_usd column converted for
// display, to a copy of the columns and of each row.
func withDisplayCost(columns []string, rows [][]any, display *fxDisplay) ([]string, [][]any) {
	at := -1
	for i, c := range columns {
		if c == "cost_usd" {
			at = i
		}
	}
	if at < 0 {
		return columns, rows
	}
	outColumns := append(append([]string{}, columns...), "cost_display")
	outRows := make([][]any, len(rows))
	for i, row := range rows {
		var converted any
		if at < len(row) {
			if usd, ok := row[at].(string); ok {
				if v := convertUSD(usd, display); v != "" {
					converted = v
				}
			}
		}
		outRows[i] = append(append([]any{}, row...), converted)
	}
	return outColumns, outRows
}

// evaluationQueryDefaultMetrics answer "how is this evaluator doing".
var evaluationQueryDefaultMetrics = []string{"evaluations", "pass_rate"}

// evaluationQueryAsked reports whether a query names an evaluation metric
// or dimension: among its metrics, groups, non-empty filters or filters.
func evaluationQueryAsked(q url.Values) bool {
	for _, m := range corekit.SplitList(q.Get("metrics")) {
		if slices.Contains(store.EvaluationQueryMetrics, m) {
			return true
		}
	}
	for _, key := range []string{"group_by", "non_empty"} {
		for _, d := range corekit.SplitList(q.Get(key)) {
			if slices.Contains(store.EvaluationOnlyDimensions, d) {
				return true
			}
		}
	}
	for name := range q {
		if slices.Contains(store.EvaluationOnlyDimensions, name) {
			return true
		}
	}
	return false
}
