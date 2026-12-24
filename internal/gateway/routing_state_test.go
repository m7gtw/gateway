package gateway

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// sharedPair is two gateway replicas of one configuration sharing one
// PostgreSQL store.
func sharedPair(t *testing.T, mutate func(*config.Config)) (*Server, *Server, *store.Store, *affinityUpstream, *affinityUpstream) {
	t.Helper()
	db, _ := isolatedPostgresStore(t)
	a, b := newAffinityUpstream(t), newAffinityUpstream(t)
	build := func() *Server {
		s := affinityServer(t, &config.RoutingAffinityPolicy{Mode: "session"}, a, b)
		next, err := cloneConfig(s.config.Load())
		if err != nil {
			t.Fatal(err)
		}
		next.Features["shared_routing_state"] = true
		next.RoutingState = config.RoutingStateConfig{Timeout: "2s", ReplicaTTL: "30s"}
		if mutate != nil {
			mutate(next)
		}
		s.config.Store(next)
		s.SetStore(db, 0)
		// Replicas of one deployment derive the same pin key from their
		// shared provider encryption key (routingKey).
		s.routingSecretState.once.Do(func() {
			s.routingSecretState.key, s.routingSecretState.source = []byte("overflow-shared-deployment-pin-key-0"), "provider_encryption_key"
		})
		return s
	}
	return build(), build(), db, a, b
}

func syncBoth(t *testing.T, first, second *Server) {
	t.Helper()
	first.syncRoutingState(context.Background())
	second.syncRoutingState(context.Background())
	first.syncRoutingState(context.Background())
	for _, s := range []*Server{first, second} {
		if st := s.routingStateStatus(s.config.Load()); st.Mode != routingStateShared {
			t.Fatalf("not shared: %+v", st)
		}
	}
}

// Latency learned on one replica orders targets on the other, which has no
// sample of its own.
func TestSharedRoutingStateLatencyPostgres(t *testing.T) {
	one, two, _, _, _ := sharedPair(t, func(c *config.Config) {
		for i := range c.Models[0].Targets {
			c.Models[0].Targets[i].Weight = nil
		}
		c.Models[0].Affinity = nil
		c.Features["latency_routing"] = true
		c.Models[0].LatencyRouting = &config.LatencyRoutingPolicy{MaxAge: "5m", ProbeEvery: 1000}
	})
	c1 := one.config.Load()
	model := &c1.Models[0]
	// Observed in the recent past, so the samples are fresh now.
	now := time.Now().Add(-2 * time.Second)
	one.latency.now = func() time.Time { return now }
	body := latencyChatBody()
	observe := func(target int, d time.Duration) {
		done := one.startLatencyAttempt(context.Background(), c1, model, "chat", body, target)
		now = now.Add(d)
		done(statusResponse(200), nil)
	}
	observe(0, 400*time.Millisecond)
	observe(1, 5*time.Millisecond)
	one.latency.now = time.Now
	c2 := two.config.Load()
	if got := two.latencyTargetOrder(c2, &c2.Models[0], "chat", body, []int{0, 1}); got[0] != 0 {
		t.Fatalf("an unshared replica should probe in declared order: %v", got)
	}
	syncBoth(t, one, two)
	if got := two.latencyTargetOrder(c2, &c2.Models[0], "chat", body, []int{0, 1}); got[0] != 1 {
		t.Fatalf("shared latency not used: %v", got)
	}
	// The flag off on the reader: back to local state at once.
	off, err := cloneConfig(c2)
	if err != nil {
		t.Fatal(err)
	}
	off.Features["shared_routing_state"] = false
	two.config.Store(off)
	if two.remoteLatency(off, "public", "chat") != nil {
		t.Fatal("remote latency read with the flag off")
	}
}

