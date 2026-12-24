package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

var (
	ErrDestinationOverflow = errors.New("destination queue is full")
	ErrDestinationTimeout  = errors.New("destination queue timed out")
	ErrDestinationRemoved  = errors.New("destination admission policy changed or was removed")
	ErrDestinationCapacity = errors.New("destination admission state capacity reached")
)

type admissionWaiter struct {
	ready   chan struct{}
	granted bool
	err     error
	started time.Time
	// tenant is the waiter's team or organization under a fairness
	// policy (admission_fairness); empty otherwise.
	tenant string
}
type destinationCounters struct {
	Admitted, Queued, Overflow, Timeouts, Canceled, Removed uint64
	// Displaced counts waiters refused to make room for a tenant under its
	// fair share (admission_fairness).
	Displaced              uint64
	WaitTotalMS, WaitMaxMS int64
}
type admissionEntry struct {
	provider, model string
	policy          config.TargetAdmission
	active          bool
	inflight        int
	// remote is the other replicas' in-flight count (shared routing state):
	// it tightens the ceiling, never loosens it. key names the entry.
	remote   int
	key      string
	queue    []*admissionWaiter
	counters destinationCounters
	// fair is the active fairness policy (flag on and a policy declared),
	// rr the tenants with waiters in arrival order, rrPos the tenant whose
	// turn it is and credit its remaining turns in this round.
	fair    *config.AdmissionFairness
	rr      []string
	rrPos   int
	credit  map[string]int
	tenants map[string]*tenantCounters
}

// tenantCounters are the admissions of one tenant at one destination
// (admission_fairness).
type tenantCounters struct {
	Admitted, Queued, Overflow, Displaced, Timeouts uint64
	WaitTotalMS, WaitMaxMS                          int64
}

// maxFairnessTenants bounds the tenants counted per destination; others
// share one row.
const maxFairnessTenants = 256

func (e *admissionEntry) tenantLocked(tenant string) *tenantCounters {
	if e.tenants == nil {
		e.tenants = map[string]*tenantCounters{}
	}
	row := e.tenants[tenant]
	if row == nil {
		if len(e.tenants) >= maxFairnessTenants {
			tenant = "(other)"
			if row = e.tenants[tenant]; row != nil {
				return row
			}
		}
		row = &tenantCounters{}
		e.tenants[tenant] = row
	}
	return row
}

// pickLocked returns the index in queue of the next waiter to admit: the
// head without fairness; with it, the oldest waiter of the tenant whose
// turn it is (weighted round robin: a tenant takes up to its weight of
// consecutive turns, then the next tenant with waiters goes).
func (e *admissionEntry) pickLocked() int {
	if e.fair == nil || len(e.queue) < 2 {
		return 0
	}
	for guard := 0; len(e.rr) > 0 && guard <= 2*len(e.rr); guard++ {
		if e.rrPos >= len(e.rr) {
			e.rrPos = 0
		}
		tenant := e.rr[e.rrPos]
		index := -1
		for i, w := range e.queue {
			if w.tenant == tenant {
				index = i
				break
			}
		}
		if index < 0 {
			// No waiter left: the tenant leaves the round.
			e.rr = append(e.rr[:e.rrPos], e.rr[e.rrPos+1:]...)
			delete(e.credit, tenant)
			continue
		}
		if e.credit[tenant] <= 0 {
			e.credit[tenant] = e.fair.WeightOf(tenant)
		}
		e.credit[tenant]--
		if e.credit[tenant] == 0 {
			e.rrPos++
		}
		return index
	}
	return 0
}

// joinLocked enters a tenant into the round when it starts waiting.
func (e *admissionEntry) joinLocked(tenant string) {
	for _, t := range e.rr {
		if t == tenant {
			return
		}
	}
	if e.credit == nil {
		e.credit = map[string]int{}
	}
	e.rr = append(e.rr, tenant)
}

