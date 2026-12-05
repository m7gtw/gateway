// Package adaptiverouting is the Enterprise adaptive routing
// (adaptive_routing, adaptive_routing_native), under the m7gtw
// Enterprise License.
//
// An alias with adaptive_routing orders its
// targets by passive provider and key health. Everything it knows comes
// from the gateway's own traffic: no request is ever sent to learn.
//
// Ranking, most significant first, ties kept in the incoming order:
//  1. available before cooling: a target in cooldown after consecutive
//     failures, under a recovery trial, or whose credential pool has every
//     key cooling goes last;
//  2. lower failure share over the bounded outcome history;
//  3. fewer requests in flight to the destination on this replica;
//  4. lower header latency (EWMA); no sample yet sorts first, so a new or
//     reset target is tried by real traffic.
//
// The decision is deterministic for a given state; there is no randomness.
package adaptiverouting

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
)

const flag = "adaptive_routing"

func init() {
	eehooks.NewAdaptiveRouter = func() eehooks.AdaptiveRouter { return newRouter() }
}

type outcome struct {
	failure bool
	at      time.Time
}

// outcomeAge is how many cooldowns an outcome keeps counting in
// the failure share: a past failure is forgiven with time, so a target
// that failed once is not demoted for the life of the process.
const outcomeAge = 10

type targetState struct {
	ring          []outcome
	next, count   int
	consecutive   int
	cooldownUntil time.Time
	// trialUntil marks a recovery trial in flight: after a cooldown, one
	// real request may try the target while the others still treat it as
	// cooling, so a still-failing target is not hit by every request.
	trialUntil time.Time
	latency    time.Duration
	samples    uint64
	selected   uint64
}

type aliasState struct {
	signature [32]byte
	targets   []targetState
	decisions []eehooks.AdaptiveDecision
	next      int
	total     uint64
}

type router struct {
	mu         sync.Mutex
	snapshot   *config.Config
	configured map[string]bool
	entries    map[string]*aliasState
	now        func() time.Time
}

func newRouter() *router {
	return &router{entries: map[string]*aliasState{}, now: time.Now}
}

func signatureOf(h eehooks.AdaptiveHost, c *config.Config, m *config.Model) [32]byte {
	raw, _ := json.Marshal([]any{m.Targets, m.AdaptiveRouting, h.LatencySignature(c, m)})
	return sha256.Sum256(raw)
}

// ownerLocked returns the alias's state, resetting it when the alias, its
// policy or a target provider or credential changed (signature, computed
// by the caller outside the lock). Only configured adaptive aliases own
// state: a model name a client invents (a wildcard) never creates an
// entry, and aliases no longer configured are dropped, so the state stays
// bounded by the configuration.
func (a *router) ownerLocked(c *config.Config, m *config.Model, signature [32]byte) *aliasState {
	if a.snapshot != c.Snapshot() {
		a.snapshot = c.Snapshot()
		a.configured = map[string]bool{}
		for _, model := range c.Models {
			if model.AdaptiveRouting != nil && !model.Disabled {
				a.configured[model.ID] = true
			}
		}
		for id := range a.entries {
			if !a.configured[id] {
				delete(a.entries, id)
			}
		}
	}
	if m.AdaptiveRouting == nil || !a.configured[m.ID] {
		return nil
	}
	owner := a.entries[m.ID]
	if owner == nil || owner.signature != signature {
		if owner == nil && len(a.entries) >= config.MaxRoutingOwners {
			return nil
		}
		owner = &aliasState{signature: signature, targets: make([]targetState, len(m.Targets)), decisions: make([]eehooks.AdaptiveDecision, 0, config.AdaptiveDecisionHistory)}
		for i := range owner.targets {
			owner.targets[i].ring = make([]outcome, m.AdaptiveRouting.History)
		}
		a.entries[m.ID] = owner
	}
	return owner
}

