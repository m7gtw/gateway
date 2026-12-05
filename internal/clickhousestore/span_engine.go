package clickhousestore

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/m7gtw/gateway/internal/store"
)

// The analytics store span engine (spans.engine analytics_store):
// the span writer inserts each batch straight into gateway_spans_v1 (the
// copy's table, with copy_id 0) and its trace summary rows into
// gateway_trace_summaries_v1, and every span read answers from here. A
// summary row is what one batch added to one trace; a read folds a trace's
// rows (store.FoldTraceSummary) with the database's upsert rules, and the
// per-trace bound reads their sum. Sorted by trace, so both are primary key
// lookups. Retention is the tables' TTL (spans.retention_days).

// listChunk bounds the identifiers one statement names: the driver writes
// bound lists into the query text, and ClickHouse refuses a query over
// max_query_size (256 KiB); 2,000 32-character identifiers are about 72 KB.
const listChunk = 2000

// rebuildSettle is how far back a summary rebuild stops: past the span
// writer's 5 s batch timeout.
const rebuildSettle = 10 * time.Second

// TraceSummaryTable holds the summary rows of the analytics store engine.
const TraceSummaryTable = "gateway_trace_summaries_v1"

// RetainedSpanTable keeps the spans of annotated traces past the TTL, as
// the database engine's gateway_spans_retained (spans.retained_max_traces).
// v2 sorts by team first: application spans carry IDs the
// application chose, so two teams may hold the same trace and span ID, and
// the replacing merge must never fold one team's span into another's. The
// rows of v1 are copied once into v2 when v2 is created.
const RetainedSpanTable = "gateway_spans_retained_v2"

// retainedV1 is the table v2 replaced.
const retainedV1 = "gateway_spans_retained_v1"

func (k SpanSink) summaries() string { return "`" + k.s.database + "`.`" + TraceSummaryTable + "`" }
func (k SpanSink) retained() string  { return "`" + k.s.database + "`.`" + RetainedSpanTable + "`" }

// EnsureEngineSchema creates the span and summary tables for the analytics
// store engine and moves their TTL to retentionDays when it differs (only
// then is ALTER TTL needed).
func (k SpanSink) EnsureEngineSchema(ctx context.Context, retentionDays int) error {
	if retentionDays <= 0 {
		retentionDays = 14
	}
	if err := k.ensureSpanTable(ctx, retentionDays); err != nil {
		return err
	}
	err := k.s.conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+k.summaries()+` (
 team_id LowCardinality(String),
 organization_id LowCardinality(String),
 trace_id String,
 first_at DateTime64(6, 'UTC'),
 last_at DateTime64(6, 'UTC'),
 root_span_id String,
 root_request_id String,
 root_name String,
 root_origin LowCardinality(String),
 spans UInt32,
 requests UInt32,
 llm_calls UInt32,
 tool_calls UInt32,
 errors UInt32,
 fell_back Bool,
 cache_hits UInt32,
 guardrail_flags UInt32,
 dropped_spans UInt32,
 cost_state LowCardinality(String),
 cost_usd Nullable(String),
 input_tokens Nullable(Int64),
 output_tokens Nullable(Int64),
 models Array(LowCardinality(String)),
 session_id String,
 end_user String,
 origin LowCardinality(String),
 parent_session_id String,
 agent String,
 written_at DateTime64(6, 'UTC'),
 end_user_erased UInt8 DEFAULT 0
) ENGINE = MergeTree PARTITION BY toYYYYMMDD(first_at) ORDER BY (trace_id, team_id)
TTL toDateTime(last_at) + INTERVAL `+fmt.Sprint(retentionDays)+` DAY`)
	if err != nil {
		return err
	}
	// The retained table has the span table's columns, no TTL, and one row
	// per span however often a trace is retained again.
	var hadV2 uint8
	if err = k.s.conn.QueryRow(ctx, `SELECT count() > 0 FROM system.tables WHERE database = ? AND name = ?`, k.s.database, RetainedSpanTable).Scan(&hadV2); err != nil {
		return err
	}
	if err = k.s.conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+k.retained()+` AS `+k.qualified()+` ENGINE = ReplacingMergeTree ORDER BY (team_id, trace_id, span_id)`); err != nil {
		return err
	}
	if hadV2 == 0 {
		var hadV1 uint8
		if err = k.s.conn.QueryRow(ctx, `SELECT count() > 0 FROM system.tables WHERE database = ? AND name = ?`, k.s.database, retainedV1).Scan(&hadV1); err != nil {
			return err
		}
		if hadV1 == 1 {
			if err = k.s.conn.Exec(ctx, `INSERT INTO `+k.retained()+` (`+spanInsertColumns+`) SELECT `+spanInsertColumns+` FROM `+"`"+k.s.database+"`.`"+retainedV1+"`"); err != nil {
				return err
			}
		}
	}
	// A summary table created before a summary row named its organization:
	// the column is added empty, so its rows record
	// none and stay with their team until a summary rebuild writes them
	// again from the spans.
	if err = k.s.conn.Exec(ctx, `ALTER TABLE `+k.summaries()+` ADD COLUMN IF NOT EXISTS organization_id LowCardinality(String) AFTER team_id`); err != nil {
		return err
	}
	// A summary row an erasure rewrote, so the session of an
	// erased end user keeps no end user (rows written before read as 0).
	if err = k.s.conn.Exec(ctx, `ALTER TABLE `+k.summaries()+` ADD COLUMN IF NOT EXISTS end_user_erased UInt8 DEFAULT 0`); err != nil {
		return err
	}
	return k.moveTTL(ctx, TraceSummaryTable, "last_at", retentionDays)
}