// A pin written on one replica routes the same session on the other.
func TestSharedRoutingStateAffinityPostgres(t *testing.T) {
	one, two, _, a, b := sharedPair(t, nil)
	affinityChat(t, one, testToken, "s0") // a
	affinityChat(t, one, testToken, "s1") // b, pinned
	if got := hitsOf(a, b); got[0] != 1 || got[1] != 1 {
		t.Fatalf("setup %v", got)
	}
	syncBoth(t, one, two)
	// Replica two's own weighted sequence would start on a.
	affinityChat(t, two, testToken, "s1")
	if got := hitsOf(a, b); got[1] != 2 {
		t.Fatalf("pin not shared: %v", got)
	}
	st := two.routingStateStatus(two.config.Load())
	if st.Replicas != 1 || st.PinsRead == 0 || st.LastSyncAt == nil {
		t.Fatalf("status %+v", st)
	}
	got := call(two, "GET", "/metrics", "", "")
	if !strings.Contains(got.Body.String(), "gateway_routing_state_shared 1") || !strings.Contains(got.Body.String(), "gateway_routing_state_replicas 1") {
		t.Fatalf("metrics %s", got.Body.String())
	}
}

// In-flight requests on one replica count against the destination ceiling
// and least-busy occupancy on the other.
func TestSharedRoutingStateCeilingPostgres(t *testing.T) {
	one, two, _, _, _ := sharedPair(t, func(c *config.Config) {
		c.Features["destination_limits"] = true
		c.Features["routing_strategies"] = true
		c.Models[0].Targets[0].Admission = &config.TargetAdmission{MaxConcurrency: 2}
	})
	c1 := one.config.Load()
	held := []func(){}
	for i := 0; i < 2; i++ {
		release, err := one.acquireDestination(context.Background(), c1, c1.Models[0].Targets[0], &c1.Providers[0])
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, release)
	}
	syncBoth(t, one, two)
	c2 := two.config.Load()
	key := admissionIdentity(c2.Models[0].Targets[0], &c2.Providers[0])
	if n := two.remoteInflight(c2, key); n != 2 {
		t.Fatalf("remote in flight %d", n)
	}
	if _, _, err := two.acquireDestinationLimit(context.Background(), c2, c2.Models[0].Targets[0], &c2.Providers[0]); !errors.Is(err, ErrDestinationOverflow) {
		t.Fatalf("global ceiling not enforced: %v", err)
	}
	// A pin to the saturated destination yields there too.
	if !two.admission.saturated(c2, key) {
		t.Fatal("saturated destination not seen")
	}
	for _, release := range held {
		release()
	}
	syncBoth(t, one, two)
	release, _, err := two.acquireDestinationLimit(context.Background(), c2, c2.Models[0].Targets[0], &c2.Providers[0])
	if err != nil {
		t.Fatalf("ceiling not restored: %v", err)
	}
	release()
}

type failingRoutingStore struct {
	block bool
	calls int
}

func (f *failingRoutingStore) SyncRoutingState(ctx context.Context, _ store.RoutingStateSync) (store.RoutingStateView, error) {
	f.calls++
	if f.block {
		<-ctx.Done()
		return store.RoutingStateView{}, ctx.Err()
	}
	return store.RoutingStateView{}, errors.New("connection refused")
}

func (f *failingRoutingStore) DeleteRoutingReplica(context.Context, string) error { return nil }

