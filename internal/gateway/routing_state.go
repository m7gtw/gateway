package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Shared routing state (shared_routing_state). The passive state the
// routers keep per replica — header latency, in-flight counts per
// destination and routing affinity pins — is published by each replica to
// PostgreSQL and read back from the others by one worker per process, every
// routing_state.sync_interval. The request path never waits for the store:
// it reads the last snapshot the worker built (an atomic pointer) and adds
// its own local state. A failed or slow cycle (routing_state.timeout) drops
// the remote part at once, so routing continues on local state alone, and
// the next successful cycle brings it back.
//
// Remote state only ever reorders targets or tightens a destination
// ceiling: it never admits a request that local checks would refuse, and a
// malformed or oversized document from the store is ignored.

const (
	routingStateOff      = "off"
	routingStateShared   = "shared"
	routingStateFallback = "local_fallback"
	// maxPendingPins bounds the pins waiting for the next cycle.
	maxPendingPins = 20000
	// routingStatePruneEvery runs the bounded prune once per this many
	// cycles.
	routingStatePruneEvery = 60
	// sharedLatencyWeightCap keeps one replica's sample count from
	// drowning the others when scores are averaged.
	sharedLatencyWeightCap = 100
)

type routingStateStore interface {
	SyncRoutingState(ctx context.Context, in store.RoutingStateSync) (store.RoutingStateView, error)
	DeleteRoutingReplica(ctx context.Context, replicaID string) error
}

// sharedLatency is a merged remote observation of one alias target, its
// time on this replica's clock.
type sharedLatency struct {
	score   time.Duration
	at      time.Time
	samples uint64
}

type sharedRoutingSnapshot struct {
	// config is the snapshot the latency keys were resolved against.
	config   *config.Config
	at       time.Time
	latency  map[string][]sharedLatency
	inflight map[string]int64
	replicas int
}

type routingStateDocument struct {
	Version  int                              `json:"v"`
	Latency  map[string][]routingStateLatency `json:"latency,omitempty"`
	InFlight map[string]int64                 `json:"inflight,omitempty"`
}

type routingStateLatency struct {
	Index   int     `json:"i"`
	ScoreMS float64 `json:"s"`
	AgeMS   int64   `json:"a"`
	Samples uint64  `json:"n"`
}

// pendingPin waits for a cycle with its absolute expiry, so an outage
// never extends it; attempts drops a pin the store keeps refusing.
type pendingPin struct {
	pin      store.RoutingPin
	expires  time.Time
	attempts int
}

// maxPinAttempts is how many failed cycles a pin survives.
const maxPinAttempts = 5

type routingStateCounters struct {
	OK, Failed, DroppedPins, PinsWritten, PinsRead uint64
}

type sharedRoutingState struct {
	snapshot atomic.Pointer[sharedRoutingSnapshot]
	mu       sync.Mutex
	pending  map[string]pendingPin
	cursor   time.Time
	exact    bool
	cycles   uint64
	mode     string
	reason   string
	lastOK   time.Time
	lastFail time.Time
	failures int
	replicas int
	counters routingStateCounters
	// override replaces the store in tests.
	override routingStateStore
	now      func() time.Time
}

func newSharedRoutingState() *sharedRoutingState {
	return &sharedRoutingState{pending: map[string]pendingPin{}, mode: routingStateOff, now: time.Now}
}

func (s *Server) routingStateStore() routingStateStore {
	if s.routingState != nil && s.routingState.override != nil {
		return s.routingState.override
	}
	if s.store == nil {
		return nil
	}
	return s.store
}

// sharedSnapshot is the remote state to add to local decisions, or nil
// when the flag is off, the last cycle failed or the snapshot is older than
// the replica TTL (a stuck worker never serves old state).
func (s *Server) sharedSnapshot(c *config.Config) *sharedRoutingSnapshot {
	if s.routingState == nil || !c.Features["shared_routing_state"] {
		return nil
	}
	snapshot := s.routingState.snapshot.Load()
	if snapshot == nil || s.routingState.now().Sub(snapshot.at) > c.RoutingState.ReplicaTTLDuration() {
		return nil
	}
	return snapshot
}

// remoteInflight is the other replicas' in-flight count to a destination.
func (s *Server) remoteInflight(c *config.Config, key string) int64 {
	if snapshot := s.sharedSnapshot(c); snapshot != nil {
		return snapshot.inflight[key]
	}
	return 0
}

