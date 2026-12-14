package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Ask AI tools. Every tool is read-only and reaches data only
// through the console's own GET endpoints, called in-process with the
// asker's already authorized session, so RBAC, team scope, flags, plan
// entitlements and retention are exactly the screens'. The tool set is
// fixed per request: nothing a tool returns can add, rename or widen a
// tool, and no tool writes, sends or runs anything. The propose_* tools of
// ask_ai_actions (ask_ai_actions.go) only store a proposal; the change runs
// when the user confirms it.

const (
	askToolTimeout   = 8 * time.Second
	askToolMaxBytes  = 24 << 10
	askQueryMaxLimit = 200
)

// askCaller makes the console reads as the asker.
type askCaller struct {
	s      *Server
	r      *http.Request
	config *config.Config
	// tools is this question's fixed tool set; actions is its proposal
	// context when ask_ai_actions offers propose_* tools.
	tools   []askToolDef
	actions *askActions
	// requestID, when set, is the request ID of each console read, and the
	// reads join the caller's trace (the gateway's own MCP tools).
	requestID string
}

func (c askCaller) get(ctx context.Context, target string) (int, []byte) {
	req := httptest.NewRequest("GET", target, nil).WithContext(ctx)
	req.RemoteAddr = c.r.RemoteAddr
	if c.requestID != "" {
		req.Header.Set("X-Request-Id", c.requestID)
		if parent := telemetry.FromContext(ctx); parent.TraceID != "" {
			req.Header.Set("traceparent", parent.Traceparent())
		}
	}
	rec := httptest.NewRecorder()
	handler, _ := c.s.self.Load().(http.Handler)
	if handler == nil {
		return 503, []byte(`{"error":{"code":"unavailable"}}`)
	}
	handler.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func askProblem(status int, body []byte) map[string]any {
	var p struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &p)
	return map[string]any{"error": p.Error.Code, "message": redactCredentials(p.Error.Message), "status": status}
}

type askToolResult struct {
	body    any
	summary string
	status  int
	query   map[string]any
}

type askToolDef struct {
	name        string
	description string
	parameters  map[string]any
	run         func(ctx context.Context, c askCaller, args map[string]any) askToolResult
}

func askStr(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
func askInt(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}
func askList(desc string) map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
}
func askEnum(desc string, values ...string) map[string]any {
	return map[string]any{"type": "string", "enum": values, "description": desc}
}
func askObject(props map[string]any, required ...string) map[string]any {
	o := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		o["required"] = required
	}
	return o
}

var askDimensionNames = []string{"team", "organization", "model", "requested_model", "provider", "key_id", "principal", "operation", "status", "status_class", "error_code", "guardrail", "timeout_kind", "cache_kind", "service_tier", "auto_route", "end_user", "session_id", "owner", "customer_org", "customer_team", "customer_member"}

// askEvaluationDimensionNames and askEvaluationMetricNames turn a
// usage_query into a query over evaluation results.
var askEvaluationDimensionNames = []string{"evaluation", "assessment", "evaluation_value", "evaluation_source", "evaluator_version", "evaluator_id", "evaluation_scope", "metric_type", "origin", "experiment_run"}
var askEvaluationMetricNames = []string{"evaluations", "evaluation_pass", "evaluation_fail", "pass_rate", "mean_score", "feedback_count", "judge_cost_usd", "evaluation_errors", "evaluation_skipped"}
var askMetricNames = []string{"requests", "calls", "success", "errors", "error_rate", "input_tokens", "output_tokens", "total_tokens", "cached_input_tokens", "token_reports", "prompt_tokens", "cache_read_tokens", "cache_write_tokens", "prompt_token_reports", "cost_usd", "priced_requests", "unpriced_requests", "p50_cost_usd", "p95_cost_usd", "p99_cost_usd", "max_cost_usd", "avg_cost_usd", "avg_latency_ms", "p50_latency_ms", "p95_latency_ms", "p99_latency_ms", "avg_ttfb_ms", "cache_hits", "saved_cost_usd", "saved_cost_hits", "saved_input_tokens", "saved_output_tokens", "saved_latency_ms", "saved_latency_hits"}

