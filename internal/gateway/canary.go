package gateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Canary routing (canary_routing). An alias with a canary policy is
// split in two sides. The side of a request is drawn from a keyed digest
// of the key or session (sticky), or per request, against the percent:
// the stable side never reaches the canary or shadow target, the canary
// side tries the canary target first and falls back to the stable ones.
// The split narrows the candidate targets before any strategy runs, the
// way tag routing does, so weights, latency, adaptive order and affinity
// work inside each side unchanged. With the flag off an alias with a policy
// routes to its stable targets only: turning it off is the kill switch.
//
// With canary_shadow, a sample of stateless requests is copied in the
// background to the shadow target as the same key (charged and logged as
// shadow); its answer is discarded and nothing it does reaches the caller.
// With canary_auto_rollback, the canary target's outcomes are watched and
// the percent drops to 0 when they pass a threshold.

const (
	canarySideStable = "stable"
	canarySideCanary = "canary"
	// canarySidePinned is a stateful call: it keeps every target but the
	// shadow, so a continuation reaches the provider holding its state.
	canarySidePinned = "pinned"
	canarySideShadow = "shadow"
)

type canaryEvent struct {
	at      time.Time
	failure bool
	latency time.Duration
	timed   bool
}

type canaryOwner struct {
	signature [32]byte
	events    []canaryEvent
	next      int
	// tripped is the local rollback: the canary percent is 0 on this
	// replica until the policy changes.
	tripped    bool
	trippedAt  time.Time
	reason     string
	persisting bool
	persisted  string
	counters   struct {
		Stable, Canary, CanaryFailures, StableFailures uint64
	}
	shadow struct {
		Sent, Dropped, Completed, Failed     uint64
		LastStatus                           int
		SampledOut, NotEligible, Unavailable uint64
	}
}

type canaryRouter struct {
	mu       sync.Mutex
	snapshot *config.Config
	entries  map[string]*canaryOwner
	// inflight counts shadow copies per alias, and shadows all of them;
	// kept apart from the owners so an edit never loses a copy in flight.
	inflight map[string]int
	shadows  int
	now      func() time.Time
}

func newCanaryRouter() *canaryRouter {
	return &canaryRouter{entries: map[string]*canaryOwner{}, inflight: map[string]int{}, now: time.Now}
}

func canarySignature(m *config.Model) [32]byte {
	raw, _ := json.Marshal([]any{m.Targets, m.Canary})
	return sha256.Sum256(raw)
}

// ownerLocked returns the alias's state, reset when its targets or policy
// change; aliases without a policy own none.
func (a *canaryRouter) ownerLocked(c *config.Config, m *config.Model) *canaryOwner {
	if a.snapshot != c.Snapshot() {
		a.snapshot = c.Snapshot()
		configured := map[string]bool{}
		for _, model := range c.Models {
			if model.Canary != nil && !model.Disabled {
				configured[model.ID] = true
			}
		}
		for id := range a.entries {
			if !configured[id] {
				delete(a.entries, id)
			}
		}
	}
	if m.Canary == nil {
		return nil
	}
	signature := canarySignature(m)
	owner := a.entries[m.ID]
	if owner == nil || owner.signature != signature {
		if owner == nil && len(a.entries) >= config.MaxRoutingOwners {
			return nil
		}
		owner = &canaryOwner{signature: signature}
		a.entries[m.ID] = owner
	}
	return owner
}

// shadowRoute marks the gateway's own shadow copy: only the shadow target
// of alias serves it. The context key type is unexported, so no client can
// set it.
type shadowRoute struct {
	alias  string
	target affinityTarget
}
type shadowRouteKey struct{}

// shadowNextKey asks internalCall to mark the call it makes as a shadow
// copy (and only that call).
type shadowNextKey struct{}

func shadowCall(r *http.Request) bool {
	_, ok := r.Context().Value(shadowRouteKey{}).(shadowRoute)
	return ok
}

// canaryRequest is one request's side of an alias with a canary policy.
type canaryRequest struct {
	s         *Server
	c         *config.Config
	alias     *config.Model
	side      string
	canaryID  affinityTarget
	shadowID  affinityTarget
	hasShadow bool
}

