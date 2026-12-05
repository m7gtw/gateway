package store

import (
	"context"
	"math"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// The analytics store span engine (spans.engine analytics_store):
// the span writer sends batches straight to the analytics store, so the
// summaries a batch adds are computed here once, the same way the database
// upserts fold them, and the analytics store keeps one summary row per
// trace and batch that a read folds back (FoldTraceSummary). The ledger
// stays in the database: a request that did not carry its cost is valued
// from the database, as for the database engine.

// TraceSummaryDelta is what one batch adds to one trace's summary.
type TraceSummaryDelta struct {
	TeamID, TraceID string
	// OrganizationID is the organization named on the batch's spans.
	OrganizationID                       string
	FirstAt, LastAt                      time.Time
	RootSpanID, RootRequestID, RootName  string
	RootOrigin                           string
	Spans, Requests, LLMCalls, ToolCalls int
	Errors, CacheHits, GuardrailFlags    int
	DroppedSpans                         int
	FellBack                             bool
	CostState                            string
	CostUSD                              *string
	InputTokens, OutputTokens            *int64
	Models                               []string
	SessionID, EndUser, Origin           string
	ParentSessionID, Agent               string
	// EndUserErased marks a summary row rewritten by an end user erasure:
	// the analytics store keeps the session of an erased end user with no
	// end user, as the database does, rather than handing it to the next.
	EndUserErased bool
	WrittenAt     time.Time
}

// SummarizeTraceDeltas is the batch's summary rows, one per team and trace
// in the fixed key order: the deltas the database engine upserts.
func SummarizeTraceDeltas(rows []SpanRow) []TraceSummaryDelta {
	return summarizeDeltas(traceDeltas(rows))
}

func summarizeDeltas(deltas []*traceDelta) []TraceSummaryDelta {
	out := make([]TraceSummaryDelta, len(deltas))
	for i, d := range deltas {
		out[i] = TraceSummaryDelta{TeamID: d.team, OrganizationID: d.organization, TraceID: d.trace, FirstAt: d.first, LastAt: d.last, RootSpanID: d.rootSpan, RootRequestID: d.rootRequest, RootName: d.rootName, RootOrigin: d.rootOrigin,
			Spans: d.spans, Requests: d.requests, LLMCalls: d.llm, ToolCalls: d.tools, Errors: d.errs, CacheHits: d.cacheHits, GuardrailFlags: d.flags, DroppedSpans: d.dropped, FellBack: d.fellBack,
			CostState: d.costState, InputTokens: d.input, OutputTokens: d.output, Models: d.models, SessionID: d.session, EndUser: d.endUser, Origin: d.origin, ParentSessionID: d.parentSession, Agent: d.agent}
		if len(d.costs) > 0 {
			v := addDecimals(d.costs)
			out[i].CostUSD = &v
		}
	}
	return out
}

// FoldTraceSummary folds a trace's summary rows, oldest write first, with
// the rules of the database's upsert (traceSummaryUpsert): counts add, the
// root moves to an earlier application request, costs add exactly, the
// first session and end user stay, at most 16 models.
func FoldTraceSummary(deltas []TraceSummaryDelta) (TraceSummary, bool) {
	if len(deltas) == 0 {
		return TraceSummary{}, false
	}
	sort.SliceStable(deltas, func(i, j int) bool { return deltas[i].WrittenAt.Before(deltas[j].WrittenAt) })
	d0 := deltas[0]
	t := TraceSummary{TraceID: d0.TraceID, FirstAt: d0.FirstAt, LastAt: d0.LastAt, RootSpanID: d0.RootSpanID, RootRequestID: d0.RootRequestID, RootName: d0.RootName, Origin: d0.Origin, UpdatedAt: d0.WrittenAt, CostState: "none", Models: []string{}}
	rootOrigin := d0.RootOrigin
	for i, d := range deltas {
		if i > 0 {
			better := d.RootSpanID != "" && (t.RootSpanID == "" || rootOrigin == "helper" && d.RootOrigin != "helper" || d.FirstAt.Before(t.FirstAt) && (d.RootOrigin != "helper" || rootOrigin == "helper"))
			if better {
				t.RootSpanID, t.RootRequestID, t.RootName, t.Origin, rootOrigin = d.RootSpanID, d.RootRequestID, d.RootName, d.Origin, d.RootOrigin
			}
			if d.FirstAt.Before(t.FirstAt) {
				t.FirstAt = d.FirstAt
			}
			if d.LastAt.After(t.LastAt) {
				t.LastAt = d.LastAt
			}
			if d.WrittenAt.After(t.UpdatedAt) {
				t.UpdatedAt = d.WrittenAt
			}
		}
		t.Spans += d.Spans
		t.Requests += d.Requests
		t.LLMCalls += d.LLMCalls
		t.ToolCalls += d.ToolCalls
		t.Errors += d.Errors
		t.FellBack = t.FellBack || d.FellBack
		t.CacheHits += d.CacheHits
		t.GuardrailFlags += d.GuardrailFlags
		t.DroppedSpans += d.DroppedSpans
		t.CostState = mergeCostState(t.CostState, d.CostState)
		if d.CostUSD != nil {
			if t.CostUSD == nil {
				v := *d.CostUSD
				t.CostUSD = &v
			} else {
				v := addDecimals([]string{*t.CostUSD, *d.CostUSD})
				t.CostUSD = &v
			}
		}
		t.InputTokens, t.OutputTokens = addInt(t.InputTokens, d.InputTokens), addInt(t.OutputTokens, d.OutputTokens)
		for _, m := range d.Models {
			if !containsText(t.Models, m) {
				t.Models = append(t.Models, m)
			}
		}
		if t.SessionID == "" {
			t.SessionID = d.SessionID
		}
		if t.EndUser == "" {
			t.EndUser = d.EndUser
		}
	}
	sort.Strings(t.Models)
	if len(t.Models) > 16 {
		t.Models = t.Models[:16]
	}
	if t.Origin == "" {
		t.Origin = "app"
	}
	return t, true
}

// ResolveSpanCosts values the request and attempt rows of a batch that did
// not carry their ledger cost (a failed or repeated usage write) from the
// database's ledger, in a read-only transaction of the span writer's own
// pool: the analytics store engine never moves money out of the database.
func (s *Store) ResolveSpanCosts(ctx context.Context, rows []SpanRow, connections int) (int, error) {
	need := false
	for _, r := range rows {
		if !r.CostResolved && r.RequestID != "" && (r.Kind == SpanKindRequest || r.Kind == SpanKindProviderAttempt) {
			need = true
			break
		}
	}
	if !need {
		return 0, nil
	}
	pool, err := s.spanPool.get(ctx, s.pool, connections)
	if err != nil {
		return 0, err
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(context.Background())
	return resolveSpanCosts(ctx, tx, rows)
}

// AcceptTraceDeltas applies spans.max_spans_per_trace as the database's
// upsert does: a trace whose stored summary already holds maxPerTrace spans
// takes nothing of the batch, a trace below it takes the whole batch. It
// returns the accepted rows, the accepted deltas and the left-out spans by
// kind.
func AcceptTraceDeltas(rows []SpanRow, deltas []TraceSummaryDelta, stored map[[2]string]int, maxPerTrace int) ([]SpanRow, []TraceSummaryDelta, map[string]int) {
	if maxPerTrace <= 0 {
		maxPerTrace = math.MaxInt32
	}
	full := map[[2]string]bool{}
	keptDeltas := deltas[:0:0]
	for _, d := range deltas {
		k := [2]string{d.TeamID, d.TraceID}
		if stored[k] >= maxPerTrace {
			full[k] = true
			continue
		}
		keptDeltas = append(keptDeltas, d)
	}
	if len(full) == 0 {
		return rows, keptDeltas, nil
	}
	over := map[string]int{}
	kept := rows[:0:0]
	for _, r := range rows {
		if full[[2]string{r.TeamID, r.TraceID}] {
			over[r.Kind]++
			continue
		}
		kept = append(kept, r)
	}
	return kept, keptDeltas, over
}

// RebuildTraceDeltas is the summary rows of whole traces recomputed from
// their stored spans (the summary rebuild of the analytics store engine):
// the summary inputs a span keeps in its attributes are read back first.
func RebuildTraceDeltas(spans []SpanRow) []TraceSummaryDelta {
	restoreSummaryFacts(spans)
	return SummarizeTraceDeltas(spans)
}

// SetSpanEngineAnalyticsStore records that spans live in the analytics
// store, so completed end-user erasures are logged for it.
func (s *Store) SetSpanEngineAnalyticsStore(on bool) { s.spanEngineAnalytics.Store(on) }

// AnnotatedRequest is a request a person annotated or queued for review,
// or (RequestID empty) a trace waiting in a review queue that the request
// log does not hold.
type AnnotatedRequest struct{ TeamID, RequestID, TraceID string }

// AnnotatedRequestsBetween lists the requests made in [from, to) that a
// person annotated (a human score) or queued for review, at most limit: the
// traces the analytics store engine keeps past its retention, as the
// database engine's retained table does.
func (s *Store) AnnotatedRequestsBetween(ctx context.Context, from, to time.Time, limit int) ([]AnnotatedRequest, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT a.team_id,a.target_id FROM (
 SELECT sc.team_id,sc.target_id FROM gateway_eval_scores sc WHERE sc.target_type='request' AND sc.source IN('annotation','human')
 UNION SELECT sc.team_id,sc.request_id FROM gateway_eval_scores sc WHERE sc.request_id IS NOT NULL AND sc.source='human'
 UNION SELECT qq.team_id,qi.target_id FROM gateway_eval_queue_items qi JOIN gateway_eval_queues qq ON qq.id=qi.queue_id WHERE qi.target_type='request'
 UNION SELECT qq.team_id,ue.request_id FROM gateway_eval_queue_items qi JOIN gateway_eval_queues qq ON qq.id=qi.queue_id JOIN gateway_usage_events ue ON ue.trace_id=split_part(qi.target_id,'/',1) AND ue.team=qq.team_id WHERE qi.target_type IN('trace','span')) a
 WHERE EXISTS(SELECT 1 FROM gateway_usage_events e WHERE e.request_id=a.target_id AND e.team=a.team_id AND e.occurred_at>=$1 AND e.occurred_at<$2)
 LIMIT $3`, from, to, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AnnotatedRequest
	for rows.Next() {
		var a AnnotatedRequest
		if err := rows.Scan(&a.TeamID, &a.RequestID); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Traces and spans queued for review whose trace the request log does
	// not hold (uploaded spans): the engine finds which of them fall in
	// the window by their spans.
	queued, err := s.pool.Query(ctx, `SELECT qq.team_id,split_part(qi.target_id,'/',1) FROM gateway_eval_queue_items qi JOIN gateway_eval_queues qq ON qq.id=qi.queue_id WHERE qi.target_type IN('trace','span') AND qi.created_at>=$2::timestamptz-interval '400 days' AND NOT EXISTS(SELECT 1 FROM gateway_usage_events ue WHERE ue.trace_id=split_part(qi.target_id,'/',1) AND ue.team=qq.team_id) GROUP BY 1,2 ORDER BY max(qi.created_at) DESC LIMIT $1`, limit, from)
	if err != nil {
		return nil, err
	}
	defer queued.Close()
	for queued.Next() {
		var a AnnotatedRequest
		if err := queued.Scan(&a.TeamID, &a.TraceID); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, queued.Err()
}