// askResources are the console reads read_console may make.
var askResources = map[string]struct{ path, about string }{
	"session":            {"/api/admin/session", "who is asking: role, teams, permissions"},
	"users":              {"/api/admin/users", "console users (administrators only): name, role, teams; never their tokens"},
	"config":             {"/api/admin/config", "effective configuration: models, providers (no credentials), features/flags, limits and their sources"},
	"features":           {"/api/admin/config", "feature flags and whether each is on (the features section of config)"},
	"models":             {"/api/admin/config", "configured model aliases and their targets (the models section of config)"},
	"providers":          {"/api/admin/config", "provider connections without credentials (the providers section of config)"},
	"keys":               {"/api/admin/keys", "API keys (never their values): owner, team, scopes, models, limits, state"},
	"teams":              {"/api/admin/teams", "teams and their policies"},
	"organizations":      {"/api/admin/organizations", "organizations"},
	"guardrails":         {"/api/admin/guardrails", "guardrails and their settings"},
	"guardrail_policies": {"/api/admin/guardrail-policies", "guardrail policies"},
	"alert_channels":     {"/api/admin/alert-channels", "alert channels"},
	"alert_deliveries":   {"/api/admin/alert-deliveries", "recent alert deliveries"},
	"quota_status":       {"/api/admin/quota-policies/status", "quotas and budgets with their current use"},
	"quota_alerts":       {"/api/admin/quota-alerts", "budget and quota alerts"},
	"rate_limits":        {"/api/admin/rate-policies/status", "rate limit policies and their state"},
	"routing_status":     {"/api/admin/routing-status", "provider routing health (circuit breakers, latency)"},
	"resilience":         {"/api/admin/resilience", "retries, fallbacks and timeouts in effect"},
	"price_book":         {"/api/admin/price-book", "operator prices"},
	"mcp_health":         {"/api/admin/mcp/health", "MCP server health"},
	"savings":            {"/api/admin/savings", "cache and routing savings"},
	"topic_maps":         {"/api/admin/topics/maps", "Topics maps (live and snapshot): what traffic each clusters, its facets and state"},
	"topic_facets":       {"/api/admin/topics/facets", "Topics facets: Intent, Sentiment, Outcome, Issues, Signals and the teams' own"},
	"topic_findings":     {"/api/admin/topics/findings", "the kinds of Topics findings and their thresholds"},
	"topic":              {"/api/admin/topics/", "one topic by ID (pass id): name, description, units, spend, p95, error rate, pass rate, trend and model deployments"},
	"request":            {"/api/admin/requests/", "one request's metadata by request_id (pass id)"},
}

