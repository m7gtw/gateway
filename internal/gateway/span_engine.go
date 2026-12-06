package gateway

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// The span store engine (spans.engine): database writes spans to
// the transactional database (store.WriteSpans); analytics_store sends each
// batch straight to the analytics store, and every span read answers from
// there. The request path is the same for both: one non-blocking send to
// the writer's bounded queue. Only the writer's sink and the reads differ.
// Financial records, keys and authorization stay in the database: a span
// whose request did not carry its ledger cost is valued from the database,
// and the request log row remains the durable anchor of a trace read.

// errNoAnalyticsStore is a batch written while the analytics store could
// not be opened: the batch is dropped and counted like any failed write.
var errNoAnalyticsStore = evaltypes.ErrNoAnalyticsStore

// analyticsSpanSink is the writer's sink for spans.engine analytics_store.
type analyticsSpanSink struct {
	s  *Server
	db *store.Store
	// schema is set once the tables exist with the retention in force; a
	// failed write clears it, so a recreated database gets its tables back.
	schema atomic.Bool
}

func (s *Server) newSpanSink(db *store.Store) spanSink {
	if s.base.Spans.AnalyticsStoreEngine() {
		return &analyticsSpanSink{s: s, db: db}
	}
	return db
}

func (k *analyticsSpanSink) ch() (clickhousestore.SpanSink, error) {
	if k.s.analyticsStore == nil {
		return clickhousestore.SpanSink{}, errNoAnalyticsStore
	}
	return k.s.analyticsStore.Spans(), nil
}

// EnsureSpanPartitions has no partitions to create: the analytics store
// partitions by day itself. It makes sure the tables exist.
func (k *analyticsSpanSink) EnsureSpanPartitions(ctx context.Context, _ []time.Time, _ int) error {
	if k.schema.Load() {
		return nil
	}
	ch, err := k.ch()
	if err != nil {
		return err
	}
	if err := ch.EnsureEngineSchema(ctx, spanRetentionDays(k.s.config.Load())); err != nil {
		return err
	}
	k.schema.Store(true)
	return nil
}

// WriteSpans values the rows that did not carry their cost from the
// database's ledger, applies spans.max_spans_per_trace from the stored
// summary rows, and inserts the spans and the batch's summary rows. A
// failure writes the batch's spans at most (never a summary without them)
// and is dropped and counted by the writer.
func (k *analyticsSpanSink) WriteSpans(ctx context.Context, rows []store.SpanRow, maxPerTrace, connections int) (out store.SpanWriteResult, err error) {
	// As the database engine: a request under a span stored apart is
	// written holding the traces' ingest locks, and the call it serves is
	// taken out of the summary with the batch.
	if pairs := store.ExternalParentTraces(rows); len(pairs) > 0 && k.db != nil {
		err = k.db.WithTraceLocks(ctx, pairs, func() error {
			var e error
			out, e = k.writeSpans(ctx, rows, maxPerTrace, connections, pairs)
			return e
		})
		if store.IsTraceLockTimeout(err) {
			out, err = k.writeSpans(ctx, rows, maxPerTrace, connections, pairs)
			out.LockTimeouts++
		}
		return out, err
	}
	// Uploads (OTLP, transcripts) already hold their traces' ingest locks
	// while they read what is stored and write; the check below
	// drops what a repeated batch already stored.
	return k.writeSpans(ctx, rows, maxPerTrace, connections, nil)
}

