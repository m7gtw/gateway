package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// Widget data. A data widget is answered by the reads a screen
// would make, as the reader: the usage query (GET /analytics/query) for a
// widget of source usage, the trace explorer's chart (GET /traces/chart)
// for one of source traces. The read goes through the gateway's own
// handler with the reader's session, so the route's permission, the
// feature flags, the team plan and the team scope all apply as they do on
// the screen, and a figure on a dashboard is the same number the API
// returns. Nothing here reads a table directly.
//
// Where a dashboard lives narrows what its widgets read: a team's
// dashboard reads that team, an organization's dashboard the teams of that
// organization, and both only as far as the reader may read them.

const (
	// dashboardSeriesLimit is how many groups a time series draws: the
	// largest, by the widget's metric. It is the size of the validated
	// series palette (design-tokens, chart.eval-runs).
	dashboardSeriesLimit = 5
	// dashboardMaxBuckets bounds the buckets of a usage time series, so
	// the largest groups times the buckets fit one answer of the usage
	// query (500 rows). A range of n units touches up to n+1 calendar
	// buckets, so the unit is chosen for 98.
	dashboardMaxBuckets  = 98
	dashboardReadTimeout = 20 * time.Second
)

// dashboardCountMetrics are counts: a bucket without rows is zero. Every
// other metric (a rate, a mean, a percentile, a cost) has no value there,
// and the series shows a gap.
var dashboardCountMetrics = map[string]bool{
	"requests": true, "calls": true, "success": true, "errors": true, "input_tokens": true, "output_tokens": true, "total_tokens": true,
	"cached_input_tokens": true, "token_reports": true, "prompt_tokens": true, "cache_read_tokens": true, "cache_write_tokens": true, "prompt_token_reports": true, "priced_requests": true, "unpriced_requests": true,
	"cache_hits": true, "saved_cost_hits": true, "saved_latency_hits": true,
	"evaluations": true, "evaluation_pass": true, "evaluation_fail": true, "feedback_count": true, "evaluation_errors": true, "evaluation_skipped": true,
}

// dashboardMetricUnit names how a figure is read: count, tokens, usd, ms,
// ratio (0 to 1) or score.
func dashboardMetricUnit(source, metric string) string {
	if source == dashboardSourceTraces {
		switch metric {
		case "duration":
			return "us"
		case "tokens":
			return "tokens"
		case "cost":
			return "usd"
		}
		return "count"
	}
	switch {
	case strings.HasSuffix(metric, "_usd"):
		return "usd"
	case strings.HasSuffix(metric, "_ms"):
		return "ms"
	case strings.HasSuffix(metric, "_tokens"):
		return "tokens"
	case metric == "error_rate" || metric == "pass_rate":
		return "ratio"
	case metric == "mean_score":
		return "score"
	}
	return "count"
}

// dashboardScope is where a dashboard lives, which narrows its widgets.
type dashboardScope struct {
	Visibility   string `json:"visibility"`
	Team         string `json:"team,omitempty"`
	Organization string `json:"organization,omitempty"`
}

// widgetFailure is a widget that could not be answered, with the status
// and code the response carries.
type widgetFailure struct {
	status        int
	code, message string
}

// dashboardReadFailure maps the refusal of a read made for a widget. The
// read already logged its own failure; the widget's answer keeps the code
// when it is the reader's (a permission, a plan, the cost of the query)
// and names the widget otherwise, so the console never takes a disabled
// source for disabled dashboards.
func dashboardReadFailure(status int, body []byte) *widgetFailure {
	var p struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &p)
	message := redactCredentials(p.Error.Message)
	switch {
	case status == 403:
		code := p.Error.Code
		if code == "" {
			code = "role_forbidden"
		}
		return &widgetFailure{403, code, message}
	case p.Error.Code == "feature_disabled":
		// 404 for a source that is off, 400 for one of its names.
		return &widgetFailure{409, "widget_source_disabled", message}
	case p.Error.Code == "query_too_costly" || p.Error.Code == "query_timeout":
		return &widgetFailure{422, "query_too_costly", "The query ran past its time limit; narrow the range, the filters or the breakdown"}
	case status == 429:
		return &widgetFailure{429, "rate_limited", "Too many requests; try again shortly"}
	case status >= 400 && status < 500:
		return &widgetFailure{422, "widget_query_refused", message}
	}
	return &widgetFailure{503, "storage_unavailable", "The widget's data is temporarily unavailable"}
}