// canaryFor returns the request's side, or nil when the alias has no
// policy. continuation is true for a call that must reach the provider
// holding its state: it keeps every target but the shadow, whatever the
// flag (narrowing could leave it nowhere to go).
func (s *Server) canaryFor(r *http.Request, k *config.Key, c *config.Config, model *config.Model, continuation bool) *canaryRequest {
	if s.canary == nil || len(model.Targets) == 0 {
		return nil
	}
	// latencyAlias encodes every target to map the request's model back to
	// its alias; the policy it returns is either the model's own or that of
	// the first enabled alias with the same ID. When neither has one, the
	// answer is nil without the mapping.
	if model.Canary == nil && !aliasHasCanary(c, model.ID) {
		return nil
	}
	alias, _ := latencyAlias(c, model)
	p := alias.Canary
	if p == nil || alias.Disabled || p.Target >= len(alias.Targets) {
		return nil
	}
	q := &canaryRequest{s: s, c: c, alias: alias, canaryID: affinityTargetIdentity(alias.Targets[p.Target])}
	if p.Shadow != nil && p.Shadow.Target < len(alias.Targets) {
		q.shadowID, q.hasShadow = affinityTargetIdentity(alias.Targets[p.Shadow.Target]), true
	}
	if route, ok := r.Context().Value(shadowRouteKey{}).(shadowRoute); ok {
		if route.alias != alias.ID || !q.hasShadow || route.target != q.shadowID {
			// The policy changed under the copy: send nothing.
			q.side, q.hasShadow = canarySideShadow, false
			return q
		}
		q.side = canarySideShadow
		return q
	}
	switch {
	case continuation:
		q.side = canarySidePinned
	case !c.Features["canary_routing"]:
		q.side = canarySideStable
	default:
		percent := p.Percent
		if s.canaryTripped(c, alias) {
			percent = 0
		}
		q.side = canarySideStable
		if percent > 0 && canaryBucket(s, r, k, alias, p) < uint64(percent)*100 {
			q.side = canarySideCanary
		}
	}
	return q
}

// aliasHasCanary reports whether the alias latencyAlias would map a model
// with this ID to (the first enabled configured model with the ID, as in
// aliasTargets) has a canary policy.
func aliasHasCanary(c *config.Config, id string) bool {
	for i := range c.Models {
		if c.Models[i].ID == id && !c.Models[i].Disabled {
			return c.Models[i].Canary != nil
		}
	}
	return false
}

// canaryBucket draws 0..9999 for the request: from a keyed digest of the
// key (or session) so the draw is the same on every replica and request,
// or at random with sticky request.
func canaryBucket(s *Server, r *http.Request, k *config.Key, alias *config.Model, p *config.CanaryPolicy) uint64 {
	mode := p.StickyMode()
	if mode == config.CanaryStickyRequest || k == nil {
		var b [8]byte
		_, _ = rand.Read(b[:])
		return binary.BigEndian.Uint64(b[:]) % 10000
	}
	subject := ""
	if mode == config.CanaryStickySession {
		// The affinity reader: one visible-ASCII header value, else the
		// key decides.
		if value, ok := affinitySubject(r, k, &config.RoutingAffinityPolicy{Mode: config.AffinityModeSession, Header: p.Header}); ok {
			subject = value
		} else {
			mode = config.CanaryStickyKey
		}
	}
	organization := ""
	if u := usageFor(r); u != nil {
		organization = u.organization
	}
	raw, _ := json.Marshal([]string{"canary-v1", mode, organization, k.Team, k.ID, alias.ID, subject})
	digest := s.routingDigest(raw)
	return binary.BigEndian.Uint64(digest[:8]) % 10000
}

// narrow returns model restricted to the request's side. It may return a
// model without targets: the caller refuses the request then.
func (q *canaryRequest) narrow(model *config.Model) *config.Model {
	if q == nil {
		return model
	}
	keep := func(t config.Target) bool {
		id := affinityTargetIdentity(t)
		switch q.side {
		case canarySideShadow:
			return q.hasShadow && id == q.shadowID
		case canarySideStable:
			return id != q.canaryID && (!q.hasShadow || id != q.shadowID)
		}
		return !q.hasShadow || id != q.shadowID
	}
	targets := make([]config.Target, 0, len(model.Targets))
	for _, t := range model.Targets {
		if keep(t) {
			targets = append(targets, t)
		}
	}
	if len(targets) == len(model.Targets) {
		return model
	}
	copied := *model
	copied.Targets = targets
	return &copied
}