func (k *analyticsSpanSink) writeSpans(ctx context.Context, rows []store.SpanRow, maxPerTrace, connections int, pairs [][2]string) (out store.SpanWriteResult, err error) {
	defer func() {
		if err != nil {
			k.schema.Store(false)
		}
	}()
	if len(rows) == 0 {
		return out, nil
	}
	ch, err := k.ch()
	if err != nil {
		return out, err
	}
	if k.db != nil {
		if out.LedgerReads, err = k.db.ResolveSpanCosts(ctx, rows, connections); err != nil {
			return out, ledgerReadError{err}
		}
	}
	// A span already stored is left out before anything is summed;
	// the tables exist before the check reads them.
	if err = k.EnsureSpanPartitions(ctx, nil, 0); err != nil {
		return out, err
	}
	if rows, err = ch.WithoutStoredSpans(ctx, rows); err != nil {
		return out, err
	}
	if len(rows) == 0 {
		return out, nil
	}
	var served []store.ServedSpan
	if len(pairs) > 0 {
		stored, err := ch.ServedCandidates(ctx, pairs)
		if err != nil {
			return out, err
		}
		served = store.NewlyServedAppSpans(stored, rows)
	}
	deltas := store.SummarizeTraceDeltasServed(rows, served)
	traces := make([]string, 0, len(deltas))
	for _, d := range deltas {
		traces = append(traces, d.TraceID)
	}
	stored, err := ch.StoredTraceSpans(ctx, traces)
	if err != nil {
		return out, err
	}
	kept, keptDeltas, over := store.AcceptTraceDeltas(rows, deltas, stored, maxPerTrace)
	out.OverTrace = over
	if len(over) > 0 {
		held := make(map[[2]string]bool, len(kept))
		for _, r := range kept {
			held[[2]string{r.TeamID, r.TraceID}] = true
		}
		out.DroppedTraces = map[[2]string]bool{}
		for _, r := range rows {
			if key := [2]string{r.TeamID, r.TraceID}; !held[key] {
				out.DroppedTraces[key] = true
			}
		}
	}
	if len(kept) == 0 {
		return out, nil
	}
	now := time.Now().UTC()
	for i := range keptDeltas {
		keptDeltas[i].WrittenAt = now
	}
	// The served spans are written again, marked served: the span table
	// keeps the last write of a span.
	held := make(map[[2]string]bool, len(kept))
	for _, r := range kept {
		held[[2]string{r.TeamID, r.TraceID}] = true
	}
	written := len(kept)
	kept = append(kept, store.ServedRows(served, func(team, trace string) bool { return held[[2]string{team, trace}] })...)
	if err = ch.WriteBatch(ctx, kept, keptDeltas, now); err != nil {
		return out, err
	}
	out.Written = written
	return out, nil
}

// ledgerReadError marks a failed ledger read-back (the database), so a
// batch failure is classed by the store that failed.
type ledgerReadError struct{ err error }

func (e ledgerReadError) Error() string { return e.err.Error() }
func (e ledgerReadError) Unwrap() error { return e.err }

// errorClass names a failed write for the status and the log.
func (k *analyticsSpanSink) errorClass(err error) string {
	if errors.Is(err, errNoAnalyticsStore) {
		return "analytics_store_unavailable"
	}
	if le := (ledgerReadError{}); errors.As(err, &le) {
		if errors.Is(err, context.DeadlineExceeded) {
			return "database_timeout"
		}
		return "database_error"
	}
	return "analytics_store_" + clickhousestore.ErrorClass(err)
}

// engineSpans is the analytics store's span tables, for the reads of the
// analytics store engine; an unopened store is an analytics store failure.
func (s *Server) engineSpans() (clickhousestore.SpanSink, error) {
	if s.analyticsStore == nil {
		return clickhousestore.SpanSink{}, &copyReadError{Err: errNoAnalyticsStore}
	}
	return s.analyticsStore.Spans(), nil
}

