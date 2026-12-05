package clickhousestore

import (
	"context"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// Alert scans on the analytics store: the same statement shape and
// the same rows as store.AlertScan on PostgreSQL for the same scan, built
// by the shared builder with this dialect. Requests read the copied usage
// events; spans read the span table (the copy, or the spans themselves when
// the span engine is the analytics store). Spend is not copied as an
// amount, so the gateway keeps spend_usd on PostgreSQL. Percentiles use
// quantileExactInclusive, PostgreSQL's percentile_cont.

const scanFailedRow = failedRow
const scanFailedSpan = `status = 'error'`

func (s *Store) alertDialect() store.AlertScanDialect {
	events, spans := s.qualified(), s.Spans().qualified()
	pick := func(signal, request, span string) string {
		if signal == config.AlertSignalSpans {
			return span
		}
		return request
	}
	bind := func(args *[]any, v any) string {
		*args = append(*args, v)
		return "?"
	}
	return store.AlertScanDialect{
		Table: func(signal string, _ bool) string { return pick(signal, events, spans) },
		// The tables are read without joins or aliases here, so the query
		// is one more predicate over the same rows.
		Query: func(q store.AlertScan, args *[]any) (string, error) {
			if q.Signal == config.AlertSignalSpans {
				return store.CompileTraceExpr(querylang.ScopeSpans, q.Query, chDialect(chSpanColumns, args))
			}
			return store.CompileTraceExpr(querylang.ScopeLogs, q.Query, chLogDialect(args))
		},
		Time: func(signal string) string { return pick(signal, "occurred_at", "started_at") },
		Team: func(signal string) string { return pick(signal, "team", "team_id") },
		// Both tables name the organization a row was recorded in.
		Organization:   func(string) string { return "organization_id" },
		NoOrganization: func(column string) string { return column + " = ''" },
		CurrentOrganization: func(args *[]any, team, column string, teams, organizations []string) string {
			return "(" + column + " = '' OR " + column + " = transform(toString(" + team + "), " + bind(args, teams) + ", " + bind(args, organizations) + ", ''))"
		},
		Fields: map[string]map[string]string{
			config.AlertSignalRequests: {
				"team": "team", "model": "model", "requested_model": "if(requested_model = '', model, requested_model)", "provider": "provider", "operation": "operation",
				"status": "toInt64(status)", "status_class": "concat(toString(intDiv(status, 100)), 'xx')", "error_code": "error_code", "origin": "if(origin = '', 'app', origin)",
				"key_id": "key_id", "principal": "principal", "end_user": "end_user", "guardrail": "guardrail_blocked", "timeout_kind": "timeout_kind",
				"service_tier": "service_tier", "duration_ms": "duration_ms", "input_tokens": "ifNull(input_tokens, 0)", "output_tokens": "ifNull(output_tokens, 0)",
				"attempts": "ifNull(attempts, 1)",
			},
			config.AlertSignalSpans: {
				"team": "team_id", "kind": "kind", "subkind": "subkind", "name": "name", "origin": "origin", "status": "status",
				"http_status": "toInt64(ifNull(http_status, 0))", "error_code": "error_code", "model": "model", "provider": "provider",
				"key_id": "key_id", "principal": "principal", "duration_ms": "intDiv(duration_us, 1000)",
			},
		},
		Metrics: map[string]map[string]string{
			config.AlertSignalRequests: {
				"count":          "toNullable(toFloat64(count()))",
				"error_count":    "toNullable(toFloat64(countIf(" + scanFailedRow + ")))",
				"error_rate":     "if(count() > 0, toNullable(countIf(" + scanFailedRow + ") / count()), NULL)",
				"avg_latency_ms": "toNullable(toFloat64(avg(duration_ms)))",
				"p50_latency_ms": "toNullable(toFloat64(quantileExactInclusive(0.5)(duration_ms)))",
				"p95_latency_ms": "toNullable(toFloat64(quantileExactInclusive(0.95)(duration_ms)))",
				"p99_latency_ms": "toNullable(toFloat64(quantileExactInclusive(0.99)(duration_ms)))",
				"total_tokens":   "toNullable(toFloat64(sum(ifNull(input_tokens, 0) + ifNull(output_tokens, 0))))",
			},
			config.AlertSignalSpans: {
				"count":          "toNullable(toFloat64(count()))",
				"error_count":    "toNullable(toFloat64(countIf(" + scanFailedSpan + ")))",
				"error_rate":     "if(count() > 0, toNullable(countIf(" + scanFailedSpan + ") / count()), NULL)",
				"avg_latency_ms": "toNullable(toFloat64(avg(duration_us)) / 1000)",
				"p50_latency_ms": "toNullable(toFloat64(quantileExactInclusive(0.5)(duration_us)) / 1000)",
				"p95_latency_ms": "toNullable(toFloat64(quantileExactInclusive(0.95)(duration_us)) / 1000)",
				"p99_latency_ms": "toNullable(toFloat64(quantileExactInclusive(0.99)(duration_us)) / 1000)",
			},
		},
		GroupText: func(expr string, _ bool) string { return "toString(" + expr + ")" },
		Param:     bind,
		AnyOf: func(args *[]any, expr string, values any) string {
			return "has(" + bind(args, values) + ", " + expr + ")"
		},
		Since: func(args *[]any, column string, t time.Time) string {
			return column + " >= fromUnixTimestamp64Micro(" + bind(args, t.UnixMicro()) + ", 'UTC')"
		},
		Until: func(args *[]any, column string, t time.Time) string {
			return column + " < fromUnixTimestamp64Micro(" + bind(args, t.UnixMicro()) + ", 'UTC')"
		},
		Bucket: func(args *[]any, column string, from time.Time, seconds int64) string {
			return "intDiv(toUnixTimestamp64Micro(" + column + ") - " + bind(args, from.UnixMicro()) + ", " + bind(args, seconds*1000000) + ")"
		},
		Rows:  "toInt64(count())",
		Empty: "''",
		Zero:  "toInt64(0)",
		Samples: map[string]string{
			config.AlertSignalRequests: "occurred_at, request_id, trace_id, '' AS span, toString(team), toString(operation), toString(model), toString(provider), status, toString(error_code), duration_ms",
			config.AlertSignalSpans:    "started_at, request_id, trace_id, span_id, toString(team_id), name, toString(model), toString(provider), toInt32(ifNull(http_status, 0)), toString(error_code), intDiv(duration_us, 1000)",
		},
	}
}

// AlertScanSupported reports whether the analytics store can answer the
// scan: every metric but spend, whose amounts stay in PostgreSQL.
// The prompt-cache metrics read the measurement split, which only
// PostgreSQL keeps.
func AlertScanSupported(q store.AlertScan) bool {
	return q.Metric != "spend_usd" && q.Metric != "cache_hit_rate" && q.Metric != "uncached_prompt_tokens"
}

// AlertScan runs the aggregate of a valid scan.
func (s *Store) AlertScan(ctx context.Context, q store.AlertScan) ([]store.AlertScanRow, error) {
	if err := q.Validate(); err != nil || !AlertScanSupported(q) {
		return nil, store.ErrConflict
	}
	sql, args, err := s.alertDialect().Statement(q)
	if err != nil {
		return nil, err
	}
	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []store.AlertScanRow{}
	for rows.Next() {
		var r store.AlertScanRow
		if err := rows.Scan(&r.Bucket, &r.Group, &r.Value, &r.Rows); err != nil {
			return nil, err
		}
		r.Value = store.FiniteValue(r.Value)
		out = append(out, r)
	}
	return out, rows.Err()
}

// AlertScanSamples returns the newest rows a valid scan matches.
func (s *Store) AlertScanSamples(ctx context.Context, q store.AlertScan, limit int) ([]store.AlertSample, error) {
	if err := q.Validate(); err != nil {
		return nil, store.ErrConflict
	}
	sql, args, err := s.alertDialect().SampleStatement(q, limit)
	if err != nil {
		return nil, err
	}
	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []store.AlertSample{}
	for rows.Next() {
		var a store.AlertSample
		var status int32
		if err := rows.Scan(&a.At, &a.RequestID, &a.TraceID, &a.SpanID, &a.Team, &a.Name, &a.Model, &a.Provider, &status, &a.ErrorCode, &a.DurationMS); err != nil {
			return nil, err
		}
		a.At, a.Status = a.At.UTC(), int(status)
		out = append(out, a)
	}
	return out, rows.Err()
}
