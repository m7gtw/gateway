package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

const latencyFailurePenalty = 30 * time.Second

type latencySample struct {
	score    time.Duration
	at       time.Time
	samples  uint64
	selected uint64
}
type latencyOwner struct {
	signature  [32]byte
	samples    []latencySample
	selections uint64
	cursor     uint64
}
type latencyRouter struct {
	mu       sync.Mutex
	snapshot *config.Config
	entries  map[string]*latencyOwner
	now      func() time.Time
}

func newLatencyRouter() *latencyRouter {
	return &latencyRouter{entries: map[string]*latencyOwner{}, now: time.Now}
}

// Hashes effective secrets without retaining them. A changed environment secret
// must also invalidate observations even when the config pointer did not change.
func latencySignature(c *config.Config, m *config.Model) [32]byte {
	h := sha256.New()
	raw, _ := json.Marshal(m)
	h.Write(raw)
	providers := make(map[string]*config.Provider, len(c.Providers))
	for i := range c.Providers {
		providers[c.Providers[i].ID] = &c.Providers[i]
	}
	for _, target := range m.Targets {
		p := providers[target.Provider]
		if p == nil {
			continue
		}
		raw, _ = json.Marshal(p)
		h.Write(raw)
		secret := string(providerCredentialIdentity(p))
		// Length-framed JSON strings prevent concatenation ambiguity.
		raw, _ = json.Marshal(secret)
		h.Write(raw)
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum
}
func latencyOwnerKey(alias, capability string) string { return alias + "\x00" + capability }
func latencyEnabled(c *config.Config, m *config.Model, capability string, body map[string]json.RawMessage) bool {
	return c.Features["latency_routing"] && !m.Disabled && m.LatencyRouting != nil && len(m.Targets) > 1 && config.LatencyRoutingCapability(capability) && latencyRequestEligible(capability, body)
}
func (m *latencyRouter) reconcileLocked(c *config.Config) {
	if m.snapshot != c.Snapshot() {
		m.entries = map[string]*latencyOwner{}
		m.snapshot = c.Snapshot()
	}
	if !c.Features["latency_routing"] {
		m.entries = map[string]*latencyOwner{}
	}
}
func (m *latencyRouter) ownerLocked(c *config.Config, model *config.Model, capability string, signature [32]byte) *latencyOwner {
	m.reconcileLocked(c)
	key := latencyOwnerKey(model.ID, capability)
	owner := m.entries[key]
	if owner == nil || owner.signature != signature {
		if owner == nil && len(m.entries) >= config.MaxRoutingOwners {
			return nil
		}
		owner = &latencyOwner{signature: signature, samples: make([]latencySample, len(model.Targets))}
		m.entries[key] = owner
	}
	return owner
}
func freshLatency(sample latencySample, now time.Time, maxAge time.Duration) bool {
	return sample.samples > 0 && !now.Before(sample.at) && now.Sub(sample.at) < maxAge
}

// The mutex covers both the probe decision and cursor advancement. A probe is
// merely this client's normal request; it never performs an extra health call.
//
// The observations belong to the configured alias, indexed by its own
// targets, whatever subset of them this request may use (tag routing, a
// pinned continuation): only the candidates in original compete, and a
// narrower set neither resets nor shifts the scores of the full one.
func (s *Server) latencyTargetOrder(c *config.Config, model *config.Model, capability string, body map[string]json.RawMessage, original []int) []int {
	if s.latency == nil || !c.Features["latency_routing"] || s.config.Load() != c.Snapshot() || len(original) < 2 {
		return original
	}
	alias, positions := latencyAlias(c, model)
	if !latencyEnabled(c, alias, capability, body) {
		return original
	}
	candidate := make(map[int]int, len(original))
	for _, index := range original {
		if index >= 0 && index < len(positions) {
			candidate[positions[index]] = index
		}
	}
	if len(candidate) < 2 {
		return original
	}
	signature := latencySignature(c, alias)
	// Other replicas' observations (shared routing state), read from
	// the worker's snapshot without waiting for the store.
	remote := s.remoteLatency(c, alias.ID, capability)
	m := s.latency
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.config.Load() != c.Snapshot() {
		return original
	}
	owner := m.ownerLocked(c, alias, capability, signature)
	if owner == nil {
		return original
	}
	now, maxAge := m.now(), alias.LatencyRouting.MaxAgeDuration()
	best := -1
	var bestScore time.Duration
	for i, sample := range owner.samples {
		if _, ok := candidate[i]; !ok {
			continue
		}
		if score, fresh := effectiveLatency(sample, remote, i, now, maxAge); fresh && (best < 0 || score < bestScore) {
			best, bestScore = i, score
		}
	}
	owner.selections++
	if best < 0 || owner.selections%uint64(alias.LatencyRouting.ProbeEvery) == 0 { // #nosec G115 -- ProbeEvery is validated positive; modulo only
		// Probe the next candidate after the cursor, in alias order, so the
		// rotation covers every target whatever sets the requests carry.
		n := uint64(len(alias.Targets)) // #nosec G115 -- a slice length is never negative
		for step := uint64(0); step < n; step++ {
			index := int((owner.cursor + step) % n) // #nosec G115 -- modulo the target count is below len(alias.Targets)
			if _, ok := candidate[index]; ok {
				best = index
				owner.cursor += step + 1
				break
			}
		}
	}
	owner.samples[best].selected++
	first := candidate[best]
	order := append([]int(nil), original...)
	for i, index := range order {
		if index == first {
			copy(order[1:i+1], order[:i])
			order[0] = first
			break
		}
	}
	return order
}

// latencyAlias is the configured alias behind model and the alias index of
// each of model's targets. A model the configuration does not know (or one
// that changed under the request) is its own alias.
func latencyAlias(c *config.Config, model *config.Model) (*config.Model, []int) {
	if alias, positions, ok := aliasTargets(c, model); ok {
		return alias, positions
	}
	positions := make([]int, len(model.Targets))
	for i := range positions {
		positions[i] = i
	}
	return model, positions
}

// Must be started immediately before a real forward, after all admission and
// breaker checks, and completed immediately after response headers/transport.
func (s *Server) startLatencyAttempt(ctx context.Context, c *config.Config, model *config.Model, capability string, body map[string]json.RawMessage, target int) func(*http.Response, error) {
	noop := func(*http.Response, error) {}
	// The flag is checked first: mapping the request's targets back to the
	// alias encodes every target, a cost every request paid with the
	// feature off.
	if s.latency == nil || !c.Features["latency_routing"] || s.config.Load() != c.Snapshot() || ctx.Err() != nil || target < 0 || target >= len(model.Targets) {
		return noop
	}
	// Observations are kept by alias target, not by the request's subset.
	model, positions := latencyAlias(c, model)
	target = positions[target]
	if !latencyEnabled(c, model, capability, body) {
		return noop
	}
	signature := latencySignature(c, model)
	m := s.latency
	m.mu.Lock()
	if s.config.Load() != c.Snapshot() {
		m.mu.Unlock()
		return noop
	}
	owner := m.ownerLocked(c, model, capability, signature)
	started := m.now()
	m.mu.Unlock()
	if owner == nil {
		return noop
	}
	var once sync.Once
	return func(response *http.Response, err error) {
		once.Do(func() {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || s.config.Load() != c.Snapshot() {
				return
			}
			code := 0
			if response != nil {
				code = response.StatusCode
				if code < 100 || code > 599 || strings.HasPrefix(strings.ToLower(response.Header.Get("Content-Type")), "text/event-stream") {
					return
				}
			}
			if err == nil && (response == nil || code < 200 || code >= 400 && code != 429 && code < 500) {
				return
			}
			now := m.now()
			duration := now.Sub(started)
			if duration < 0 {
				return
			}
			if err != nil || code == 429 || code >= 500 {
				duration += latencyFailurePenalty
			}
			// Check mutable env credentials again so an old response cannot revive a
			// score belonging to a credential that rotated during the request.
			if latencySignature(c, model) != signature {
				return
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.snapshot != c.Snapshot() || m.entries[latencyOwnerKey(model.ID, capability)] != owner {
				return
			}
			sample := &owner.samples[target]
			if !freshLatency(*sample, now, model.LatencyRouting.MaxAgeDuration()) {
				sample.score = duration
			} else {
				sample.score = time.Duration(.8*float64(sample.score) + .2*float64(duration))
			}
			sample.at = now
			sample.samples++
		})
	}
}
