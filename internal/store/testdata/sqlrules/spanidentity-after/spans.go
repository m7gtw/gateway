// Package spans is parsed, never compiled. It holds, verbatim, the
// statements the span identity fix wrote in place of those in
// ../spanidentity-before: the repeat check names the team, and both page
// cursors continue by trace and team. The store architecture rules must
// report none of them.
package spans

import (
	"context"
	"fmt"
)

func migrateSpanStore(ctx context.Context, tx Tx) error {
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_spans(
 copy_id BIGINT NOT NULL,
 team_id TEXT NOT NULL CHECK(char_length(team_id)<=256),
 trace_id TEXT NOT NULL CHECK(char_length(trace_id)=32),
 span_id TEXT NOT NULL CHECK(char_length(span_id)=16),
 started_at TIMESTAMPTZ NOT NULL)`)
	return err
}

func (k SpanSink) ensureSpanTable(ctx context.Context) error {
	return k.s.conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+k.qualified()+` (
  team_id LowCardinality(String),
  trace_id String,
  span_id String,
  started_at DateTime64(6, 'UTC')
) ENGINE = ReplacingMergeTree ORDER BY (team_id, trace_id, span_id)`)
}

const SpanTable = "gateway_spans_v1"

const chMicros = `fromUnixTimestamp64Micro(?, 'UTC')`

func (k SpanSink) qualified() string { return "`" + k.s.database + "`.`" + SpanTable + "`" }

func (k SpanSink) querySpans(ctx context.Context, query string, args ...any) ([]SpanRow, error) {
	rows, err := k.s.conn.Query(ctx, query, args...)
	return scan(rows), err
}

func withoutStoredSpans(ctx context.Context, tx Tx, rows []SpanRow) ([]SpanRow, error) {
	teams, traces, spans, starts := make([]string, len(rows)), make([]string, len(rows)), make([]string, len(rows)), make([]time.Time, len(rows))
	q, err := tx.Query(ctx, `SELECT g.team_id,g.trace_id,g.span_id,g.started_at FROM gateway_spans g
 JOIN unnest($1::text[],$2::text[],$3::timestamptz[],$4::text[]) AS k(t,sp,st,tm) ON g.trace_id=k.t AND g.span_id=k.sp AND g.started_at=k.st AND g.team_id=k.tm`, traces, spans, starts, teams)
	return keep(q), err
}

func (s *Store) listSpans(ctx context.Context, q TraceQuery) ([]SpanRow, error) {
	where, args := `team_id = ANY($1::text[])`, []any{q.Teams}
	if q.After != nil {
		args = append(args, q.After.At, q.After.ID, q.After.Trace, q.After.Team)
		where += fmt.Sprintf(" AND (started_at,span_id,trace_id,team_id) < ($%d::timestamptz,$%d,$%d,$%d)", len(args)-3, len(args)-2, len(args)-1, len(args))
	}
	columns := spanListColumns
	rows, err := s.pool.Query(ctx, `SELECT `+columns+` FROM gateway_spans WHERE `+where+fmt.Sprintf(` ORDER BY started_at DESC,span_id DESC,trace_id DESC,team_id DESC LIMIT %d`, ExplorerLimit(q.Limit)), args...)
	return scan(rows), err
}

func (k SpanSink) ListSpans(ctx context.Context, q TraceQuery) ([]SpanRow, error) {
	args := []any{q.Teams}
	where := `has(?, team_id)`
	if c := q.After; c != nil {
		where += ` AND (started_at < ` + chMicros + ` OR (started_at = ` + chMicros + ` AND (span_id < ? OR (span_id = ? AND (trace_id < ? OR (trace_id = ? AND toString(team_id) < ?))))))`
		args = append(args, c.At.UnixMicro(), c.At.UnixMicro(), c.ID, c.ID, c.Trace, c.Trace, c.Team)
	}
	columns := spanListColumns
	return k.querySpans(ctx, `SELECT `+columns+` FROM `+k.qualified()+` WHERE `+where+` ORDER BY started_at DESC, span_id DESC, trace_id DESC, team_id DESC LIMIT ?`, args...)
}
