package gateway

import "sync"

// The per-process realtime session limit of in-process test servers built
// without a store. The binary leases sessions in PostgreSQL.
func init() {
	newStoreLessRealtimeLeases = func() storeLessRealtimeLeases { return &processLeases{count: map[string]int{}} }
}

type processLeases struct {
	mu    sync.Mutex
	count map[string]int
}

func (p *processLeases) acquire(keyID string, limit int) (func(), bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.count[keyID] >= limit {
		return nil, false
	}
	p.count[keyID]++
	return func() {
		p.mu.Lock()
		if p.count[keyID]--; p.count[keyID] <= 0 {
			delete(p.count, keyID)
		}
		p.mu.Unlock()
	}, true
}
