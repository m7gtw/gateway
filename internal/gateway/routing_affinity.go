package gateway

import (
	"container/list"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Routing affinity (routing_affinity). An alias with an affinity
// policy keeps the requests of one session (a declared header) or one key
// on the target that last answered them. The pin only decides the first
// target, and only while that target is still a candidate of the request
// (tag routing, target conditions, health-based routing, organization
// aliases and ceilings already narrowed the set), is not cooling under
// adaptive routing and is not at its destination ceiling. Everything after
// the order (admission, circuit breakers, budgets, retries, fallback) runs
// unchanged: a pinned target that refuses or fails is left for the next
// one, and the target that answers becomes the new pin.
//
// Pins are scoped by organization, team, key, alias and capability, so a
// session identifier never pins another tenant's or another key's traffic.
// They are kept per alias in a bounded LRU, per replica unless the shared
// routing state carries them across replicas.

// affinityKey identifies one pin scope; affinityTarget one alias target.
type affinityKey [32]byte
type affinityTarget [32]byte

type affinityEntry struct {
	key     affinityKey
	target  affinityTarget
	expires time.Time
}

type affinityCounters struct {
	Hits, Misses, Moves, Evictions, Expired uint64
}

type affinityTable struct {
	capacity int
	entries  map[affinityKey]*list.Element
	order    *list.List
	counters affinityCounters
}

type affinityRouter struct {
	mu       sync.Mutex
	snapshot *config.Config
	tables   map[string]*affinityTable
	now      func() time.Time
	// publish, when set (shared routing state), receives every pin written
	// locally; it must not block.
	publish func(alias string, entry affinityEntry)
}

func newAffinityRouter() *affinityRouter {
	return &affinityRouter{tables: map[string]*affinityTable{}, now: time.Now}
}

// reconcileLocked drops the tables of aliases that no longer declare an
// affinity policy and applies a changed capacity.
func (a *affinityRouter) reconcileLocked(c *config.Config) {
	if a.snapshot == c.Snapshot() {
		return
	}
	a.snapshot = c.Snapshot()
	configured := map[string]int{}
	if c.Features["routing_affinity"] {
		for _, m := range c.Models {
			if m.Affinity != nil && !m.Disabled {
				configured[m.ID] = m.Affinity.Capacity()
			}
		}
	}
	for alias, table := range a.tables {
		capacity, ok := configured[alias]
		if !ok {
			delete(a.tables, alias)
			continue
		}
		table.capacity = capacity
		table.trimLocked()
	}
}

func (t *affinityTable) trimLocked() {
	for t.order.Len() > t.capacity {
		oldest := t.order.Back()
		delete(t.entries, oldest.Value.(*affinityEntry).key)
		t.order.Remove(oldest)
		t.counters.Evictions++
	}
}

func (a *affinityRouter) tableLocked(alias string, capacity int, create bool) *affinityTable {
	table := a.tables[alias]
	if table == nil && create {
		table = &affinityTable{capacity: capacity, entries: map[affinityKey]*list.Element{}, order: list.New()}
		a.tables[alias] = table
	}
	return table
}

// lookup returns the pinned target of key, refreshing its recency. An
// expired pin is removed.
func (a *affinityRouter) lookup(c *config.Config, alias string, key affinityKey) (affinityTarget, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reconcileLocked(c)
	table := a.tableLocked(alias, 0, false)
	if table == nil {
		return affinityTarget{}, false
	}
	element := table.entries[key]
	if element == nil {
		table.counters.Misses++
		return affinityTarget{}, false
	}
	entry := element.Value.(*affinityEntry)
	if !a.now().Before(entry.expires) {
		delete(table.entries, key)
		table.order.Remove(element)
		table.counters.Expired++
		table.counters.Misses++
		return affinityTarget{}, false
	}
	table.order.MoveToFront(element)
	return entry.target, true
}

// store writes a pin (a local answer, or a newer one from another replica
// when remote is true) and reports whether it moved an existing pin.
func (a *affinityRouter) store(c *config.Config, policy *config.RoutingAffinityPolicy, alias string, entry affinityEntry, remote bool) {
	a.mu.Lock()
	a.reconcileLocked(c)
	table := a.tableLocked(alias, policy.Capacity(), true)
	if element := table.entries[entry.key]; element != nil {
		current := element.Value.(*affinityEntry)
		if remote && !entry.expires.After(current.expires) {
			a.mu.Unlock()
			return
		}
		if current.target != entry.target && !remote {
			table.counters.Moves++
		}
		*current = entry
		table.order.MoveToFront(element)
	} else {
		copied := entry
		table.entries[entry.key] = table.order.PushFront(&copied)
		table.trimLocked()
	}
	publish := a.publish
	a.mu.Unlock()
	if publish != nil && !remote {
		publish(alias, entry)
	}
}

func (a *affinityRouter) hit(alias string) {
	a.mu.Lock()
	if table := a.tables[alias]; table != nil {
		table.counters.Hits++
	}
	a.mu.Unlock()
}

// affinityTargetIdentity names an alias target by its provider connection
// and upstream model: editing a weight or an admission policy keeps the
// pins, removing or replacing the target ends them.
func affinityTargetIdentity(t config.Target) affinityTarget {
	raw, _ := json.Marshal([]string{t.Provider, t.Model})
	return sha256.Sum256(raw)
}

// affinityRequest is one request's pin scope on one alias.
type affinityRequest struct {
	s      *Server
	c      *config.Config
	policy *config.RoutingAffinityPolicy
	alias  string
	key    affinityKey
	pinned int
}

// affinitySubject is the scope tuple a pin key is hashed from. The session
// value is used as sent, up to MaxAffinitySessionBytes of visible ASCII;
// anything else routes as if no session were sent.
func affinitySubject(r *http.Request, k *config.Key, p *config.RoutingAffinityPolicy) (string, bool) {
	if k == nil || k.ID == "" {
		return "", false
	}
	if p.Mode == config.AffinityModeKey {
		return "", true
	}
	values := r.Header.Values(p.HeaderName())
	if len(values) != 1 {
		return "", false
	}
	value := values[0]
	if value == "" || len(value) > config.MaxAffinitySessionBytes {
		return "", false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < 0x21 || value[i] > 0x7e {
			return "", false
		}
	}
	return value, true
}

// affinityFor returns the request's pin scope, or nil when affinity does
// not apply: the flag is off, the alias declares no policy, the call is
// stateful (allowed false) or the request carries no usable subject.
func (s *Server) affinityFor(r *http.Request, k *config.Key, c *config.Config, model *config.Model, capability string, allowed bool) *affinityRequest {
	if s.affinity == nil || !allowed || !c.Features["routing_affinity"] || len(model.Targets) == 0 || shadowCall(r) {
		return nil
	}
	alias, _ := latencyAlias(c, model)
	if alias.Affinity == nil || alias.Disabled {
		return nil
	}
	policy := alias.Affinity
	subject, ok := affinitySubject(r, k, policy)
	if !ok {
		return nil
	}
	organization := ""
	if u := usageFor(r); u != nil {
		organization = u.organization
	}
	// A keyed digest (routingDigest): a reader of the shared state cannot
	// confirm a guessed session or key against a stored pin.
	raw, _ := json.Marshal([]string{"routing-affinity-v2", policy.Mode, organization, k.Team, k.ID, alias.ID, capability, subject})
	return &affinityRequest{s: s, c: c, policy: policy, alias: alias.ID, key: affinityKey(s.routingDigest(raw)), pinned: -1}
}

// order returns the pinned order (the pin first, then the declared order)
// when the pin names a target that is still eligible for this request, or
// nil when the normal strategies must choose.
func (a *affinityRequest) order(model *config.Model, capability string) []int {
	if a == nil {
		return nil
	}
	target, ok := a.s.affinity.lookup(a.c, a.alias, a.key)
	if !ok {
		return nil
	}
	index := -1
	for i, t := range model.Targets {
		if affinityTargetIdentity(t) == target {
			index = i
			break
		}
	}
	if index < 0 || !a.s.affinityEligible(a.c, model, capability, index) {
		return nil
	}
	a.pinned = index
	order := make([]int, 0, len(model.Targets))
	order = append(order, index)
	for i := range model.Targets {
		if i != index {
			order = append(order, i)
		}
	}
	return order
}

// affinityEligible refuses a pin to a target the routing strategies would
// avoid right now: cooling under adaptive routing, or at its destination
// ceiling (counting the other replicas when the state is shared).
func (s *Server) affinityEligible(c *config.Config, model *config.Model, capability string, index int) bool {
	t := model.Targets[index]
	p := s.providerByID(c, t.Provider)
	if p == nil {
		return false
	}
	if c.Features["destination_limits"] && s.admission != nil && s.admission.saturated(c, admissionIdentity(t, p)) {
		return false
	}
	return !s.adaptiveCooling(c, model, capability, index)
}

// record pins the target that answered (index into model.Targets): a
// response below 400 without a transport error. Failures leave the pin to
// the next answer.
func (a *affinityRequest) record(model *config.Model, index int, response *http.Response, err error) {
	if a == nil || err != nil || response == nil || response.StatusCode >= 400 || index < 0 || index >= len(model.Targets) {
		return
	}
	if index == a.pinned {
		a.s.affinity.hit(a.alias)
	}
	entry := affinityEntry{key: a.key, target: affinityTargetIdentity(model.Targets[index]), expires: a.s.affinity.now().Add(a.policy.TTLDuration())}
	a.s.affinity.store(a.c, a.policy, a.alias, entry, false)
}

// saturated reports whether a limited destination has no free slot now.
func (m *destinationAdmission) saturated(c *config.Config, key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Read only: a request's (possibly derived or older) configuration must
	// never rebuild the shared admission policies.
	if m.snapshot != c.Snapshot() {
		return false
	}
	entry := m.entries[key]
	if entry == nil || !entry.active {
		return false
	}
	entry.remote = m.remoteLocked(key)
	return entry.inflight >= entry.limit() || len(entry.queue) > 0
}

// adaptiveCooling reports whether adaptive routing currently demotes the
// target (cooling or under another request's recovery trial).
func (s *Server) adaptiveCooling(c *config.Config, model *config.Model, capability string, index int) bool {
	if s.adaptive == nil || !c.Features["adaptive_routing"] {
		return false
	}
	return s.adaptive.Cooling(serverHost{s}, c, model, capability, index)
}

type affinityStatus struct {
	Alias      string `json:"alias"`
	Mode       string `json:"mode"`
	Header     string `json:"header,omitempty"`
	TTLSeconds int64  `json:"ttl_seconds"`
	MaxEntries int    `json:"max_entries"`
	Entries    int    `json:"entries"`
	Hits       uint64 `json:"hits"`
	Misses     uint64 `json:"misses"`
	Moves      uint64 `json:"moves"`
	Evictions  uint64 `json:"evictions"`
	Expired    uint64 `json:"expired"`
}

// affinityStatuses lists every alias with an affinity policy and its pins
// on this replica; no pin key, session value or key ID is shown.
func (s *Server) affinityStatuses(c *config.Config) []affinityStatus {
	out := []affinityStatus{}
	if s.affinity == nil || !c.Features["routing_affinity"] {
		return out
	}
	a := s.affinity
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reconcileLocked(c)
	for _, m := range c.Models {
		if m.Affinity == nil || m.Disabled {
			continue
		}
		row := affinityStatus{Alias: m.ID, Mode: m.Affinity.Mode, TTLSeconds: int64(m.Affinity.TTLDuration().Seconds()), MaxEntries: m.Affinity.Capacity()}
		if m.Affinity.Mode == config.AffinityModeSession {
			row.Header = m.Affinity.HeaderName()
		}
		if table := a.tables[m.ID]; table != nil {
			row.Entries = table.order.Len()
			row.Hits, row.Misses, row.Moves, row.Evictions, row.Expired = table.counters.Hits, table.counters.Misses, table.counters.Moves, table.counters.Evictions, table.counters.Expired
		}
		out = append(out, row)
	}
	return out
}

// affinityTotals sums the counters of every table for /metrics.
func (s *Server) affinityTotals() (entries int, counters affinityCounters) {
	if s.affinity == nil {
		return 0, counters
	}
	a := s.affinity
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, table := range a.tables {
		entries += table.order.Len()
		counters.Hits += table.counters.Hits
		counters.Misses += table.counters.Misses
		counters.Moves += table.counters.Moves
		counters.Evictions += table.counters.Evictions
		counters.Expired += table.counters.Expired
	}
	return entries, counters
}