// engineSpansFor is engineSpans for a reader of teams (nil: unscoped): the
// analytics store holds no team catalogue, so the current organization of
// each team is read from the database and handed to the sink, whose
// team-scoped reads return only what a team recorded in it. A sink without
// them reads no row that names an organization.
func (s *Server) engineSpansFor(ctx context.Context, teams []string) (clickhousestore.SpanSink, error) {
	ch, err := s.engineSpans()
	if err != nil {
		return ch, err
	}
	orgs, err := s.store.CurrentOrganizations(ctx, teams)
	if err != nil {
		return ch, err
	}
	// A read names columns an older release's table lacks until the
	// schema is ensured (the summary rows' organization for a team-scoped
	// read; end_user_erased for every session read). The
	// writer ensures it on its first batch; a read that arrives first
	// (right after an upgrade) does it here, once per process.
	if s.base.Spans.AnalyticsStoreEngine() && !s.engineReadSchema.Load() {
		// A store that answers reads but refuses the change (a read-only
		// moment, a blocked ALTER) still serves the read when the column
		// is already there: the failure is logged and the read decides.
		if err := ch.EnsureEngineSchema(ctx, spanRetentionDays(s.config.Load())); err != nil {
			s.log.WarnContext(ctx, "span_engine_schema_failed", "error_class", clickhousestore.ErrorClass(err))
		} else {
			s.engineReadSchema.Store(true)
		}
	}
	return ch.In(orgs), nil
}

// readStoredTrace reads a trace from the selected engine, with its source.
// pgx.ErrNoRows when the reader sees no span of it. With the analytics
// store engine, a trace written before the switch is still read from the
// database (switching moves no data); an analytics store failure is a
// copyReadError (503 analytics_store_unavailable, never an absence).
func (s *Server) readStoredTrace(ctx context.Context, id string, teams []string) (store.TraceRead, string, error) {
	if !s.base.Spans.AnalyticsStoreEngine() {
		trace, err := s.store.ReadTrace(ctx, id, teams)
		return trace, spanSourceDatabase, err
	}
	ch, err := s.engineSpansFor(ctx, teams)
	if err != nil {
		return store.TraceRead{}, "", err
	}
	read, err := ch.ReadEngineTrace(ctx, id, teams, store.SpanTraceLimit)
	if err != nil {
		return store.TraceRead{}, "", &copyReadError{Err: err}
	}
	if len(read.Spans) == 0 {
		trace, err := s.store.ReadTrace(ctx, id, teams)
		return trace, spanSourceDatabase, err
	}
	return read, spanSourceAnalyticsStore, nil
}

// traceOfRequest finds a request's trace and request span in the selected
// engine, with its source; pgx.ErrNoRows when there is none.
func (s *Server) traceOfRequest(ctx context.Context, id string, teams []string) (traceID, spanID, source string, err error) {
	if !s.base.Spans.AnalyticsStoreEngine() {
		traceID, spanID, err = s.store.TraceOfRequest(ctx, id, teams)
		return traceID, spanID, spanSourceDatabase, err
	}
	ch, err := s.engineSpansFor(ctx, teams)
	if err != nil {
		return "", "", "", err
	}
	traceID, spanID, found, err := ch.TraceOfRequest(ctx, id, teams)
	if err != nil {
		return "", "", "", &copyReadError{Err: err}
	}
	if found {
		return traceID, spanID, spanSourceAnalyticsStore, nil
	}
	traceID, spanID, err = s.store.TraceOfRequest(ctx, id, teams)
	return traceID, spanID, spanSourceDatabase, err
}

// readStoredSpan reads one span from the selected engine.
func (s *Server) readStoredSpan(ctx context.Context, traceID, spanID string, teams []string) (store.SpanRow, error) {
	if !s.base.Spans.AnalyticsStoreEngine() {
		return s.store.ReadSpan(ctx, traceID, spanID, teams)
	}
	ch, err := s.engineSpansFor(ctx, teams)
	if err != nil {
		return store.SpanRow{}, err
	}
	sp, found, err := ch.ReadEngineSpan(ctx, traceID, spanID, teams)
	if err != nil {
		return store.SpanRow{}, &copyReadError{Err: err}
	}
	if found {
		return sp, nil
	}
	return s.store.ReadSpan(ctx, traceID, spanID, teams)
}

