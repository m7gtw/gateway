package gateway

import (
	"container/list"
	"strings"
	"sync"
	"time"
)

// The process-local chat cache of in-process test servers built without a
// store. The binary always has PostgreSQL, so this lives in test code.
func init() {
	newStoreLessSemanticCache = func() storeLessSemanticCache { return newSemanticMemory() }
}

const (
	semanticMemoryMaxItems  = 4096
	semanticMemoryMaxBytes  = 64 << 20
	semanticMemoryBucketMax = 500
)

type semanticMemory struct {
	mu      sync.Mutex
	lru     *list.List
	buckets map[[32]byte]map[*list.Element]struct{}
	bytes   int
}

func newSemanticMemory() *semanticMemory {
	return &semanticMemory{lru: list.New(), buckets: map[[32]byte]map[*list.Element]struct{}{}}
}

// semanticMemoryRecord is one entry with its accounted size.
type semanticMemoryRecord struct {
	semanticMemoryEntry
	cost int
}

func (m *semanticMemory) removeLocked(el *list.Element) {
	e := el.Value.(*semanticMemoryRecord)
	delete(m.buckets[e.bucket], el)
	if len(m.buckets[e.bucket]) == 0 {
		delete(m.buckets, e.bucket)
	}
	m.bytes -= e.cost
	m.lru.Remove(el)
}

func (m *semanticMemory) lookup(bucket, textHash [32]byte, vector []float32, threshold float64, now time.Time) (*semanticMemoryEntry, float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var best *list.Element
	bestScore := -2.0
	for el := range m.buckets[bucket] {
		e := el.Value.(*semanticMemoryRecord)
		if !now.Before(e.expires) {
			m.removeLocked(el)
			continue
		}
		if e.textHash == textHash {
			best, bestScore = el, 1
			break
		}
		if vector != nil && len(e.vector) == len(vector) {
			if score := dot32(e.vector, vector); score >= threshold && score > bestScore {
				best, bestScore = el, score
			}
		}
	}
	if best == nil {
		return nil, 0
	}
	m.lru.MoveToFront(best)
	e := best.Value.(*semanticMemoryRecord).semanticMemoryEntry
	exact := e.textHash == textHash
	if exact {
		bestScore = 1
	}
	return &e, bestScore
}

func (m *semanticMemory) store(entry *semanticMemoryEntry) {
	e := &semanticMemoryRecord{semanticMemoryEntry: *entry}
	e.cost = len(e.body) + 4*len(e.vector) + len(e.provider) + len(e.model) + 256
	if e.cost > semanticMemoryMaxBytes {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.buckets[e.bucket]) >= semanticMemoryBucketMax {
		for el := m.lru.Back(); el != nil; el = el.Prev() {
			if el.Value.(*semanticMemoryRecord).bucket == e.bucket {
				m.removeLocked(el)
				break
			}
		}
	}
	for m.lru.Len() >= semanticMemoryMaxItems || m.bytes+e.cost > semanticMemoryMaxBytes {
		m.removeLocked(m.lru.Back())
	}
	el := m.lru.PushFront(e)
	if m.buckets[e.bucket] == nil {
		m.buckets[e.bucket] = map[*list.Element]struct{}{}
	}
	m.buckets[e.bucket][el] = struct{}{}
	m.bytes += e.cost
}

func (m *semanticMemory) purge(model string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for el := m.lru.Front(); el != nil; {
		next := el.Next()
		stored := el.Value.(*semanticMemoryRecord).model
		prefix, wildcard := strings.CutSuffix(model, "*")
		if model == "" || stored == model || wildcard && strings.HasSuffix(prefix, "/") && strings.HasPrefix(stored, prefix) {
			m.removeLocked(el)
			n++
		}
		el = next
	}
	return n
}

func (m *semanticMemory) purgeGroup(group [32]byte) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for el := m.lru.Front(); el != nil; {
		next := el.Next()
		if stored := el.Value.(*semanticMemoryRecord).group; stored != nil && *stored == group {
			m.removeLocked(el)
			n++
		}
		el = next
	}
	return n
}

func (m *semanticMemory) counts(now time.Time) map[string]int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]int64{}
	for el := m.lru.Front(); el != nil; el = el.Next() {
		if e := el.Value.(*semanticMemoryRecord); now.Before(e.expires) {
			out[e.model]++
		}
	}
	return out
}

func dot32(a, b []float32) float64 {
	sum := 0.0
	for i := range a {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}