// dashboardRead makes one console read as the reader and decodes its
// answer, numbers kept as written.
func (s *Server) dashboardRead(ctx context.Context, r *http.Request, path string, q url.Values) (map[string]any, *widgetFailure) {
	status, body := askCaller{s: s, r: r}.get(ctx, path+"?"+q.Encode())
	if status != 200 {
		return nil, dashboardReadFailure(status, body)
	}
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if dec.Decode(&doc) != nil {
		return nil, &widgetFailure{503, "storage_unavailable", "The widget's data is temporarily unavailable"}
	}
	return doc, nil
}

// dashboardWindow resolves the time range of a read: from and to of the
// request, else its range preset, else the dashboard's own.
func dashboardWindow(q url.Values, def dashboardDefinition, now time.Time) (time.Time, time.Time, string) {
	if q.Get("from") != "" || q.Get("to") != "" {
		from, e1 := time.Parse(time.RFC3339, q.Get("from"))
		to, e2 := time.Parse(time.RFC3339, q.Get("to"))
		if e1 != nil || e2 != nil || !from.Before(to) || to.Sub(from) > 90*24*time.Hour || to.After(now.Add(time.Minute)) {
			return from, to, "from and to are RFC 3339 times, from before to, at most 90 days apart and not in the future"
		}
		return from.UTC(), to.UTC(), ""
	}
	preset := q.Get("range")
	if preset == "" {
		preset = def.Range
	}
	if preset == "custom" && q.Get("range") == "" {
		from, e1 := time.Parse(time.RFC3339, def.From)
		to, e2 := time.Parse(time.RFC3339, def.To)
		if e1 != nil || e2 != nil {
			return from, to, "the dashboard's custom range cannot be read"
		}
		return from.UTC(), to.UTC(), ""
	}
	span, ok := dashboardRanges[preset]
	if !ok {
		return time.Time{}, time.Time{}, "range is 1h, 6h, 24h, 7d, 30d or 90d"
	}
	// The end is the next whole second: the read's end is exclusive and
	// written to the second, and the request that just finished counts.
	to := now.UTC().Truncate(time.Second).Add(time.Second)
	return to.Add(-span), to, ""
}

// dashboardBucket is the calendar unit a usage time series is drawn in:
// the widget's own, or the finest that fits, and in both cases never one
// that would need more than dashboardMaxBuckets buckets.
func dashboardBucket(want string, from, to time.Time) string {
	units := []string{"minute", "hour", "day", "week", "month"}
	sizes := map[string]time.Duration{"minute": time.Minute, "hour": time.Hour, "day": 24 * time.Hour, "week": 7 * 24 * time.Hour, "month": 28 * 24 * time.Hour}
	start := max(slices.Index(units, want), 0)
	for _, unit := range units[start:] {
		if to.Sub(from) <= dashboardMaxBuckets*sizes[unit] {
			return unit
		}
	}
	return "month"
}

func columnIndex(doc map[string]any, name string) int {
	columns, _ := doc["columns"].([]any)
	for i, c := range columns {
		if c == name {
			return i
		}
	}
	return -1
}

func docRows(doc map[string]any) [][]any {
	rows, _ := doc["rows"].([]any)
	out := make([][]any, 0, len(rows))
	for _, row := range rows {
		if cells, ok := row.([]any); ok {
			out = append(out, cells)
		}
	}
	return out
}

func cell(row []any, i int) any {
	if i < 0 || i >= len(row) {
		return nil
	}
	return row[i]
}

// dashboardPoint is one bucket of a series; Value keeps the read's own
// number (an integer, a decimal, an exact decimal string for money) or is
// null when the bucket has none.
type dashboardPoint struct {
	At    string `json:"at"`
	Value any    `json:"value"`
}

type dashboardSeries struct {
	Key    string           `json:"key"`
	Total  any              `json:"total"`
	Points []dashboardPoint `json:"points"`
}