// displaceLocked makes room in a full queue for a waiter of tenant: when
// tenant holds less than its weighted share of the queue, the newest
// waiter of the tenant furthest over its own share is removed and
// returned; otherwise nil (the arrival is the one over its share).
func (e *admissionEntry) displaceLocked(tenant string) *admissionWaiter {
	capacity := e.policy.QueueCapacity
	if e.fair == nil || capacity == 0 {
		return nil
	}
	counts := map[string]int{}
	for _, w := range e.queue {
		counts[w.tenant]++
	}
	total := 0
	weights := map[string]int{}
	for t := range counts {
		weights[t] = e.fair.WeightOf(t)
	}
	weights[tenant] = e.fair.WeightOf(tenant)
	for _, w := range weights {
		total += w
	}
	share := func(t string) float64 { return float64(capacity) * float64(weights[t]) / float64(total) }
	if float64(counts[tenant]+1) > share(tenant) {
		return nil
	}
	victim, worst := "", 0.0
	for t, n := range counts {
		if t == tenant || float64(n) <= share(t) {
			continue
		}
		over := float64(n) / float64(weights[t])
		if victim == "" || over > worst || over == worst && t < victim {
			victim, worst = t, over
		}
	}
	if victim == "" {
		return nil
	}
	for i := len(e.queue) - 1; i >= 0; i-- {
		if w := e.queue[i]; w.tenant == victim {
			e.queue = append(e.queue[:i], e.queue[i+1:]...)
			return w
		}
	}
	return nil
}

// admissionTenant names the request's tenant for a fairness policy, from
// the server-owned usage state (never a client header).
func admissionTenant(ctx context.Context, fair *config.AdmissionFairness) string {
	if fair == nil {
		return ""
	}
	u, _ := ctx.Value(usageContextKey{}).(*usageState)
	if u == nil {
		return ""
	}
	if fair.By == config.FairnessByOrganization {
		return u.organization
	}
	return u.team
}

// limit is the effective concurrency of a destination on this replica.
func (e *admissionEntry) limit() int {
	return max(e.policy.MaxConcurrency-e.remote, 0)
}

type destinationAdmission struct {
	mu         sync.Mutex
	snapshot   *config.Config
	entries    map[string]*admissionEntry
	policies   map[string]config.TargetAdmission
	configured map[string]bool
	totals     destinationCounters
	// remote and remoteUntil hold the other replicas' in-flight counts per
	// destination while the shared routing state is fresh.
	remote      map[string]int64
	remoteUntil time.Time
}

func newDestinationAdmission() *destinationAdmission {
	return &destinationAdmission{entries: map[string]*admissionEntry{}, policies: map[string]config.TargetAdmission{}}
}

// Scope excludes the public alias and HTTP path: all operations and aliases
// using the same configured provider/model consume the same process-local slots.
func admissionIdentity(target config.Target, p *config.Provider) string {
	return admissionModelIdentity(target.Model, p)
}