// remoteLatency is the other replicas' observations of an alias's targets
// for one capability, when they were resolved against this configuration.
func (s *Server) remoteLatency(c *config.Config, alias, capability string) []sharedLatency {
	snapshot := s.sharedSnapshot(c)
	if snapshot == nil || snapshot.config != c.Snapshot() {
		return nil
	}
	return snapshot.latency[latencyOwnerKey(alias, capability)]
}

// effectiveLatency combines the local sample of one target with the remote
// one: each counts when fresh, averaged by sample count (capped).
func effectiveLatency(local latencySample, remote []sharedLatency, index int, now time.Time, maxAge time.Duration) (time.Duration, bool) {
	localFresh := freshLatency(local, now, maxAge)
	var r sharedLatency
	remoteFresh := false
	if index < len(remote) {
		r = remote[index]
		remoteFresh = r.samples > 0 && !now.Before(r.at) && now.Sub(r.at) < maxAge
	}
	switch {
	case localFresh && remoteFresh:
		wl, wr := float64(min(local.samples, sharedLatencyWeightCap)), float64(min(r.samples, sharedLatencyWeightCap))
		return time.Duration((float64(local.score)*wl + float64(r.score)*wr) / (wl + wr)), true
	case localFresh:
		return local.score, true
	case remoteFresh:
		return r.score, true
	}
	return 0, false
}