// A failing or slow store falls back to local state at once, never fails a
// request, keeps the unsent pins and recovers on its own.
func TestSharedRoutingStateFallbackPostgres(t *testing.T) {
	one, two, _, a, b := sharedPair(t, func(c *config.Config) {
		c.Features["destination_limits"] = true
		c.Models[0].Targets[0].Admission = &config.TargetAdmission{MaxConcurrency: 1}
		// The real store gets the longest timeout, so a loaded machine
		// never turns its sync into a timeout; only the slow fake below
		// runs under a short one.
		c.RoutingState.Timeout = "10s"
	})
	c1 := one.config.Load()
	release, err := one.acquireDestination(context.Background(), c1, c1.Models[0].Targets[0], &c1.Providers[0])
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	syncBoth(t, one, two)
	c2 := two.config.Load()
	key := admissionIdentity(c2.Models[0].Targets[0], &c2.Providers[0])
	if two.remoteInflight(c2, key) != 1 {
		t.Fatal("setup: remote count missing")
	}
	broken := &failingRoutingStore{}
	two.routingState.override = broken
	two.syncRoutingState(context.Background())
	st := two.routingStateStatus(c2)
	if st.Mode != routingStateFallback || st.Reason != "store_error" || st.ConsecutiveFailures != 1 {
		t.Fatalf("fallback status %+v", st)
	}
	// The remote count is gone at once: the local ceiling admits again.
	if two.remoteInflight(c2, key) != 0 {
		t.Fatal("remote state kept after a failure")
	}
	r, _, err := two.acquireDestinationLimit(context.Background(), c2, c2.Models[0].Targets[0], &c2.Providers[0])
	if err != nil {
		t.Fatalf("local fallback refused: %v", err)
	}
	r()
	// Requests keep working, and their pins wait for the store.
	for i := 0; i < 3; i++ {
		affinityChat(t, two, testToken, "during-outage")
	}
	if got := hitsOf(a, b); got[0]+got[1] != 3 {
		t.Fatalf("requests during the outage %v", got)
	}
	if st := two.routingStateStatus(c2); st.PendingPins != 1 {
		t.Fatalf("pin not kept for the store: %+v", st)
	}
	// A store slower than the timeout is cut at the timeout.
	broken.block = true
	short := *c2
	short.RoutingState.Timeout = "100ms"
	two.config.Store(&short)
	started := time.Now()
	two.syncRoutingState(context.Background())
	two.config.Store(c2)
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("slow store held the cycle %s", elapsed)
	}
	if st := two.routingStateStatus(c2); st.Reason != "store_timeout" {
		t.Fatalf("timeout status %+v", st)
	}
	got := call(two, "GET", "/metrics", "", "")
	if !strings.Contains(got.Body.String(), "gateway_routing_state_shared 0") {
		t.Fatalf("metrics %s", got.Body.String())
	}
	// The store comes back: shared again, and the pin reaches replica one.
	two.routingState.override = nil
	syncBoth(t, two, one)
	if st := two.routingStateStatus(c2); st.PendingPins != 0 || st.PinsWritten == 0 {
		t.Fatalf("recovery status %+v", st)
	}
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	req.Header.Set("X-Gateway-Session-Id", "during-outage")
	req = req.WithContext(tenantContext(c2.Keys[0].Team, config.DefaultOrganizationID))
	scope := two.affinityFor(req, &c2.Keys[0], c2, &c2.Models[0], "chat", true)
	pinnedTwo, okTwo := two.affinity.lookup(c2, "public", scope.key)
	pinnedOne, okOne := one.affinity.lookup(one.config.Load(), "public", scope.key)
	if !okTwo || !okOne || pinnedOne != pinnedTwo {
		t.Fatal("replica one did not follow the pin written during the outage")
	}
}

// Rows written to the store by something other than a well-behaved replica
// are bounded: malformed documents are ignored, counts and lifetimes
// capped, pins for aliases without a policy dropped.
func TestSharedRoutingStatePoisonedRowsPostgres(t *testing.T) {
	one, _, db, _, _ := sharedPair(t, func(c *config.Config) {
		c.Features["destination_limits"] = true
		c.Models[0].Targets[0].Admission = &config.TargetAdmission{MaxConcurrency: 4}
	})
	c := one.config.Load()
	key := admissionIdentity(c.Models[0].Targets[0], &c.Providers[0])
	for _, doc := range []string{`{"v":2,"inflight":{"` + key + `":3}}`, `{"v":1,"inflight":{"` + key + `":-5,"short":9}}`, `{"v":1,"inflight":{"` + key + `":99999999999}}`} {
		if _, err := db.SyncRoutingState(context.Background(), store.RoutingStateSync{ReplicaID: "poison-" + hex.EncodeToString([]byte(doc))[:8], State: []byte(doc), ReplicaTTL: time.Minute}); err != nil {
			t.Fatal(err)
		}
	}
	far := strings.Repeat("ab", 32)
	if _, err := db.SyncRoutingState(context.Background(), store.RoutingStateSync{ReplicaID: "poison-pins", State: []byte(`{"v":1}`), ReplicaTTL: time.Minute, Pins: []store.RoutingPin{
		{ID: strings.Repeat("cd", 32), Alias: "public", Target: far, TTL: 72 * time.Hour},
		{ID: strings.Repeat("ef", 32), Alias: "no-such-alias", Target: far, TTL: time.Minute},
	}}); err != nil {
		t.Fatal(err)
	}
	one.syncRoutingState(context.Background())
	if st := one.routingStateStatus(c); st.Mode != routingStateShared {
		t.Fatalf("status %+v", st)
	}
	// None of the counts is accepted: another version, a negative count,
	// a malformed key and an absurd count are each skipped.
	if n := one.remoteInflight(c, key); n != 0 {
		t.Fatalf("poisoned in-flight count accepted: %d", n)
	}
	one.affinity.mu.Lock()
	defer one.affinity.mu.Unlock()
	table := one.affinity.tables["public"]
	if table == nil || len(table.entries) != 1 || len(one.affinity.tables) != 1 {
		t.Fatalf("pins %+v", one.affinity.tables)
	}
	for _, element := range table.entries {
		if left := time.Until(element.Value.(*affinityEntry).expires); left > time.Hour+time.Minute {
			t.Fatalf("pin lifetime not clamped to the policy: %s", left)
		}
	}
}