func admissionModelIdentity(model string, p *config.Provider) string {
	if p == nil {
		return ""
	}
	raw, _ := json.Marshal([]string{p.ID, p.Protocol, p.BaseURL, p.APIVersion, model})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// admissionKey resolves a destination against the live declarations with
// m.mu held. A removed ordinary target cannot fall back to a wildcard.
func (m *destinationAdmission) admissionKey(exact string, target *config.Target, p *config.Provider) (key, model string) {
	if target.ResolvedFromWildcard() && !m.configured[exact] {
		wildcard := admissionModelIdentity("*", p)
		if m.configured[wildcard] {
			return wildcard, "*"
		}
	}
	return exact, target.Model
}

func (m *destinationAdmission) reconcileLocked(c *config.Config) {
	if m.snapshot == c.Snapshot() {
		return
	}
	m.snapshot = c.Snapshot()
	m.configured = map[string]bool{}
	m.policies = map[string]config.TargetAdmission{}
	providers := map[string]*config.Provider{}
	for i := range c.Providers {
		providers[c.Providers[i].ID] = &c.Providers[i]
	}
	providersForConfigured := providers
	for _, alias := range c.Models {
		if alias.Disabled {
			continue
		}
		for _, target := range alias.Targets {
			m.configured[admissionIdentity(target, providersForConfigured[target.Provider])] = true
		}
	}
	if c.Features["destination_limits"] {
		for _, alias := range c.Models {
			if alias.Disabled {
				continue
			}
			for _, target := range alias.Targets {
				if target.Admission != nil {
					key := admissionIdentity(target, providers[target.Provider])
					policy := *target.Admission
					if previous, exists := m.policies[key]; exists {
						// The first declared fairness policy of a shared
						// destination applies.
						if previous.Fairness != nil {
							policy.Fairness = previous.Fairness
						}
						if previous.MaxConcurrency < policy.MaxConcurrency {
							policy.MaxConcurrency = previous.MaxConcurrency
						}
						if previous.QueueCapacity < policy.QueueCapacity {
							policy.QueueCapacity = previous.QueueCapacity
						}
						if previous.Timeout() < policy.Timeout() {
							policy.QueueTimeout = previous.Timeout().String()
						}
					}
					m.policies[key] = policy
				}
			}
		}
	}
	for key, entry := range m.entries {
		policy, active := m.policies[key]
		entry.active = active
		if active {
			entry.policy = policy
			entry.fair = nil
			if c.Features["admission_fairness"] {
				entry.fair = policy.Fairness
			}
			if entry.fair == nil {
				entry.rr, entry.rrPos, entry.credit = nil, 0, nil
			} else {
				// Waiters queued before fairness applied join the round, so
				// none waits behind tenants that joined later.
				for _, w := range entry.queue {
					entry.joinLocked(w.tenant)
				}
			}
			for len(entry.queue) > policy.QueueCapacity {
				last := len(entry.queue) - 1
				waiter := entry.queue[last]
				entry.queue = entry.queue[:last]
				waiter.err = ErrDestinationRemoved
				close(waiter.ready)
				entry.counters.Removed++
				m.totals.Removed++
			}
		} else {
			for _, waiter := range entry.queue {
				waiter.err = ErrDestinationRemoved
				close(waiter.ready)
				entry.counters.Removed++
				m.totals.Removed++
			}
			entry.queue = nil
		}
		if entry.inflight == 0 && len(entry.queue) == 0 && !active {
			delete(m.entries, key)
		} else if active {
			m.dispatchLocked(entry)
		}
	}
}

func (m *destinationAdmission) dispatchLocked(entry *admissionEntry) {
	if entry.key != "" {
		entry.remote = m.remoteLocked(entry.key)
	}
	for entry.active && entry.inflight < entry.limit() && len(entry.queue) > 0 {
		index := entry.pickLocked()
		waiter := entry.queue[index]
		entry.queue = append(entry.queue[:index], entry.queue[index+1:]...)
		waiter.granted = true
		entry.inflight++
		entry.counters.Admitted++
		m.totals.Admitted++
		waited := time.Since(waiter.started).Milliseconds()
		if entry.fair != nil {
			row := entry.tenantLocked(waiter.tenant)
			row.Admitted++
			row.WaitTotalMS += waited
			row.WaitMaxMS = max(row.WaitMaxMS, waited)
		}
		entry.counters.WaitTotalMS += waited
		m.totals.WaitTotalMS += waited
		if waited > entry.counters.WaitMaxMS {
			entry.counters.WaitMaxMS = waited
		}
		if waited > m.totals.WaitMaxMS {
			m.totals.WaitMaxMS = waited
		}
		close(waiter.ready)
	}
}

func (s *Server) acquireDestinationLimit(ctx context.Context, c *config.Config, target config.Target, p *config.Provider) (func(), string, error) {
	noop := func() {}
	if !c.Features["destination_limits"] {
		return noop, "", nil
	}
	if err := ctx.Err(); err != nil {
		return noop, "", err
	}
	m := s.admission
	if m == nil {
		return noop, "", ErrDestinationCapacity
	}
	exact := admissionIdentity(target, p)
	m.mu.Lock()
	m.reconcileLocked(s.config.Load())
	key, model := m.admissionKey(exact, &target, p)
	policy, exists := m.policies[key]
	if !exists {
		configured := m.configured[key]
		m.mu.Unlock()
		// A wildcard's captured policy belongs to "*" and does not
		// make a separately declared exact destination limited.
		if configured && (target.Admission == nil || target.ResolvedFromWildcard() && model != "*") {
			return noop, key, nil
		}
		return noop, "", ErrDestinationRemoved
	}
	entry := m.entries[key]
	if entry == nil {
		if len(m.entries) >= config.MaxRoutingOwners {
			m.mu.Unlock()
			return noop, "", ErrDestinationCapacity
		}
		entry = &admissionEntry{provider: p.ID, model: model, policy: policy, active: true, key: key}
		if s.config.Load().Features["admission_fairness"] {
			entry.fair = policy.Fairness
		}
		m.entries[key] = entry
	}
	tenant := admissionTenant(ctx, entry.fair)
	// A lower remote count may free waiters that arrived earlier.
	m.dispatchLocked(entry)
	release := s.destinationRelease(key, entry)
	if entry.inflight < entry.limit() && len(entry.queue) == 0 {
		entry.inflight++
		entry.counters.Admitted++
		m.totals.Admitted++
		if entry.fair != nil {
			entry.tenantLocked(tenant).Admitted++
		}
		m.mu.Unlock()
		return release, key, nil
	}
	if len(entry.queue) >= entry.policy.QueueCapacity {
		// Under a fairness policy a tenant below its share takes the
		// place of the newest waiter of the tenant furthest over its own.
		victim := entry.displaceLocked(tenant)
		if victim == nil {
			entry.counters.Overflow++
			m.totals.Overflow++
			if entry.fair != nil {
				entry.tenantLocked(tenant).Overflow++
			}
			m.mu.Unlock()
			return noop, "", ErrDestinationOverflow
		}
		victim.err = ErrDestinationOverflow
		close(victim.ready)
		entry.counters.Displaced++
		m.totals.Displaced++
		entry.tenantLocked(victim.tenant).Displaced++
	}
	waiter := &admissionWaiter{ready: make(chan struct{}), started: time.Now(), tenant: tenant}
	entry.queue = append(entry.queue, waiter)
	if entry.fair != nil {
		entry.joinLocked(tenant)
		entry.tenantLocked(tenant).Queued++
	}
	entry.counters.Queued++
	m.totals.Queued++
	timeout := entry.policy.Timeout()
	m.mu.Unlock()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var err error
	select {
	case <-waiter.ready:
	case <-ctx.Done():
		err = ctx.Err()
	case <-timer.C:
		err = ErrDestinationTimeout
	}
	m.mu.Lock()
	m.reconcileLocked(s.config.Load())
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = waiter.err
	}
	if err == nil && (!entry.active || m.entries[key] != entry) {
		err = ErrDestinationRemoved
	}
	if err != nil {
		if waiter.granted {
			entry.inflight--
		} else {
			for i, item := range entry.queue {
				if item == waiter {
					entry.queue = append(entry.queue[:i], entry.queue[i+1:]...)
					break
				}
			}
		}
		if errors.Is(err, ErrDestinationTimeout) {
			entry.counters.Timeouts++
			m.totals.Timeouts++
			if entry.fair != nil {
				entry.tenantLocked(tenant).Timeouts++
			}
		} else if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			entry.counters.Canceled++
			m.totals.Canceled++
		}
		m.dispatchLocked(entry)
		if m.entries[key] == entry && !entry.active && entry.inflight == 0 && len(entry.queue) == 0 {
			delete(m.entries, key)
		}
		m.mu.Unlock()
		return noop, "", err
	}
	m.mu.Unlock()
	return release, key, nil
}

