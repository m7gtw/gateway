package store

import (
	"context"
	"errors"
	"math/big"
	"sort"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The span store against PostgreSQL: partitions, the batch write
// with ledger costs and summaries, team isolation, retention by partition
// drop with annotated traces retained, the summary rebuild and the
// analytics store copy of the spans.

func spanTestRow(team, trace, span, parent, kind, requestID string, at time.Time, dur time.Duration) SpanRow {
	return SpanRow{TeamID: team, TraceID: trace, SpanID: span, ParentSpanID: parent, TraceSource: "gateway", RequestID: requestID, Kind: kind, Name: kind + " test", Origin: "app", StartedAt: at, DurationUS: dur.Microseconds(), Status: "ok", CostState: "none"}
}

func i16(v int16) *int16 { return &v }

func TestSpanStoreWriteSummariesAndIsolationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	if err := s.EnsureSpanPartitions(ctx, []time.Time{now}, 2); err != nil {
		t.Fatal(err)
	}
	// Idempotent, and concurrent callers serialize.
	if err := s.EnsureSpanPartitions(ctx, []time.Time{now, now}, 2); err != nil {
		t.Fatal(err)
	}
	usage := func(requestID, team string, at time.Time) int64 {
		var id int64
		if err := s.pool.QueryRow(ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms) VALUES($3,$1,'t','app','k1',$2,'chat','chat-flaky','b',200,10) RETURNING id`, requestID, team, at).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err, sql)
		}
	}
	trace := "4bf92f3577b34da6a3ce929d0e0e4736"
	// Request 1: a fallback. Attempt 1 answered 500 (unknown cost), attempt
	// 2 answered (known): the valuation is partial, its known part exact.
	fallback := usage("req-fallback", "team-a", now)
	exec(`INSERT INTO gateway_usage_valuations(usage_id,state,reason,amount_usd) VALUES($1,'partial','attempt_unknown',NULL)`, fallback)
	exec(`INSERT INTO gateway_usage_charge_lines(usage_id,attempt,provider,model,outcome,status,final,state,reason,amount_usd,input_tokens,output_tokens) VALUES
 ($1,1,'a','m1','provider_error',500,false,'unknown','provider_error_unproven',NULL,NULL,NULL),
 ($1,2,'b','m2','answered',200,true,'known','priced',0.00042,12,7)`, fallback)
	// Request 2, same trace: a cache hit, known at zero.
	hit := usage("req-cache", "team-a", now.Add(time.Second))
	exec(`INSERT INTO gateway_usage_valuations(usage_id,state,reason,amount_usd) VALUES($1,'known','cache_hit_zero_cost',0)`, hit)
	twelve, seven := int64(12), int64(7)
	rows := []SpanRow{}
	req := spanTestRow("team-a", trace, "aaaaaaaaaaaaaaa1", "00f067aa0ba902b7", SpanKindRequest, "req-fallback", now, 900*time.Millisecond)
	req.TraceSource, req.Model, req.FellBack, req.SessionID, req.EndUser = "caller", "chat-flaky", true, "sess-1", "user-1"
	req.InputTokens, req.OutputTokens = &twelve, &seven
	// The summary facts are kept in the attributes, as the writer stores
	// them, so a rebuild finds them again.
	req.Attributes = []byte(`{"fell_back":true}`)
	rows = append(rows, req)
	routing := spanTestRow("team-a", trace, "aaaaaaaaaaaaaaa2", "aaaaaaaaaaaaaaa1", SpanKindRouting, "req-fallback", now.Add(time.Millisecond), time.Millisecond)
	a1 := spanTestRow("team-a", trace, "aaaaaaaaaaaaaaa3", "aaaaaaaaaaaaaaa1", SpanKindProviderAttempt, "req-fallback", now.Add(2*time.Millisecond), 300*time.Millisecond)
	a1.Attempt, a1.LLMCall, a1.Status, a1.CostState, a1.Attributes = i16(1), true, "error", "unknown", []byte(`{"sent":true}`)
	a2 := spanTestRow("team-a", trace, "aaaaaaaaaaaaaaa4", "aaaaaaaaaaaaaaa1", SpanKindProviderAttempt, "req-fallback", now.Add(310*time.Millisecond), 500*time.Millisecond)
	a2.Attempt, a2.LLMCall, a2.CostState = i16(2), true, "unknown"
	rows = append(rows, routing, a1, a2)
	req2 := spanTestRow("team-a", trace, "bbbbbbbbbbbbbbb1", "00f067aa0ba902b7", SpanKindRequest, "req-cache", now.Add(time.Second), 5*time.Millisecond)
	req2.Model, req2.SessionID = "chat-flaky", "sess-1"
	cache := spanTestRow("team-a", trace, "bbbbbbbbbbbbbbb2", "bbbbbbbbbbbbbbb1", SpanKindCache, "req-cache", now.Add(time.Second+time.Millisecond), time.Millisecond)
	cache.CacheHit, cache.Attributes = true, []byte(`{"kind":"exact","hit":true}`)
	guard := spanTestRow("team-a", trace, "bbbbbbbbbbbbbbb3", "bbbbbbbbbbbbbbb1", SpanKindGuardrail, "req-cache", now.Add(time.Second+2*time.Millisecond), time.Millisecond)
	guard.GuardrailFlagged, guard.Attributes = true, []byte(`{"outcome":"would_block","mode":"monitor"}`)
	rows = append(rows, req2, cache, guard)
	// Another team's span in the same W3C trace.
	foreign := spanTestRow("team-b", trace, "ccccccccccccccc1", "", SpanKindRequest, "req-other", now, time.Millisecond)
	rows = append(rows, foreign)
	res, err := s.WriteSpans(ctx, rows, 2000, 2)
	if err != nil || res.Written != len(rows) {
		t.Fatal(res, err)
	}
	// Attempt costs come from the charge lines and sum to the known part
	// of the request; the request is partial, never zero.
	read, err := s.ReadTrace(ctx, trace, []string{"team-a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(read.Spans) != 7 {
		t.Fatalf("team-a reads %d spans, want 7 (the other team's is hidden)", len(read.Spans))
	}
	by := map[string]SpanRow{}
	for _, sp := range read.Spans {
		if sp.TeamID != "team-a" {
			t.Fatal("another team's span leaked", sp)
		}
		by[sp.SpanID] = sp
	}
	if got := by["aaaaaaaaaaaaaaa3"]; got.CostState != "unknown" || got.CostUSD != nil {
		t.Fatalf("failed attempt cost %+v", got)
	}
	if got := by["aaaaaaaaaaaaaaa4"]; got.CostState != "known" || got.CostUSD == nil || *got.CostUSD != "0.00042" || got.InputTokens == nil || *got.InputTokens != 12 {
		t.Fatalf("answered attempt %+v", got)
	}
	if got := by["aaaaaaaaaaaaaaa1"]; got.CostState != "partial" || got.CostUSD == nil || *got.CostUSD != "0.00042" {
		t.Fatalf("fallback request %+v %v", got.CostState, got.CostUSD)
	}
	if got := by["bbbbbbbbbbbbbbb1"]; got.CostState != "known" || got.CostUSD == nil || *got.CostUSD != "0" {
		t.Fatalf("cache hit request %+v", got)
	}
	if got := by["aaaaaaaaaaaaaaa2"]; got.CostState != "none" || got.CostUSD != nil {
		t.Fatal("routing costs nothing", got.CostState)
	}
	sum := read.Summary
	if sum == nil {
		t.Fatal("one team's trace has its summary")
	}
	if sum.Spans != 7 || sum.Requests != 2 || sum.LLMCalls != 2 || sum.Errors != 1 || !sum.FellBack || sum.CacheHits != 1 || sum.GuardrailFlags != 1 ||
		sum.CostState != "partial" || sum.CostUSD == nil || *sum.CostUSD != "0.00042" || sum.RootSpanID != "aaaaaaaaaaaaaaa1" || sum.RootRequestID != "req-fallback" ||
		sum.InputTokens == nil || *sum.InputTokens != 12 || len(sum.Models) != 1 || sum.SessionID != "sess-1" || sum.EndUser != "user-1" {
		t.Fatalf("summary %+v", sum)
	}
	if !sum.LastAt.Equal(now.Add(time.Second + 5*time.Millisecond)) {
		t.Fatalf("last_at %s", sum.LastAt)
	}
	sess, err := s.SessionSummaryOf(ctx, "team-a", "sess-1")
	if err != nil || sess.Traces != 1 || sess.Requests != 2 || sess.CostState != "partial" || sess.FirstTraceID != trace {
		t.Fatalf("session %+v %v", sess, err)
	}
	// A second team-a batch in the same trace adds to the summary.
	late := spanTestRow("team-a", trace, "ddddddddddddddd1", "00f067aa0ba902b7", SpanKindRequest, "req-late", now.Add(2*time.Second), time.Millisecond)
	late.SessionID = "sess-1"
	if _, err = s.WriteSpans(ctx, []SpanRow{late}, 2000, 2); err != nil {
		t.Fatal(err)
	}
	if sum, err := s.TraceSummaryOf(ctx, "team-a", trace); err != nil || sum.Spans != 8 || sum.Requests != 3 || sum.CostState != "partial" {
		t.Fatalf("summary after a late request %+v %v", sum, err)
	}
	if sess, _ := s.SessionSummaryOf(ctx, "team-a", "sess-1"); sess.Traces != 1 || sess.Requests != 3 {
		t.Fatalf("a request of a known trace is not a new trace of the session: %+v", sess)
	}
	// Unscoped readers see both teams' spans and no summary (it would
	// count one team's steps as the trace's).
	all, err := s.ReadTrace(ctx, trace, nil)
	if err != nil || len(all.Spans) != 9 || all.Summary != nil {
		t.Fatalf("unscoped read %d spans summary %v %v", len(all.Spans), all.Summary, err)
	}
	if _, err = s.ReadTrace(ctx, trace, []string{}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("an empty team set reads nothing", err)
	}
	if _, err = s.ReadTrace(ctx, trace, []string{"team-c"}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("a team with no span in the trace reads 404", err)
	}
	if tid, sid, err := s.TraceOfRequest(ctx, "req-cache", []string{"team-a"}); err != nil || tid != trace || sid != "bbbbbbbbbbbbbbb1" {
		t.Fatal(tid, sid, err)
	}
	if _, _, err := s.TraceOfRequest(ctx, "req-other", []string{"team-a"}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("another team's request is not found", err)
	}
	if sp, err := s.ReadSpan(ctx, trace, "ccccccccccccccc1", []string{"team-a"}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("another team's span is not found", sp, err)
	}
	// Within one batch the root is the earliest application request, not
	// the first to finish: agent-2 (called by agent-1) ends first.
	chain := "66666666666666666666666666666666"
	child := spanTestRow("team-a", chain, "6666666666666662", "6666666666666661", SpanKindRequest, "req-agent-2", now.Add(10*time.Millisecond), 5*time.Millisecond)
	parent := spanTestRow("team-a", chain, "6666666666666661", "", SpanKindRequest, "req-agent-1", now, 50*time.Millisecond)
	if _, err = s.WriteSpans(ctx, []SpanRow{child, parent}, 2000, 2); err != nil {
		t.Fatal(err)
	}
	if sum, err := s.TraceSummaryOf(ctx, "team-a", chain); err != nil || sum.RootRequestID != "req-agent-1" {
		t.Fatalf("root %+v %v", sum.RootRequestID, err)
	}
	// The per-trace bound counts from the summary: a trace below it takes
	// the whole batch (it may pass the bound by one batch); once its summary
	// holds the bound, its spans are left out and counted, and its summary
	// does not move.
	more := []SpanRow{spanTestRow("team-a", trace, "eeeeeeeeeeeeeee1", "", SpanKindTool, "req-late", now.Add(3*time.Second), time.Millisecond), spanTestRow("team-a", trace, "eeeeeeeeeeeeeee2", "", SpanKindTool, "req-late", now.Add(3*time.Second), time.Millisecond)}
	res, err = s.WriteSpans(ctx, more, 9, 2)
	if err != nil || res.Written != 2 || len(res.OverTrace) != 0 {
		t.Fatalf("below the bound: %+v %v", res, err)
	}
	over := []SpanRow{spanTestRow("team-a", trace, "eeeeeeeeeeeeeee3", "", SpanKindTool, "req-late", now.Add(4*time.Second), time.Millisecond)}
	res, err = s.WriteSpans(ctx, over, 9, 2)
	if err != nil || res.Written != 0 || res.OverTrace[SpanKindTool] != 1 {
		t.Fatalf("at the bound: %+v %v", res, err)
	}
	if sum, _ := s.TraceSummaryOf(ctx, "team-a", trace); sum.Spans != 10 || sum.ToolCalls != 2 {
		t.Fatalf("a refused batch moved the summary: %+v", sum)
	}
	// The rebuild recomputes the same summary from the spans.
	before, _ := s.TraceSummaryOf(ctx, "team-a", trace)
	if _, err = s.RebuildSpanSummaries(ctx, now.Add(-time.Hour), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	after, err := s.TraceSummaryOf(ctx, "team-a", trace)
	if err != nil || after.Spans != before.Spans || after.Requests != before.Requests || after.LLMCalls != before.LLMCalls || after.Errors != before.Errors || after.FellBack != before.FellBack ||
		after.CacheHits != before.CacheHits || after.GuardrailFlags != before.GuardrailFlags || after.CostState != before.CostState || *after.CostUSD != *before.CostUSD || after.RootSpanID != before.RootSpanID || after.ToolCalls != before.ToolCalls {
		t.Fatalf("rebuild %+v, incremental %+v (%v)", after, before, err)
	}
	if sess, _ := s.SessionSummaryOf(ctx, "team-a", "sess-1"); sess.Traces != 1 || sess.Requests != 3 {
		t.Fatalf("rebuilt session %+v", sess)
	}
	// End-user erasure clears the label from spans and summaries.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = eraseSpanSubject(ctx, tx, endUserSubjectOf("end_user"), "team-a", "user-1", []string{"req-fallback"}); err != nil {
		t.Fatal(err)
	}
	if err = finishSpanErasure(ctx, tx, endUserSubjectOf("end_user"), "team-a", "user-1", false); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var labelled int
	if err = s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_spans WHERE end_user='user-1')+(SELECT count(*) FROM gateway_trace_summaries WHERE end_user='user-1')`).Scan(&labelled); err != nil || labelled != 0 {
		t.Fatal("erased end user still on spans or summaries", labelled, err)
	}
	// With the copy off nothing is logged for the analytics store,
	// with the analytics store engine the erasure is logged for it.
	var logged int
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_span_copy_erasures`).Scan(&logged); err != nil || logged != 0 {
		t.Fatal("erasure logged without a reader", logged, err)
	}
	if tx, err = s.pool.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	if err = finishSpanErasure(ctx, tx, endUserSubjectOf("end_user"), "team-a", "user-1", true); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_span_copy_erasures WHERE team_id='team-a' AND subject='user-1'`).Scan(&logged); err != nil || logged != 1 {
		t.Fatal("erasure not logged for the analytics store engine", logged, err)
	}
}