// reorder puts the canary target first on the canary side; the strategies
// already ordered the rest.
func (q *canaryRequest) reorder(model *config.Model, order []int) []int {
	if q == nil || q.side != canarySideCanary {
		return order
	}
	at := -1
	for i, index := range order {
		if index >= 0 && index < len(model.Targets) && affinityTargetIdentity(model.Targets[index]) == q.canaryID {
			at = i
			break
		}
	}
	if at <= 0 {
		return order
	}
	out := make([]int, 0, len(order))
	out = append(out, order[at])
	out = append(out, order[:at]...)
	return append(out, order[at+1:]...)
}

// refuse answers a request whose side has no eligible target.
func (q *canaryRequest) refuse(w http.ResponseWriter, model *config.Model) bool {
	if q == nil || len(model.Targets) > 0 {
		return false
	}
	if q.side == canarySideShadow {
		// gateway:problem-policy the canary shadow side has no eligible target and refuses without dispatch
		problem(w, 503, "shadow_target_unavailable", "The shadow target is no longer eligible")
		return true
	}
	// gateway:problem-policy this canary side has no eligible target and refuses without dispatch
	problem(w, 503, "no_eligible_target", "No target of this side of the canary is eligible for this request")
	return true
}

// record counts an attempt's outcome for the status and the rollback
// decision; the shadow copy is counted on its own.
func (q *canaryRequest) record(model *config.Model, index int, response *http.Response, err error, started time.Time) {
	if q == nil || q.side == canarySideShadow || index < 0 || index >= len(model.Targets) || errors.Is(err, context.Canceled) || providerNotSent(err) {
		return
	}
	counted, failure := adaptiveFailure(response, err, false)
	if !counted {
		return
	}
	isCanary := affinityTargetIdentity(model.Targets[index]) == q.canaryID
	a := q.s.canary
	now := a.now()
	a.mu.Lock()
	owner := a.ownerLocked(q.c, q.alias)
	if owner == nil {
		a.mu.Unlock()
		return
	}
	if !isCanary {
		owner.counters.Stable++
		if failure {
			owner.counters.StableFailures++
		}
		a.mu.Unlock()
		return
	}
	owner.counters.Canary++
	if failure {
		owner.counters.CanaryFailures++
	}
	event := canaryEvent{at: now, failure: failure}
	if response != nil && !failure && !strings.HasPrefix(strings.ToLower(response.Header.Get("Content-Type")), "text/event-stream") {
		event.latency, event.timed = now.Sub(started), true
	}
	if len(owner.events) < config.MaxCanaryOutcomes {
		owner.events = append(owner.events, event)
	} else {
		owner.events[owner.next] = event
		owner.next = (owner.next + 1) % config.MaxCanaryOutcomes
	}
	trip := ""
	if q.c.Features["canary_auto_rollback"] && q.alias.Canary.AutoRollback != nil && !owner.tripped && q.alias.Canary.Percent > 0 {
		trip = owner.evaluateLocked(q.alias.Canary.AutoRollback, now)
		if trip != "" {
			owner.tripped, owner.trippedAt, owner.reason = true, now.UTC(), trip
		}
	}
	persist := trip != "" && !owner.persisting
	if persist {
		owner.persisting = true
	}
	a.mu.Unlock()
	if persist {
		q.s.persistCanaryRollback(q.c, q.alias.ID, owner, trip)
	}
}

// evaluateLocked returns why the canary must roll back, or "".
func (o *canaryOwner) evaluateLocked(p *config.CanaryAutoRollback, now time.Time) string {
	oldest := now.Add(-p.WindowDuration())
	var n, failures, timed int
	var total time.Duration
	for _, e := range o.events {
		if e.at.Before(oldest) {
			continue
		}
		n++
		if e.failure {
			failures++
		}
		if e.timed {
			timed++
			total += e.latency
		}
	}
	if n < p.Minimum() {
		return ""
	}
	if float64(failures)/float64(n) > p.ErrorRate() {
		return "error_rate"
	}
	if limit := p.Latency(); limit > 0 && timed > 0 && total/time.Duration(timed) > limit {
		return "latency"
	}
	return ""
}