// window counts the outcomes still in the failure share at now: the bounded
// ring, and within it only those younger than outcomeAge cooldowns.
func (t *targetState) window(now time.Time, cooldown time.Duration) (outcomes, failures int) {
	oldest := now.Add(-outcomeAge * cooldown)
	for i := 0; i < t.count; i++ {
		o := t.ring[i]
		if o.at.Before(oldest) {
			continue
		}
		outcomes++
		if o.failure {
			failures++
		}
	}
	return outcomes, failures
}

// Order reorders original (indexes into model.Targets). Only the candidates
// in original compete: a pinned continuation or tag routing narrows them,
// and the state of the others is neither read nor reset.
func (a *router) Order(h eehooks.AdaptiveHost, c *config.Config, model *config.Model, capability string, original []int) []int {
	if len(original) < 2 || h.Running() != c.Snapshot() {
		return original
	}
	alias, positions := h.LatencyAlias(c, model)
	if !h.AdaptiveApplies(c, alias, capability) {
		return original
	}
	signature := signatureOf(h, c, alias)
	a.mu.Lock()
	defer a.mu.Unlock()
	if h.Running() != c.Snapshot() {
		return original
	}
	owner := a.ownerLocked(c, alias, signature)
	if owner == nil {
		return original
	}
	now := a.now()
	cooldown := alias.AdaptiveRouting.CooldownDuration()
	type row struct {
		index, position int
		cooling         bool
		share           float64
		load            int64
		latency         time.Duration
		known           bool
		recovering      bool
	}
	rows := make([]row, 0, len(original))
	cooling := 0
	for position, index := range original {
		if index < 0 || index >= len(positions) {
			return original
		}
		t := &owner.targets[positions[index]]
		target := model.Targets[index]
		r := row{index: index, position: position, latency: t.latency, known: t.samples > 0}
		if outcomes, failures := t.window(now, cooldown); outcomes > 0 {
			r.share = float64(failures) / float64(outcomes)
		}
		recovering := t.consecutive >= alias.AdaptiveRouting.FailureThreshold && !now.Before(t.cooldownUntil)
		r.cooling = now.Before(t.cooldownUntil) || now.Before(t.trialUntil)
		r.recovering = recovering && !r.cooling
		if p := h.ProviderByID(c, target.Provider); p != nil {
			local, remote := h.DestinationInFlight(c, target, p)
			r.load = local + remote
			// Key pools rotate keys for Chat only; other capabilities send
			// with the primary key, whatever the pool's state.
			if capability == "chat" && p.HasCredentialPool() && h.ProviderCredentialsExhausted(c, p.ID, now) {
				r.cooling, r.recovering = true, false
			}
		}
		if r.cooling {
			cooling++
		}
		rows = append(rows, r)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.cooling != b.cooling {
			return !a.cooling
		}
		// A target whose cooldown just ended gets its single recovery
		// trial ahead of healthier peers; otherwise it could never prove it
		// recovered while one of them stays healthy.
		if a.recovering != b.recovering {
			return a.recovering
		}
		if a.share != b.share {
			return a.share < b.share
		}
		if a.load != b.load {
			return a.load < b.load
		}
		if a.known != b.known {
			return !a.known
		}
		if a.latency != b.latency {
			return a.latency < b.latency
		}
		return a.position < b.position
	})
	first := rows[0]
	reason := "best_health"
	switch {
	case first.cooling:
		reason = "all_cooling"
	case first.recovering:
		// One trial at a time: the others keep treating it as cooling
		// until its outcome arrives or the cooldown passes again.
		owner.targets[positions[first.index]].trialUntil = now.Add(alias.AdaptiveRouting.CooldownDuration())
		reason = "recovery_trial"
	case !first.known:
		reason = "unobserved"
	}
	owner.targets[positions[first.index]].selected++
	owner.total++
	decision := eehooks.AdaptiveDecision{At: now.UTC(), Target: positions[first.index], Reason: reason, Eligible: len(rows), Cooling: cooling}
	if len(owner.decisions) < config.AdaptiveDecisionHistory {
		owner.decisions = append(owner.decisions, decision)
	} else {
		owner.decisions[owner.next] = decision
		owner.next = (owner.next + 1) % config.AdaptiveDecisionHistory
	}
	out := make([]int, len(rows))
	for i, r := range rows {
		out[i] = r.index
	}
	return out
}