// widgetData answers one data widget for a reader.
func (s *Server) widgetData(ctx context.Context, r *http.Request, session adminSession, wd dashboardWidget, scope dashboardScope, from, to time.Time, zone string) (map[string]any, *widgetFailure) {
	if wd.Type == dashboardWidgetMarkdown {
		return nil, &widgetFailure{422, "widget_has_no_data", "A Markdown widget has no data"}
	}
	if zone == "" {
		zone = "UTC"
	}
	out := map[string]any{"widget": wd.ID, "type": wd.Type, "source": wd.Source, "metric": wd.Metric, "unit": dashboardMetricUnit(wd.Source, wd.Metric),
		"from": from.Format(time.RFC3339), "to": to.Format(time.RFC3339), "timezone": zone, "scope": scope}
	reads := []string{}
	read := func(path string, q url.Values) (map[string]any, *widgetFailure) {
		reads = append(reads, strings.Replace(path, "/api/admin/", "/api/v1/admin/", 1)+"?"+q.Encode())
		return s.dashboardRead(ctx, r, path, q)
	}
	var failure *widgetFailure
	if wd.Source == dashboardSourceTraces {
		failure = s.tracesWidgetData(ctx, r, session, wd, scope, from, to, out, read)
	} else {
		failure = usageWidgetData(wd, scope, from, to, zone, out, read)
	}
	if failure != nil {
		return nil, failure
	}
	// The reads the figure came from, so a reader can ask the API for the
	// same numbers.
	out["reads"] = reads
	return out, nil
}

type dashboardReader func(path string, q url.Values) (map[string]any, *widgetFailure)

