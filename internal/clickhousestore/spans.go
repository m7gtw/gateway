package clickhousestore

import (
	"context"
	"fmt"
	"slices"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/m7gtw/gateway/internal/store"
)

// SpanTable is the copied span table (analytics_store_spans). As
// for the usage events, a layout change takes a new name and a full copy.
const SpanTable = "gateway_spans_v1"

// SpanSink is the read store side of the span copy: the same pass as the
// usage events, keyed by the span's copy identifier.
type SpanSink struct {
	s *Store
	// orgs is the current organization of each of the reader's teams (In).
	orgs store.TeamOrganizations
}

// Spans returns the span sink of this store.
func (s *Store) Spans() SpanSink { return SpanSink{s: s} }

func (k SpanSink) qualified() string { return "`" + k.s.database + "`.`" + SpanTable + "`" }

// EnsureSchema creates the span table, or moves its TTL to the configured
// analytics_store.spans_retention_days: the copy may keep spans longer than
// the database (spans.retention_days). Sorted by team and time, the order
// every trace list and aggregate reads.
func (k SpanSink) EnsureSchema(ctx context.Context) error {
	days := k.s.settings.SpansRetentionDays
	if days <= 0 {
		days = 90
	}
	return k.ensureSpanTable(ctx, days)
}

// ensureSpanTable creates the span table, adds the columns an older build
// lacks and moves its TTL to days when it differs.
func (k SpanSink) ensureSpanTable(ctx context.Context, days int) error {
	err := k.s.conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+k.qualified()+` (
 copy_id Int64,
 team_id LowCardinality(String),
 organization_id LowCardinality(String),
 trace_id String,
 span_id String,
 parent_span_id String,
 trace_source LowCardinality(String),
 caller_trace_id String,
 caller_parent_span_id String,
 request_id String,
 attempt Nullable(Int16),
 kind LowCardinality(String),
 subkind LowCardinality(String),
 name String,
 origin LowCardinality(String),
 started_at DateTime64(6, 'UTC'),
 duration_us Int64,
 status LowCardinality(String),
 http_status Nullable(Int32),
 error_code LowCardinality(String),
 model LowCardinality(String),
 provider LowCardinality(String),
 provider_model LowCardinality(String),
 input_tokens Nullable(Int64),
 output_tokens Nullable(Int64),
 cache_read_tokens Nullable(Int64),
 cache_write_tokens Nullable(Int64),
 reasoning_tokens Nullable(Int64),
 cost_state LowCardinality(String),
 cost_usd Nullable(String),
 key_id LowCardinality(String),
 principal LowCardinality(String),
 session_id String,
 end_user String,
 customer_org String,
 customer_team String,
 customer_member String,
 tags Map(LowCardinality(String), String),
 attributes String,
 events String,
 links String,
 written_at DateTime64(6, 'UTC'),
 INDEX copy_minmax copy_id TYPE minmax GRANULARITY 1,
 INDEX trace_bf trace_id TYPE bloom_filter GRANULARITY 4,
 INDEX request_bf request_id TYPE bloom_filter GRANULARITY 4
) ENGINE = ReplacingMergeTree PARTITION BY toYYYYMMDD(started_at) ORDER BY (team_id, started_at, trace_id, span_id)
TTL toDateTime(started_at) + INTERVAL `+fmt.Sprint(days)+` DAY`)
	if err != nil {
		return err
	}
	if err := k.addMissingColumns(ctx); err != nil {
		return err
	}
	// The TTL moves only when the configured retention differs from the
	// table's, so an unchanged retention never needs the ALTER TTL grant.
	return k.moveTTL(ctx, SpanTable, "started_at", days)
}

// spanAddedColumns are the columns added to the span table, with
// their types and the column each follows: a table created by an earlier
// build gets them, and only a missing one needs ALTER ADD COLUMN.
var spanAddedColumns = []struct{ name, kind, after string }{
	{"organization_id", "LowCardinality(String)", "team_id"},
	{"caller_parent_span_id", "String", "caller_trace_id"},
	{"events", "String", "attributes"},
	{"links", "String", "events"},
}

func (k SpanSink) addMissingColumns(ctx context.Context) error {
	rows, err := k.s.conn.Query(ctx, `SELECT name FROM system.columns WHERE database = ? AND table = ?`, k.s.database, SpanTable)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		have[name] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range spanAddedColumns {
		if !have[c.name] {
			if err := k.s.conn.Exec(ctx, `ALTER TABLE `+k.qualified()+` ADD COLUMN IF NOT EXISTS `+c.name+` `+c.kind+` AFTER `+c.after); err != nil {
				return err
			}
		}
	}
	return nil
}