// Start must run immediately before a real forward, after
// admission, breaker and credential checks: a refusal before send is not an
// outcome of the target. The returned function records the attempt once.
func (a *router) Start(h eehooks.AdaptiveHost, ctx context.Context, c *config.Config, model *config.Model, capability string, target int) func(*http.Response, error) {
	noop := func(*http.Response, error) {}
	if !c.Features[flag] || h.Running() != c.Snapshot() || ctx.Err() != nil || target < 0 || target >= len(model.Targets) {
		return noop
	}
	alias, positions := h.LatencyAlias(c, model)
	if !h.AdaptiveApplies(c, alias, capability) {
		return noop
	}
	index := positions[target]
	pooled := false
	if p := h.ProviderByID(c, model.Targets[target].Provider); p != nil {
		pooled = capability == "chat" && p.HasCredentialPool() && c.Features["provider_credential_pools"]
	}
	signature := signatureOf(h, c, alias)
	a.mu.Lock()
	owner := a.ownerLocked(c, alias, signature)
	started := a.now()
	a.mu.Unlock()
	if owner == nil {
		return noop
	}
	var once sync.Once
	return func(response *http.Response, err error) {
		once.Do(func() {
			// A client that went away says nothing about the target, nor
			// does a refusal before send. A gateway deadline (the model's
			// request timeout, a stream clock) that expired while the
			// target had not answered is the target's slowness: it counts.
			deadline := errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded)
			if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) && !deadline || h.AttemptNotSent(err) {
				a.mu.Lock()
				owner.targets[index].trialUntil = time.Time{}
				a.mu.Unlock()
				return
			}
			counted, failure := h.AttemptFailure(response, err, pooled)
			if deadline && response == nil {
				counted, failure = true, true
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.snapshot != c.Snapshot() || a.entries[alias.ID] != owner {
				return
			}
			t := &owner.targets[index]
			// Any result ends a recovery trial, counted or not.
			t.trialUntil = time.Time{}
			if !counted {
				return
			}
			now := a.now()
			t.ring[t.next] = outcome{failure: failure, at: now}
			t.next = (t.next + 1) % len(t.ring)
			t.count = min(t.count+1, len(t.ring))
			if failure {
				t.consecutive++
				if t.consecutive >= alias.AdaptiveRouting.FailureThreshold {
					t.cooldownUntil = now.Add(alias.AdaptiveRouting.CooldownDuration())
				}
				return
			}
			t.consecutive, t.cooldownUntil = 0, time.Time{}
			// Header latency of a buffered answer only; a stream's headers
			// say nothing comparable.
			if response != nil && !strings.HasPrefix(strings.ToLower(response.Header.Get("Content-Type")), "text/event-stream") {
				if d := now.Sub(started); d >= 0 {
					if t.samples == 0 {
						t.latency = d
					} else {
						t.latency = time.Duration(.8*float64(t.latency) + .2*float64(d))
					}
					t.samples++
				}
			}
		})
	}
}

