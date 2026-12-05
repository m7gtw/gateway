package gateway

import (
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

// TestSpanBatchWrittenTwiceAnalyticsStore: with spans in the
// analytics store, the same batch written twice (an OTLP client's retry)
// leaves one span and one count in the trace summaries.
func TestSpanBatchWrittenTwiceAnalyticsStore(t *testing.T) {
	l := newTracingLab(t, true, false)
	ctx := t.Context()
	sink := l.s.newSpanSink(l.db)
	at := time.Now().UTC().Truncate(time.Millisecond)
	trace := strings.Repeat("d", 32)
	cost := "0.0001"
	in, out := int64(11), int64(7)
	r := store.SpanRow{TeamID: l.acmeTeam, TraceID: trace, SpanID: strings.Repeat("2", 16), Kind: store.SpanKindRequest, Name: "chat", RequestID: "ch-repeat", StartedAt: at, DurationUS: 300000, Status: "ok", Origin: "app",
		CostResolved: true, CostState: "known", CostUSD: &cost, InputTokens: &in, OutputTokens: &out}
	for i := 0; i < 2; i++ {
		if _, err := sink.WriteSpans(ctx, []store.SpanRow{r}, 10000, 2); err != nil {
			t.Fatal(i, err)
		}
	}
	ch := l.s.analyticsStore.Spans()
	got, err := ch.WithoutStoredSpans(ctx, []store.SpanRow{r})
	if err != nil || len(got) != 0 {
		t.Fatalf("the span must be stored: %d %v", len(got), err)
	}
	spans, requests, tokens, err := ch.SummedTrace(ctx, trace)
	if err != nil {
		t.Fatal(err)
	}
	if requests != 1 || tokens != 11 {
		t.Fatalf("summary rows %d, requests %d, input tokens %d; want 1 request and 11 tokens", spans, requests, tokens)
	}
}