// engineStoreState is the storage half of /span-store for the analytics
// store engine, in the database engine's shape.
func (s *Server) engineStoreState(ctx context.Context) (store.SpanStoreStatus, error) {
	ch, err := s.engineSpans()
	if err != nil {
		return store.SpanStoreStatus{}, err
	}
	st, err := ch.State(ctx)
	if err != nil {
		return store.SpanStoreStatus{}, &copyReadError{Err: err}
	}
	parts := st.Partitions
	if parts == nil {
		parts = []store.SpanPartition{}
	}
	return store.SpanStoreStatus{Partitions: parts, OldestDay: st.OldestDay, NewestDay: st.NewestDay, EstimatedSpans: st.EstimatedSpans, EstimatedTraces: st.EstimatedTraces, RetainedTraces: st.RetainedTraces, LastWrittenAt: st.LastWrittenAt, SessionSummaries: st.Sessions}, nil
}

// runEngineSpanMaintenance is the hourly pass of the analytics store
// engine: the tables' TTL follows the retention in force (spans.retention_days,
// never longer than an active metadata retention), and the traces a person
// annotated or queued for review whose spans are within a day of expiring
// (or expired within the past week, the TTL acting lazily) are copied to
// the retained table, up to spans.retained_max_traces.
func (s *Server) runEngineSpanMaintenance(ctx context.Context, c *config.Config, now time.Time) {
	ch, err := s.engineSpans()
	if err != nil {
		return
	}
	days := spanRetentionDays(c)
	if err := ch.EnsureEngineSchema(ctx, days); err != nil {
		if ctx.Err() == nil {
			s.log.Warn("span_retention_failed", "engine", "analytics_store", "error_class", clickhousestore.ErrorClass(err))
		}
		return
	}
	max := c.Spans.Effective().RetainedMaxTraces
	if max <= 0 {
		return
	}
	from, to := now.AddDate(0, 0, -days-7), now.AddDate(0, 0, -days+1)
	annotated, err := s.store.AnnotatedRequestsBetween(ctx, from, to, 100000)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("span_retention_failed", "engine", "analytics_store", "error", err)
		}
		return
	}
	traces, full, err := ch.RetainTraces(ctx, annotated, max, from, to)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("span_retention_failed", "engine", "analytics_store", "error_class", clickhousestore.ErrorClass(err))
		}
		return
	}
	if traces > 0 {
		s.log.Info("span_retention", "engine", "analytics_store", "retained_traces", traces)
	}
	if full {
		s.log.Warn("span_retained_table_full", "retained_max_traces", max)
	}
}

// applyEngineErasures applies completed end-user erasures to the analytics
// store engine's spans, retained spans and summaries (lightweight deletes),
// then marks each applied; a failure leaves it for the next pass.
func (s *Server) applyEngineErasures(ctx context.Context) {
	if s.store == nil || s.analyticsStore == nil {
		return
	}
	ectx, cancel := s.backgroundStoreContext(ctx, time.Minute)
	defer cancel()
	pending, err := s.store.PendingSpanCopyErasures(ectx, 100)
	if err != nil {
		return
	}
	ch := s.analyticsStore.Spans()
	for _, e := range pending {
		if err := ch.EraseEngine(ectx, e.TeamID, e.SubjectKind, e.Subject); err != nil {
			if ctx.Err() == nil {
				s.log.Warn("span_erasure_failed", "engine", "analytics_store", "error_class", clickhousestore.ErrorClass(err))
			}
			return
		}
		// The subject's evaluation results there too, when that
		// table was ever created (no CREATE from the erasure pass).
		results := s.analyticsStore.Results()
		if exists, err := results.Exists(ectx); err != nil {
			return
		} else if !exists {
			// Nothing to erase.
		} else if err := results.Erase(ectx, e.TeamID, e.SubjectKind, e.Subject); err != nil {
			if ctx.Err() == nil {
				s.log.Warn("evaluation_erasure_failed", "engine", "analytics_store", "error_class", clickhousestore.ErrorClass(err))
			}
			return
		}
		if err := s.store.SpanCopyErasureApplied(ectx, e.Seq); err != nil {
			return
		}
	}
}