func askResourceNames() []string {
	names := make([]string, 0, len(askResources))
	for name := range askResources {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func askTools() []askToolDef {
	return []askToolDef{
		{
			name: "usage_query",
			description: "Exact usage analytics computed by the server over every matching request: group by any combination of dimensions, optionally per time bucket, with chosen metrics, exact filters, order and row limit. " +
				"Ask for all the metrics you need in one call. Use bucket only when the question asks for a series (per hour, per day); without bucket each group is one total over the whole range. " +
				"Example, cost per team per model per hour: group_by [team, model], bucket hour, metrics [cost_usd, requests]. A top N: order_by the metric, order desc, limit N; without order_by a bucketed query is in time order and a breakdown is largest first by its first metric. total_groups and truncated say whether rows were left out. " +
				"Meanings: cost_usd is the exact decimal USD sum of priced requests; unpriced_requests have no known cost (never zero). saved_cost_usd is what chat cache hits saved: the recorded provider cost of the calls whose stored answers they replayed, never spend; cache_hits minus saved_cost_hits hits have an unknown saving (never zero), and saved_latency_ms is the time those hits spared (needs the cache_hit_savings feature). requests counts each client request once; calls counts every row, helper calls and fallback attempts included, and the token sums, token_reports and prompt_token_reports are over every row too: a token coverage is token_reports / calls (at most 100%), never / requests. status is the HTTP status as text, status_class 2xx/4xx/5xx. error_code is the gateway's own code (rate_limited for its own rate limit, guardrail_blocked or guardrail_blocked_output, model_forbidden, ...) and is empty when the error came from the provider, so a 429 with error_code rate_limited is the gateway's limit and a 429 with empty error_code is the provider's. guardrail is the ID of the guardrail that blocked the request. timeout_kind (first_byte, idle, max_duration, client_stall, request, attempt) is set when a timeout ended the request, usually with status 504. An empty string means not set; non_empty keeps only rows where a dimension is set. " +
				"When unsure which values exist, group by that dimension first. Range at most 90 days, default the last 24 hours; to may not be in the future. " +
				"Quality questions (pass rate, scores, feedback, judge spend) are the same tool over evaluation results: ask only for evaluation metrics (" + strings.Join(askEvaluationMetricNames, ", ") + ") and group by evaluation dimensions (" + strings.Join(askEvaluationDimensionNames, ", ") + ") or by any usage dimension of the judged request, e.g. pass rate per evaluator per model: group_by [evaluation, model], metrics [pass_rate, evaluations]. pass_rate is pass/(pass+fail), a fraction 0-1, null when nothing was assessed; always read it beside evaluations (how many results it stands on). Evaluation and usage metrics cannot be mixed in one call. Needs the evaluation_metrics feature.",
			parameters: askObject(map[string]any{
				"from": askStr("RFC 3339 start"), "to": askStr("RFC 3339 end (now or earlier)"),
				"group_by":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "up to 5 of: " + strings.Join(askDimensionNames, ", ") + ", or tag:<name>; for evaluation results also " + strings.Join(askEvaluationDimensionNames, ", ")},
				"bucket":    askEnum("time bucket, only for a series", "minute", "hour", "day", "week", "month"),
				"timezone":  askStr("IANA zone for buckets, default UTC"),
				"metrics":   map[string]any{"type": "array", "items": askEnum("metric", append(append([]string{}, askMetricNames...), askEvaluationMetricNames...)...)},
				"filters":   map[string]any{"type": "object", "description": "dimension -> exact value or list of values, e.g. {\"status\": [\"429\"], \"team\": \"t1\"}; tag filters as tag:<name>", "additionalProperties": true},
				"non_empty": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "dimensions that must be set, e.g. [guardrail] or [timeout_kind]"},
				"order_by":  askStr("bucket, a grouped dimension or a requested metric"),
				"order":     askEnum("sort order", "asc", "desc"),
				"limit":     askInt("rows, 1-200 (default 100)"),
			}),
			run: runAskUsageQuery,
		},
		{
			name:        "usage_report",
			description: "The Analytics screen's report for a range: totals with the previous period, and the top models, providers, teams, keys, principals, operations and statuses. from/to RFC 3339, at most 90 days (default last 24 hours).",
			parameters: askObject(map[string]any{
				"from": askStr("RFC 3339 start"), "to": askStr("RFC 3339 end"), "team": askStr("team ID"), "model": askStr("model alias"),
				"provider": askStr("provider ID"), "key_id": askStr("key ID"), "operation": askStr("operation"),
			}),
			run: func(ctx context.Context, c askCaller, args map[string]any) askToolResult {
				return runAskEndpoint(ctx, c, "/api/admin/analytics", args, []string{"from", "to", "team", "model", "provider", "key_id", "operation"}, compactUsageReport)
			},
		},
		{
			name:        "request_logs",
			description: "Individual requests, newest first (metadata only; the gateway never stores prompts or answers): time, request_id, model, requested_model, provider, team, key, principal, operation, HTTP status, error_code, guardrail_blocked, timeout_kind, latency and tokens. status is all, success or error; status_code is one HTTP status; limit 1-50 (default 20). For counts use usage_query, not this sample.",
			parameters: askObject(map[string]any{
				"from": askStr("RFC 3339 start"), "to": askStr("RFC 3339 end"), "team": askStr("team ID"), "model": askStr("model alias"),
				"provider": askStr("provider ID"), "key_id": askStr("key ID"), "operation": askStr("operation"), "principal": askStr("principal"),
				"request_id": askStr("one request ID"), "status": askEnum("outcome", "all", "success", "error"), "status_code": askInt("HTTP status"), "limit": askInt("1-50"),
			}),
			run: runAskLogs,
		},
		{
			name: "search_text",
			description: "grep/sed-like RE2 regex search, run by the gateway. Use short keywords or alternations such as (?i)fallback|failover, never a whole sentence. Sources: request_logs (request metadata records, each as field=value pairs), audit (control-plane audit events), config (effective configuration as path = value lines, secrets redacted), docs (the documentation pages this gateway serves), api (the OpenAPI reference). " +
				"Options: field restricts matching to one record field; invert selects non-matching; count_by tallies a record field over all matches; extract is a sed-like template of capture groups ($1, ${name}) tallied over all matches; context adds lines around text matches. Text results list matching files ranked by count. Record sources accept the request log/audit filters and scan at most 2000 records. Audit records have at, source, action (such as team.create or key.revoke), target_id, actor and request_id; to list every record in a range use pattern . and count_by actor or action. A result with records_scanned above zero and no matches means the pattern found nothing, not that nothing exists. For how-to questions search docs for one keyword, then read_document the page whose name and match count fit best, looking for its YAML example.",
			parameters: askObject(map[string]any{
				"source":      askEnum("where to search", "request_logs", "audit", "config", "docs", "api"),
				"pattern":     askStr("RE2 regular expression, at most 512 bytes; default . (every record or line)"),
				"ignore_case": map[string]any{"type": "boolean"},
				"field":       askStr("record field to match, e.g. error_code, model, action"),
				"invert":      map[string]any{"type": "boolean"},
				"count_by":    askStr("record field to tally over every match, e.g. key_id or provider"),
				"extract":     askStr("template of capture groups to tally, e.g. $1"),
				"context":     askInt("lines of context for text sources, 0-3"),
				"max_results": askInt("matches returned, 1-50 (default 20); totals and tallies cover all matches"),
				"from":        askStr("RFC 3339 start (record sources)"), "to": askStr("RFC 3339 end (record sources)"),
				"team": askStr("request_logs filter"), "model": askStr("request_logs filter"), "provider": askStr("request_logs filter"),
				"key_id": askStr("request_logs filter"), "operation": askStr("request_logs filter"), "status": askEnum("request_logs outcome", "all", "success", "error"),
				"status_code": askInt("request_logs HTTP status"),
			}, "source"),
			run: runAskSearchTool,
		},
		{
			name:        "read_document",
			description: "Read lines of one documentation page found by search_text (file as returned, e.g. features/routing.md) or of openapi.yaml, like sed -n 'from,+lines p'. At most 200 lines per call.",
			parameters: askObject(map[string]any{
				"file": askStr("page path from a docs search result, or openapi.yaml"), "from_line": askInt("first line, default 1"), "lines": askInt("1-200, default 200"),
			}, "file"),
			run: func(ctx context.Context, c askCaller, args map[string]any) askToolResult {
				body, summary, status := c.s.readAskDocument(ctx, c, argString(args, "file"), argInt(args, "from_line"), argInt(args, "lines"))
				return askToolResult{body: body, summary: summary, status: status}
			},
		},
		{
			name:        "read_console",
			description: "Read one console resource as the asker sees it on screen (secrets and key values are never included): " + askResourceList() + ". path selects a sub-tree with dots (e.g. features, models.0); match keeps only list items whose JSON matches an RE2 pattern.",
			parameters: askObject(map[string]any{
				"resource": askEnum("resource", askResourceNames()...),
				"path":     askStr("optional dotted path into the result"),
				"match":    askStr("optional RE2 filter for list items"),
				"id":       askStr("request_id for resource=request"),
			}, "resource"),
			run: runAskConsole,
		},
	}
}

