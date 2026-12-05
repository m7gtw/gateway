package gateway

import (
	"context"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// discardSpanSink accepts every batch and keeps nothing.
type discardSpanSink struct{}

func (discardSpanSink) EnsureSpanPartitions(context.Context, []time.Time, int) error { return nil }
func (discardSpanSink) WriteSpans(_ context.Context, rows []store.SpanRow, _, _ int) (store.SpanWriteResult, error) {
	return store.SpanWriteResult{Written: len(rows)}, nil
}

// attachBenchSpanStore gives the benchmark a writer whose queue holds every
// request of the run and is never drained: allocs/op then counts only what
// the request path does (collection and the enqueue), not the writer.
func attachBenchSpanStore(b *testing.B, s *Server) {
	b.Helper()
	s.spans = newSpanWriter(s, discardSpanSink{}, config.SpanStoreWriter{QueueSize: config.SpanMaxQueueSize, BatchSize: 500, Flush: time.Second, MaxConnections: 1})
}
