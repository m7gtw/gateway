package gateway

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A realtime session does not pass through beginDurableUsage, yet it is
// refused before the provider like any other inference request while the
// charged usage records of earlier requests fill the deferred writer, and
// admitted again once they are written. Before, the session reached the
// provider with the backlog full.
func TestRealtimeSessionRefusedWhileUsageBacklogIsFull(t *testing.T) {
	var dialed atomic.Int64
	upstream := holdingRealtimeUpstream(t, &dialed)
	s, addr := realtimeServer(t, upstream.URL)
	r := s.usageRetries()
	var down atomic.Bool
	down.Store(true)
	write := func(context.Context) error {
		if down.Load() {
			return context.DeadlineExceeded
		}
		return nil
	}
	for range usageRetryQueue {
		r.add("held", true, write)
	}
	refused, _, status := dialRealtime(t, addr, "/v1/realtime?model=public", testToken)
	refused.Close()
	if !strings.Contains(status, "503") || dialed.Load() != 0 {
		t.Fatalf("a session with the usage backlog full: %s (provider dialed %d)", status, dialed.Load())
	}
	down.Store(false)
	// The writer settles each record as it is written; the bound covers
	// its longest backoff (30 s).
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if !s.awaitUsageRetries(ctx, []string{"held"}) || r.charged.Load() != 0 {
		t.Fatal("the backlog did not drain", r.charged.Load())
	}
	admitted, _, status := dialRealtime(t, addr, "/v1/realtime?model=public", testToken)
	defer admitted.Close()
	if !strings.Contains(status, "101") {
		t.Fatal("a session once the backlog drained", status)
	}
}