func (s *Server) canaryTripped(c *config.Config, alias *config.Model) bool {
	if !c.Features["canary_auto_rollback"] || alias.Canary.AutoRollback == nil {
		return false
	}
	a := s.canary
	a.mu.Lock()
	defer a.mu.Unlock()
	owner := a.ownerLocked(c, alias)
	return owner != nil && owner.tripped
}

// persistCanaryRollback writes the rollback (canary percent 0) as a new
// routing version, so every replica and the console see it. It runs off
// the request path, once per trip, and only while the stored alias still
// has the policy that tripped: a concurrent human edit or another
// replica's rollback wins, and this one stops.
func (s *Server) persistCanaryRollback(c *config.Config, alias string, owner *canaryOwner, reason string, then ...func(state string)) {
	done := func(state string) {
		a := s.canary
		a.mu.Lock()
		owner.persisted = state
		a.mu.Unlock()
		s.log.Info("canary_auto_rollback", "model", alias, "reason", reason, "persisted", state)
		// The caller that asked (a route experiment) learns
		// what was written.
		for _, f := range then {
			f(state)
		}
	}
	if s.store == nil || !c.Features["routing_versions"] {
		done("local")
		return
	}
	b := &s.bg
	b.init()
	b.add()
	go func() {
		defer corekit.RecoverWorker(s.log, "canary_auto_rollback")
		defer b.done()
		ctx, cancel := s.backgroundStoreContext(b.ctx, 10*time.Second)
		defer cancel()
		for attempt := 0; attempt < 3; attempt++ {
			// The version first: a refresh publishes the configuration
			// before the version, so a newer configuration with an older
			// version only makes the CAS fail and retry, never revert a
			// save this goroutine has not seen.
			expected := s.version.Load()
			current := s.config.Load()
			if current.SourceOfTruthFile() && current.Declares("models", alias) {
				// The GitOps file owns the alias: only the file can change it.
				done("file_owned")
				return
			}
			var model *config.Model
			for i := range current.Models {
				if current.Models[i].ID == alias {
					model = &current.Models[i]
				}
			}
			if model == nil || model.Canary == nil || canarySignature(model) != owner.signature {
				done("superseded")
				return
			}
			next := *model
			policy := *model.Canary
			policy.Percent = 0
			next.Canary = &policy
			candidate, err := cloneConfig(current)
			if err != nil {
				done("failed")
				return
			}
			for i := range candidate.Models {
				if candidate.Models[i].ID == alias {
					candidate.Models[i] = next
				}
			}
			if err := candidate.Validate(); err != nil {
				done("failed")
				return
			}
			write := store.WithAuditActor(store.WithRoutingVersion(ctx, store.RoutingVersionWrite{Source: store.RoutingVersionAutoRollback, Previous: model}), "system:canary_auto_rollback")
			_, err = s.store.UpsertModel(write, next, expected, "")
			if errors.Is(err, store.ErrConflict) {
				_ = s.RefreshControl(ctx)
				continue
			}
			if err != nil {
				s.log.Warn("canary_auto_rollback_write_failed", "model", alias, "error_class", "storage")
				done("failed")
				return
			}
			_ = s.RefreshControl(ctx)
			state := "superseded"
			for _, m := range s.config.Load().Models {
				if m.ID == alias && m.Canary != nil && m.Canary.Percent == 0 {
					state = "stored"
				}
			}
			done(state)
			return
		}
		done("conflict")
	}()
}

// shadowCapability lists the routes a shadow copy may follow: stateless
// requests whose repetition creates nothing at the provider.
func shadowCapability(capability string) bool {
	switch capability {
	case "chat", "embeddings", "moderations", "rerank", "messages", "responses":
		return true
	}
	return false
}

// shadowHeaders are the client headers a copy keeps: protocol versions
// and betas, never credentials, idempotency keys or request IDs.
var shadowHeaders = []string{"Anthropic-Version", "Anthropic-Beta", "Openai-Beta"}