// usageWidgetData answers a widget of source usage from the usage query.
func usageWidgetData(wd dashboardWidget, scope dashboardScope, from, to time.Time, zone string, out map[string]any, read dashboardReader) *widgetFailure {
	const path = "/api/admin/analytics/query"
	base := func() url.Values {
		q := url.Values{}
		q.Set("from", from.Format(time.RFC3339))
		q.Set("to", to.Format(time.RFC3339))
		q.Set("timezone", zone)
		q.Set("metrics", wd.Metric)
		for name, values := range wd.Filters {
			q[name] = append([]string{}, values...)
		}
		if wd.Source == dashboardSourceExperiments {
			// The results of experiment runs alone.
			q["origin"] = []string{"experiment"}
		}
		// Where the dashboard lives comes last: a widget's own filter
		// never widens it.
		switch scope.Visibility {
		case store.DashboardTeam:
			q["team"] = []string{scope.Team}
		case store.DashboardOrganization:
			q["organization"] = []string{scope.Organization}
		}
		return q
	}
	var none any
	if dashboardCountMetrics[wd.Metric] {
		none = json.Number("0")
	}
	// A widget's own filter on the dashboard's team or organization
	// narrows within it: one that names another matches nothing, rather
	// than being replaced by the dashboard's.
	outside := scope.Visibility == store.DashboardTeam && wd.Filters["team"] != nil && !slices.Contains(wd.Filters["team"], scope.Team) ||
		scope.Visibility == store.DashboardOrganization && wd.Filters["organization"] != nil && !slices.Contains(wd.Filters["organization"], scope.Organization)
	evaluation := slices.Contains(store.EvaluationQueryMetrics, wd.Metric)
	if wd.Type == dashboardWidgetTable {
		// One read: the largest groups by the first metric, with every
		// column of the table.
		columns := append([]string{wd.GroupBy}, wd.Metrics...)
		units := map[string]string{}
		for _, m := range wd.Metrics {
			units[m] = dashboardMetricUnit(wd.Source, m)
		}
		out["group_by"], out["columns"], out["units"], out["metric"], out["unit"] = wd.GroupBy, columns, units, wd.Metrics[0], units[wd.Metrics[0]]
		rows := [][]any{}
		if !outside {
			q := base()
			q.Set("metrics", strings.Join(wd.Metrics, ","))
			q.Set("group_by", wd.GroupBy)
			q.Set("limit", strconv.Itoa(wd.Limit))
			doc, failure := read(path, q)
			if failure != nil {
				return failure
			}
			index := make([]int, len(columns))
			for i, c := range columns {
				index[i] = columnIndex(doc, c)
			}
			for _, row := range docRows(doc) {
				line := make([]any, len(columns))
				for i, at := range index {
					line[i] = cell(row, at)
				}
				rows = append(rows, line)
			}
			out["groups_total"] = doc["total_groups"]
		} else {
			out["groups_total"] = 0
		}
		out["rows"], out["groups_shown"] = rows, len(rows)
		return nil
	}
	if wd.Type == dashboardWidgetSingleMetric {
		if outside {
			out["value"] = none
			return nil
		}
		q := base()
		q.Set("limit", "1")
		if none == nil && !evaluation {
			// A rate, a latency or a cost of no requests is no value, not
			// the zero the aggregate falls back to: read the count too.
			q.Set("metrics", wd.Metric+",requests")
		}
		doc, failure := read(path, q)
		if failure != nil {
			return failure
		}
		rows := docRows(doc)
		value := none
		if len(rows) == 1 {
			value = cell(rows[0], columnIndex(doc, wd.Metric))
			if counted, ok := cell(rows[0], columnIndex(doc, "requests")).(json.Number); ok && none == nil && !evaluation && counted.String() == "0" {
				value = nil
			}
		}
		out["value"] = value
		return nil
	}
	bucket := dashboardBucket(wd.Bucket, from, to)
	out["bucket"] = bucket
	out["group_by"] = wd.GroupBy
	if outside {
		out["groups_total"], out["groups_shown"], out["series"] = 0, 0, []dashboardSeries{}
		return nil
	}
	keys, totals := []string{""}, map[string]any{}
	groupsTotal := any(json.Number("1"))
	filter := ""
	if wd.GroupBy != "" {
		// The largest groups first, by the widget's own metric, then the
		// series of those groups alone.
		filter = strings.Replace(wd.GroupBy, "tag:", "tag.", 1)
		q := base()
		q.Set("group_by", wd.GroupBy)
		q.Set("limit", strconv.Itoa(dashboardSeriesLimit))
		doc, failure := read(path, q)
		if failure != nil {
			return failure
		}
		keys = []string{}
		ki, mi := columnIndex(doc, wd.GroupBy), columnIndex(doc, wd.Metric)
		for _, row := range docRows(doc) {
			key, _ := cell(row, ki).(string)
			keys = append(keys, key)
			totals[key] = cell(row, mi)
		}
		groupsTotal = doc["total_groups"]
	}
	out["groups_total"] = groupsTotal
	out["groups_shown"] = len(keys)
	series := make([]dashboardSeries, 0, len(keys))
	if len(keys) == 0 {
		out["series"] = series
		return nil
	}
	q := base()
	q.Set("bucket", bucket)
	q.Set("order_by", "bucket")
	q.Set("order", "asc")
	q.Set("limit", strconv.Itoa(usageQueryMaxLimit))
	if wd.GroupBy != "" {
		q.Set("group_by", wd.GroupBy)
		q[filter] = keys
	}
	doc, failure := read(path, q)
	if failure != nil {
		return failure
	}
	bi, ki, mi := columnIndex(doc, "bucket"), columnIndex(doc, wd.GroupBy), columnIndex(doc, wd.Metric)
	values := map[string]map[int64]any{}
	order := []int64{}
	seen := map[int64]bool{}
	for _, row := range docRows(doc) {
		label, _ := cell(row, bi).(string)
		at, err := time.Parse(evaltypes.BucketLabel, label)
		if err != nil {
			continue
		}
		key := ""
		if wd.GroupBy != "" {
			key, _ = cell(row, ki).(string)
		}
		if values[key] == nil {
			values[key] = map[int64]any{}
		}
		values[key][at.Unix()] = cell(row, mi)
		if !seen[at.Unix()] {
			seen[at.Unix()] = true
			order = append(order, at.Unix())
		}
	}
	// Every bucket of the range, so a quiet hour is drawn as one: zero for
	// a count, no value for anything else.
	if loc, err := time.LoadLocation(zone); err == nil {
		order = order[:0]
		for at := evaltypes.BucketStart(from, bucket, loc); at.Before(to) && len(order) < usageQueryMaxLimit/dashboardSeriesLimit; at = evaltypes.NextBucket(at, bucket, loc) {
			order = append(order, at.Unix())
		}
	} else {
		slices.Sort(order)
	}
	empty := none
	for _, key := range keys {
		line := dashboardSeries{Key: key, Total: totals[key], Points: make([]dashboardPoint, 0, len(order))}
		for _, at := range order {
			value, ok := values[key][at]
			if !ok {
				value = empty
			}
			line.Points = append(line.Points, dashboardPoint{At: time.Unix(at, 0).UTC().Format(time.RFC3339), Value: value})
		}
		series = append(series, line)
	}
	out["series"] = series
	out["truncated"] = doc["truncated"]
	return nil
}

