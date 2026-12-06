package gateway

import (
	"context"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// The analytics store copy of the spans (analytics_store_spans):
// the usage copy's loop over the span stream. PostgreSQL stays the source
// of truth and serves every single-trace read; the copy is for the trace
// lists and aggregates of later slices and keeps spans for
// analytics_store.spans_retention_days.

// classifiedSpanSink marks read store failures so a pass error is classed
// as the analytics store or the database.
type classifiedSpanSink struct{ k clickhousestore.SpanSink }

func (c classifiedSpanSink) Reset(ctx context.Context) error { return wrapSink(c.k.Reset(ctx)) }
func (c classifiedSpanSink) Present(ctx context.Context, ids []int64) (map[int64]bool, error) {
	m, err := c.k.Present(ctx, ids)
	return m, wrapSink(err)
}
func (c classifiedSpanSink) Insert(ctx context.Context, rows []store.SpanCopyRow) error {
	return wrapSink(c.k.Insert(ctx, rows))
}
func (c classifiedSpanSink) Delete(ctx context.Context, ids []int64) error {
	return wrapSink(c.k.Delete(ctx, ids))
}

func (s *Server) applySpanCopyErasures(ctx context.Context, sink classifiedSpanSink) error {
	pending, err := s.store.PendingSpanCopyErasures(ctx, 100)
	if err != nil {
		return err
	}
	for _, e := range pending {
		if err := wrapSink(sink.k.Erase(ctx, e.TeamID, e.SubjectKind, e.Subject)); err != nil {
			return err
		}
		if err := s.store.SpanCopyErasureApplied(ctx, e.Seq); err != nil {
			return err
		}
	}
	return nil
}

// spanCopyWanted: the copy runs with its flag, and only for the database
// engine (with spans.engine analytics_store the spans are written there
// already, so the flag has nothing to copy).
func (s *Server) spanCopyWanted(features map[string]bool) bool {
	return features["analytics_store_spans"] && features["span_store"] && !s.base.Spans.AnalyticsStoreEngine()
}

// startSpanCopy runs the span copy until ctx ends. Without the
// analytics_store block it only turns the span change log off, so it
// cannot grow unread.
func (s *Server) startSpanCopy(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	if s.store == nil {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		defer corekit.RecoverWorker(s.log, "startSpanCopy")
		if s.analyticsStore == nil {
			if s.base.AnalyticsStore.Configured() {
				return
			}
			for {
				c, cancel := s.backgroundStoreContext(ctx, 30*time.Second)
				if changed, err := s.store.DisableSpanCopy(c, copyAbandonedAfter); err == nil && changed {
					s.log.Info("span_copy_disabled", "reason", "not_configured")
				}
				cancel()
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Minute):
				}
			}
		}
		e := s.base.AnalyticsStore.Effective()
		opts := store.AnalyticsCopyOptions{BatchSize: e.BatchSize, GapGrace: e.GapGrace}
		sink := classifiedSpanSink{s.analyticsStore.Spans()}
		schema, failing, wait := false, "", time.Duration(0)
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			wait = e.Interval
			c := s.config.Load()
			if !s.spanCopyWanted(c.Features) {
				dctx, cancel := context.WithTimeout(ctx, e.QueryTimeout)
				if changed, err := s.store.DisableSpanCopy(dctx, copyUnwantedAfter); err == nil && changed {
					s.log.Info("span_copy_disabled", "reason", "no_purpose")
				}
				cancel()
				schema = false
				continue
			}
			if s.Panicked() || s.stopping() {
				continue
			}
			pctx, cancel := context.WithTimeout(ctx, 4*e.QueryTimeout)
			var err error
			if !schema {
				if err = sink.k.EnsureSchema(pctx); err != nil {
					err = copySinkError{err}
				}
				schema = err == nil
			}
			var pass store.AnalyticsCopyPass
			if err == nil {
				pass, err = s.store.CopySpansPass(pctx, sink, opts)
			}
			// Completed end-user erasures reach the copy too, including spans
			// the database no longer holds.
			if err == nil {
				err = s.applySpanCopyErasures(pctx, sink)
			}
			cancel()
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				class := copyErrorClass(err)
				if strings.HasPrefix(class, "clickhouse_") {
					s.noteReadStoreFailure()
				}
				rctx, rdone := s.backgroundStoreContext(ctx, 5*time.Second)
				_ = s.store.RecordSpanCopyError(rctx, class)
				rdone()
				if class != failing {
					s.log.Warn("span_copy_failed", "class", class)
					failing = class
				}
				continue
			}
			if failing != "" {
				s.log.Info("span_copy_recovered", "previous_class", failing)
				failing = ""
			}
			if pass.Enabled {
				s.log.Info("span_copy_enabled", "action", "full_copy")
			}
			if pass.More || pass.Enabled || pass.Truncated {
				wait = 0
			}
		}
	}()
	return done
}