func askResourceList() string {
	parts := []string{}
	for _, name := range askResourceNames() {
		parts = append(parts, name+" ("+askResources[name].about+")")
	}
	return strings.Join(parts, "; ")
}

func askToolSchemas(defs []askToolDef) []map[string]any {
	out := []map[string]any{}
	for _, t := range defs {
		out = append(out, map[string]any{"type": "function", "function": map[string]any{"name": t.name, "description": t.description, "parameters": t.parameters}})
	}
	return out
}

func askToolByName(defs []askToolDef, name string) (askToolDef, bool) {
	for _, t := range defs {
		if t.name == name {
			return t, true
		}
	}
	return askToolDef{}, false
}

// Argument helpers accept what models send: strings, numbers, lists.
func argString(args map[string]any, k string) string {
	switch v := args[k].(type) {
	case string:
		if len(v) <= 512 {
			return strings.TrimSpace(v)
		}
	case float64:
		return strconv.FormatInt(int64(v), 10)
	}
	return ""
}

func argInt(args map[string]any, k string) int {
	switch v := args[k].(type) {
	case float64:
		return int(v)
	case string:
		n, _ := strconv.Atoi(v)
		return n
	}
	return 0
}

func argBool(args map[string]any, k string) bool {
	v, _ := args[k].(bool)
	return v
}