// dashboardTeamTerm is the query-language term that keeps the rows of the
// given teams. An ID is always quoted, since it may be a word the language
// reads (such as "or"); the caller refuses an ID a quoted value cannot
// hold.
func dashboardTeamTerm(teams []string) string {
	quoted := make([]string, len(teams))
	for i, team := range teams {
		quoted[i] = `"` + team + `"`
	}
	if len(quoted) == 1 {
		return "team:" + quoted[0]
	}
	return "team:(" + strings.Join(quoted, " OR ") + ")"
}

// quotableTeam reports a team ID a quoted value of the query language can
// hold: the language has no escape inside quotes.
func quotableTeam(v string) bool {
	return v != "" && !strings.ContainsAny(v, "\"\\") && printableText(v, 256)
}

// tracesScopeQuery narrows a widget's query to where its dashboard lives:
// a team's dashboard to that team, an organization's to that organization
// by the query language's organization term, which reads the same rows as
// the usage query's organization filter (those recorded in the
// organization, and those recording none whose team is in it now). The
// reader's own team scope bounds both in the store.
func tracesScopeQuery(scope dashboardScope, query string, queryLanguage bool) (string, *widgetFailure) {
	var term string
	switch scope.Visibility {
	case store.DashboardTeam:
		if !quotableTeam(scope.Team) {
			return "", &widgetFailure{422, "widget_query_refused", "The team of this dashboard cannot be named in a query"}
		}
		term = dashboardTeamTerm([]string{scope.Team})
	case store.DashboardOrganization:
		if !quotableTeam(scope.Organization) {
			return "", &widgetFailure{422, "widget_query_refused", "The organization of this dashboard cannot be named in a query"}
		}
		term = querylang.FieldOrganization + `:"` + scope.Organization + `"`
	default:
		return query, nil
	}
	if strings.TrimSpace(query) == "" {
		return term, nil
	}
	if !queryLanguage {
		// Without the whole language a query is terms that must all hold:
		// it has no OR to keep inside the scope, and no parentheses.
		return term + " " + query, nil
	}
	// Parentheses keep an OR of the widget's query inside the scope.
	return term + " (" + query + ")", nil
}

