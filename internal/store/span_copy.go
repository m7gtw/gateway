package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

// The analytics store copy of the spans (analytics_store_spans):
// the usage events' cursor, gap and change-log pass over gateway_spans,
// keyed by copy_id (a sequence, so it has the same commit-order gaps as a
// BIGSERIAL). A dropped partition is not a change: the copy keeps spans for
// analytics_store.spans_retention_days, past the database's retention.

// SpanCopyRow is one span as the copy reads it.
type SpanCopyRow struct {
	CopyID int64
	SpanRow
}

const spanCopyRowColumns = `copy_id,` + spanSelectColumns

var spanCopyStream = copyStream[SpanCopyRow]{
	state: "gateway_span_copy_state", gaps: "gateway_span_copy_gaps", changes: "gateway_span_copy_changes", cursor: "cursor_id",
	after: `SELECT ` + spanCopyRowColumns + ` FROM gateway_spans WHERE copy_id > $1 ORDER BY copy_id LIMIT $2`,
	// One index range scan per open range, as for the usage events.
	gapRows: `SELECT e.* FROM (SELECT from_id,to_id FROM gateway_span_copy_gaps OFFSET 0) g
 CROSS JOIN LATERAL (SELECT ` + spanCopyRowColumns + ` FROM gateway_spans WHERE copy_id BETWEEN g.from_id AND g.to_id OFFSET 0) e ORDER BY 1 LIMIT $1`,
	byIDs:        `SELECT ` + spanCopyRowColumns + ` FROM gateway_spans WHERE copy_id=ANY($1::bigint[]) ORDER BY copy_id`,
	pendingCount: `(SELECT count(*) FROM (SELECT 1 FROM gateway_spans e WHERE e.copy_id>st.cursor_id LIMIT 100001) p)`,
	scan:         scanSpanCopyRow,
	id:           func(r SpanCopyRow) int64 { return r.CopyID },
}

func scanSpanCopyRow(rows pgx.Rows) (SpanCopyRow, error) {
	var r SpanCopyRow
	var tags, attrs, events, links []byte
	err := rows.Scan(&r.CopyID, &r.TraceID, &r.SpanID, &r.ParentSpanID, &r.TraceSource, &r.CallerTraceID, &r.CallerParentSpanID, &r.RequestID, &r.Attempt, &r.Kind, &r.Subkind, &r.Name, &r.Origin, &r.StartedAt, &r.DurationUS, &r.Status, &r.HTTPStatus, &r.ErrorCode,
		&r.Model, &r.Provider, &r.ProviderModel, &r.InputTokens, &r.OutputTokens, &r.CacheReadTokens, &r.CacheWriteTokens, &r.ReasoningTokens, &r.CostState, &r.CostUSD, &r.KeyID, &r.Principal, &r.SessionID, &r.EndUser,
		&r.CustomerOrg, &r.CustomerTeam, &r.CustomerMember, &tags, &r.CaptureID, &attrs, &events, &links, &r.WrittenAt, &r.TeamID, &r.OrganizationID)
	if err != nil {
		return r, err
	}
	if len(tags) > 0 {
		_ = json.Unmarshal(tags, &r.Tags)
	}
	r.Attributes, r.Events, r.Links = attrs, events, links
	return r, nil
}

// SpanCopySink is the read store side of the span copy.
type SpanCopySink = copySink[SpanCopyRow]

// CopySpansPass runs one pass of the span copy into sink.
func (s *Store) CopySpansPass(ctx context.Context, sink SpanCopySink, o AnalyticsCopyOptions) (AnalyticsCopyPass, error) {
	return copyPass(ctx, s, spanCopyStream, o, func(pgx.Tx) copySink[SpanCopyRow] { return sink })
}

// DisableSpanCopy turns the span change log off once no pass ran for idle.
func (s *Store) DisableSpanCopy(ctx context.Context, idle time.Duration) (bool, error) {
	return disableCopy(ctx, s, spanCopyStream.state, spanCopyStream.gaps, spanCopyStream.changes, idle)
}

// RecordSpanCopyError keeps the class of the latest failed span pass.
func (s *Store) RecordSpanCopyError(ctx context.Context, class string) error {
	return recordCopyError(ctx, s, spanCopyStream.state, class)
}

// SpanCopyStatus is the state of the span copy for the status view.
func (s *Store) SpanCopyStatus(ctx context.Context) (AnalyticsCopyStatus, error) {
	return copyStatus(ctx, s, spanCopyStream.state, spanCopyStream.cursor, spanCopyStream.gaps, spanCopyStream.changes, spanCopyStream.pendingCount)
}

// UsageRecordObserver receives, on the request's own goroutine, the usage
// row the request just wrote: its identifier and the valuation with its
// charge lines exactly as stored. The span writer then knows
// the ledger cost of the request and of each provider attempt without
// reading them back. The caller uses it only when the write returned no
// error; UsageID 0 means the write did not report one (an idempotent
// repeat, or a store path without valuation), and the writer reads the
// ledger for that request instead.
type UsageRecordObserver struct {
	UsageID int64
	Valued  bool
	// State, Reason, AmountUSD, Rate and Lines are the stored valuation's:
	// Rate is the price-book or catalog entry that valued the final send.
	State     string
	Reason    string
	AmountUSD *string
	Rate      *RateSnapshot
	Lines     []ChargeLine
}

// UsageObserverKey is the context key of a *UsageRecordObserver. A caller
// sets it with its own context node, so observing costs no allocation.
type UsageObserverKey struct{}

func observeUsageRecord(ctx context.Context, usageID int64, v *UsageValuation) {
	o, _ := ctx.Value(UsageObserverKey{}).(*UsageRecordObserver)
	if o == nil {
		return
	}
	o.UsageID = usageID
	if v != nil {
		o.Valued, o.State, o.Reason, o.AmountUSD, o.Rate, o.Lines = true, v.State, v.Reason, v.AmountUSD, v.Rate, v.Lines
	}
}

// clearUsageObserver forgets an earlier observation: a write that is tried
// again (the single charge's fallback) must never leave the identifier of a
// rolled-back insert behind.
func clearUsageObserver(ctx context.Context) {
	if o, _ := ctx.Value(UsageObserverKey{}).(*UsageRecordObserver); o != nil {
		*o = UsageRecordObserver{}
	}
}