// sharedLatencyOwner names an alias's latency observations across
// replicas: the alias, the capability and the public identity of its
// targets. No credential enters it, so a replica mid-rotation still shares.
func sharedLatencyOwner(c *config.Config, alias *config.Model, capability string) string {
	parts := []any{"routing-latency-v1", alias.ID, capability}
	for _, t := range alias.Targets {
		var protocol, base, version string
		for i := range c.Providers {
			if c.Providers[i].ID == t.Provider {
				protocol, base, version = c.Providers[i].Protocol, c.Providers[i].BaseURL, c.Providers[i].APIVersion
				break
			}
		}
		parts = append(parts, []string{t.Provider, t.Model, protocol, base, version})
	}
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// queuePin hands a local pin to the next cycle; it never blocks.
func (s *Server) queuePin(alias string, entry affinityEntry) {
	st := s.routingState
	if st == nil || !s.config.Load().Features["shared_routing_state"] {
		return
	}
	if time.Until(entry.expires) <= 0 || len(alias) == 0 || len(alias) > 512 || strings.IndexByte(alias, 0) >= 0 || !utf8.ValidString(alias) {
		return
	}
	id := hex.EncodeToString(entry.key[:])
	st.mu.Lock()
	defer st.mu.Unlock()
	if _, queued := st.pending[id]; !queued && len(st.pending) >= maxPendingPins {
		st.counters.DroppedPins++
		return
	}
	st.pending[id] = pendingPin{pin: store.RoutingPin{ID: id, Alias: alias, Target: hex.EncodeToString(entry.target[:])}, expires: entry.expires}
}

// localRoutingDocument is what this replica publishes.
func (s *Server) localRoutingDocument(c *config.Config) json.RawMessage {
	doc := routingStateDocument{Version: 1, Latency: map[string][]routingStateLatency{}, InFlight: map[string]int64{}}
	s.busy.mu.Lock()
	for key, n := range s.busy.inflight {
		if n > 0 {
			doc.InFlight[key] = n
		}
	}
	s.busy.mu.Unlock()
	if m := s.admission; m != nil {
		m.mu.Lock()
		for key, entry := range m.entries {
			if n := int64(entry.inflight); n > doc.InFlight[key] {
				doc.InFlight[key] = n
			}
		}
		m.mu.Unlock()
	}
	if s.latency != nil && c.Features["latency_routing"] {
		models := map[string]*config.Model{}
		for i := range c.Models {
			if c.Models[i].LatencyRouting != nil && !c.Models[i].Disabled {
				models[c.Models[i].ID] = &c.Models[i]
			}
		}
		m := s.latency
		m.mu.Lock()
		if m.snapshot == c.Snapshot() {
			now := m.now()
			for key, owner := range m.entries {
				alias, capability := splitLatencyOwnerKey(key)
				model := models[alias]
				if model == nil || len(owner.samples) != len(model.Targets) {
					continue
				}
				rows := []routingStateLatency{}
				for i, sample := range owner.samples {
					if freshLatency(sample, now, model.LatencyRouting.MaxAgeDuration()) {
						rows = append(rows, routingStateLatency{Index: i, ScoreMS: float64(sample.score) / float64(time.Millisecond), AgeMS: now.Sub(sample.at).Milliseconds(), Samples: sample.samples})
					}
				}
				if len(rows) > 0 {
					doc.Latency[sharedLatencyOwner(c, model, capability)] = rows
				}
			}
		}
		m.mu.Unlock()
	}
	raw, _ := json.Marshal(doc)
	// JSONB's text form is longer than compact JSON (a space after each
	// separator): keep headroom under the table's bound.
	if len(raw) > store.MaxRoutingStateBytes*3/4 {
		// Latency is the larger part; occupancy keeps the ceilings honest.
		doc.Latency = nil
		raw, _ = json.Marshal(doc)
	}
	return raw
}

func splitLatencyOwnerKey(key string) (string, string) {
	for i := len(key) - 1; i >= 0; i-- {
		if key[i] == 0 {
			return key[:i], key[i+1:]
		}
	}
	return key, ""
}

// buildRoutingSnapshot merges the other replicas' documents, resolving
// latency owners against c. Anything malformed or out of bounds is skipped.
func buildRoutingSnapshot(c *config.Config, view store.RoutingStateView, now time.Time) *sharedRoutingSnapshot {
	out := &sharedRoutingSnapshot{config: c.Snapshot(), at: now, latency: map[string][]sharedLatency{}, inflight: map[string]int64{}, replicas: len(view.Replicas)}
	owners := map[string]string{}
	targets := map[string]int{}
	for i := range c.Models {
		m := &c.Models[i]
		if m.LatencyRouting == nil || m.Disabled {
			continue
		}
		for _, capability := range m.Capabilities {
			if config.LatencyRoutingCapability(capability) {
				owners[sharedLatencyOwner(c, m, capability)] = latencyOwnerKey(m.ID, capability)
				targets[latencyOwnerKey(m.ID, capability)] = len(m.Targets)
			}
		}
	}
	known := map[string]bool{}
	providers := map[string]*config.Provider{}
	for i := range c.Providers {
		providers[c.Providers[i].ID] = &c.Providers[i]
	}
	for i := range c.Models {
		for _, t := range c.Models[i].Targets {
			if p := providers[t.Provider]; p != nil {
				known[admissionIdentity(t, p)] = true
			}
		}
	}
	type weighted struct {
		sum, weight float64
		at          time.Time
		samples     uint64
	}
	merged := map[string][]weighted{}
	for _, replica := range view.Replicas {
		var doc routingStateDocument
		if len(replica.State) > store.MaxRoutingStateBytes || json.Unmarshal(replica.State, &doc) != nil || doc.Version != 1 {
			continue
		}
		for key, n := range doc.InFlight {
			if !known[key] || n <= 0 || n > 1<<20 {
				continue
			}
			out.inflight[key] += n
		}
		for owner, rows := range doc.Latency {
			local, ok := owners[owner]
			if !ok {
				continue
			}
			list := merged[local]
			if list == nil {
				list = make([]weighted, targets[local])
				merged[local] = list
			}
			for _, row := range rows {
				if row.Index < 0 || row.Index >= len(list) || row.Samples == 0 || row.AgeMS < 0 || row.ScoreMS < 0 || row.ScoreMS > float64(24*time.Hour/time.Millisecond) {
					continue
				}
				at := now.Add(-replica.Age - time.Duration(row.AgeMS)*time.Millisecond)
				w := float64(min(row.Samples, sharedLatencyWeightCap))
				cell := &list[row.Index]
				cell.sum += row.ScoreMS * float64(time.Millisecond) * w
				cell.weight += w
				cell.samples += row.Samples
				if at.After(cell.at) {
					cell.at = at
				}
			}
		}
	}
	for key, list := range merged {
		rows := make([]sharedLatency, len(list))
		for i, cell := range list {
			if cell.weight > 0 {
				rows[i] = sharedLatency{score: time.Duration(cell.sum / cell.weight), at: cell.at, samples: cell.samples}
			}
		}
		out.latency[key] = rows
	}
	return out
}

// applyRemotePins merges the pins other replicas wrote. A pin for an alias
// without a policy, or with a lifetime beyond the policy's, is ignored or
// clamped.
func (s *Server) applyRemotePins(c *config.Config, pins []store.RoutingPin) {
	// Trajectory session records travel as pins of their router alias;
	// what is left are affinity pins.
	pins = s.applyRemoteTrajectory(c, pins)
	if s.affinity == nil || !c.Features["routing_affinity"] || len(pins) == 0 {
		return
	}
	policies := map[string]*config.RoutingAffinityPolicy{}
	for i := range c.Models {
		if c.Models[i].Affinity != nil && !c.Models[i].Disabled {
			policies[c.Models[i].ID] = c.Models[i].Affinity
		}
	}
	now := s.affinity.now()
	for _, pin := range pins {
		policy := policies[pin.Alias]
		key, keyErr := hex.DecodeString(pin.ID)
		target, targetErr := hex.DecodeString(pin.Target)
		if policy == nil || keyErr != nil || targetErr != nil || len(key) != 32 || len(target) != 32 || pin.TTL <= 0 {
			continue
		}
		entry := affinityEntry{expires: now.Add(min(pin.TTL, policy.TTLDuration()))}
		copy(entry.key[:], key)
		copy(entry.target[:], target)
		s.affinity.store(c, policy, pin.Alias, entry, true)
	}
}

// syncRoutingState runs one cycle.
func (s *Server) syncRoutingState(ctx context.Context) {
	st := s.routingState
	if st == nil {
		return
	}
	c := s.config.Load()
	if !c.Features["shared_routing_state"] {
		st.mu.Lock()
		already := st.mode == routingStateOff && len(st.pending) == 0
		st.mode, st.reason, st.replicas = routingStateOff, "", 0
		clear(st.pending)
		st.mu.Unlock()
		if !already || st.snapshot.Load() != nil {
			st.snapshot.Store(nil)
			s.admission.applyRemote(nil, time.Time{})
		}
		return
	}
	backend := s.routingStateStore()
	if backend == nil {
		s.routingStateFailed(ctx, "storage_unavailable", nil, errNoStorage)
		return
	}
	st.mu.Lock()
	taken := make([]pendingPin, 0, min(len(st.pending), store.MaxRoutingPinsPerSync))
	pins := make([]store.RoutingPin, 0, cap(taken))
	now := time.Now()
	for id, p := range st.pending {
		delete(st.pending, id)
		if !p.expires.After(now) {
			continue
		}
		p.pin.TTL = p.expires.Sub(now)
		taken, pins = append(taken, p), append(pins, p.pin)
		if len(pins) == store.MaxRoutingPinsPerSync {
			break
		}
	}
	cursor, exact := st.cursor, st.exact
	st.cycles++
	prune := st.cycles%routingStatePruneEvery == 1
	st.mu.Unlock()
	doc := s.localRoutingDocument(c)
	syncCtx, cancel := context.WithTimeout(ctx, c.RoutingState.TimeoutDuration())
	view, err := backend.SyncRoutingState(syncCtx, store.RoutingStateSync{ReplicaID: s.breakers.instanceID, State: doc, Pins: pins, PinsAfter: cursor, PinsExact: exact, ReplicaTTL: c.RoutingState.ReplicaTTLDuration(), Prune: prune})
	cancel()
	if err != nil {
		reason := "store_error"
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(syncCtx.Err(), context.DeadlineExceeded) {
			reason = "store_timeout"
		}
		s.routingStateFailed(ctx, reason, taken, err)
		return
	}
	now = st.now()
	snapshot := buildRoutingSnapshot(c, view, now)
	st.snapshot.Store(snapshot)
	s.admission.applyRemote(snapshot.inflight, now.Add(c.RoutingState.ReplicaTTLDuration()))
	s.applyRemotePins(c, view.Pins)
	st.mu.Lock()
	recovered := st.mode == routingStateFallback
	st.mode, st.reason, st.lastOK, st.failures, st.replicas = routingStateShared, "", now, 0, snapshot.replicas
	st.cursor, st.exact = view.PinsCursor, view.Full
	st.counters.OK++
	st.counters.PinsWritten += uint64(len(pins))
	st.counters.PinsRead += uint64(len(view.Pins))
	st.mu.Unlock()
	if recovered {
		s.log.InfoContext(ctx, "routing_state_recovered", "replicas", snapshot.replicas)
	}
}

// routingStateFailed drops the remote part at once and keeps the unsent
// pins for the next cycle.
func (s *Server) routingStateFailed(ctx context.Context, reason string, pins []pendingPin, err error) {
	st := s.routingState
	st.snapshot.Store(nil)
	s.admission.applyRemote(nil, time.Time{})
	st.mu.Lock()
	for _, p := range pins {
		if p.attempts++; p.attempts >= maxPinAttempts {
			st.counters.DroppedPins++
			continue
		}
		if _, newer := st.pending[p.pin.ID]; !newer && len(st.pending) < maxPendingPins {
			st.pending[p.pin.ID] = p
		}
	}
	first := st.mode != routingStateFallback || st.reason != reason
	st.mode, st.reason, st.lastFail, st.replicas = routingStateFallback, reason, st.now(), 0
	st.failures++
	st.counters.Failed++
	st.mu.Unlock()
	if first && ctx.Err() == nil {
		s.log.WarnContext(ctx, "routing_state_fallback", "reason", reason, "error", err)
	}
}

// StartRoutingState runs the shared routing state worker until ctx ends.
// The interval is read on every cycle, so a configuration change applies
// without a restart; with the flag off a cycle only clears the state.
func (s *Server) StartRoutingState(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer corekit.RecoverWorker(s.log, "StartRoutingState")
		defer close(done)
		timer := time.NewTimer(0)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				s.leaveRoutingState()
				return
			case <-timer.C:
			}
			s.syncRoutingState(ctx)
			timer.Reset(s.config.Load().RoutingState.SyncIntervalDuration())
		}
	}()
	return done
}