func TestSpanRetentionDropsPartitionsAndKeepsAnnotatedTracesPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	old := today.AddDate(0, 0, -20)
	if err := s.EnsureSpanPartitions(ctx, []time.Time{old, old.AddDate(0, 0, 1), today}, 2); err != nil {
		t.Fatal(err)
	}
	kept := "11111111111111111111111111111111"
	plain := "22222222222222222222222222222222"
	recent := "33333333333333333333333333333333"
	queued := "44444444444444444444444444444444"
	queuedSpan := "55555555555555555555555555555555"
	rows := []SpanRow{
		spanTestRow("team-a", queued, "4444444444444441", "", SpanKindRequest, "req-queued", old.Add(3*time.Hour), time.Millisecond),
		spanTestRow("team-a", queuedSpan, "5555555555555551", "", SpanKindRequest, "req-queued-span", old.Add(3*time.Hour), time.Millisecond),
		spanTestRow("team-a", kept, "1111111111111111", "", SpanKindRequest, "req-kept", old.Add(time.Hour), time.Millisecond),
		spanTestRow("team-a", kept, "1111111111111112", "1111111111111111", SpanKindRouting, "req-kept", old.Add(time.Hour), time.Microsecond),
		spanTestRow("team-a", plain, "2222222222222221", "", SpanKindRequest, "req-plain", old.Add(2*time.Hour), time.Millisecond),
		spanTestRow("team-a", recent, "3333333333333331", "", SpanKindRequest, "req-recent", today.Add(time.Minute), time.Millisecond),
	}
	if _, err := s.WriteSpans(ctx, rows, 2000, 2); err != nil {
		t.Fatal(err)
	}
	// A person annotated req-kept: its trace outlives normal retention.
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_eval_scores(id,team_id,name,data_type,value,source,target_type,target_id,created_by) VALUES('sc1','team-a','helpful','numeric',1,'annotation','request','req-kept','reviewer')`); err != nil {
		t.Fatal(err)
	}
	// A trace and a span waiting in a review queue are kept
	// too, before anyone reviewed them; another team's queue keeps nothing
	// of this team.
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_eval_queues(id,team_id,name,score_names) VALUES('q1','team-a','review','{helpful}'),('q2','team-b','other','{helpful}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_eval_queue_items(queue_id,target_type,target_id,status) VALUES('q1','trace',$1,'pending'),('q1','span',$2,'pending'),('q2','trace',$3,'pending')`, queued, queuedSpan+"/5555555555555551", plain); err != nil {
		t.Fatal(err)
	}
	cutoff := today.AddDate(0, 0, -13)
	res, err := s.DropSpanPartitionsBefore(ctx, cutoff, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.DroppedPartitions) != 2 || res.RetainedSpans != 4 {
		t.Fatalf("%+v", res)
	}
	parts, err := s.SpanPartitions(ctx)
	if err != nil || len(parts) != 1 || !parts[0].Day.Equal(today) {
		t.Fatalf("partitions left %+v %v", parts, err)
	}
	if read, err := s.ReadTrace(ctx, kept, []string{"team-a"}); err != nil || len(read.Spans) != 2 || !read.Retained || read.Summary == nil {
		t.Fatalf("annotated trace %+v %v", read, err)
	}
	for _, id := range []string{queued, queuedSpan} {
		if read, err := s.ReadTrace(ctx, id, []string{"team-a"}); err != nil || len(read.Spans) != 1 || !read.Retained {
			t.Fatalf("queued trace %s %+v %v", id, read, err)
		}
	}
	if _, err := s.ReadTrace(ctx, plain, []string{"team-a"}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("a dropped trace is gone", err)
	}
	if _, err := s.TraceSummaryOf(ctx, "team-a", plain); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("its summary follows the retention", err)
	}
	if read, err := s.ReadTrace(ctx, recent, []string{"team-a"}); err != nil || len(read.Spans) != 1 {
		t.Fatal("a recent trace stays", err)
	}
	// Idempotent: a second pass drops nothing more.
	if res, err = s.DropSpanPartitionsBefore(ctx, cutoff, 10); err != nil || len(res.DroppedPartitions) != 0 {
		t.Fatal(res, err)
	}
	// The analytics store engine finds the same annotated
	// requests by their request log rows' time.
	for _, rid := range []string{"req-kept", "req-plain"} {
		if err := s.Record(ctx, UsageEvent{At: old.Add(time.Hour), RequestID: rid, Principal: "app", KeyID: "k", Team: "team-a", Operation: "chat", Model: "m", Provider: "p", Status: 200}); err != nil {
			t.Fatal(err)
		}
	}
	for rid, trace := range map[string]string{"req-queued": queued, "req-queued-span": queuedSpan} {
		if err := s.Record(ctx, UsageEvent{At: old.Add(time.Hour), RequestID: rid, TraceID: trace, Principal: "app", KeyID: "k", Team: "team-a", Operation: "chat", Model: "m", Provider: "p", Status: 200}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.AnnotatedRequestsBetween(ctx, old, old.AddDate(0, 0, 1), 100)
	sort.Slice(got, func(i, j int) bool { return got[i].RequestID < got[j].RequestID })
	// The first entry is the other team's queued trace, which the request
	// log does not hold for it: the engine looks its spans up by trace.
	if err != nil || len(got) != 4 || got[0] != (AnnotatedRequest{TeamID: "team-b", TraceID: plain}) || got[1].RequestID != "req-kept" || got[2].RequestID != "req-queued" || got[3].RequestID != "req-queued-span" || got[2].TeamID != "team-a" {
		t.Fatal("annotated requests", got, err)
	}
	if got, err = s.AnnotatedRequestsBetween(ctx, today, today.AddDate(0, 0, 1), 100); err != nil || len(got) != 1 || got[0].RequestID != "" {
		t.Fatal("annotated requests outside the window", got, err)
	}
}

// memorySpanSink is a read store in memory, for the copy pass.
type memorySpanSink struct {
	rows   map[int64]SpanCopyRow
	resets int
}

func (m *memorySpanSink) Reset(context.Context) error {
	m.rows, m.resets = map[int64]SpanCopyRow{}, m.resets+1
	return nil
}
func (m *memorySpanSink) Present(_ context.Context, ids []int64) (map[int64]bool, error) {
	out := map[int64]bool{}
	for _, id := range ids {
		_, out[id] = m.rows[id]
	}
	return out, nil
}
func (m *memorySpanSink) Insert(_ context.Context, rows []SpanCopyRow) error {
	for _, r := range rows {
		m.rows[r.CopyID] = r
	}
	return nil
}
func (m *memorySpanSink) Delete(_ context.Context, ids []int64) error {
	for _, id := range ids {
		delete(m.rows, id)
	}
	return nil
}

func TestSpanAnalyticsCopyPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	now := time.Now().UTC()
	if err := s.EnsureSpanPartitions(ctx, []time.Time{now}, 2); err != nil {
		t.Fatal(err)
	}
	trace := "44444444444444444444444444444444"
	r := spanTestRow("team-a", trace, "4444444444444441", "", SpanKindRequest, "req-copy", now, time.Millisecond)
	r.EndUser = "user-9"
	if _, err := s.WriteSpans(ctx, []SpanRow{r, spanTestRow("team-a", trace, "4444444444444442", "4444444444444441", SpanKindRouting, "req-copy", now, time.Microsecond)}, 2000, 2); err != nil {
		t.Fatal(err)
	}
	sink := &memorySpanSink{rows: map[int64]SpanCopyRow{}}
	opts := AnalyticsCopyOptions{BatchSize: 100, GapSettle: time.Millisecond}
	pass := func() AnalyticsCopyPass {
		t.Helper()
		p, err := s.CopySpansPass(ctx, sink, opts)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := pass(); !p.Enabled {
		t.Fatal("first pass enables", p)
	}
	// The truncate step waits until every transaction older than the
	// enable has ended; other tests' transactions on the same server can
	// hold the horizon for a moment.
	deadline := time.Now().Add(20 * time.Second)
	for len(sink.rows) < 2 && time.Now().Before(deadline) {
		if p := pass(); p.Waiting {
			time.Sleep(50 * time.Millisecond)
		}
	}
	if len(sink.rows) != 2 || sink.resets != 1 {
		t.Fatalf("copied %d resets %d", len(sink.rows), sink.resets)
	}
	// An erasure is a change: the copy deletes and inserts the current row.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = eraseSpanSubject(ctx, tx, endUserSubjectOf("end_user"), "team-a", "user-9", []string{"req-copy"}); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if p := pass(); p.Changed != 1 {
		t.Fatal("erasure not copied", p)
	}
	for _, row := range sink.rows {
		if row.EndUser != "" {
			t.Fatal("the copy still holds the erased end user")
		}
	}
	status, err := s.SpanCopyStatus(ctx)
	if err != nil || !status.Enabled || status.CopiedTotal < 2 {
		t.Fatal(status, err)
	}
	// The usage copy is untouched by the span stream.
	usage, err := s.AnalyticsCopyStatus(ctx)
	if err != nil || usage.Enabled {
		t.Fatal("the usage copy state is its own", usage, err)
	}
}