func (s *Server) destinationRelease(key string, entry *admissionEntry) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			m := s.admission
			m.mu.Lock()
			defer m.mu.Unlock()
			m.reconcileLocked(s.config.Load())
			if m.entries[key] != entry {
				return
			}
			entry.inflight--
			m.dispatchLocked(entry)
			if m.entries[key] == entry && !entry.active && entry.inflight == 0 && len(entry.queue) == 0 {
				delete(m.entries, key)
			}
		})
	}
}

type destinationBody struct {
	io.ReadCloser
	release func()
}

func (b *destinationBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.release()
	}
	return n, err
}
func (b *destinationBody) Close() error { defer b.release(); return b.ReadCloser.Close() }
func holdDestinationResponse(response *http.Response, release func()) {
	if response == nil || response.Body == nil {
		release()
		return
	}
	response.Body = &destinationBody{ReadCloser: response.Body, release: release}
}

// remoteLocked is the other replicas' in-flight count to key while the
// shared state is fresh.
func (m *destinationAdmission) remoteLocked(key string) int {
	if m.remote == nil || !time.Now().Before(m.remoteUntil) {
		return 0
	}
	return int(min(m.remote[key], 1<<20))
}

// applyRemote installs the other replicas' in-flight counts (nil drops
// them) and admits the waiters a lower remote count now allows.
func (m *destinationAdmission) applyRemote(remote map[string]int64, until time.Time) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.remote, m.remoteUntil = remote, until
	for key, entry := range m.entries {
		entry.remote = m.remoteLocked(key)
		m.dispatchLocked(entry)
	}
}
