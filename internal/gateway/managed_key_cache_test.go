package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/m7gtw/gateway/internal/config"
	"net"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func managedCacheTest(t *testing.T, ttl, stale string, slots int) (*managedKeyCache, *atomic.Int64, time.Time) {
	t.Helper()
	base := time.Unix(1800000000, 0)
	clock := &atomic.Int64{}
	c := newManagedKeyCache(slots)
	c.now = func() time.Time { return base.Add(time.Duration(clock.Load())) }
	p := config.ManagedKeyCachePolicy{TTL: ttl, StaleOnDatabaseError: stale, MaxEntries: 2, MaxBytesMiB: 1}.Effective()
	c.configure(p, true, "profile", 1)
	return c, clock, base
}
func managedCacheKey(at time.Time) *config.Key {
	return &config.Key{ID: "key", Team: "team", Principal: "app", Kind: "service_account", AllowedModels: []string{"model"}, Scopes: []string{"route:chat"}, Owner: &config.KeyOwner{Kind: "user", ID: "owner"}, Require: config.AttributionRequirement{Tags: []string{"key-tag"}}, TeamRequire: config.AttributionRequirement{Tags: []string{"team-tag"}}, GroupRefs: map[string]bool{"group": true}, TeamExcluded: []string{"denied"}, ManagedCredentialProof: true, ManagedObservedAt: at, ManagedNotAfter: at.Add(time.Hour)}
}
func managedDigest(value string) []byte { d := sha256.Sum256([]byte(value)); return d[:] }
func TestManagedKeyCacheFreshStaleAbsoluteDeadlineAndClone(t *testing.T) {
	c, clock, base := managedCacheTest(t, "1s", "2s", 2)
	source := managedCacheKey(base)
	calls := 0
	load := func() (*config.Key, error) { calls++; return source, nil }
	key, e := c.lookup(context.Background(), managedDigest("a"), "profile", load)
	if e != nil || key == nil {
		t.Fatal(e)
	}
	key.AllowedModels[0] = "changed"
	key.Owner.ID = "changed"
	key.Require.Tags[0] = "changed"
	key.TeamRequire.Tags[0] = "changed"
	key.GroupRefs["new"] = true
	key.TeamExcluded[0] = "changed"
	clock.Store(int64(500 * time.Millisecond))
	key, e = c.lookup(context.Background(), managedDigest("a"), "profile", load)
	if e != nil || calls != 1 || key.AllowedModels[0] != "model" || key.Owner.ID != "owner" || key.Require.Tags[0] != "key-tag" || key.TeamRequire.Tags[0] != "team-tag" || key.GroupRefs["new"] || key.TeamExcluded[0] != "denied" {
		t.Fatal("cached alias", e)
	}
	unavailable := func() (*config.Key, error) { calls++; return nil, syscall.ECONNREFUSED }
	clock.Store(int64(1500 * time.Millisecond))
	if k, e := c.lookup(context.Background(), managedDigest("a"), "profile", unavailable); e != nil || k == nil {
		t.Fatal("stale unavailable", e)
	}
	clock.Store(int64(2999 * time.Millisecond))
	if k, e := c.lookup(context.Background(), managedDigest("a"), "profile", unavailable); e != nil || k == nil {
		t.Fatal("bounded stale", e)
	}
	clock.Store(int64(3 * time.Second))
	if k, e := c.lookup(context.Background(), managedDigest("a"), "profile", unavailable); e == nil || k != nil {
		t.Fatal("hit/error extended deadline")
	}
	if c.snapshot().StaleHits != 2 {
		t.Fatal("stale stats")
	}
}
func TestManagedKeyCacheKnownExpirySkewAndZeroFresh(t *testing.T) {
	c, clock, base := managedCacheTest(t, "0s", "5s", 1)
	source := managedCacheKey(base.Add(4 * time.Hour))
	source.ManagedNotAfter = source.ManagedObservedAt.Add(2 * time.Second)
	calls := 0
	load := func() (*config.Key, error) {
		calls++
		fresh := *source
		fresh.ManagedObservedAt = source.ManagedObservedAt.Add(time.Duration(clock.Load()))
		return &fresh, nil
	}
	for i := 0; i < 2; i++ {
		if k, e := c.lookup(context.Background(), managedDigest("a"), "profile", load); k == nil || e != nil {
			t.Fatal(e)
		}
	}
	if calls != 2 {
		t.Fatal("zero fresh shared positive")
	}
	clock.Store(int64(time.Second))
	if k, e := c.lookup(context.Background(), managedDigest("a"), "profile", func() (*config.Key, error) { return nil, syscall.ECONNRESET }); e != nil || k == nil {
		t.Fatal("relative DB expiry", e)
	}
	clock.Store(int64(2 * time.Second))
	if k, e := c.lookup(context.Background(), managedDigest("a"), "profile", load); e != nil || k != nil {
		t.Fatal("known expiry prolonged", e)
	}
	// An unsupported reader's result is live but is never a cache proof.
	c2, _, _ := managedCacheTest(t, "1s", "1s", 1)
	unsupported := *source
	unsupported.ManagedCredentialProof = false
	n := 0
	for i := 0; i < 2; i++ {
		_, _ = c2.lookup(context.Background(), managedDigest("b"), "profile", func() (*config.Key, error) { n++; return &unsupported, nil })
	}
	if n != 2 || c2.snapshot().Entries != 0 {
		t.Fatal("unproved reader cached")
	}
}
func TestManagedKeyCacheCancellationNegativeAndFailureClass(t *testing.T) {
	c, clock, base := managedCacheTest(t, "1s", "5s", 1)
	_, _ = c.lookup(context.Background(), managedDigest("a"), "profile", func() (*config.Key, error) { return managedCacheKey(base), nil })
	clock.Store(int64(2 * time.Second))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if k, e := c.lookup(ctx, managedDigest("a"), "profile", func() (*config.Key, error) { t.Fatal("cancelled lookup reached storage"); return nil, nil }); k != nil || !errors.Is(e, context.Canceled) {
		t.Fatal("cancelled accepted")
	}
	if k, e := c.lookup(context.Background(), managedDigest("a"), "profile", func() (*config.Key, error) { return nil, nil }); k != nil || e != nil {
		t.Fatal("negative fallback")
	}
	if k, e := c.lookup(context.Background(), managedDigest("a"), "profile", func() (*config.Key, error) { return nil, syscall.ECONNREFUSED }); k != nil || e == nil {
		t.Fatal("negative not evicted")
	}
	for _, e := range []error{context.Canceled, errKeyLookupBusy, &pgconn.PgError{Code: "28P01"}, &pgconn.PgError{Code: "42501"}, &pgconn.PgError{Code: "42703"}, &pgconn.PgError{Code: "23505"}, &net.OpError{Op: "dial", Err: x509.UnknownAuthorityError{}}} {
		if transientManagedKeyError(e) {
			t.Fatal("unsafe stale class", e)
		}
	}
	for _, e := range []error{context.DeadlineExceeded, syscall.ECONNREFUSED, &pgconn.PgError{Code: "57P01"}, &pgconn.PgError{Code: "53300"}, pgconn.ErrConnClosed} {
		if !transientManagedKeyError(e) {
			t.Fatal("availability class refused", e)
		}
	}
}
func TestManagedKeyCacheBoundsEvictionMutationAndPublicationFence(t *testing.T) {
	c, _, base := managedCacheTest(t, "1s", "1s", 1)
	for _, id := range []string{"a", "b", "c"} {
		_, _ = c.lookup(context.Background(), managedDigest(id), "profile", func() (*config.Key, error) { return managedCacheKey(base), nil })
	}
	if c.snapshot().Entries != 2 || c.snapshot().Bytes > 1<<20 {
		t.Fatal("unbounded cache")
	}
	large := managedCacheKey(base)
	large.AllowedModels = []string{strings.Repeat("x", 2<<20)}
	_, _ = c.lookup(context.Background(), managedDigest("large"), "profile", func() (*config.Key, error) { return large, nil })
	if c.snapshot().Entries != 2 {
		t.Fatal("oversize cached")
	}
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = c.lookup(context.Background(), managedDigest("late"), "profile", func() (*config.Key, error) { close(started); <-release; return managedCacheKey(base), nil })
	}()
	<-started
	c.reset()
	close(release)
	<-done
	if c.snapshot().Entries != 0 {
		t.Fatal("late mutation refill")
	}
	c.configure(c.policy, true, "new", 2)
	c.configure(c.policy, true, "profile", 1)
	if c.identity != "new" {
		t.Fatal("old publication restored cache")
	}
}
func TestManagedKeyCacheDecisionSamplesTimeUnderLock(t *testing.T) {
	c, clock, base := managedCacheTest(t, "0s", "2s", 1)
	_, _ = c.lookup(context.Background(), managedDigest("a"), "profile", func() (*config.Key, error) { return managedCacheKey(base), nil })
	clock.Store(int64(time.Second))
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		k, e := c.lookup(context.Background(), managedDigest("a"), "profile", func() (*config.Key, error) { close(started); <-release; return nil, syscall.ECONNREFUSED })
		if k != nil {
			e = nil
		}
		done <- e
	}()
	<-started
	c.mu.Lock()
	clock.Store(int64(3 * time.Second))
	close(release)
	c.mu.Unlock()
	if e := <-done; e == nil {
		t.Fatal("pre-lock clock accepted expired stale")
	}
}
func TestManagedKeyCacheProfileSensitiveBypass(t *testing.T) {
	p := config.ManagedKeyCachePolicy{TTL: "1s"}
	base := &config.Config{Features: map[string]bool{"managed_key_cache": true}, Security: config.SecurityConfig{ManagedKeyCache: &p}}
	_, active, _, _ := managedKeyCacheProfile(base, base)
	if !active {
		t.Fatal("safe profile disabled")
	}
	for _, flag := range []string{"attribution_requirements", "identity_ownership", "mcp_user_oauth"} {
		base.Features[flag] = true
		_, active, _, _ = managedKeyCacheProfile(base, base)
		if active {
			t.Fatal("sensitive identity cached", flag)
		}
		delete(base.Features, flag)
	}
	base.ManagedKeyCacheOverride = &p
	base.ManagedKeyCacheStoredBase = "old"
	_, active, _, _ = managedKeyCacheProfile(base, base)
	if active {
		t.Fatal("drift activated")
	}
}