// Regressions: a pin the store keeps refusing is dropped after a bounded
// number of cycles and never outlives its absolute expiry; a replica that
// stops deletes its row; a queued request is admitted as soon as a lower
// remote count allows it.
func TestSharedRoutingStateBoundsPostgres(t *testing.T) {
	one, two, _, _, _ := sharedPair(t, func(c *config.Config) {
		c.Features["destination_limits"] = true
		c.Models[0].Targets[0].Admission = &config.TargetAdmission{MaxConcurrency: 1, QueueCapacity: 2, QueueTimeout: "5s"}
	})
	broken := &failingRoutingStore{}
	two.routingState.override = broken
	affinityChat(t, two, testToken, "refused")
	for i := 0; i < maxPinAttempts; i++ {
		two.syncRoutingState(context.Background())
	}
	if st := two.routingStateStatus(two.config.Load()); st.PendingPins != 0 || st.PinsDropped != 1 {
		t.Fatalf("refused pin kept forever: %+v", st)
	}
	two.routingState.override = nil
	// An expired pending pin is never sent.
	two.routingState.mu.Lock()
	two.routingState.pending["x"] = pendingPin{pin: store.RoutingPin{ID: strings.Repeat("ab", 32), Alias: "public", Target: strings.Repeat("cd", 32)}, expires: time.Now().Add(-time.Second)}
	two.routingState.mu.Unlock()
	syncBoth(t, one, two)
	if st := two.routingStateStatus(two.config.Load()); st.PinsWritten != 0 {
		t.Fatalf("expired pin written: %+v", st)
	}
	// One holds the only slot: two's request queues, and is admitted at
	// the cycle that shows the release.
	c1 := one.config.Load()
	release, err := one.acquireDestination(context.Background(), c1, c1.Models[0].Targets[0], &c1.Providers[0])
	if err != nil {
		t.Fatal(err)
	}
	syncBoth(t, one, two)
	c2 := two.config.Load()
	admitted := make(chan error, 1)
	go func() {
		r, _, err := two.acquireDestinationLimit(context.Background(), c2, c2.Models[0].Targets[0], &c2.Providers[0])
		if err == nil {
			r()
		}
		admitted <- err
	}()
	time.Sleep(100 * time.Millisecond)
	select {
	case err := <-admitted:
		t.Fatalf("admitted past the global ceiling: %v", err)
	default:
	}
	release()
	syncBoth(t, one, two)
	select {
	case err := <-admitted:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("queued request stranded after the remote release")
	}
	// A stopping replica removes its row: the other sees no replica.
	one.leaveRoutingState()
	two.syncRoutingState(context.Background())
	if st := two.routingStateStatus(c2); st.Replicas != 0 {
		t.Fatalf("stopped replica still counted: %+v", st)
	}
}