// Statuses is the process-local view; callers enforce global
// providers:read. Recent decisions are newest first.
func (a *router) Statuses(h eehooks.AdaptiveHost, c *config.Config) []eehooks.AdaptiveAliasStatus {
	items := []eehooks.AdaptiveAliasStatus{}
	if h.Running() != c.Snapshot() || !c.Features[flag] {
		return items
	}
	now := a.now()
	type snapshot struct {
		targetState
		outcomes, failures int
	}
	type pending struct {
		row    eehooks.AdaptiveAliasStatus
		model  config.Model
		target []snapshot
	}
	signatures := map[string][32]byte{}
	for i := range c.Models {
		if m := &c.Models[i]; !m.Disabled && m.AdaptiveRouting != nil {
			signatures[m.ID] = signatureOf(h, c, m)
		}
	}
	rows := []pending{}
	a.mu.Lock()
	for _, model := range c.Models {
		if model.Disabled || model.AdaptiveRouting == nil {
			continue
		}
		owner := a.ownerLocked(c, &model, signatures[model.ID])
		row := eehooks.AdaptiveAliasStatus{Alias: model.ID, History: model.AdaptiveRouting.History, FailureThreshold: model.AdaptiveRouting.FailureThreshold, Cooldown: model.AdaptiveRouting.Cooldown, Targets: []eehooks.AdaptiveTargetStatus{}, Recent: []eehooks.AdaptiveDecision{}}
		var targets []snapshot
		if owner != nil {
			row.Decisions = owner.total
			// Everything read from the rings is computed under the lock.
			for i := range owner.targets {
				t := owner.targets[i]
				outcomes, failures := t.window(now, model.AdaptiveRouting.CooldownDuration())
				t.ring = nil
				targets = append(targets, snapshot{targetState: t, outcomes: outcomes, failures: failures})
			}
			for i := len(owner.decisions) - 1; i >= 0; i-- {
				row.Recent = append(row.Recent, owner.decisions[(owner.next+i)%len(owner.decisions)])
			}
		}
		rows = append(rows, pending{row: row, model: model, target: targets})
	}
	a.mu.Unlock()
	// Load and key state come from their own owners, outside this lock.
	for _, p := range rows {
		row := p.row
		for i, target := range p.model.Targets {
			item := eehooks.AdaptiveTargetStatus{Index: i, ProviderID: target.Provider, ModelID: target.Model}
			if provider := h.ProviderByID(c, target.Provider); provider != nil {
				item.InFlight, _ = h.DestinationInFlight(c, target, provider)
				item.KeysExhausted = provider.HasCredentialPool() && h.ProviderCredentialsExhausted(c, provider.ID, now) && p.model.Supports("chat")
			}
			if i < len(p.target) {
				t := p.target[i]
				item.Outcomes, item.Failures, item.ConsecutiveFails, item.Selected = t.outcomes, t.failures, t.consecutive, t.selected
				if t.outcomes > 0 {
					item.FailureShare = float64(t.failures) / float64(t.outcomes)
				}
				if now.Before(t.cooldownUntil) {
					at := t.cooldownUntil.UTC()
					item.CoolingUntil = &at
				}
				if now.Before(t.trialUntil) {
					at := t.trialUntil.UTC()
					item.RecoveryTrialUntil = &at
				}
				if t.samples > 0 {
					ms := float64(t.latency) / float64(time.Millisecond)
					item.HeaderLatencyMS = &ms
				}
			}
			row.Targets = append(row.Targets, item)
		}
		items = append(items, row)
	}
	return items
}

// Cooling implements eehooks.AdaptiveRouter: whether the target is demoted
// right now (cooling or under another request's recovery trial).
func (a *router) Cooling(h eehooks.AdaptiveHost, c *config.Config, model *config.Model, capability string, index int) bool {
	if !c.Features[flag] || h.Running() != c.Snapshot() {
		return false
	}
	alias, positions := h.LatencyAlias(c, model)
	if !h.AdaptiveApplies(c, alias, capability) || index >= len(positions) {
		return false
	}
	signature := signatureOf(h, c, alias)
	a.mu.Lock()
	defer a.mu.Unlock()
	if h.Running() != c.Snapshot() {
		return false
	}
	owner := a.ownerLocked(c, alias, signature)
	if owner == nil {
		return false
	}
	now := a.now()
	t := owner.targets[positions[index]]
	return now.Before(t.cooldownUntil) || now.Before(t.trialUntil)
}

// SetClock implements eehooks.AdaptiveRouter.
func (a *router) SetClock(now func() time.Time) { a.now = now }