// leaveRoutingState deletes this replica's row when it shared state.
func (s *Server) leaveRoutingState() {
	st := s.routingState
	backend := s.routingStateStore()
	if st == nil || backend == nil {
		return
	}
	st.mu.Lock()
	shared := st.counters.OK > 0
	st.mu.Unlock()
	if !shared {
		return
	}
	// The same backend and bound as each sync (routing_state.timeout).
	ctx, cancel := context.WithTimeout(context.Background(), s.config.Load().RoutingState.TimeoutDuration())
	defer cancel()
	if err := backend.DeleteRoutingReplica(ctx, s.breakers.instanceID); err != nil {
		s.log.Warn("routing_state_leave_failed", "error", err)
	}
}

type routingStateStatus struct {
	Enabled             bool       `json:"enabled"`
	Mode                string     `json:"mode"`
	Reason              string     `json:"reason,omitempty"`
	Replicas            int        `json:"replicas"`
	LastSyncAt          *time.Time `json:"last_sync_at"`
	LastFailureAt       *time.Time `json:"last_failure_at"`
	ConsecutiveFailures int        `json:"consecutive_failures"`
	PendingPins         int        `json:"pending_pins"`
	SyncIntervalMS      int64      `json:"sync_interval_ms"`
	TimeoutMS           int64      `json:"timeout_ms"`
	ReplicaTTLMS        int64      `json:"replica_ttl_ms"`
	Syncs               uint64     `json:"syncs"`
	Failures            uint64     `json:"failures"`
	PinsWritten         uint64     `json:"pins_written"`
	PinsRead            uint64     `json:"pins_read"`
	PinsDropped         uint64     `json:"pins_dropped"`
}