// moveTTL sets a table's TTL to days unless it already is.
func (k SpanSink) moveTTL(ctx context.Context, table, column string, days int) error {
	ttl := "toDateTime(" + column + ") + toIntervalDay(" + fmt.Sprint(days) + ")"
	var current string
	if err := k.s.conn.QueryRow(ctx, `SELECT create_table_query FROM system.tables WHERE database = ? AND name = ?`, k.s.database, table).Scan(&current); err != nil {
		return err
	}
	if strings.Contains(current, "TTL "+ttl) {
		return nil
	}
	return k.s.conn.Exec(ctx, "ALTER TABLE `"+k.s.database+"`.`"+table+"` MODIFY TTL toDateTime("+column+") + INTERVAL "+fmt.Sprint(days)+" DAY")
}

// StoredTraceSpans is the number of spans the analytics store holds for
// each of the batch's traces (the per-trace bound), from the summary rows.
func (k SpanSink) StoredTraceSpans(ctx context.Context, traces []string) (map[[2]string]int, error) {
	out := map[[2]string]int{}
	if len(traces) == 0 {
		return out, nil
	}
	for chunk := range slices.Chunk(traces, listChunk) {
		rows, err := k.s.conn.Query(ctx, `SELECT team_id, trace_id, sum(spans) FROM `+k.summaries()+` WHERE trace_id IN (SELECT arrayJoin(?)) GROUP BY team_id, trace_id`, chunk)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var team, trace string
			var n uint64
			if err := rows.Scan(&team, &trace, &n); err != nil {
				rows.Close()
				return nil, err
			}
			out[[2]string{team, trace}] = int(min(n, 1<<31)) // #nosec G115 -- bounded above
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// WriteBatch inserts a batch's spans, then its summary rows. The spans go
// first: a failed summary insert leaves spans a rebuild can summarize, never
// a summary without its spans.
func (k SpanSink) WriteBatch(ctx context.Context, spans []store.SpanRow, deltas []store.TraceSummaryDelta, writtenAt time.Time) error {
	if len(spans) > 0 {
		rows := make([]store.SpanCopyRow, len(spans))
		for i := range spans {
			rows[i] = store.SpanCopyRow{SpanRow: spans[i]}
			rows[i].WrittenAt = writtenAt
		}
		if err := k.Insert(ctx, rows); err != nil {
			return err
		}
	}
	// The spans are in: one more try keeps a passing failure from leaving
	// them without their summary (the batch is still counted failed when
	// both tries fail; a summary rebuild restores the rows).
	if err := k.insertSummaries(ctx, deltas, writtenAt); err == nil || ctx.Err() != nil {
		return err
	}
	return k.insertSummaries(ctx, deltas, writtenAt)
}

func (k SpanSink) insertSummaries(ctx context.Context, deltas []store.TraceSummaryDelta, writtenAt time.Time) error {
	if len(deltas) == 0 {
		return nil
	}
	batch, err := k.s.conn.PrepareBatch(ctx, `INSERT INTO `+k.summaries()+` (team_id,organization_id,trace_id,first_at,last_at,root_span_id,root_request_id,root_name,root_origin,spans,requests,llm_calls,tool_calls,errors,fell_back,cache_hits,guardrail_flags,dropped_spans,cost_state,cost_usd,input_tokens,output_tokens,models,session_id,end_user,origin,parent_session_id,agent,written_at,end_user_erased)`)
	if err != nil {
		return err
	}
	defer batch.Abort()
	u32 := func(v int) uint32 { return uint32(max(0, min(v, 1<<31))) } // #nosec G115 -- clamped
	for _, d := range deltas {
		models := d.Models
		if models == nil {
			models = []string{}
		}
		at := d.WrittenAt
		if at.IsZero() {
			at = writtenAt
		}
		if err := batch.Append(d.TeamID, d.OrganizationID, d.TraceID, d.FirstAt.UTC(), d.LastAt.UTC(), d.RootSpanID, d.RootRequestID, d.RootName, d.RootOrigin, u32(d.Spans), u32(d.Requests), u32(d.LLMCalls), u32(d.ToolCalls), u32(d.Errors), d.FellBack,
			u32(d.CacheHits), u32(d.GuardrailFlags), u32(d.DroppedSpans), d.CostState, d.CostUSD, d.InputTokens, d.OutputTokens, models, d.SessionID, d.EndUser, d.Origin, d.ParentSessionID, d.Agent, at.UTC(), erasedFlag(d.EndUserErased)); err != nil {
			return err
		}
	}
	return batch.Send()
}

func erasedFlag(v bool) uint8 {
	if v {
		return 1
	}
	return 0
}

// TraceSummary folds one team's summary rows of a trace.
func (k SpanSink) TraceSummary(ctx context.Context, team, traceID string) (store.TraceSummary, bool, error) {
	byTeam, err := k.summaryRows(ctx, traceID, []string{team})
	if err != nil {
		return store.TraceSummary{}, false, err
	}
	sum, ok := store.FoldTraceSummary(byTeam[team])
	return sum, ok, nil
}

// summaryRows reads a trace's summary rows in the authorized teams (nil:
// unscoped), by team.
func (k SpanSink) summaryRows(ctx context.Context, traceID string, teams []string) (map[string][]store.TraceSummaryDelta, error) {
	out := map[string][]store.TraceSummaryDelta{}
	if teams != nil && len(teams) == 0 {
		return out, nil
	}
	args := []any{traceID}
	q := teamScope(teams, k.orgs, &args)
	rows, err := k.s.conn.Query(ctx, `SELECT team_id,first_at,last_at,root_span_id,root_request_id,root_name,root_origin,spans,requests,llm_calls,tool_calls,errors,fell_back,cache_hits,guardrail_flags,dropped_spans,cost_state,cost_usd,input_tokens,output_tokens,models,session_id,end_user,origin,written_at
 FROM `+k.summaries()+` WHERE trace_id = ?`+q+` ORDER BY written_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		d := store.TraceSummaryDelta{TraceID: traceID}
		var spans, requests, llm, tools, errs, hits, flags, dropped uint32
		if err := rows.Scan(&d.TeamID, &d.FirstAt, &d.LastAt, &d.RootSpanID, &d.RootRequestID, &d.RootName, &d.RootOrigin, &spans, &requests, &llm, &tools, &errs, &d.FellBack, &hits, &flags, &dropped, &d.CostState, &d.CostUSD, &d.InputTokens, &d.OutputTokens, &d.Models, &d.SessionID, &d.EndUser, &d.Origin, &d.WrittenAt); err != nil {
			return nil, err
		}
		d.Spans, d.Requests, d.LLMCalls, d.ToolCalls, d.Errors, d.CacheHits, d.GuardrailFlags, d.DroppedSpans = int(spans), int(requests), int(llm), int(tools), int(errs), int(hits), int(flags), int(dropped)
		out[d.TeamID] = append(out[d.TeamID], d)
	}
	return out, rows.Err()
}

// TraceOfRequest finds the trace of a request ID among the authorized
// teams' request spans (the latest one of a reused request ID); found is
// false when there is none.
func (k SpanSink) TraceOfRequest(ctx context.Context, requestID string, teams []string) (traceID, spanID string, found bool, err error) {
	if teams != nil && len(teams) == 0 {
		return "", "", false, nil
	}
	// The live spans and the retained copy of annotated traces, whose live
	// rows the TTL may already have removed.
	// The scope is bound once per table of the union.
	args := []any{requestID}
	scope := teamScope(teams, k.orgs, &args)
	args = append(args, requestID)
	teamScope(teams, k.orgs, &args)
	rows, err := k.s.conn.Query(ctx, `SELECT trace_id, span_id FROM (
 SELECT trace_id, span_id, started_at FROM `+k.qualified()+` WHERE request_id = ? AND kind = 'request'`+scope+`
 UNION ALL SELECT trace_id, span_id, started_at FROM `+k.retained()+` WHERE request_id = ? AND kind = 'request'`+scope+`) ORDER BY started_at DESC LIMIT 1`, args...)
	if err != nil {
		return "", "", false, err
	}
	defer rows.Close()
	if rows.Next() {
		if err := rows.Scan(&traceID, &spanID); err != nil {
			return "", "", false, err
		}
		return traceID, spanID, true, nil
	}
	return "", "", false, rows.Err()
}

// ReadEngineSpan returns one span of a trace in the authorized teams.
func (k SpanSink) ReadEngineSpan(ctx context.Context, traceID, spanID string, teams []string) (store.SpanRow, bool, error) {
	if teams != nil && len(teams) == 0 {
		return store.SpanRow{}, false, nil
	}
	args := []any{traceID, spanID}
	scope := teamScope(teams, k.orgs, &args)
	args = append(args, traceID, spanID)
	teamScope(teams, k.orgs, &args)
	got, err := k.querySpans(ctx, `SELECT `+spanReadColumns+` FROM (
 SELECT `+spanReadColumns+`, 0 AS from_retained FROM `+k.qualified()+` WHERE trace_id = ? AND span_id = ?`+scope+`
 UNION ALL SELECT `+spanReadColumns+`, 1 AS from_retained FROM `+k.retained()+` WHERE trace_id = ? AND span_id = ?`+scope+`) ORDER BY from_retained, written_at DESC LIMIT 1`, args...)
	if err != nil || len(got) == 0 {
		return store.SpanRow{}, false, err
	}
	return got[0], true, nil
}

// EngineState is the storage side of the span store status for the
// analytics store engine.
type EngineState struct {
	EstimatedSpans  int64
	EstimatedTraces int64
	RetainedTraces  int64
	Sessions        int64
	OldestDay       *time.Time
	NewestDay       *time.Time
	LastWrittenAt   *time.Time
	Partitions      []store.SpanPartition
}

// State reads the span table's rows per daily partition, and estimates of
// traces and sessions from the summary rows. It reads the tables
// themselves, not system.parts, which the shipped user may not read.
func (k SpanSink) State(ctx context.Context) (EngineState, error) {
	var out EngineState
	rows, err := k.s.conn.Query(ctx, `SELECT _partition_id, count() FROM `+k.qualified()+` GROUP BY _partition_id ORDER BY _partition_id`)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var part string
		var n uint64
		if err := rows.Scan(&part, &n); err != nil {
			rows.Close()
			return out, err
		}
		day, perr := time.Parse("20060102", part)
		if perr != nil {
			continue
		}
		out.Partitions = append(out.Partitions, store.SpanPartition{Name: SpanTable + "/" + part, Day: day, EstimateRows: int64(min(n, 1<<62))}) // #nosec G115 -- bounded
		out.EstimatedSpans += int64(min(n, 1<<62))                                                                                               // #nosec G115 -- bounded
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
	if n := len(out.Partitions); n > 0 {
		o, nw := out.Partitions[0].Day, out.Partitions[n-1].Day
		out.OldestDay, out.NewestDay = &o, &nw
	}
	var traces, sessions uint64
	var last time.Time
	if err := k.s.conn.QueryRow(ctx, `SELECT uniq(team_id, trace_id), uniqIf((team_id, session_id), session_id != ''), max(written_at) FROM `+k.summaries()).Scan(&traces, &sessions, &last); err != nil {
		return out, err
	}
	out.EstimatedTraces, out.Sessions = int64(min(traces, 1<<62)), int64(min(sessions, 1<<62)) // #nosec G115 -- bounded
	var retained uint64
	if err := k.s.conn.QueryRow(ctx, `SELECT uniqExact(trace_id) FROM `+k.retained()).Scan(&retained); err != nil {
		return out, err
	}
	out.RetainedTraces = int64(min(retained, 1<<62)) // #nosec G115 -- bounded
	if !last.IsZero() && last.Year() > 1970 {
		out.LastWrittenAt = &last
	}
	return out, nil
}

// ReadEngineTrace is a trace as the analytics store engine holds it: the
// spans of the authorized teams (nil: unscoped, empty: nothing), oldest
// first, at most limit, and the folded summary when one team owns them all
// (a W3C trace may cross teams; another team's step is never counted).
func (k SpanSink) ReadEngineTrace(ctx context.Context, traceID string, teams []string, limit int) (store.TraceRead, error) {
	out := store.TraceRead{TraceID: traceID, Spans: []store.SpanRow{}}
	if teams != nil && len(teams) == 0 {
		return out, nil
	}
	// The summary rows (in the reader's teams) are read alongside the spans:
	// two round trips in the time of one.
	type summaries struct {
		byTeam map[string][]store.TraceSummaryDelta
		err    error
	}
	sumc := make(chan summaries, 1)
	go func() {
		m, err := k.summaryRows(ctx, traceID, teams)
		sumc <- summaries{m, err}
	}()
	// The live spans and the retained copy, oldest first; each span once,
	// the live row first, then the newest write. No FINAL and no LIMIT BY:
	// the engine writes a span once, and an erasure writes its blank row with
	// a newer written_at before deleting the old one, so the rare duplicate
	// sits next to its twin in this order and is skipped here (measured at a
	// million spans: 4-5 ms, against 17 with FINAL and 9 with LIMIT 1 BY).
	args := []any{traceID}
	scope := teamScope(teams, k.orgs, &args)
	args = append(args, traceID)
	teamScope(teams, k.orgs, &args)
	args = append(args, 2*(limit+1))
	all, fromRetainedAll, err := k.querySpansFlagged(ctx, true, `SELECT `+spanReadColumns+`, from_retained FROM (
 SELECT `+spanReadColumns+`, 0 AS from_retained FROM `+k.qualified()+` WHERE trace_id = ?`+scope+`
 UNION ALL SELECT `+spanReadColumns+`, 1 AS from_retained FROM `+k.retained()+` WHERE trace_id = ?`+scope+`)
 ORDER BY started_at, span_id, from_retained, written_at DESC LIMIT ?`, args...)
	var rows []store.SpanRow
	var fromRetained []bool
	for i, r := range all {
		if n := len(rows); n > 0 && rows[n-1].SpanID == r.SpanID && rows[n-1].StartedAt.Equal(r.StartedAt) {
			continue
		}
		rows, fromRetained = append(rows, r), append(fromRetained, fromRetainedAll[i])
	}
	if len(rows) > limit+1 {
		rows, fromRetained = rows[:limit+1], fromRetained[:limit+1]
	}
	got := <-sumc
	if err == nil {
		err = got.err
	}
	if err != nil || len(rows) == 0 {
		return out, err
	}
	if len(rows) > limit {
		rows, out.Truncated = rows[:limit], true
	}
	out.Spans = rows
	// As in the database: retained when a returned span came from the
	// retained copy because its live row is gone.
	for _, r := range fromRetained[:len(rows)] {
		out.Retained = out.Retained || r
	}
	team, one := rows[0].TeamID, true
	for _, r := range rows {
		if r.TeamID != team {
			one = false
			break
		}
	}
	if one {
		sum, ok := store.FoldTraceSummary(got.byTeam[team])
		if !ok && !out.Truncated {
			// A retained trace outlives its summary rows' TTL: its summary
			// is folded from its spans, as a rebuild would.
			sum, ok = store.FoldTraceSummary(store.RebuildTraceDeltas(append([]store.SpanRow(nil), rows...)))
		}
		if ok {
			out.Summary = &sum
		}
	}
	return out, nil
}

// RetainTraces copies every span of the traces of the given annotated
// requests into the retained table, at most retainedMax traces held in all
// (the oldest retained stay). full reports annotated traces left out.
//
// An entry with a TraceID and no RequestID is a trace waiting in a review
// queue that the request log does not hold (uploaded spans): it
// is retained when the team has spans of it in [from, to).
func (k SpanSink) RetainTraces(ctx context.Context, requests []store.AnnotatedRequest, retainedMax int, from, to time.Time) (traces int, full bool, err error) {
	if len(requests) == 0 || retainedMax <= 0 {
		return 0, len(requests) > 0 && retainedMax <= 0, nil
	}
	ids := make([]string, 0, len(requests))
	want := map[[2]string]bool{}
	var queued []string
	wantTrace := map[[2]string]bool{}
	for _, a := range requests {
		if a.RequestID == "" {
			if a.TraceID != "" {
				queued = append(queued, a.TraceID)
				wantTrace[[2]string{a.TeamID, a.TraceID}] = true
			}
			continue
		}
		ids = append(ids, a.RequestID)
		want[[2]string{a.TeamID, a.RequestID}] = true
	}
	// Candidates are (team, trace) pairs, "team/trace": a trace ID two
	// teams share is retained for the team that annotated it alone.
	var candidates []string
	seen := map[string]bool{}
	for chunk := range slices.Chunk(ids, listChunk) {
		rows, err := k.s.conn.Query(ctx, `SELECT DISTINCT team_id, request_id, trace_id FROM `+k.qualified()+` WHERE request_id IN (SELECT arrayJoin(?)) AND kind = 'request'`, chunk)
		if err != nil {
			return 0, false, err
		}
		for rows.Next() {
			var team, request, trace string
			if err := rows.Scan(&team, &request, &trace); err != nil {
				rows.Close()
				return 0, false, err
			}
			if pair := team + "/" + trace; want[[2]string{team, request}] && !seen[pair] {
				seen[pair] = true
				candidates = append(candidates, pair)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, false, err
		}
	}
	for chunk := range slices.Chunk(queued, listChunk) {
		rows, err := k.s.conn.Query(ctx, `SELECT DISTINCT team_id, trace_id FROM `+k.qualified()+` WHERE trace_id IN (SELECT arrayJoin(?)) AND started_at >= ? AND started_at < ?`, chunk, from.UTC(), to.UTC())
		if err != nil {
			return 0, false, err
		}
		for rows.Next() {
			var team, trace string
			if err := rows.Scan(&team, &trace); err != nil {
				rows.Close()
				return 0, false, err
			}
			if pair := team + "/" + trace; wantTrace[[2]string{team, trace}] && !seen[pair] {
				seen[pair] = true
				candidates = append(candidates, pair)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, false, err
		}
	}
	if len(candidates) == 0 {
		return 0, false, nil
	}
	var held uint64
	if err := k.s.conn.QueryRow(ctx, `SELECT uniqExact(team_id, trace_id) FROM `+k.retained()).Scan(&held); err != nil {
		return 0, false, err
	}
	already := map[string]bool{}
	for chunk := range slices.Chunk(candidates, listChunk) {
		present, err := k.s.conn.Query(ctx, `SELECT DISTINCT concat(toString(team_id), '/', trace_id) FROM `+k.retained()+` WHERE concat(toString(team_id), '/', trace_id) IN (SELECT arrayJoin(?))`, chunk)
		if err != nil {
			return 0, false, err
		}
		for present.Next() {
			var trace string
			if err := present.Scan(&trace); err != nil {
				present.Close()
				return 0, false, err
			}
			already[trace] = true
		}
		present.Close()
		if err := present.Err(); err != nil {
			return 0, false, err
		}
	}
	var fresh []string
	for _, tr := range candidates {
		if !already[tr] {
			fresh = append(fresh, tr)
		}
	}
	room := retainedMax - int(min(held, 1<<31)) // #nosec G115 -- bounded
	if room < len(fresh) {
		full = true
		fresh = fresh[:max(room, 0)]
	}
	if len(fresh) == 0 {
		return 0, full, nil
	}
	for chunk := range slices.Chunk(fresh, listChunk) {
		if err := k.s.conn.Exec(ctx, `INSERT INTO `+k.retained()+` (`+spanInsertColumns+`) SELECT `+spanInsertColumns+` FROM `+k.qualified()+` FINAL WHERE concat(toString(team_id), '/', trace_id) IN (SELECT arrayJoin(?))`, chunk); err != nil {
			return traces, full, err
		}
		traces += len(chunk)
	}
	return traces, full, nil
}

// EraseEngine removes an erased end user's (or customer member's) label
// from the analytics store engine's spans, retained spans and summary rows
// of a team: lightweight deletes. A span is inserted again with
// the label blank, then its labelled row is deleted (the span tables keep
// the newest row of a span, so a failure between the two never shows the
// label). Summary rows are read, deleted and inserted again blank (adding
// rows first would count a trace twice if the delete failed); a failure
// after the delete loses the rows, which a summary rebuild restores.
func (k SpanSink) EraseEngine(ctx context.Context, team, kind, subject string) error {
	match, column := "end_user = ?", "end_user"
	if kind == "customer_member" {
		match, column = "concat(customer_org, '/', customer_member) = ?", "customer_member"
	}
	// The insert's columns with the erased one blank and a newer
	// written_at (a read keeps the newest row of a span), by position: an
	// alias named like the column would also replace it in the WHERE clause.
	blanked := strings.Trim(strings.Replace(","+spanInsertColumns+",", ","+column+",", ",'',", 1), ",")
	blanked = strings.TrimSuffix(blanked, ",written_at") + ",now64(6)"
	del := clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"lightweight_deletes_sync": 2}))
	for _, table := range []string{k.qualified(), k.retained()} {
		if err := k.s.conn.Exec(ctx, `INSERT INTO `+table+` (`+spanInsertColumns+`) SELECT `+blanked+` FROM `+table+` FINAL WHERE team_id = ? AND `+match, team, subject); err != nil {
			return err
		}
		if err := k.s.conn.Exec(del, `DELETE FROM `+table+` WHERE team_id = ? AND `+match, team, subject); err != nil {
			return err
		}
	}
	if kind == "customer_member" {
		return nil
	}
	held, err := k.s.conn.Query(ctx, `SELECT team_id,organization_id,trace_id,first_at,last_at,root_span_id,root_request_id,root_name,root_origin,spans,requests,llm_calls,tool_calls,errors,fell_back,cache_hits,guardrail_flags,dropped_spans,cost_state,cost_usd,input_tokens,output_tokens,models,session_id,origin,parent_session_id,agent,written_at FROM `+k.summaries()+` WHERE team_id = ? AND end_user = ?`, team, subject)
	if err != nil {
		return err
	}
	var deltas []store.TraceSummaryDelta
	for held.Next() {
		var d store.TraceSummaryDelta
		var spans, requests, llm, tools, errs, hits, flags, dropped uint32
		if err := held.Scan(&d.TeamID, &d.OrganizationID, &d.TraceID, &d.FirstAt, &d.LastAt, &d.RootSpanID, &d.RootRequestID, &d.RootName, &d.RootOrigin, &spans, &requests, &llm, &tools, &errs, &d.FellBack, &hits, &flags, &dropped, &d.CostState, &d.CostUSD, &d.InputTokens, &d.OutputTokens, &d.Models, &d.SessionID, &d.Origin, &d.ParentSessionID, &d.Agent, &d.WrittenAt); err != nil {
			held.Close()
			return err
		}
		d.Spans, d.Requests, d.LLMCalls, d.ToolCalls, d.Errors, d.CacheHits, d.GuardrailFlags, d.DroppedSpans = int(spans), int(requests), int(llm), int(tools), int(errs), int(hits), int(flags), int(dropped)
		d.EndUserErased = true
		deltas = append(deltas, d)
	}
	held.Close()
	if err := held.Err(); err != nil || len(deltas) == 0 {
		return err
	}
	if err := k.s.conn.Exec(del, `DELETE FROM `+k.summaries()+` WHERE team_id = ? AND end_user = ?`, team, subject); err != nil {
		return err
	}
	return k.insertSummaries(ctx, deltas, time.Now().UTC())
}

// RebuildSummaries recomputes the summary rows of every trace with a span
// started in [from, to) from its stored spans (every team's), replacing the
// old rows: one folded row per team and trace. Traces go in chunks, so a
// month of traces is never held at once. The writer may be writing the same
// traces: the rebuild covers only spans and summary rows written before a
// settled instant (the writer finishes a batch within its 5 s timeout, and
// a batch's spans and summary rows share one written_at), so a batch either
// lies wholly before it and is rebuilt, or wholly after and is kept.
func (k SpanSink) RebuildSummaries(ctx context.Context, from, to time.Time) (traces, sessions int64, err error) {
	settled := time.Now().UTC().Add(-rebuildSettle)
	rows, err := k.s.conn.Query(ctx, `SELECT DISTINCT trace_id FROM `+k.qualified()+` WHERE started_at >= ? AND started_at < ?`, from.UTC(), to.UTC())
	if err != nil {
		return 0, 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	seen := map[[2]string]bool{}
	del := clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"lightweight_deletes_sync": 2}))
	for chunk := range slices.Chunk(ids, 1000) {
		spans, err := k.querySpans(ctx, `SELECT `+spanReadColumns+` FROM `+k.qualified()+` FINAL WHERE trace_id IN (SELECT arrayJoin(?)) AND written_at < ? ORDER BY team_id, trace_id, started_at`, chunk, settled)
		if err != nil {
			return traces, sessions, err
		}
		deltas := store.RebuildTraceDeltas(spans)
		if err := k.s.conn.Exec(del, `DELETE FROM `+k.summaries()+` WHERE trace_id IN (SELECT arrayJoin(?)) AND written_at < ?`, chunk, settled); err != nil {
			return traces, sessions, err
		}
		// Before every kept row, so a later batch folds after it.
		at := settled.Add(-time.Microsecond)
		for i := range deltas {
			deltas[i].WrittenAt = at
			if deltas[i].SessionID != "" && !seen[[2]string{deltas[i].TeamID, deltas[i].SessionID}] {
				seen[[2]string{deltas[i].TeamID, deltas[i].SessionID}] = true
				sessions++
			}
		}
		if err := k.insertSummaries(ctx, deltas, at); err != nil {
			return traces, sessions, err
		}
		traces += int64(len(deltas))
	}
	return traces, sessions, nil
}

// ServedCandidates reads the application and request spans of the pairs'
// traces, as stored, for store.NewlyServedAppSpans.
func (k SpanSink) ServedCandidates(ctx context.Context, pairs [][2]string) ([]store.SpanRow, error) {
	want := make(map[[2]string]bool, len(pairs))
	traces, teams := make([]string, 0, len(pairs)), []string{}
	for _, p := range pairs {
		if !want[p] {
			traces = append(traces, p[1])
			if !slices.Contains(teams, p[0]) {
				teams = append(teams, p[0])
			}
		}
		want[p] = true
	}
	var out []store.SpanRow
	for chunk := range slices.Chunk(traces, listChunk) {
		rows, err := k.querySpans(ctx, `SELECT `+spanReadColumns+` FROM `+k.qualified()+` FINAL WHERE team_id IN (SELECT arrayJoin(?)) AND trace_id IN (SELECT arrayJoin(?)) AND kind IN ('app','request')`, teams, chunk)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if want[[2]string{r.TeamID, r.TraceID}] {
				out = append(out, r)
			}
		}
	}
	return out, nil
}

// WithoutStoredSpans drops the rows of a batch already stored (read through
// FINAL) or repeated within the batch, so a batch written twice (an OTLP
// client's retry) adds nothing to the trace summaries the second time.
// A stored span is its team's: another team that sends the same
// trace and span IDs (they are the sender's to choose) keeps its own span,
// as the table's key keeps a row for each.
func (k SpanSink) WithoutStoredSpans(ctx context.Context, rows []store.SpanRow) ([]store.SpanRow, error) {
	key := func(team, trace, span string) string { return team + "\x00" + trace + "/" + span }
	traces := []string{}
	seenTrace := map[string]bool{}
	for _, r := range rows {
		if !seenTrace[r.TraceID] {
			seenTrace[r.TraceID] = true
			traces = append(traces, r.TraceID)
		}
	}
	stored := map[string]bool{}
	for chunk := range slices.Chunk(traces, listChunk) {
		got, err := k.querySpans(ctx, `SELECT `+spanReadColumns+` FROM `+k.qualified()+` FINAL WHERE trace_id IN (SELECT arrayJoin(?))`, chunk)
		if err != nil {
			return nil, err
		}
		for _, r := range got {
			stored[key(r.TeamID, r.TraceID, r.SpanID)] = true
		}
	}
	kept := rows[:0:0]
	for _, r := range rows {
		k := key(r.TeamID, r.TraceID, r.SpanID)
		if stored[k] {
			continue
		}
		stored[k] = true
		kept = append(kept, r)
	}
	return kept, nil
}

// SummedTrace reads a trace's summed counters from the summary table, as
// the readers sum them (a test hook for the repeat check).
func (k SpanSink) SummedTrace(ctx context.Context, traceID string) (rows, requests uint64, inputTokens int64, err error) {
	err = k.s.conn.QueryRow(ctx, `SELECT count(), sum(requests), sum(ifNull(input_tokens,0)) FROM `+k.summaries()+` WHERE trace_id = ?`, traceID).Scan(&rows, &requests, &inputTokens)
	return
}
