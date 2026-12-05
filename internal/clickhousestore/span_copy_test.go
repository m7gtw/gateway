package clickhousestore

import (
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

// The span copy against a real ClickHouse: the generic pass fills
// gateway_spans_v1 from gateway_spans, a second pass copies nothing twice,
// an erasure (an update of the span) is deleted and copied again, and the
// table's TTL follows analytics_store.spans_retention_days.
func TestSpanCopyIntoClickHouse(t *testing.T) {
	f := newFixture(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := f.pg.EnsureSpanPartitions(f.ctx, []time.Time{now}, 2); err != nil {
		t.Fatal(err)
	}
	five := int64(5)
	rows := []store.SpanRow{
		{TeamID: "team-a", OrganizationID: "org-a", Events: []byte(`[{"name":"refused","time":"2026-11-23T00:00:00Z","attributes":{"error_code":"x"}}]`), TraceID: "55555555555555555555555555555555", SpanID: "5555555555555551", TraceSource: "gateway", RequestID: "req-ch", Kind: store.SpanKindRequest, Name: "POST /v1/chat/completions", Origin: "app", StartedAt: now, DurationUS: 1200, Status: "ok", CostState: "unknown", EndUser: "user-ch", InputTokens: &five, Tags: map[string]string{"env": "prod"}, Attributes: []byte(`{"route":"POST /v1/chat/completions"}`)},
		{TeamID: "team-a", TraceID: "55555555555555555555555555555555", SpanID: "5555555555555552", ParentSpanID: "5555555555555551", TraceSource: "gateway", RequestID: "req-ch", Kind: store.SpanKindRouting, Name: "route chat", Origin: "app", StartedAt: now, DurationUS: 30, Status: "ok", CostState: "none"},
	}
	if _, err := f.pg.WriteSpans(f.ctx, rows, 2000, 2); err != nil {
		t.Fatal(err)
	}
	sink := f.ch.Spans().In(store.TeamOrganizations{"team-a": "org-a", "team-b": "org-b"})
	if err := sink.EnsureSchema(f.ctx); err != nil {
		t.Fatal(err)
	}
	opts := store.AnalyticsCopyOptions{BatchSize: 100, GapSettle: time.Millisecond}
	drain := func() store.AnalyticsCopyPass {
		t.Helper()
		var total store.AnalyticsCopyPass
		// A waiting pass is a setup step, as in fixture.pass: the first
		// copy waits for every older transaction on the server to end.
		deadline := time.Now().Add(settleWait)
		for steps := 0; steps < 20; {
			p, err := f.pg.CopySpansPass(f.ctx, sink, opts)
			if err != nil {
				t.Fatal(err)
			}
			if p.Waiting {
				if time.Now().After(deadline) {
					t.Fatal("the first span copy still waits for a transaction older than its enable")
				}
				time.Sleep(settlePoll)
				continue
			}
			steps++
			total.Copied += p.Copied
			total.Changed += p.Changed
			if !p.More && !p.Enabled && !p.Truncated {
				return total
			}
		}
		t.Fatal("span copy did not drain")
		return total
	}
	if p := drain(); p.Copied != 2 {
		t.Fatalf("copied %d", p.Copied)
	}
	if n, err := sink.Count(f.ctx); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	// A trace read from the copy, team-filtered in the query,
	// with the organization and the events.
	read, err := sink.ReadTrace(f.ctx, "55555555555555555555555555555555", []string{"team-a"}, 2000)
	if err != nil || len(read) != 2 || read[0].OrganizationID != "org-a" || read[0].RequestID != "req-ch" || !strings.Contains(string(read[0].Events), "refused") || read[0].Tags["env"] != "prod" {
		t.Fatalf("copied trace %+v %v", read, err)
	}
	if other, err := sink.ReadTrace(f.ctx, "55555555555555555555555555555555", []string{"team-b"}, 2000); err != nil || len(other) != 0 {
		t.Fatal("another team reads the copied trace", other, err)
	}
	if none, err := sink.ReadTrace(f.ctx, "55555555555555555555555555555555", []string{}, 2000); err != nil || len(none) != 0 {
		t.Fatal("no team, no spans", none, err)
	}
	var name, team, endUser string
	var tokens *int64
	if err := f.ch.conn.QueryRow(f.ctx, `SELECT name,team_id,end_user,input_tokens FROM `+sink.qualified()+` WHERE span_id='5555555555555551'`).Scan(&name, &team, &endUser, &tokens); err != nil || name != "POST /v1/chat/completions" || team != "team-a" || endUser != "user-ch" || tokens == nil || *tokens != 5 {
		t.Fatal(name, team, endUser, tokens, err)
	}
	if p := drain(); p.Copied != 0 {
		t.Fatal("a second pass copies nothing again", p)
	}
	// An end-user erasure updates the span: the change log copies it again.
	if _, err := f.sql.Exec(f.ctx, `UPDATE gateway_spans SET end_user=NULL WHERE request_id='req-ch'`); err != nil {
		t.Fatal(err)
	}
	if p := drain(); p.Changed == 0 {
		t.Fatal("erasure not copied", p)
	}
	if err := f.ch.conn.QueryRow(f.ctx, `SELECT end_user FROM `+sink.qualified()+` WHERE span_id='5555555555555551'`).Scan(&endUser); err != nil || endUser != "" {
		t.Fatal("the copy still holds the erased end user", endUser, err)
	}
	if n, _ := sink.Count(f.ctx); n != 2 {
		t.Fatal("erasure left a duplicate or lost the span", n)
	}
	// Past the database's retention: the partition is gone, the copy still
	// holds the span; a completed erasure is applied to the copy directly.
	if _, err := f.sql.Exec(f.ctx, `UPDATE gateway_spans SET end_user='user-late' WHERE request_id='req-ch'`); err != nil {
		t.Fatal(err)
	}
	drain()
	if err := sink.Erase(f.ctx, "team-a", "end_user", "user-late"); err != nil {
		t.Fatal(err)
	}
	if err := f.ch.conn.QueryRow(f.ctx, `SELECT end_user FROM `+sink.qualified()+` WHERE span_id='5555555555555551'`).Scan(&endUser); err != nil || endUser != "" {
		t.Fatal("erase did not reach the copy", endUser, err)
	}
	var ttl string
	if err := f.ch.conn.QueryRow(f.ctx, `SELECT engine_full FROM system.tables WHERE database=? AND name=?`, f.ch.database, SpanTable).Scan(&ttl); err != nil {
		t.Fatal(err)
	}
	if want := "toIntervalDay(90)"; !contains(ttl, want) {
		t.Fatalf("TTL %q, want %q", ttl, want)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// A span table created by an earlier build (without the
// organization, the caller's parent span, events and links) gets the new
// columns when the copy ensures its schema, and the copy then writes them.
func TestSpanSchemaAddsColumnsToAnOlderTable(t *testing.T) {
	f := newFixture(t)
	sink := f.ch.Spans().In(store.TeamOrganizations{"team-a": "org-a", "team-b": "org-b"})
	if err := f.ch.conn.Exec(f.ctx, `CREATE TABLE `+sink.qualified()+` (
 copy_id Int64, team_id LowCardinality(String), trace_id String, span_id String, parent_span_id String, trace_source LowCardinality(String),
 caller_trace_id String, request_id String, attempt Nullable(Int16), kind LowCardinality(String), subkind LowCardinality(String), name String,
 origin LowCardinality(String), started_at DateTime64(6, 'UTC'), duration_us Int64, status LowCardinality(String), http_status Nullable(Int32),
 error_code LowCardinality(String), model LowCardinality(String), provider LowCardinality(String), provider_model LowCardinality(String),
 input_tokens Nullable(Int64), output_tokens Nullable(Int64), cache_read_tokens Nullable(Int64), cache_write_tokens Nullable(Int64),
 reasoning_tokens Nullable(Int64), cost_state LowCardinality(String), cost_usd Nullable(String), key_id LowCardinality(String),
 principal LowCardinality(String), session_id String, end_user String, customer_org String, customer_team String, customer_member String,
 tags Map(LowCardinality(String), String), attributes String, written_at DateTime64(6, 'UTC')
) ENGINE = ReplacingMergeTree PARTITION BY toYYYYMMDD(started_at) ORDER BY (team_id, started_at, trace_id, span_id)`); err != nil {
		t.Fatal(err)
	}
	if err := sink.EnsureSchema(f.ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	row := store.SpanCopyRow{CopyID: 1, SpanRow: store.SpanRow{TeamID: "team-a", OrganizationID: "org-a", TraceID: "66666666666666666666666666666666", SpanID: "6666666666666661", TraceSource: "gateway", RequestID: "req-old-table",
		Kind: store.SpanKindRequest, Name: "POST /v1/chat/completions", Origin: "app", StartedAt: now, Status: "ok", CostState: "unknown", Events: []byte(`[{"name":"refused"}]`), WrittenAt: now}}
	if err := sink.Insert(f.ctx, []store.SpanCopyRow{row}); err != nil {
		t.Fatal(err)
	}
	got, err := sink.ReadTrace(f.ctx, row.TraceID, nil, 10)
	if err != nil || len(got) != 1 || got[0].OrganizationID != "org-a" || !strings.Contains(string(got[0].Events), "refused") {
		t.Fatalf("%+v %v", got, err)
	}
	// A second ensure finds every column and alters nothing.
	if err := sink.EnsureSchema(f.ctx); err != nil {
		t.Fatal(err)
	}
}