// dispatchShadow copies the request to the shadow target in the
// background. raw is the client's body; candidates is the request's
// candidate set before the split (the copy is sent only while the shadow
// target is among them).
func (q *canaryRequest) dispatchShadow(r *http.Request, k *config.Key, capability string, stateless bool, candidates *config.Model, raw []byte) {
	if q == nil || q.side == canarySideShadow || !q.hasShadow || k == nil || len(raw) == 0 || !q.c.Features["canary_routing"] || !q.c.Features["canary_shadow"] || isInternalCall(r) || q.s.draining.Load() {
		return
	}
	p := q.alias.Canary.Shadow
	a := q.s.canary
	eligible := stateless && shadowCapability(capability)
	if eligible && capability == "responses" {
		// A stored response would stay at the shadow provider, unreferenced:
		// only store:false requests are copied.
		var body struct {
			Store *bool `json:"store"`
		}
		eligible = json.Unmarshal(raw, &body) == nil && body.Store != nil && !*body.Store
	}
	present := false
	for _, t := range candidates.Targets {
		present = present || affinityTargetIdentity(t) == q.shadowID
	}
	var sample [2]byte
	_, _ = rand.Read(sample[:])
	a.mu.Lock()
	owner := a.ownerLocked(q.c, q.alias)
	if owner == nil {
		a.mu.Unlock()
		return
	}
	switch {
	case !eligible:
		owner.shadow.NotEligible++
		a.mu.Unlock()
		return
	case !present:
		owner.shadow.Unavailable++
		a.mu.Unlock()
		return
	case int(binary.BigEndian.Uint16(sample[:])%100) >= p.SamplePercent():
		owner.shadow.SampledOut++
		a.mu.Unlock()
		return
	case a.inflight[q.alias.ID] >= p.Concurrency() || a.shadows >= config.MaxCanaryShadowInFlight:
		owner.shadow.Dropped++
		a.mu.Unlock()
		return
	}
	a.inflight[q.alias.ID]++
	owner.shadow.Sent++
	a.shadows++
	a.mu.Unlock()
	body := append([]byte(nil), raw...)
	path := r.URL.Path
	headers := []string{}
	for _, name := range shadowHeaders {
		if v := r.Header.Get(name); v != "" {
			headers = append(headers, name, v)
		}
	}
	route := shadowRoute{alias: q.alias.ID, target: q.shadowID}
	requestID := requestIDOf(r) + "-shadow"
	timeout := 10 * time.Minute
	if d, err := time.ParseDuration(q.alias.RequestTimeout); err == nil && d > 0 && d < timeout {
		timeout = d
	}
	b := &q.s.bg
	b.init()
	b.add()
	parent := context.WithoutCancel(r.Context())
	go func() {
		defer corekit.RecoverWorker(q.s.log, "canary_shadow")
		defer b.done()
		// internalCall turns shadowNextKey into the shadow marker of this
		// call only; the gateway's own nested calls of the copy lose it.
		// timeout-policy:outbound the shadow copy calls a provider: the alias's request_timeout, capped at 10 minutes for a copy nobody waits on
		ctx, cancel := context.WithTimeout(context.WithValue(parent, shadowNextKey{}, route), timeout)
		defer cancel()
		stop := context.AfterFunc(b.ctx, cancel)
		defer stop()
		rec := q.s.internalCall(ctx, http.MethodPost, path, body, k, requestID, headers...)
		a.mu.Lock()
		if a.inflight[route.alias]--; a.inflight[route.alias] <= 0 {
			delete(a.inflight, route.alias)
		}
		a.shadows--
		owner.shadow.LastStatus = rec.Code
		if rec.Code < 400 {
			owner.shadow.Completed++
		} else {
			owner.shadow.Failed++
		}
		a.mu.Unlock()
	}()
}