// tracesWidgetData answers a widget of source traces from the trace
// explorer's chart, without the gateway's own calls (judges, helpers), as
// the Traces screen lists them.
func (s *Server) tracesWidgetData(ctx context.Context, r *http.Request, session adminSession, wd dashboardWidget, scope dashboardScope, from, to time.Time, out map[string]any, read dashboardReader) *widgetFailure {
	query, failure := tracesScopeQuery(scope, wd.Query, s.current(r).Features[corekit.TraceQueryFlag])
	if failure != nil {
		return failure
	}
	q := url.Values{}
	q.Set("scope", wd.Scope)
	q.Set("q", query)
	q.Set("from", from.Format(time.RFC3339))
	q.Set("to", to.Format(time.RFC3339))
	q.Set("metric", wd.Metric)
	q.Set("internal", "false")
	by := "none"
	if wd.Type != dashboardWidgetSingleMetric && wd.GroupBy != "" {
		by = wd.GroupBy
	}
	q.Set("by", by)
	doc, failure := read("/api/admin/traces/chart", q)
	if failure != nil {
		return failure
	}
	out["query"] = query
	out["trace_scope"] = wd.Scope
	raw, _ := doc["series"].([]any)
	if wd.Type == dashboardWidgetSingleMetric {
		var value any
		if len(raw) > 0 {
			first, _ := raw[0].(map[string]any)
			value = first["total"]
		} else if wd.Metric != "duration" && wd.Metric != "cost" {
			value = json.Number("0")
		}
		out["value"] = value
		return nil
	}
	if wd.Type == dashboardWidgetTable {
		// The chart's own totals, one row per group; it folds the groups
		// past its largest eight, which the table says rather than lists.
		rows, more := [][]any{}, false
		for _, item := range raw {
			line, _ := item.(map[string]any)
			if folded, _ := line["folded"].(bool); folded || len(rows) == wd.Limit {
				more = true
				continue
			}
			rows = append(rows, []any{line["key"], line["total"]})
		}
		out["group_by"], out["columns"], out["units"] = wd.GroupBy, []string{wd.GroupBy, wd.Metric}, map[string]string{wd.Metric: dashboardMetricUnit(wd.Source, wd.Metric)}
		out["rows"], out["groups_shown"], out["more_groups"] = rows, len(rows), more
		return nil
	}
	out["step_seconds"] = doc["step_seconds"]
	out["group_by"] = wd.GroupBy
	series := make([]dashboardSeries, 0, dashboardSeriesLimit)
	more := false
	for _, item := range raw {
		line, _ := item.(map[string]any)
		if folded, _ := line["folded"].(bool); folded {
			// The chart sums the groups past its own largest; a dashboard
			// draws the largest alone and says there are more.
			more = true
			continue
		}
		if len(series) == dashboardSeriesLimit {
			more = true
			continue
		}
		key, _ := line["key"].(string)
		points := []dashboardPoint{}
		list, _ := line["points"].([]any)
		for _, p := range list {
			point, _ := p.(map[string]any)
			at, _ := point["at"].(string)
			points = append(points, dashboardPoint{At: at, Value: point["value"]})
		}
		series = append(series, dashboardSeries{Key: key, Total: line["total"], Points: points})
	}
	out["series"] = series
	// The chart itself folds the groups past its own largest, so how many
	// there are in all is not known here: only that there are more.
	out["groups_shown"] = len(series)
	out["more_groups"] = more
	return nil
}

func writeWidgetFailure(w http.ResponseWriter, f *widgetFailure) {
	// gateway:problem-logged the read made for the widget logged its own failure; this answer names the widget's
	problem(w, f.status, f.code, f.message)
}

// dashboardWidgetData answers one widget of a stored dashboard:
// GET /dashboards/{id}/widgets/{widget}/data with an optional from and to,
// or range, and timezone (without them the dashboard's own), and an
// optional version to read the widget as a kept version had it.
func (s *Server) dashboardWidgetData(w http.ResponseWriter, r *http.Request) {
	access, session, ok := s.dashboardsReady(w, r, false)
	if !ok {
		return
	}
	id, ok := anyDashboardPathID(w, r)
	if !ok {
		return
	}
	widget := r.PathValue("widget")
	if !dashboardWidgetIDPattern.MatchString(widget) {
		problem(w, 400, "invalid_id", "Invalid widget ID")
		return
	}
	q := r.URL.Query()
	for name := range q {
		if name != "from" && name != "to" && name != "range" && name != "timezone" && name != "version" {
			problem(w, 400, "invalid_request", "Widget data takes from and to, or range, timezone and version")
			return
		}
	}
	// version reads the widget as a kept version had it.
	var kept int64
	if raw := q.Get("version"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 1 || strings.TrimLeft(raw, "0123456789") != "" {
			problem(w, 400, "invalid_request", "version is a positive number")
			return
		}
		kept = n
	}
	ctx, cancel := s.adminStoreContext(r.Context(), dashboardReadTimeout)
	defer cancel()
	d, ok := s.readableDashboard(ctx, w, r, access, id)
	if !ok {
		return
	}
	definition := d.Definition
	if kept > 0 && kept != d.Version {
		v, err := s.store.DashboardVersionByNumber(ctx, access, id, kept)
		if err != nil {
			if errors.Is(err, store.ErrDashboardNotFound) {
				problem(w, 404, "dashboard_not_found", "Dashboard or version not found (the oldest versions are dropped past dashboards.versions_kept)")
				return
			}
			s.dashboardFailure(w, r, err)
			return
		}
		definition = v.Definition
	}
	var def dashboardDefinition
	if json.Unmarshal(definition, &def) != nil {
		s.fail(w, r, 500, "internal_error", "The dashboard cannot be read", errDashboardDefinition)
		return
	}
	at := slices.IndexFunc(def.Widgets, func(x dashboardWidget) bool { return x.ID == widget })
	if at < 0 {
		problem(w, 404, "widget_not_found", "This dashboard has no such widget")
		return
	}
	from, to, reason := dashboardWindow(q, def, time.Now())
	if reason != "" {
		problem(w, 400, "invalid_range", reason)
		return
	}
	zone := q.Get("timezone")
	if zone == "" {
		zone = def.TimeZone
	}
	if zone != "" && (len(zone) > 64 || !timeZoneName.MatchString(zone)) {
		problem(w, 400, "invalid_timezone", "timezone must be an IANA time zone such as UTC or America/Sao_Paulo")
		return
	}
	scope := dashboardScope{Visibility: d.Visibility, Team: d.Team, Organization: d.Organization}
	content := def.Widgets[at]
	if content.Library != "" {
		// A link shows the library's widget as it is now, when it was
		// shared with this dashboard's whole audience.
		linked, err := s.linkedWidgets(ctx, access, dashboardDefinition{Widgets: []dashboardWidget{content}}, scope)
		if err != nil {
			s.dashboardFailure(w, r, err)
			return
		}
		entry, found := linked[content.Library]
		if found {
			content, found = linkedContent(content, entry)
		}
		if !found {
			problem(w, 404, "library_widget_not_found", "The library widget this widget links was removed, or is no longer shared with this dashboard's audience")
			return
		}
	}
	out, failure := s.widgetData(ctx, r, session, content, scope, from, to, zone)
	if failure != nil {
		writeWidgetFailure(w, failure)
		return
	}
	out["dashboard"] = d.ID
	out["version"] = d.Version
	if kept > 0 {
		out["version"] = kept
	}
	corekit.WriteJSON(w, 200, out)
}