// The in-memory ledger (what the request wrote, carried on its recorder)
// values every span exactly as the read-back of the stored usage event,
// valuation and charge lines does: a fallback (partial, with an unknown
// first line), a single priced send, and no usage row at all (unknown,
// never zero).
func TestSpanLedgerInMemoryEqualsReadBackPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	if err := s.EnsureSpanPartitions(ctx, []time.Time{now}, 2); err != nil {
		t.Fatal(err)
	}
	usage := func(requestID string) int64 {
		var id int64
		if err := s.pool.QueryRow(ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms) VALUES($2,$1,'t','app','k1','team-a','chat','m','b',200,10) RETURNING id`, requestID, now).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err, sql)
		}
	}
	fb := usage("req-mem-fallback")
	exec(`INSERT INTO gateway_usage_valuations(usage_id,state,reason) VALUES($1,'partial','attempt_unknown')`, fb)
	exec(`INSERT INTO gateway_usage_charge_lines(usage_id,attempt,provider,model,outcome,status,final,state,reason,amount_usd,input_tokens,output_tokens) VALUES
 ($1,1,'a','m1','provider_error',500,false,'unknown','provider_error_unproven',NULL,NULL,NULL),
 ($1,2,'b','m2','answered',200,true,'known','priced',0.00042,12,7)`, fb)
	one := usage("req-mem-single")
	exec(`INSERT INTO gateway_usage_valuations(usage_id,state,reason,amount_usd) VALUES($1,'known','priced',0.0000063)`, one)
	twelve, seven, amount, single := int64(12), int64(7), "0.00042", "0.0000063"
	observers := map[string]*UsageRecordObserver{
		"req-mem-fallback": {UsageID: fb, Valued: true, State: "partial", Lines: []ChargeLine{
			{Attempt: 1, State: "unknown"}, {Attempt: 2, State: "known", AmountUSD: &amount, InputTokens: &twelve, OutputTokens: &seven, Final: true}}},
		"req-mem-single": {UsageID: one, Valued: true, State: "known", AmountUSD: &single},
		"req-mem-none":   nil,
	}
	build := func(requestID, trace string) []SpanRow {
		req := spanTestRow("team-a", trace, trace[:15]+"1", "", SpanKindRequest, requestID, now, time.Millisecond)
		a1 := spanTestRow("team-a", trace, trace[:15]+"2", req.SpanID, SpanKindProviderAttempt, requestID, now, time.Microsecond)
		a1.Attempt, a1.LLMCall, a1.CostState = i16(1), true, "unknown"
		rows := []SpanRow{req, a1}
		if requestID == "req-mem-fallback" {
			a2 := spanTestRow("team-a", trace, trace[:15]+"3", req.SpanID, SpanKindProviderAttempt, requestID, now, time.Microsecond)
			a2.Attempt, a2.LLMCall, a2.CostState = i16(2), true, "unknown"
			rows = append(rows, a2)
		}
		return rows
	}
	traces := map[string]string{"req-mem-fallback": "77777777777777777777777777777771", "req-mem-single": "77777777777777777777777777777772", "req-mem-none": "77777777777777777777777777777773"}
	for requestID, trace := range traces {
		// The read-back path writes the rows; the in-memory path values a copy.
		readBack := build(requestID, trace)
		res, err := s.WriteSpans(ctx, readBack, 2000, 2)
		if err != nil || res.LedgerReads != 1 {
			t.Fatal(requestID, res, err)
		}
		stored, err := s.ReadTrace(ctx, trace, []string{"team-a"})
		if err != nil {
			t.Fatal(err)
		}
		mem := build(requestID, trace)
		if o := observers[requestID]; o != nil {
			ApplyRequestLedger(mem, o)
		} else {
			ApplyNoLedger(mem)
		}
		byID := map[string]SpanRow{}
		for _, sp := range stored.Spans {
			byID[sp.SpanID] = sp
		}
		for _, m := range mem {
			got := byID[m.SpanID]
			if !m.CostResolved || got.CostState != m.CostState || (got.CostUSD == nil) != (m.CostUSD == nil) || got.CostUSD != nil && !sameRat(*got.CostUSD, *m.CostUSD) {
				t.Fatalf("%s %s: read back %s %v, in memory %s %v", requestID, m.Kind, got.CostState, got.CostUSD, m.CostState, m.CostUSD)
			}
			if m.Kind == SpanKindRequest && observers[requestID] != nil && (m.UsageID == nil || *m.UsageID != observers[requestID].UsageID) {
				t.Fatal("usage_id", m.UsageID)
			}
		}
	}
	// A batch of rows the requests valued themselves reads nothing back.
	mem := build("req-mem-single", "77777777777777777777777777777774")
	ApplyRequestLedger(mem, observers["req-mem-single"])
	if res, err := s.WriteSpans(ctx, mem, 2000, 2); err != nil || res.LedgerReads != 0 {
		t.Fatal(res, err)
	}
}

func sameRat(a, b string) bool {
	x, okx := new(big.Rat).SetString(a)
	y, oky := new(big.Rat).SetString(b)
	return okx && oky && x.Cmp(y) == 0
}