func (s *Server) routingStateStatus(c *config.Config) routingStateStatus {
	out := routingStateStatus{Enabled: c.Features["shared_routing_state"], Mode: routingStateOff, SyncIntervalMS: c.RoutingState.SyncIntervalDuration().Milliseconds(), TimeoutMS: c.RoutingState.TimeoutDuration().Milliseconds(), ReplicaTTLMS: c.RoutingState.ReplicaTTLDuration().Milliseconds()}
	st := s.routingState
	if st == nil || !out.Enabled {
		return out
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	out.Mode, out.Reason, out.ConsecutiveFailures, out.PendingPins = st.mode, st.reason, st.failures, len(st.pending)
	if out.Mode == routingStateOff {
		// Enabled, before the first cycle.
		out.Mode = routingStateFallback
		out.Reason = "starting"
	}
	if out.Mode == routingStateShared && s.sharedSnapshot(c) == nil {
		out.Mode, out.Reason = routingStateFallback, "stale"
	}
	if out.Mode == routingStateShared {
		out.Replicas = st.replicas
	}
	if !st.lastOK.IsZero() {
		at := st.lastOK.UTC()
		out.LastSyncAt = &at
	}
	if !st.lastFail.IsZero() {
		at := st.lastFail.UTC()
		out.LastFailureAt = &at
	}
	out.Syncs, out.Failures, out.PinsWritten, out.PinsRead, out.PinsDropped = st.counters.OK, st.counters.Failed, st.counters.PinsWritten, st.counters.PinsRead, st.counters.DroppedPins
	return out
}