func argList(v any) []string {
	out := []string{}
	switch x := v.(type) {
	case string:
		for _, p := range strings.Split(x, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	case float64:
		out = append(out, strconv.FormatInt(int64(x), 10))
	case []any:
		for _, e := range x {
			out = append(out, argList(e)...)
		}
	}
	if len(out) > 100 {
		out = out[:100]
	}
	return out
}

func runAskUsageQuery(ctx context.Context, c askCaller, args map[string]any) askToolResult {
	q := url.Values{}
	for _, k := range []string{"from", "to", "bucket", "timezone", "order_by", "order"} {
		if v := argString(args, k); v != "" {
			q.Set(k, v)
		}
	}
	// Models often list the time bucket among the dimensions
	// (group_by [hour, team]); that is a bucket, not a refusal.
	groups := []string{}
	for _, g := range argList(args["group_by"]) {
		unit := strings.TrimPrefix(g, "bucket:")
		switch {
		case g == "bucket" || g == "time":
			if q.Get("bucket") == "" {
				q.Set("bucket", "hour")
			}
		case strings.HasPrefix(g, "bucket:") || unit == "minute" || unit == "hour" || unit == "day" || unit == "week" || unit == "month":
			if q.Get("bucket") == "" {
				q.Set("bucket", unit)
			}
		default:
			groups = append(groups, g)
		}
	}
	if len(groups) > 0 {
		q.Set("group_by", strings.Join(groups, ","))
	}
	if m := argList(args["metrics"]); len(m) > 0 {
		q.Set("metrics", strings.Join(m, ","))
	}
	nonEmpty := argList(args["non_empty"])
	limit := argInt(args, "limit")
	if limit <= 0 {
		limit = 100
	}
	q.Set("limit", strconv.Itoa(min(limit, askQueryMaxLimit)))
	if filters, ok := args["filters"].(map[string]any); ok {
		for name, v := range filters {
			key := name
			// Models say status_code for the HTTP status dimension.
			if name == "status_code" {
				key = "status"
			}
			if strings.HasPrefix(name, "tag:") {
				key = "tag." + strings.TrimPrefix(name, "tag:")
			}
			if isUsageQueryControl(key) {
				continue
			}
			for _, value := range argList(v) {
				// A wildcard ("any guardrail") means the dimension is set.
				if value == "*" {
					if !corekit.ContainsString(nonEmpty, key) {
						nonEmpty = append(nonEmpty, key)
					}
					continue
				}
				q.Add(key, value)
			}
		}
	}
	if len(nonEmpty) > 0 {
		q.Set("non_empty", strings.Join(nonEmpty, ","))
	}
	status, body := c.get(ctx, "/api/admin/analytics/query?"+q.Encode())
	if status != 200 {
		return askToolResult{body: askProblem(status, body), summary: fmt.Sprintf("refused (%d)", status), status: status}
	}
	var doc map[string]any
	if json.Unmarshal(body, &doc) != nil {
		return askToolResult{body: map[string]any{"error": "unreadable_result"}, status: 502}
	}
	query, _ := doc["query"].(map[string]any)
	rows, _ := doc["rows"].([]any)
	summary := fmt.Sprintf("%d rows of %v groups", len(rows), doc["total_groups"])
	if len(rows) == 0 {
		// An empty result after an exact filter is usually a guessed value
		// ("timeout" as an error code). Show the values that do exist for
		// each filtered dimension, in the same range and scope, so the
		// model can correct itself instead of reporting "no data".
		if present := askPresentValues(ctx, c, q); len(present) > 0 {
			doc["values_present"] = present
			doc["hint"] = "No rows matched. values_present lists the values each filtered dimension has in this range; retry with one of them, or use non_empty."
		}
	}
	return askToolResult{body: doc, summary: summary, status: 200, query: query}
}

// askPresentValues groups by each filtered dimension (without its own
// filter, keeping the range) and returns up to 20 values per dimension.
func askPresentValues(ctx context.Context, c askCaller, q url.Values) map[string]any {
	out := map[string]any{}
	for name := range q {
		if isUsageQueryControl(name) || strings.HasPrefix(name, "tag.") || len(out) == 3 {
			continue
		}
		probe := url.Values{"metrics": {"requests"}, "group_by": {name}, "limit": {"20"}}
		for _, k := range []string{"from", "to"} {
			if v := q.Get(k); v != "" {
				probe.Set(k, v)
			}
		}
		status, body := c.get(ctx, "/api/admin/analytics/query?"+probe.Encode())
		if status != 200 {
			continue
		}
		var res struct {
			Rows [][]any `json:"rows"`
		}
		if json.Unmarshal(body, &res) != nil {
			continue
		}
		values := []any{}
		for _, row := range res.Rows {
			if len(row) > 0 {
				values = append(values, row[0])
			}
		}
		out[name] = values
	}
	return out
}

// runAskEndpoint calls one console GET with allowed parameters only.
func runAskEndpoint(ctx context.Context, c askCaller, path string, args map[string]any, allowed []string, compact func(map[string]any) map[string]any) askToolResult {
	q := url.Values{}
	for _, k := range allowed {
		if v := argString(args, k); v != "" && len(v) <= 200 {
			q.Set(k, v)
		}
	}
	target := path
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	status, body := c.get(ctx, target)
	if status != 200 {
		return askToolResult{body: askProblem(status, body), summary: fmt.Sprintf("refused (%d)", status), status: status}
	}
	var doc map[string]any
	if json.Unmarshal(body, &doc) != nil {
		return askToolResult{body: map[string]any{"error": "unreadable_result"}, status: 502}
	}
	return askToolResult{body: compact(doc), summary: "ok", status: 200}
}

func compactUsageReport(doc map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"from", "to", "summary", "previous_summary", "truncated_dimensions"} {
		if v, ok := doc[k]; ok {
			out[k] = v
		}
	}
	for _, k := range []string{"by_model", "by_provider", "by_team", "by_key", "by_principal", "by_operation", "by_status", "by_end_user"} {
		if rows, ok := doc[k].([]any); ok {
			out[k] = rows[:min(len(rows), 10)]
		}
	}
	return out
}