type canaryStatus struct {
	Alias            string     `json:"alias"`
	Enabled          bool       `json:"enabled"`
	Target           int        `json:"target"`
	Percent          int        `json:"percent"`
	EffectivePercent int        `json:"effective_percent"`
	Sticky           string     `json:"sticky"`
	Header           string     `json:"header,omitempty"`
	StableRequests   uint64     `json:"stable_requests"`
	StableFailures   uint64     `json:"stable_failures"`
	CanaryRequests   uint64     `json:"canary_requests"`
	CanaryFailures   uint64     `json:"canary_failures"`
	WindowOutcomes   int        `json:"window_outcomes"`
	WindowFailures   int        `json:"window_failures"`
	WindowLatencyMS  *float64   `json:"window_latency_ms"`
	AutoRollback     bool       `json:"auto_rollback"`
	RolledBack       bool       `json:"rolled_back"`
	RolledBackAt     *time.Time `json:"rolled_back_at,omitempty"`
	RollbackReason   string     `json:"rollback_reason,omitempty"`
	RollbackStored   string     `json:"rollback_stored,omitempty"`
	Shadow           *struct {
		Target         int    `json:"target"`
		Enabled        bool   `json:"enabled"`
		Percent        int    `json:"percent"`
		MaxConcurrency int    `json:"max_concurrency"`
		InFlight       int    `json:"in_flight"`
		Sent           uint64 `json:"sent"`
		Completed      uint64 `json:"completed"`
		Failed         uint64 `json:"failed"`
		Dropped        uint64 `json:"dropped"`
		SampledOut     uint64 `json:"sampled_out"`
		NotEligible    uint64 `json:"not_eligible"`
		Unavailable    uint64 `json:"unavailable"`
		LastStatus     int    `json:"last_status,omitempty"`
	} `json:"shadow,omitempty"`
}

// canaryStatuses lists every alias with a canary policy on this replica.
func (s *Server) canaryStatuses(c *config.Config) []canaryStatus {
	out := []canaryStatus{}
	if s.canary == nil {
		return out
	}
	a := s.canary
	now := a.now()
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range c.Models {
		m := &c.Models[i]
		if m.Canary == nil || m.Disabled {
			continue
		}
		p := m.Canary
		row := canaryStatus{Alias: m.ID, Enabled: c.Features["canary_routing"], Target: p.Target, Percent: p.Percent, Sticky: p.StickyMode(), AutoRollback: c.Features["canary_auto_rollback"] && p.AutoRollback != nil}
		if p.StickyMode() == config.CanaryStickySession {
			row.Header = p.HeaderName()
		}
		if row.Enabled {
			row.EffectivePercent = p.Percent
		}
		owner := a.ownerLocked(c, m)
		if owner != nil {
			row.StableRequests, row.StableFailures, row.CanaryRequests, row.CanaryFailures = owner.counters.Stable, owner.counters.StableFailures, owner.counters.Canary, owner.counters.CanaryFailures
			window := 5 * time.Minute
			if p.AutoRollback != nil {
				window = p.AutoRollback.WindowDuration()
			}
			var timed int
			var total time.Duration
			for _, e := range owner.events {
				if e.at.Before(now.Add(-window)) {
					continue
				}
				row.WindowOutcomes++
				if e.failure {
					row.WindowFailures++
				}
				if e.timed {
					timed++
					total += e.latency
				}
			}
			if timed > 0 {
				ms := float64(total/time.Duration(timed)) / float64(time.Millisecond)
				row.WindowLatencyMS = &ms
			}
			if owner.tripped && row.AutoRollback {
				at := owner.trippedAt
				row.RolledBack, row.RolledBackAt, row.RollbackReason, row.RollbackStored = true, &at, owner.reason, owner.persisted
				row.EffectivePercent = 0
			}
		}
		if p.Shadow != nil {
			sh := &struct {
				Target         int    `json:"target"`
				Enabled        bool   `json:"enabled"`
				Percent        int    `json:"percent"`
				MaxConcurrency int    `json:"max_concurrency"`
				InFlight       int    `json:"in_flight"`
				Sent           uint64 `json:"sent"`
				Completed      uint64 `json:"completed"`
				Failed         uint64 `json:"failed"`
				Dropped        uint64 `json:"dropped"`
				SampledOut     uint64 `json:"sampled_out"`
				NotEligible    uint64 `json:"not_eligible"`
				Unavailable    uint64 `json:"unavailable"`
				LastStatus     int    `json:"last_status,omitempty"`
			}{Target: p.Shadow.Target, Enabled: row.Enabled && c.Features["canary_shadow"], Percent: p.Shadow.SamplePercent(), MaxConcurrency: p.Shadow.Concurrency(), InFlight: a.inflight[m.ID]}
			if owner != nil {
				st := owner.shadow
				sh.Sent, sh.Completed, sh.Failed, sh.Dropped, sh.SampledOut, sh.NotEligible, sh.Unavailable, sh.LastStatus = st.Sent, st.Completed, st.Failed, st.Dropped, st.SampledOut, st.NotEligible, st.Unavailable, st.LastStatus
			}
			row.Shadow = sh
		}
		out = append(out, row)
	}
	return out
}
