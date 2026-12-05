package gateway

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"

	"github.com/jackc/pgx/v5"
)

// BenchmarkSpanWriterFlushPostgres is the writer's half of the span store:
// building the rows of chat requests (a routing decision and one
// priced attempt each, with their usage rows in the ledger) and writing them
// in batches of 500 to PostgreSQL. ns/op and allocs/op are per request.
func BenchmarkSpanWriterFlushPostgres(b *testing.B) {
	db, url := isolatedPostgresStore(b)
	s := New(&config.Config{Version: 1, Features: map[string]bool{"span_store": true}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.SetStore(db, 0)
	w := newSpanWriter(s, db, config.SpanStoreWriter{QueueSize: 1024, BatchSize: 1500, Flush: time.Hour, MaxConnections: 2})
	ctx := b.Context()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		b.Fatal(err)
	}
	defer conn.Close(ctx)
	make1 := func() *spanRecorder {
		rec := newSpanRecorder(64)
		root := telemetry.NewRoot("")
		now := time.Now()
		in, out := int64(12), int64(7)
		f := &rec.req
		f.traceID, f.spanID, f.requestID = root.TraceID, root.SpanID, "req-"+root.SpanID
		f.startNS, f.endNS, f.status, f.origin, f.method, f.route = now.UnixNano(), now.Add(5*time.Millisecond).UnixNano(), 200, "app", "POST", "POST /v1/chat/completions"
		f.operation, f.model, f.provider, f.team, f.keyID, f.principal = "chat", "chat-default", "openai", "platform", "local-app", "example-app"
		f.input, f.output, f.attempts = &in, &out, 1
		f.tags = map[string]string{"env": "prod"}
		rec.steps = append(rec.steps, spanStep{kind: stepRouting, startNS: now.UnixNano(), dur: 20 * time.Microsecond, count: 1, a: "ordered", b: "openai"})
		rec.steps = append(rec.steps, spanStep{kind: stepAttempt, sent: true, attempt: 1, status: 200, startNS: now.Add(time.Millisecond).UnixNano(), dur: 3 * time.Millisecond, id: telemetry.NewRoot("").SpanID, a: "openai", b: "m", c: "chat-default", d: "chat_completions"})
		rec.attempts = 1
		rec.sealed = true
		// The usage row, its valuation, as the root handler wrote it.
		var id int64
		if err := conn.QueryRow(ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms) VALUES($1,$2,$3,'example-app','local-app','platform','chat','chat-default','openai',200,5) RETURNING id`, now, f.requestID, f.traceID).Scan(&id); err != nil {
			b.Fatal(err)
		}
		if _, err := conn.Exec(ctx, `INSERT INTO gateway_usage_valuations(usage_id,state,reason,amount_usd) VALUES($1,'known','priced',0.0000063)`, id); err != nil {
			b.Fatal(err)
		}
		return rec
	}
	const batch = 500
	b.ReportAllocs()
	b.ResetTimer()
	for done := 0; done < b.N; done += batch {
		n := min(batch, b.N-done)
		b.StopTimer()
		pending := make([]*spanRecorder, n)
		for i := range pending {
			pending[i] = make1()
		}
		b.StartTimer()
		w.flush(pending, nil)
	}
	b.StopTimer()
	if snap := w.snapshot(); snap.Batches["failed"] != 0 {
		b.Fatal("a batch failed", snap.LastError)
	}
}
