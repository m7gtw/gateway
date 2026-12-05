package gateway

import (
	"context"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// With spans.engine analytics_store and no reachable analytics
// store, a batch is dropped and counted under its own class, and the
// request path never waits; the database engine keeps the store as sink.
func TestSpanEngineAnalyticsStoreUnavailableDropsAndCounts(t *testing.T) {
	s := fixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["span_store"] = true })
	if _, ok := s.newSpanSink(nil).(*analyticsSpanSink); ok {
		t.Fatal("the database engine must write to the database")
	}
	s.base.Spans.Engine = config.SpanEngineAnalyticsStore
	sink, ok := s.newSpanSink(nil).(*analyticsSpanSink)
	if !ok {
		t.Fatal("the analytics store engine must write to the analytics store")
	}
	s.spans = newSpanWriter(s, sink, config.SpanStoreWriter{QueueSize: 64, BatchSize: 1, Flush: 10 * time.Millisecond, MaxConnections: 1})
	s.spans.start()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = s.spans.shutdown(ctx)
	}()
	started := time.Now()
	for i := 0; i < 3; i++ {
		s.spans.offer(sealedRecorder("t1"))
	}
	if time.Since(started) > 100*time.Millisecond {
		t.Fatal("the request path waited")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		snap := s.spans.snapshot()
		if snap.Spans[store.SpanKindRequest][spanResultWriteFailed] >= 1 && snap.LastError == "analytics_store_unavailable" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%+v", snap)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
