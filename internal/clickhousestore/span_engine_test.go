package clickhousestore

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

// The analytics store engine against a real ClickHouse. Two
// batches of one trace fold into the summary the database's upsert would
// build (counts, exact cost, root, models), the per-trace bound reads the
// stored sum, reads are team-filtered in the query, a request finds its
// trace, and a copy reset keeps the engine's own spans.
func TestSpanEngineWriteAndReadClickHouse(t *testing.T) {
	f := newFixture(t)
	// The reader's teams with the organization each is in now: what the
	// gateway hands the sink for a team-scoped read.
	sink := f.ch.Spans().In(store.TeamOrganizations{"team-a": "org-a", "team-b": "org-b"})
	if err := sink.EnsureEngineSchema(f.ctx, 14); err != nil {
		t.Fatal(err)
	}
	// A second call with the same retention changes nothing; a new one
	// moves both TTLs.
	if err := sink.EnsureEngineSchema(f.ctx, 14); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	trace := "77777777777777777777777777777777"
	cost1, cost2 := "0.0010", "0.00025"
	in := int64(3)
	batch1 := []store.SpanRow{
		{TeamID: "team-a", OrganizationID: "org-a", TraceID: trace, SpanID: "7777777777777771", TraceSource: "gateway", RequestID: "req-2", Kind: store.SpanKindRequest, Name: "POST /v1/chat/completions", Origin: "app", StartedAt: now.Add(time.Second), DurationUS: 500, Status: "ok", CostState: "known", CostUSD: &cost1, Model: "m-b", InputTokens: &in, SessionID: "sess-1", EndUser: "u-1"},
		{TeamID: "team-a", OrganizationID: "org-a", TraceID: trace, SpanID: "7777777777777772", ParentSpanID: "7777777777777771", TraceSource: "gateway", RequestID: "req-2", Kind: store.SpanKindProviderAttempt, Name: "chat m", Origin: "app", StartedAt: now.Add(time.Second), DurationUS: 400, Status: "ok", CostState: "known", CostUSD: &cost1, LLMCall: true},
		{TeamID: "team-b", OrganizationID: "org-b", TraceID: trace, SpanID: "7777777777777779", TraceSource: "caller", RequestID: "req-b", Kind: store.SpanKindRequest, Name: "POST /v1/chat/completions", Origin: "app", StartedAt: now, DurationUS: 100, Status: "ok", CostState: "unknown"},
	}
	batch2 := []store.SpanRow{
		{TeamID: "team-a", OrganizationID: "org-a", TraceID: trace, SpanID: "7777777777777773", TraceSource: "gateway", RequestID: "req-1", Kind: store.SpanKindRequest, Name: "POST /v1/chat/completions", Origin: "app", StartedAt: now, DurationUS: 300, Status: "error", CostState: "partial", CostUSD: &cost2, Model: "m-a", InputTokens: &in},
	}
	write := func(rows []store.SpanRow, max int) map[string]int {
		t.Helper()
		deltas := store.SummarizeTraceDeltas(rows)
		var traces []string
		for _, d := range deltas {
			traces = append(traces, d.TraceID)
		}
		stored, err := sink.StoredTraceSpans(f.ctx, traces)
		if err != nil {
			t.Fatal(err)
		}
		kept, keptDeltas, over := store.AcceptTraceDeltas(rows, deltas, stored, max)
		at := time.Now().UTC()
		for i := range keptDeltas {
			keptDeltas[i].WrittenAt = at
		}
		if err := sink.WriteBatch(f.ctx, kept, keptDeltas, at); err != nil {
			t.Fatal(err)
		}
		return over
	}
	write(batch1, 2000)
	write(batch2, 2000)
	// A batch naming more traces than one query may list (chunked).
	many := []string{trace}
	for i := 0; i < 3*listChunk; i++ {
		many = append(many, fmt.Sprintf("%032x", i+1))
	}
	stored, err := sink.StoredTraceSpans(f.ctx, many)
	if err != nil || stored[[2]string{"team-a", trace}] != 3 || stored[[2]string{"team-b", trace}] != 1 || len(stored) != 2 {
		t.Fatal(stored, err)
	}
	sum, ok, err := sink.TraceSummary(f.ctx, "team-a", trace)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	// The earlier request of the second batch becomes the root; the cost
	// adds exactly; a known and a partial request make the trace partial.
	if sum.Spans != 3 || sum.Requests != 2 || sum.LLMCalls != 1 || sum.Errors != 1 || sum.RootRequestID != "req-1" || sum.CostState != "partial" || sum.CostUSD == nil || *sum.CostUSD != "0.00125" ||
		len(sum.Models) != 2 || sum.Models[0] != "m-a" || sum.SessionID != "sess-1" || sum.EndUser != "u-1" || *sum.InputTokens != 6 || !sum.FirstAt.Equal(now) {
		t.Fatalf("summary %+v", sum)
	}
	// At the bound, a later batch of the trace is left out and counted.
	if over := write([]store.SpanRow{{TeamID: "team-a", TraceID: trace, SpanID: "7777777777777774", TraceSource: "gateway", RequestID: "req-3", Kind: store.SpanKindRequest, Name: "x", Origin: "app", StartedAt: now, Status: "ok", CostState: "unknown"}}, 3); over[store.SpanKindRequest] != 1 {
		t.Fatal("over the bound", over)
	}
	// Team-scoped reads, in the query.
	got, err := sink.ReadTrace(f.ctx, trace, []string{"team-a"}, 2000)
	if err != nil || len(got) != 3 {
		t.Fatal(len(got), err)
	}
	for _, sp := range got {
		if sp.TeamID != "team-a" || sp.OrganizationID != "org-a" {
			t.Fatal("another team's span", sp.TeamID)
		}
	}
	if all, err := sink.ReadTrace(f.ctx, trace, nil, 2000); err != nil || len(all) != 4 {
		t.Fatal(len(all), err)
	}
	if none, err := sink.ReadTrace(f.ctx, trace, []string{}, 2000); err != nil || len(none) != 0 {
		t.Fatal(len(none), err)
	}
	if tr, sp, found, err := sink.TraceOfRequest(f.ctx, "req-b", []string{"team-a"}); err != nil || found {
		t.Fatal("another team's request", tr, sp, err)
	}
	if tr, sp, found, err := sink.TraceOfRequest(f.ctx, "req-2", []string{"team-a"}); err != nil || !found || tr != trace || sp != "7777777777777771" {
		t.Fatal(tr, sp, found, err)
	}
	if sp, found, err := sink.ReadEngineSpan(f.ctx, trace, "7777777777777779", []string{"team-a"}); err != nil || found {
		t.Fatal("another team's span", sp.SpanID, err)
	}
	// A team that moved to another organization keeps its ID and no longer
	// reads what it recorded under the former one: not the spans, not the
	// request's trace, not the summary. A sink that was given no
	// organizations reads none of it either (it fails closed).
	for name, moved := range map[string]SpanSink{"moved": f.ch.Spans().In(store.TeamOrganizations{"team-a": "org-new"}), "no organizations": f.ch.Spans()} {
		if tr, err := moved.ReadEngineTrace(f.ctx, trace, []string{"team-a"}, 2000); err != nil || len(tr.Spans) != 0 || tr.Summary != nil {
			t.Fatal(name, "trace of the former organization", tr, err)
		}
		if _, _, found, err := moved.TraceOfRequest(f.ctx, "req-2", []string{"team-a"}); err != nil || found {
			t.Fatal(name, "request of the former organization", found, err)
		}
		if _, found, err := moved.ReadEngineSpan(f.ctx, trace, "7777777777777772", []string{"team-a"}); err != nil || found {
			t.Fatal(name, "span of the former organization", found, err)
		}
		if _, ok, err := moved.TraceSummary(f.ctx, "team-a", trace); err != nil || ok {
			t.Fatal(name, "summary of the former organization", ok, err)
		}
		if got, err := moved.ReadTrace(f.ctx, trace, []string{"team-a"}, 2000); err != nil || len(got) != 0 {
			t.Fatal(name, "copied trace of the former organization", got, err)
		}
	}
	if sp, found, err := sink.ReadEngineSpan(f.ctx, trace, "7777777777777772", nil); err != nil || !found || sp.ParentSpanID != "7777777777777771" {
		t.Fatal(sp, found, err)
	}
	st, err := sink.State(f.ctx)
	if err != nil || st.EstimatedSpans != 4 || st.EstimatedTraces != 2 || st.Sessions != 1 || st.LastWrittenAt == nil || len(st.Partitions) == 0 {
		t.Fatalf("%+v %v", st, err)
	}
	// A copy reset (the deployment moved back to the database engine and
	// turned the copy on) removes copied spans only.
	if err := sink.Insert(f.ctx, []store.SpanCopyRow{{CopyID: 9, SpanRow: store.SpanRow{TeamID: "team-c", TraceID: "88888888888888888888888888888888", SpanID: "8888888888888881", TraceSource: "gateway", Kind: store.SpanKindRequest, Name: "x", Origin: "app", StartedAt: now, Status: "ok", CostState: "unknown", WrittenAt: now}}}); err != nil {
		t.Fatal(err)
	}
	if err := sink.Reset(f.ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := sink.Count(f.ctx); err != nil || n != 4 {
		t.Fatal("reset removed the engine's spans", n, err)
	}
	if err := sink.EnsureEngineSchema(f.ctx, 30); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{SpanTable, TraceSummaryTable} {
		var q string
		if err := f.ch.conn.QueryRow(f.ctx, `SELECT create_table_query FROM system.tables WHERE database = ? AND name = ?`, f.conf.Database, table).Scan(&q); err != nil || !strings.Contains(q, "toIntervalDay(30)") {
			t.Fatal(table, q, err)
		}
	}
}

// An annotated trace is copied to the retained table and still
// opens (with a summary folded from its spans) once the TTL removed its live
// rows; the retained table's bound is reported; an end-user erasure blanks
// the label on spans, retained spans and summary rows without duplicating
// or losing one.
func TestSpanEngineRetainAndEraseClickHouse(t *testing.T) {
	f := newFixture(t)
	// The reader's teams with the organization each is in now: what the
	// gateway hands the sink for a team-scoped read.
	sink := f.ch.Spans().In(store.TeamOrganizations{"team-a": "org-a", "team-b": "org-b"})
	if err := sink.EnsureEngineSchema(f.ctx, 14); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	annotated, plain := "a1111111111111111111111111111111", "b2222222222222222222222222222222"
	rows := []store.SpanRow{
		{TeamID: "team-a", TraceID: annotated, SpanID: "a111111111111111", TraceSource: "gateway", RequestID: "req-ann", Kind: store.SpanKindRequest, Name: "POST /v1/chat/completions", Origin: "app", StartedAt: now, DurationUS: 50, Status: "ok", CostState: "unknown", EndUser: "u-x", CustomerOrg: "acme", CustomerMember: "m-1"},
		{TeamID: "team-a", TraceID: annotated, SpanID: "a111111111111112", ParentSpanID: "a111111111111111", TraceSource: "gateway", RequestID: "req-ann", Kind: store.SpanKindRouting, Name: "route", Origin: "app", StartedAt: now, DurationUS: 5, Status: "ok", CostState: "none", EndUser: "u-x"},
		{TeamID: "team-a", TraceID: plain, SpanID: "b222222222222221", TraceSource: "gateway", RequestID: "req-plain", Kind: store.SpanKindRequest, Name: "POST /v1/chat/completions", Origin: "app", StartedAt: now, DurationUS: 50, Status: "ok", CostState: "unknown", EndUser: "u-x"},
	}
	deltas := store.SummarizeTraceDeltas(rows)
	for i := range deltas {
		deltas[i].WrittenAt = now
	}
	if err := sink.WriteBatch(f.ctx, rows, deltas, now); err != nil {
		t.Fatal(err)
	}
	ann := []store.AnnotatedRequest{{TeamID: "team-a", RequestID: "req-ann"}, {TeamID: "team-b", RequestID: "req-plain"}}
	if n, full, err := sink.RetainTraces(f.ctx, ann, 10, time.Time{}, time.Time{}); err != nil || n != 1 || full {
		t.Fatal("retain", n, full, err)
	}
	if n, full, err := sink.RetainTraces(f.ctx, ann, 10, time.Time{}, time.Time{}); err != nil || n != 0 || full {
		t.Fatal("a retained trace is not copied twice", n, full, err)
	}
	// While its live rows exist the trace is not served from the copy.
	if live, err := sink.ReadEngineTrace(f.ctx, annotated, []string{"team-a"}, 2000); err != nil || len(live.Spans) != 2 || live.Retained {
		t.Fatal("a live annotated trace", live.Retained, err)
	}
	var create string
	if err := f.ch.conn.QueryRow(f.ctx, `SELECT create_table_query FROM system.tables WHERE database = ? AND name = ?`, f.conf.Database, RetainedSpanTable).Scan(&create); err != nil || strings.Contains(create, "TTL") {
		t.Fatal("the retained table must have no TTL", create, err)
	}
	if n, full, err := sink.RetainTraces(f.ctx, []store.AnnotatedRequest{{TeamID: "team-a", RequestID: "req-plain"}}, 1, time.Time{}, time.Time{}); err != nil || n != 0 || !full {
		t.Fatal("the retained table's bound", n, full, err)
	}
	// The TTL removes the live rows and the summary rows of the trace.
	for _, table := range []string{sink.qualified(), sink.summaries()} {
		if err := f.ch.conn.Exec(f.ctx, `DELETE FROM `+table+` WHERE trace_id = ?`, annotated); err != nil {
			t.Fatal(err)
		}
	}
	read, err := sink.ReadEngineTrace(f.ctx, annotated, []string{"team-a"}, 2000)
	if err != nil || len(read.Spans) != 2 || !read.Retained || read.Summary == nil || read.Summary.Requests != 1 || read.Summary.RootRequestID != "req-ann" {
		t.Fatalf("retained trace %+v %v", read, err)
	}
	if other, err := sink.ReadEngineTrace(f.ctx, annotated, []string{"team-b"}, 2000); err != nil || len(other.Spans) != 0 {
		t.Fatal("another team reads the retained trace", other, err)
	}
	if sp, found, err := sink.ReadEngineSpan(f.ctx, annotated, "a111111111111112", []string{"team-a"}); err != nil || !found || sp.Kind != store.SpanKindRouting {
		t.Fatal("retained span", sp, found, err)
	}
	if tr, sp, found, err := sink.TraceOfRequest(f.ctx, "req-ann", []string{"team-a"}); err != nil || !found || tr != annotated || sp != "a111111111111111" {
		t.Fatal("request of a retained trace", tr, sp, found, err)
	}
	if _, _, found, err := sink.TraceOfRequest(f.ctx, "req-ann", []string{"team-b"}); err != nil || found {
		t.Fatal("another team finds the retained request", found, err)
	}
	if live, err := sink.ReadEngineTrace(f.ctx, plain, nil, 2000); err != nil || len(live.Spans) != 1 || live.Retained {
		t.Fatal("live trace", live, err)
	}
	if err := sink.EraseEngine(f.ctx, "team-a", "customer_member", "acme/m-1"); err != nil {
		t.Fatal(err)
	}
	if err := sink.EraseEngine(f.ctx, "team-a", "end_user", "u-x"); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{sink.qualified(), sink.retained(), sink.summaries()} {
		var labelled uint64
		if err := f.ch.conn.QueryRow(f.ctx, `SELECT count() FROM `+table+` WHERE end_user = 'u-x'`).Scan(&labelled); err != nil || labelled != 0 {
			t.Fatal(table, "still holds the erased end user", labelled, err)
		}
	}
	var members uint64
	if err := f.ch.conn.QueryRow(f.ctx, `SELECT count() FROM `+sink.retained()+` FINAL WHERE customer_member = 'm-1'`).Scan(&members); err != nil || members != 0 {
		t.Fatal("the erased customer member is still retained", members, err)
	}
	after, err := sink.ReadEngineTrace(f.ctx, annotated, nil, 2000)
	if err != nil || len(after.Spans) != 2 {
		t.Fatal("erasure lost or duplicated a retained span", len(after.Spans), err)
	}
	sum, ok, err := sink.TraceSummary(f.ctx, "team-a", plain)
	if err != nil || !ok || sum.Spans != 1 || sum.Requests != 1 || sum.EndUser != "" {
		t.Fatalf("erased summary %+v %v %v", sum, ok, err)
	}
	if st, err := sink.State(f.ctx); err != nil || st.RetainedTraces != 1 {
		t.Fatal(st, err)
	}
}