// dashboardPreview answers a widget that is not saved yet, for the
// builder's live preview: {widget, visibility?, team?, organization?,
// range? | from? and to?, timezone?}. It stores nothing; the placement
// narrows the widget as it will once the dashboard is saved there.
func (s *Server) dashboardPreview(w http.ResponseWriter, r *http.Request) {
	_, session, ok := s.dashboardsReady(w, r, true)
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "A preview takes no query parameters")
		return
	}
	raw, ok := readAdminJSONObject(w, r, 64<<10)
	if !ok {
		return
	}
	var in struct {
		Widget       dashboardWidget `json:"widget"`
		Visibility   string          `json:"visibility"`
		Team         *string         `json:"team"`
		Organization *string         `json:"organization"`
		Range        string          `json:"range"`
		From         string          `json:"from"`
		To           string          `json:"to"`
		TimeZone     string          `json:"timezone"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil {
		problem(w, 400, "invalid_request", "Preview fields are widget, visibility, team, organization, range, from, to and timezone")
		return
	}
	if in.Widget.Library != "" {
		problem(w, 422, "invalid_dashboard_definition", "a preview takes the widget itself, not a link to the library")
		return
	}
	if reason := validateDashboardWidget(&in.Widget); reason != "" {
		problem(w, 422, "invalid_dashboard_definition", reason)
		return
	}
	visibility, team, organization, valid := dashboardPlacement(in.Visibility, in.Team, in.Organization)
	if !valid {
		problem(w, 422, "invalid_dashboard", "visibility is private, team (with team) or organization (with organization)")
		return
	}
	window := url.Values{}
	for name, value := range map[string]string{"range": in.Range, "from": in.From, "to": in.To} {
		if value != "" {
			window.Set(name, value)
		}
	}
	from, to, reason := dashboardWindow(window, dashboardDefinition{Range: "24h"}, time.Now())
	if reason != "" {
		problem(w, 400, "invalid_range", reason)
		return
	}
	if in.TimeZone != "" && (len(in.TimeZone) > 64 || !timeZoneName.MatchString(in.TimeZone)) {
		problem(w, 400, "invalid_timezone", "timezone must be an IANA time zone such as UTC or America/Sao_Paulo")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), dashboardReadTimeout)
	defer cancel()
	out, failure := s.widgetData(ctx, r, session, in.Widget, dashboardScope{Visibility: visibility, Team: team, Organization: organization}, from, to, in.TimeZone)
	if failure != nil {
		writeWidgetFailure(w, failure)
		return
	}
	corekit.WriteJSON(w, 200, out)
}