var askLogFields = []string{"at", "request_id", "model", "requested_model", "provider", "team", "key_id", "principal", "operation", "status", "error_code", "guardrail_blocked", "timeout_kind", "duration_ms", "ttfb_ms", "input_tokens", "output_tokens", "attempts", "session_id", "cache_kind", "service_tier", "end_user"}

func runAskLogs(ctx context.Context, c askCaller, args map[string]any) askToolResult {
	q := url.Values{}
	for _, k := range []string{"from", "to", "team", "model", "provider", "key_id", "operation", "principal", "request_id"} {
		if v := argString(args, k); v != "" && len(v) <= 200 {
			q.Set(k, v)
		}
	}
	if st := argString(args, "status"); st == "success" || st == "error" {
		q.Set("status", st)
	}
	if code := argInt(args, "status_code"); code >= 100 && code <= 599 {
		q.Set("status_code", strconv.Itoa(code))
	}
	limit := argInt(args, "limit")
	if limit <= 0 {
		limit = 20
	}
	q.Set("limit", strconv.Itoa(min(limit, 50)))
	status, body := c.get(ctx, "/api/admin/logs?"+q.Encode())
	if status != 200 {
		return askToolResult{body: askProblem(status, body), summary: fmt.Sprintf("refused (%d)", status), status: status}
	}
	var doc struct {
		Items   []map[string]any `json:"items"`
		HasMore bool             `json:"has_more"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return askToolResult{body: map[string]any{"error": "unreadable_result"}, status: 502}
	}
	keep := []any{}
	for _, row := range doc.Items {
		slim := map[string]any{}
		for _, k := range askLogFields {
			if v, ok := row[k]; ok {
				slim[k] = v
			}
		}
		keep = append(keep, slim)
	}
	return askToolResult{body: map[string]any{"items": keep, "has_more": doc.HasMore, "note": "a sample, newest first; count with usage_query"}, summary: fmt.Sprintf("%d requests", len(keep)), status: 200}
}

func runAskSearchTool(ctx context.Context, c askCaller, args map[string]any) askToolResult {
	a := askSearchArgs{
		Source: argString(args, "source"), Pattern: defaultPattern(stringArg(args, "pattern")), IgnoreCase: argBool(args, "ignore_case"),
		Field: argString(args, "field"), Invert: argBool(args, "invert"), CountBy: argString(args, "count_by"), Extract: stringArg(args, "extract"),
		Context: argInt(args, "context"), MaxResults: argInt(args, "max_results"),
		From: argString(args, "from"), To: argString(args, "to"), Team: argString(args, "team"), Model: argString(args, "model"),
		Provider: argString(args, "provider"), KeyID: argString(args, "key_id"), Operation: argString(args, "operation"),
		Status: argString(args, "status"), StatusCode: argInt(args, "status_code"),
	}
	body, summary, status := c.s.runAskSearch(ctx, c, a)
	return askToolResult{body: body, summary: summary, status: status}
}

// defaultPattern lists everything when the model names no pattern, which is
// what "show the audit records of today" means.
func defaultPattern(p string) string {
	if p == "" {
		return "."
	}
	return p
}

// stringArg keeps a pattern exactly (no trimming), bounded in size.
func stringArg(args map[string]any, k string) string {
	v, _ := args[k].(string)
	if len(v) > 1024 {
		return v[:1024]
	}
	return v
}

func runAskConsole(ctx context.Context, c askCaller, args map[string]any) askToolResult {
	name := argString(args, "resource")
	res, ok := askResources[name]
	if !ok {
		return askToolResult{body: map[string]any{"error": "invalid_resource", "message": "resource is one of " + strings.Join(askResourceNames(), ", ")}, summary: "invalid resource", status: 400}
	}
	target := res.path
	// features, models and providers are sections of the configuration
	// read; asking for them by name is the common case.
	if name == "features" || name == "models" || name == "providers" {
		if p := argString(args, "path"); p != "" {
			args["path"] = name + "." + p
		} else {
			args["path"] = name
		}
	}
	if name == "request" {
		id := argString(args, "id")
		if !safeRequestID.MatchString(id) {
			return askToolResult{body: map[string]any{"error": "invalid_request_id"}, summary: "invalid id", status: 400}
		}
		target += url.PathEscape(id)
	}
	if name == "topic" {
		id := argString(args, "id")
		if len(id) != 19 || !strings.HasPrefix(id, "tp_") || !safeRequestID.MatchString(id) {
			return askToolResult{body: map[string]any{"error": "invalid_topic_id"}, summary: "invalid id", status: 400}
		}
		target += url.PathEscape(id)
	}
	status, body := c.get(ctx, target)
	if status != 200 {
		return askToolResult{body: askProblem(status, body), summary: fmt.Sprintf("refused (%d)", status), status: status}
	}
	var doc any
	if json.Unmarshal(body, &doc) != nil {
		return askToolResult{body: map[string]any{"error": "unreadable_result"}, status: 502}
	}
	doc = redactAskValue("", doc)
	if p := argString(args, "path"); p != "" {
		for _, part := range strings.Split(p, ".") {
			switch x := doc.(type) {
			case map[string]any:
				doc = x[part]
			case []any:
				i, err := strconv.Atoi(part)
				if err != nil || i < 0 || i >= len(x) {
					doc = nil
				} else {
					doc = x[i]
				}
			default:
				doc = nil
			}
		}
		if doc == nil {
			return askToolResult{body: map[string]any{"error": "path_not_found", "message": "No value at " + p}, summary: "path not found", status: 404}
		}
	}
	if m := stringArg(args, "match"); m != "" {
		re, err := compileAskPattern(m, true)
		if err != nil {
			return askToolResult{body: map[string]any{"error": "invalid_pattern", "message": err.Error()}, summary: "invalid pattern", status: 400}
		}
		doc = filterAskLists(doc, re)
	}
	return askToolResult{body: map[string]any{"resource": name, "data": doc}, summary: "ok", status: 200}
}

// filterAskLists keeps list items whose JSON matches, at any depth.
func filterAskLists(v any, re *regexp.Regexp) any {
	switch x := v.(type) {
	case []any:
		out := []any{}
		for _, e := range x {
			raw, _ := json.Marshal(e)
			if re.Match(raw) {
				out = append(out, e)
			}
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			out[k] = filterAskLists(e, re)
		}
		return out
	}
	return v
}

// secretField names fields whose text is a credential or carries one. The
// console endpoints already omit secrets; this is the second line, so a
// field added later cannot reach the model by accident. Names ending in
// _env hold an environment variable's name, not its value.
var secretField = lazyregexp.New(`(?i)(secret|password|passwd|token|api[_-]?key|apikey|credential|private[_-]?key|authorization|cookie|signing|dsn|database_url|connection_string|webhook|access[_-]?key|session_key|ciphertext|subscription|(^|[-_])key$)`)

func redactAskValue(key string, v any) any {
	switch x := v.(type) {
	case map[string]any:
		// Provider headers are sent upstream as they are and often carry
		// a key under any name (an APIM subscription key, a tenant ID):
		// every header value is withheld, only the names are kept.
		lower := strings.ToLower(key)
		headers := lower == "headers" || strings.HasSuffix(lower, "_headers")
		out := make(map[string]any, len(x))
		for k, e := range x {
			if headers {
				out[k] = "[redacted]"
				continue
			}
			out[k] = redactAskValue(k, e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = redactAskValue(key, e)
		}
		return out
	case string:
		if x != "" && secretField.MatchString(key) && !strings.HasSuffix(strings.ToLower(key), "_env") {
			return "[redacted]"
		}
		if len(x) > 1000 {
			x = x[:1000] + "…"
		}
		return redactCredentials(x)
	}
	return v
}

// compactAskJSON fits a result into the prompt budget by halving the
// longest list until it fits, and says so.
func compactAskJSON(v any) string { return compactJSONWithin(v, askToolMaxBytes) }

// compactJSONWithin fits a result into limit bytes of JSON by halving the
// longest list until it fits, and says so.
func compactJSONWithin(v any, limit int) string {
	out, _ := json.Marshal(v)
	if len(out) <= limit {
		return string(out)
	}
	// Typed lists ([]map[string]string from a search) are not []any:
	// a JSON round trip gives every list the one shape the halving reads.
	if json.Unmarshal(out, &v) != nil {
		return `{"error":"result_too_large","message":"Narrow the query: fewer groups, rows or fields"}`
	}
	for i := 0; i < 40 && len(out) > limit; i++ {
		// The sample lists (matches, items, rows, data) are cut first: the
		// tallies beside them (count_by, extracted, files) cover every match
		// and are what the answer counts with.
		if m, ok := v.(map[string]any); ok && halveSample(m) {
			m["truncated_for_size"] = true
			out, _ = json.Marshal(v)
			continue
		}
		n := longestList(v)
		if n <= 1 {
			return `{"error":"result_too_large","message":"Narrow the query: fewer groups, rows or fields"}`
		}
		halveList(v, n)
		if m, ok := v.(map[string]any); ok {
			m["truncated_for_size"] = true
		}
		out, _ = json.Marshal(v)
	}
	if len(out) > limit {
		return `{"error":"result_too_large","message":"Narrow the query: fewer groups, rows or fields"}`
	}
	return string(out)
}

// halveSample halves the longest top-level sample list, if one has more
// than one entry.
func halveSample(m map[string]any) bool {
	best, n := "", 1
	for _, k := range []string{"matches", "items", "rows", "data"} {
		if l, ok := m[k].([]any); ok && len(l) > n {
			best, n = k, len(l)
		}
	}
	if best == "" {
		return false
	}
	m[best] = m[best].([]any)[:n/2]
	if best == "matches" {
		m["matches_shown"] = n / 2
	}
	return true
}

// longestList is the length of the longest list held by an object key.
// Lists inside lists (the cells of a table row) are never cut, so a halved
// table keeps whole rows.
func longestList(v any) int {
	n := 0
	switch y := v.(type) {
	case map[string]any:
		for k, e := range y {
			// A table's header stays aligned with its cells.
			if l, ok := e.([]any); ok && k != "columns" {
				n = max(n, len(l))
			}
			n = max(n, longestList(e))
		}
	case []any:
		for _, e := range y {
			if _, isList := e.([]any); !isList {
				n = max(n, longestList(e))
			}
		}
	}
	return n
}

// halveList halves the first object-held list of length n in the tree.
func halveList(v any, n int) bool {
	switch y := v.(type) {
	case map[string]any:
		for k, e := range y {
			if l, ok := e.([]any); ok && len(l) == n && k != "columns" {
				y[k] = l[:n/2]
				return true
			}
			if halveList(e, n) {
				return true
			}
		}
	case []any:
		for _, e := range y {
			if _, isList := e.([]any); !isList && halveList(e, n) {
				return true
			}
		}
	}
	return false
}