// Reset empties the span table of copied spans. Spans the analytics store
// engine wrote (copy_id 0: before the deployment moved back to
// spans.engine database) are not the copy's to remove: with any of them
// present only the copied rows are deleted.
func (k SpanSink) Reset(ctx context.Context) error {
	if err := k.EnsureSchema(ctx); err != nil {
		return err
	}
	var direct uint8
	if err := k.s.conn.QueryRow(ctx, `SELECT count() > 0 FROM `+k.qualified()+` WHERE copy_id = 0`).Scan(&direct); err != nil {
		return err
	}
	if direct == 0 {
		return k.s.conn.Exec(ctx, `TRUNCATE TABLE `+k.qualified())
	}
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"lightweight_deletes_sync": 2}))
	return k.s.conn.Exec(ctx, `DELETE FROM `+k.qualified()+` WHERE copy_id <> 0`)
}

// Present reports which copy identifiers the table holds.
func (k SpanSink) Present(ctx context.Context, ids []int64) (map[int64]bool, error) {
	out := map[int64]bool{}
	for chunk := range slices.Chunk(ids, idChunk) {
		lo, hi := chunk[0], chunk[0]
		for _, id := range chunk {
			lo, hi = min(lo, id), max(hi, id)
		}
		rows, err := k.s.conn.Query(ctx, `SELECT copy_id FROM `+k.qualified()+` WHERE copy_id BETWEEN ? AND ? AND has(?, copy_id)`, lo, hi, chunk)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = true
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

const spanInsertColumns = `copy_id,team_id,organization_id,trace_id,span_id,parent_span_id,trace_source,caller_trace_id,caller_parent_span_id,request_id,attempt,kind,subkind,name,origin,started_at,duration_us,status,http_status,error_code,model,provider,provider_model,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,reasoning_tokens,cost_state,cost_usd,key_id,principal,session_id,end_user,customer_org,customer_team,customer_member,tags,attributes,events,links,written_at`

// spanReadColumns are what a trace read returns, in SpanRow order.
const spanReadColumns = `trace_id,span_id,parent_span_id,trace_source,caller_trace_id,caller_parent_span_id,request_id,attempt,kind,subkind,name,origin,started_at,duration_us,status,http_status,error_code,model,provider,provider_model,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,reasoning_tokens,cost_state,cost_usd,key_id,principal,session_id,end_user,customer_org,customer_team,customer_member,tags,attributes,events,links,written_at,team_id,organization_id`

// ReadTrace returns a copied trace's spans in the authorized teams (nil:
// unscoped, an empty slice: nothing), oldest first, at most limit+1 so the
// caller can tell a truncated trace (a trace whose database spans
// retention dropped still opens from the copy). The team filter runs in the
// query, before the bound; FINAL folds a span copied twice.
func (k SpanSink) ReadTrace(ctx context.Context, traceID string, teams []string, limit int) ([]store.SpanRow, error) {
	if teams != nil && len(teams) == 0 {
		return nil, nil
	}
	q := `SELECT ` + spanReadColumns + ` FROM ` + k.qualified() + ` FINAL WHERE trace_id = ?`
	args := []any{traceID}
	q += teamScope(teams, k.orgs, &args)
	q += ` ORDER BY started_at, span_id LIMIT ?`
	args = append(args, limit+1)
	return k.querySpans(ctx, q, args...)
}

// querySpans runs a span query whose columns are spanReadColumns.
func (k SpanSink) querySpans(ctx context.Context, q string, args ...any) ([]store.SpanRow, error) {
	out, _, err := k.querySpansFlagged(ctx, false, q, args...)
	return out, err
}

// querySpansFlagged also scans a trailing UInt8 column per row when
// flagged (the analytics store engine's from_retained).
func (k SpanSink) querySpansFlagged(ctx context.Context, flagged bool, q string, args ...any) ([]store.SpanRow, []bool, error) {
	rows, err := k.s.conn.Query(ctx, q, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var out []store.SpanRow
	var flags []bool
	for rows.Next() {
		var r store.SpanRow
		var status *int32
		var tags map[string]string
		var attrs, events, links string
		var flag uint8
		dest := []any{&r.TraceID, &r.SpanID, &r.ParentSpanID, &r.TraceSource, &r.CallerTraceID, &r.CallerParentSpanID, &r.RequestID, &r.Attempt, &r.Kind, &r.Subkind, &r.Name, &r.Origin, &r.StartedAt, &r.DurationUS, &r.Status, &status, &r.ErrorCode,
			&r.Model, &r.Provider, &r.ProviderModel, &r.InputTokens, &r.OutputTokens, &r.CacheReadTokens, &r.CacheWriteTokens, &r.ReasoningTokens, &r.CostState, &r.CostUSD, &r.KeyID, &r.Principal, &r.SessionID, &r.EndUser,
			&r.CustomerOrg, &r.CustomerTeam, &r.CustomerMember, &tags, &attrs, &events, &links, &r.WrittenAt, &r.TeamID, &r.OrganizationID}
		if flagged {
			dest = append(dest, &flag)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, nil, err
		}
		flags = append(flags, flag != 0)
		if status != nil {
			v := int(*status)
			r.HTTPStatus = &v
		}
		if len(tags) > 0 {
			r.Tags = tags
		}
		r.Attributes, r.Events, r.Links = rawJSON(attrs), rawJSON(events), rawJSON(links)
		out = append(out, r)
	}
	return out, flags, rows.Err()
}

// rawJSON keeps a stored JSON text, or nothing for an empty one.
func rawJSON(v string) []byte {
	if v == "" {
		return nil
	}
	return []byte(v)
}

// Insert writes spans in one block.
func (k SpanSink) Insert(ctx context.Context, rows []store.SpanCopyRow) error {
	if len(rows) == 0 {
		return nil
	}
	batch, err := k.s.conn.PrepareBatch(ctx, `INSERT INTO `+k.qualified()+` (`+spanInsertColumns+`)`)
	if err != nil {
		return err
	}
	defer batch.Abort()
	for _, r := range rows {
		tags := r.Tags
		if tags == nil {
			tags = map[string]string{}
		}
		var status *int32
		if r.HTTPStatus != nil {
			v := int32(*r.HTTPStatus) // #nosec G115 -- an HTTP status (100-599 by CHECK)
			status = &v
		}
		if err := batch.Append(r.CopyID, r.TeamID, r.OrganizationID, r.TraceID, r.SpanID, r.ParentSpanID, r.TraceSource, r.CallerTraceID, r.CallerParentSpanID, r.RequestID, r.Attempt, r.Kind, r.Subkind, r.Name, r.Origin, r.StartedAt.UTC(), r.DurationUS, r.Status, status, r.ErrorCode,
			r.Model, r.Provider, r.ProviderModel, r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheWriteTokens, r.ReasoningTokens, r.CostState, r.CostUSD, r.KeyID, r.Principal, r.SessionID, r.EndUser, r.CustomerOrg, r.CustomerTeam, r.CustomerMember,
			tags, string(r.Attributes), string(r.Events), string(r.Links), r.WrittenAt.UTC()); err != nil {
			return err
		}
	}
	return batch.Send()
}

// Delete removes spans by copy identifier (an end-user erasure updates the
// span, which the change log copies again) and waits for the delete.
func (k SpanSink) Delete(ctx context.Context, ids []int64) error {
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"lightweight_deletes_sync": 2}))
	for chunk := range slices.Chunk(ids, idChunk) {
		lo, hi := chunk[0], chunk[0]
		for _, id := range chunk {
			lo, hi = min(lo, id), max(hi, id)
		}
		if err := k.s.conn.Exec(ctx, `DELETE FROM `+k.qualified()+` WHERE copy_id BETWEEN ? AND ? AND has(?, copy_id)`, lo, hi, chunk); err != nil {
			return err
		}
	}
	return nil
}

// Erase blanks an erased end user's (or customer member's) label on the
// copied spans of a team, including those the database no longer holds
// (the copy keeps spans past its retention), and waits for the update.
func (k SpanSink) Erase(ctx context.Context, team, kind, subject string) error {
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"mutations_sync": 2}))
	if kind == "customer_member" {
		return k.s.conn.Exec(ctx, `ALTER TABLE `+k.qualified()+` UPDATE customer_member='' WHERE team_id=? AND concat(customer_org,'/',customer_member)=?`, team, subject)
	}
	return k.s.conn.Exec(ctx, `ALTER TABLE `+k.qualified()+` UPDATE end_user='' WHERE team_id=? AND end_user=?`, team, subject)
}
