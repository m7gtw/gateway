package gateway

import (
	"context"
	"sync"
	"time"
)

// durableLeases tracks this replica's live handlers and realtime responses.
// The operation owns its timeout: a separate request_timeout timer here would
// prematurely release streams with independent idle/maximum-duration clocks.
// A crash or a stopped recovery worker leaves the last database lease to expire.
type durableLeases struct {
	mu     sync.Mutex
	active map[string]context.Context
}

func (l *durableLeases) hold(ctx context.Context, id string) func() {
	l.mu.Lock()
	if l.active == nil {
		l.active = map[string]context.Context{}
	}
	l.active[id] = ctx
	l.mu.Unlock()
	var once sync.Once
	drop := func() {
		once.Do(func() {
			l.mu.Lock()
			delete(l.active, id)
			l.mu.Unlock()
		})
	}
	stop := context.AfterFunc(ctx, drop)
	return func() { stop(); drop() }
}

func (l *durableLeases) held() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	ids := make([]string, 0, len(l.active))
	for id, ctx := range l.active {
		// Cancellation is synchronous even before AfterFunc gets scheduled.
		if ctx.Err() == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

// Renew in bounded batches. Finalized/recovered receipts cannot be revived.
func (s *Server) renewDurableLeases(ctx context.Context) {
	if s.usageRepository() == nil {
		return
	}
	ids := s.durableLeases.held()
	for len(ids) > 0 {
		batch := ids[:min(len(ids), 1000)]
		ids = ids[len(batch):]
		queryCtx, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
		_, err := s.usageRepository().RenewDurableUsage(queryCtx, batch)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				s.log.WarnContext(ctx, "durable_lease_renew_failed", "receipts", len(batch), "error", err)
			}
			return
		}
	}
}