func TestManagedKeyCacheStoreReplacementClearsSameRevision(t *testing.T) {
	c, _, base := managedCacheTest(t, "1s", "1s", 1)
	_, _ = c.lookup(context.Background(), managedDigest("a"), "profile", func() (*config.Key, error) { return managedCacheKey(base), nil })
	cfg := &config.Config{Features: map[string]bool{"managed_key_cache": true}, Security: config.SecurityConfig{ManagedKeyCache: &c.policy}}
	s := &Server{managedKeys: c, base: cfg}
	s.config.Store(cfg)
	s.SetStore(nil, 1)
	if c.snapshot().Entries != 0 || c.snapshot().Bytes != 0 {
		t.Fatal("old authority cached")
	}
	if k, e := s.keyByDigest(httptest.NewRequest("GET", "/v1/models", nil), managedDigest("a")); k != nil || e != nil {
		t.Fatal("removed authority retained key", e)
	}
}

func TestManagedKeyCacheOverflowAuthorityOrdering(t *testing.T) {
	for _, profile := range []string{"negative", "shorter_positive", "expired_positive", "cancelled_negative"} {
		t.Run(profile, func(t *testing.T) {
			c, _, base := managedCacheTest(t, "0s", "5s", 1)
			id := managedDigest("a")
			_, _ = c.lookup(context.Background(), id, "profile", func() (*config.Key, error) { return managedCacheKey(base), nil })
			started, release := make(chan struct{}), make(chan struct{})
			done := make(chan error, 1)
			go func() {
				_, e := c.lookup(context.Background(), id, "profile", func() (*config.Key, error) { close(started); <-release; return managedCacheKey(base), nil })
				done <- e
			}()
			<-started
			c.mu.Lock()
			c.waiters = c.maxFlights // deterministic admission-overflow boundary
			c.mu.Unlock()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			_, e := c.lookup(ctx, id, "profile", func() (*config.Key, error) {
				if profile == "cancelled_negative" {
					cancel()
					return nil, nil
				}
				if profile == "negative" {
					return nil, nil
				}
				k := managedCacheKey(base)
				k.ManagedNotAfter = base.Add(time.Millisecond)
				if profile == "expired_positive" {
					k.ManagedNotAfter = base.Add(-time.Millisecond)
				}
				return k, nil
			})
			if profile == "cancelled_negative" {
				if !errors.Is(e, context.Canceled) {
					t.Fatal(e)
				}
			} else if e != nil {
				t.Fatal(e)
			}
			c.mu.Lock()
			c.waiters = 0
			c.mu.Unlock()
			close(release)
			if e = <-done; !errors.Is(e, errKeyLookupBusy) {
				t.Fatal("superseded authority accepted", e)
			}
			if k, e := c.lookup(context.Background(), id, "profile", func() (*config.Key, error) { return nil, syscall.ECONNREFUSED }); k != nil || e == nil {
				t.Fatal("older grant resurrected")
			}
		})
	}
}

func TestManagedKeyCacheUnrelatedOverflowCannotSuppressNegative(t *testing.T) {
	c, _, base := managedCacheTest(t, "0s", "5s", 1)
	id := managedDigest("a")
	_, _ = c.lookup(context.Background(), id, "profile", func() (*config.Key, error) { return managedCacheKey(base), nil })
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = c.lookup(context.Background(), id, "profile", func() (*config.Key, error) { close(started); <-release; return nil, nil })
	}()
	<-started
	_, _ = c.lookup(context.Background(), managedDigest("other"), "profile", func() (*config.Key, error) { return nil, nil })
	close(release)
	<-done
	if k, e := c.lookup(context.Background(), id, "profile", func() (*config.Key, error) { return nil, syscall.ECONNREFUSED }); k != nil || e == nil {
		t.Fatal("unrelated overflow resurrected revoked key")
	}
}
