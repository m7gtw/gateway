package gateway

import (
	"context"
	"encoding/binary"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Why a request or a trace has no stored spans. The request log
// row is the durable anchor: it is never sampled and outlives the span
// store's retention, so a read that finds no spans says what happened to
// them instead of "not found": the analytics store copy still holds them
// (read from there), the retention removed them, sampling dropped them, or
// they were never stored (the request predates the span store, or its
// spans were dropped and counted).

// Span states of a request or trace read.
const (
	spanStateStored         = "stored"
	spanStateAnalyticsStore = "stored_in_analytics_store"
	spanStateExpired        = "expired"
	spanStateSampledOut     = "sampled_out"
	spanStateNotStored      = "not_stored"
)

// Span sources of a trace read.
const (
	spanSourceDatabase       = "database"
	spanSourceAnalyticsStore = "analytics_store"
)

// spanHeadKept is the head sampling decision for a trace: a keyed hash of
// the trace ID compared with the rate, the same on every replica.
func (s *Server) spanHeadKept(traceID string, rate float64) bool {
	if rate >= 1 {
		return true
	}
	if rate <= 0 {
		return false
	}
	digest := s.routingDigest([]byte("span-sample-v1\x00" + traceID))
	return float64(binary.BigEndian.Uint64(digest[:8])>>11)/float64(1<<53) < rate
}

// spanAbsence classifies a request log row whose trace has no stored spans
// in the database: past the retention, sampled out by the current
// sample_rate, or not stored.
func (s *Server) spanAbsence(c *config.Config, anchor store.RequestAnchor, now time.Time) string {
	days := spanRetentionDays(c)
	if days > 0 && anchor.OccurredAt.Before(now.AddDate(0, 0, -days)) {
		return spanStateExpired
	}
	p := c.Spans.Effective()
	// A request a keep_always rule keeps was not sampled out: its spans
	// were dropped (and counted) or never collected.
	// (A retried request had a failed attempt: the error rule keeps it.)
	if p.Keeps(config.SpanKeepError) && (failedStatus(anchor.Status, anchor.ErrorCode) || anchor.Attempts > 1) || p.Keeps(config.SpanKeepFallback) && anchor.Attempts > 1 ||
		p.Keeps(config.SpanKeepGuardrailFlagged) && anchor.GuardrailBlocked {
		return spanStateNotStored
	}
	if anchor.TraceID != "" && !s.spanHeadKept(anchor.TraceID, p.SampleRate) {
		return spanStateSampledOut
	}
	return spanStateNotStored
}

// spanAbsenceProblem answers a trace read that found no spans, naming why.
func spanAbsenceProblem(w http.ResponseWriter, c *config.Config, state string) {
	switch state {
	case spanStateExpired:
		problem(w, 404, "spans_expired", "The spans of this request were removed after the span store's retention ("+strconv.Itoa(spanRetentionDays(c))+" days); its request log row, ledger and receipts remain")
	case spanStateSampledOut:
		problem(w, 404, "spans_sampled_out", "The span store sampled this trace out (spans.sample_rate); its request log row and ledger remain")
	default:
		problem(w, 404, "trace_not_found", "No stored spans for this request")
	}
}

// copiedTrace reads a trace from the analytics store copy, when the copy is
// on: the spans the database's retention already dropped. Team filtering
// runs in the query, as in the database read.
func (s *Server) copiedTrace(ctx context.Context, c *config.Config, traceID string, teams []string) ([]store.SpanRow, bool, error) {
	if s.analyticsStore == nil || !s.spanCopyWanted(c.Features) {
		return nil, false, nil
	}
	// The copy names each span's organization, the database the teams'.
	orgs, err := s.store.CurrentOrganizations(ctx, teams)
	if err != nil {
		return nil, false, err
	}
	rows, err := s.analyticsStore.Spans().In(orgs).ReadTrace(ctx, traceID, teams, store.SpanTraceLimit)
	if err != nil {
		return nil, false, err
	}
	truncated := len(rows) > store.SpanTraceLimit
	if truncated {
		rows = rows[:store.SpanTraceLimit]
	}
	return rows, truncated, nil
}

// copyReadError marks a failed read of the analytics store copy, answered
// 503 analytics_store_unavailable like a trace read.
type copyReadError = evaltypes.CopyReadError

// requestSpanOf is the request span of requestID among rows (the latest).
func requestSpanOf(rows []store.SpanRow, requestID string) (store.SpanRow, bool) {
	var out store.SpanRow
	found := false
	for _, r := range rows {
		if r.Kind == store.SpanKindRequest && r.RequestID == requestID && (!found || r.StartedAt.After(out.StartedAt)) {
			out, found = r, true
		}
	}
	return out, found
}

// requestSpanState explains a request whose spans the database does not
// hold: the copy's trace when it still has it, else why there are none.
// The anchor lookup failing other than "no row" is an error.
func (s *Server) requestSpanState(ctx context.Context, c *config.Config, requestID string, teams []string) (state string, traceID, spanID string, err error) {
	anchor, err := s.store.RequestAnchorOf(ctx, requestID, teams)
	if errors.Is(err, pgx.ErrNoRows) {
		return spanStateNotStored, "", "", nil
	}
	if err != nil {
		return "", "", "", err
	}
	if anchor.TraceID != "" {
		rows, _, cerr := s.copiedTrace(ctx, c, anchor.TraceID, teams)
		if cerr != nil {
			// The copy may hold the spans: an unreadable copy is an error,
			// never an absence.
			return "", "", "", &copyReadError{Err: cerr}
		}
		if sp, ok := requestSpanOf(rows, requestID); ok {
			return spanStateAnalyticsStore, sp.TraceID, sp.SpanID, nil
		}
	}
	return s.spanAbsence(c, anchor, time.Now()), anchor.TraceID, "", nil
}
