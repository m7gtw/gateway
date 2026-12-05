package store

import (
	"strings"
	"testing"
	"time"
)

// TestUsageRecordRetryIsIdempotentPostgres: a usage write retried after a
// timeout records its event once. The first write may have committed
// before its context expired; the retry carries the same internal ID and is
// then a no-op. An event without an internal ID keeps the old behaviour.
func TestUsageRecordRetryIsIdempotentPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	e := UsageEvent{At: time.Now().UTC(), RequestID: "retry-1", TraceID: strings.Repeat("b", 32), Principal: "p", KeyID: "k", Team: "acme", Operation: "chat", Model: "public", Status: 200, InternalID: strings.Repeat("c", 32)}
	in, out := int64(11), int64(7)
	e.InputTokens, e.OutputTokens = &in, &out
	for i := 0; i < 3; i++ {
		if err := s.Record(ctx, e); err != nil {
			t.Fatal(i, err)
		}
	}
	var n, input int64
	if err := s.pool.QueryRow(ctx, `SELECT count(*),max(input_tokens) FROM gateway_usage_events WHERE request_id='retry-1'`).Scan(&n, &input); err != nil || n != 1 || input != 11 {
		t.Fatalf("rows %d, input %d, err %v; want one row of 11 input tokens", n, input, err)
	}
	plain := e
	plain.RequestID, plain.InternalID = "retry-2", ""
	for i := 0; i < 2; i++ {
		if err := s.Record(ctx, plain); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_events WHERE request_id='retry-2'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("without an internal ID each write is its own event: %d %v", n, err)
	}
}

// TestAgentRunFoldIsIdempotentPostgres: the same request folded into its
// run twice (a retried write) counts once.
func TestAgentRunFoldIsIdempotentPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	now := time.Now().UTC()
	o := AgentRunObservation{TeamID: "acme", RunID: "run-1", KeyID: "k", Principal: "p", Agent: "claude-code", RunBasis: AgentRunBasisClient, At: now, Until: now, ModelCalls: 1, Turns: 1, RequestID: "req-1", TraceID: strings.Repeat("d", 32)}
	for i := 0; i < 2; i++ {
		if err := s.RecordAgentRun(ctx, o); err != nil {
			t.Fatal(i, err)
		}
	}
	next := o
	next.RequestID, next.At, next.Until = "req-2", now.Add(time.Second), now.Add(time.Second)
	if err := s.RecordAgentRun(ctx, next); err != nil {
		t.Fatal(err)
	}
	var calls, turns int
	if err := s.pool.QueryRow(ctx, `SELECT model_calls,turns FROM gateway_agent_runs WHERE run_id='run-1'`).Scan(&calls, &turns); err != nil || calls != 2 || turns != 2 {
		t.Fatalf("model_calls %d, turns %d, err %v; want 2 and 2 (req-1 once, req-2 once)", calls, turns, err)
	}
}

// TestContentCaptureCompletedInPlacePostgres: the request side
// written before the send and the full record at the end are one record;
// the second write completes the first, and a write of the same ID for
// another request changes nothing.
func TestContentCaptureCompletedInPlacePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	at := time.Now().UTC().Truncate(time.Microsecond)
	base := ContentCapture{ID: "cc_" + strings.Repeat("e", 32), RequestID: "early-1", TeamID: "acme", KeyID: "k", Model: "m", Operation: "chat", Status: 0, Captured: "request",
		KeyRef: strings.Repeat("b", 16), WrappedKey: []byte("w"), Ciphertext: []byte("request"), OccurredAt: at, ExpiresAt: at.Add(24 * time.Hour), Purposes: []string{"audit"}}
	if err := s.InsertContentCapture(ctx, base); err != nil {
		t.Fatal(err)
	}
	full := base
	full.Status, full.Captured, full.Ciphertext, full.ResponseBytes = 200, "both", []byte("request+response"), 2
	if err := s.InsertContentCapture(ctx, full); err != nil {
		t.Fatal(err)
	}
	other := full
	other.RequestID, other.Status = "someone-else", 500
	_ = s.InsertContentCapture(ctx, other) // same ID, another request: never applied
	var n, status int
	var captured string
	if err := s.pool.QueryRow(ctx, `SELECT count(*),max(status),max(captured) FROM gateway_content_captures WHERE id=$1`, base.ID).Scan(&n, &status, &captured); err != nil || n != 1 || status != 200 || captured != "both" {
		t.Fatalf("records %d status %d captured %q %v; want one completed record", n, status, captured, err)
	}
}
