package gateway

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// A repeated unknown bearer must not reach the database on every request.
// With the credential table locked, a lookup would wait for the 2 s budget
// and fail with 503; a remembered unknown digest answers 401 at once. A new
// unknown bearer still goes to the database (and fails closed), so the
// memory is per digest and errors are never remembered.
func TestUnknownBearerIsNotLookedUpAgainPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	s := fixture(t)
	s.SetStore(db, 0)
	bad := "gw_unknown_token_that_matches_no_key_000"
	if got := call(s, "GET", "/v1/models", bad, ""); got.Code != 401 {
		t.Fatalf("unknown key=%d", got.Code)
	}
	ctx := context.Background()
	lock, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close(ctx)
	tx, err := lock.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `LOCK TABLE gateway_key_credentials IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	s.databaseBounds.admission.Store(int64(2 * time.Second)) // the shipped bound, which the stall outlasts
	started := time.Now()
	if got := call(s, "GET", "/v1/models", bad, ""); got.Code != 401 || time.Since(started) > time.Second {
		t.Fatalf("repeated unknown key went to the database: %d after %v", got.Code, time.Since(started))
	}
	if got := call(s, "GET", "/v1/models", "gw_another_unknown_token_000000000000", ""); got.Code != 503 {
		t.Fatalf("new unknown key during a database stall=%d, want fail-closed 503", got.Code)
	}
	if got := call(s, "GET", "/v1/models", testToken, ""); got.Code != 200 {
		t.Fatalf("declared key=%d", got.Code)
	}
}

// Creating and rotating a key clear the memory, so a just-issued secret is
// never refused by a stale entry.
func TestUnknownKeyCacheClearedByKeyCreationAndRotationPostgres(t *testing.T) {
	f := newRotationFixture(t)
	cache, ok := f.server.keyReader.(*unknownKeyCache)
	if !ok {
		t.Fatalf("store key reader is %T, not the unknown-key cache", f.server.keyReader)
	}
	remember := func() {
		t.Helper()
		if got := call(f.server, "GET", "/v1/models", "gw_unknown_token_that_matches_no_key_111", ""); got.Code != 401 || cache.size() == 0 {
			t.Fatalf("unknown key not remembered: %d size=%d", got.Code, cache.size())
		}
	}
	remember()
	key := f.issue(t, "virtual", "platform")
	if cache.size() != 0 {
		t.Fatal("key creation kept unknown digests")
	}
	if got := call(f.server, "GET", "/v1/models", key.Secret, ""); got.Code != 200 {
		t.Fatalf("new key=%d", got.Code)
	}
	remember()
	_, rotated := parseRotation(t, f.rotate(key.Key.ID, f.cookie, f.csrf, 0, 900))
	if cache.size() != 0 {
		t.Fatal("rotation kept unknown digests")
	}
	if got := call(f.server, "GET", "/v1/models", rotated, ""); got.Code != 200 {
		t.Fatalf("rotated key=%d", got.Code)
	}
	// Revocation stays live: found keys are never remembered.
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/keys/"+key.Key.ID+"/revoke", f.cookie, f.csrf, ""); got.Code >= 300 {
		t.Fatalf("revoke=%d %s", got.Code, got.Body.String())
	}
	if got := call(f.server, "GET", "/v1/models", rotated, ""); got.Code != 401 {
		t.Fatalf("revoked key=%d", got.Code)
	}
}

type countingKeyReader struct {
	calls atomic.Int64
	key   *config.Key
	err   error
	block chan struct{} // when set, each lookup waits for it
	entry chan struct{} // when set, signalled as a lookup starts
}

func (r *countingKeyReader) LookupManagedKey(context.Context, []byte) (*config.Key, error) {
	r.calls.Add(1)
	if r.entry != nil {
		r.entry <- struct{}{}
	}
	if r.block != nil {
		<-r.block
	}
	return r.key, r.err
}

func digestOf(token string) []byte {
	d := sha256.Sum256([]byte(token))
	return d[:]
}

func TestUnknownKeyCacheRemembersOnlyMisses(t *testing.T) {
	ctx := context.Background()
	reader := &countingKeyReader{}
	c := newUnknownKeyCache(reader, 64)
	now := time.Unix(1000, 0)
	c.now = func() time.Time { return now }
	for range 3 {
		if k, err := c.LookupManagedKey(ctx, digestOf("a")); k != nil || err != nil {
			t.Fatal(k, err)
		}
	}
	if reader.calls.Load() != 1 {
		t.Fatalf("miss looked up %d times", reader.calls.Load())
	}
	now = now.Add(unknownKeyTTL)
	_, _ = c.LookupManagedKey(ctx, digestOf("a"))
	if reader.calls.Load() != 2 {
		t.Fatal("expired entry still answered")
	}
	// Found keys and errors are never remembered.
	reader.key = &config.Key{ID: "k"}
	for range 3 {
		if k, _ := c.LookupManagedKey(ctx, digestOf("b")); k == nil || k.ID != "k" {
			t.Fatal("found key lost")
		}
	}
	reader.key, reader.err = nil, errors.New("database down")
	for range 3 {
		if _, err := c.LookupManagedKey(ctx, digestOf("c")); err == nil {
			t.Fatal("error hidden")
		}
	}
	if reader.calls.Load() != 2+3+3 {
		t.Fatalf("calls=%d", reader.calls.Load())
	}
	// A malformed digest is passed through and not remembered.
	reader.err = nil
	_, _ = c.LookupManagedKey(ctx, []byte("short"))
	_, _ = c.LookupManagedKey(ctx, []byte("short"))
	if reader.calls.Load() != 10 {
		t.Fatalf("non-digest remembered: calls=%d", reader.calls.Load())
	}
	// No raw token is ever stored: the only keys are SHA-256 digests.
	for d := range c.entries {
		if len(d) != sha256.Size {
			t.Fatal("entry is not a digest")
		}
	}
}

func TestUnknownKeyCacheIsBounded(t *testing.T) {
	reader := &countingKeyReader{}
	c := newUnknownKeyCache(reader, 64)
	c.max = 64
	for i := range 1000 {
		_, _ = c.LookupManagedKey(context.Background(), digestOf(fmt.Sprint(i)))
		if c.size() > c.max {
			t.Fatalf("size %d above bound", c.size())
		}
	}
	// The newest entry always fits, even when the map is full of live ones.
	before := reader.calls.Load()
	_, _ = c.LookupManagedKey(context.Background(), digestOf("999"))
	if reader.calls.Load() != before {
		t.Fatal("newest unknown digest was evicted")
	}
	// Expired entries are swept before live ones are dropped.
	now := time.Now().Add(time.Hour)
	c.now = func() time.Time { return now }
	_, _ = c.LookupManagedKey(context.Background(), digestOf("fresh"))
	if c.size() != 1 {
		t.Fatalf("expired entries kept: %d", c.size())
	}
}

// A lookup that started before a reset (a key created meanwhile) must not
// store its stale miss.
func TestUnknownKeyCacheResetDuringLookup(t *testing.T) {
	reader := &countingKeyReader{block: make(chan struct{}), entry: make(chan struct{})}
	c := newUnknownKeyCache(reader, 64)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = c.LookupManagedKey(context.Background(), digestOf("new-secret"))
	}()
	<-reader.entry
	c.reset()
	close(reader.block)
	<-done
	if c.size() != 0 {
		t.Fatal("miss from before the reset was remembered")
	}
	reader.entry = nil
	_, _ = c.LookupManagedKey(context.Background(), digestOf("new-secret"))
	if reader.calls.Load() != 2 {
		t.Fatal("digest not looked up again after reset")
	}
}

func TestUnknownKeyCacheConcurrentCallers(t *testing.T) {
	reader := &countingKeyReader{}
	c := newUnknownKeyCache(reader, 64)
	c.max = 32
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 200 {
				_, _ = c.LookupManagedKey(context.Background(), digestOf(fmt.Sprint(g, i%50)))
				if i%40 == 0 {
					c.reset()
				}
			}
		}()
	}
	wg.Wait()
	if c.size() > c.max {
		t.Fatalf("size %d above bound", c.size())
	}
}

// Without a store there is no cache to clear; the call is a no-op.
func TestForgetUnknownKeysWithoutCache(t *testing.T) {
	s := fixture(t)
	s.forgetUnknownKeys()
	s.keyReader = fakeKeyReader{}
	s.forgetUnknownKeys()
}

// A flood of distinct unknown bearers cannot be cached, so the lookups that
// reach the database are bounded: with every slot held, a further lookup
// waits within its own deadline and is refused as busy instead of taking
// another pool connection. The slot comes back once a lookup finishes.
func TestUnknownKeyLookupsAreBounded(t *testing.T) {
	reader := &countingKeyReader{block: make(chan struct{}), entry: make(chan struct{}, 8)}
	c := newUnknownKeyCache(reader, 2)
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = c.LookupManagedKey(context.Background(), digestOf(fmt.Sprintf("flood-token-%02d-0000000", i)))
		}()
	}
	<-reader.entry
	<-reader.entry
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	_, err := c.LookupManagedKey(ctx, digestOf("flood-token-third-00000000"))
	cancel()
	if !errors.Is(err, errKeyLookupBusy) {
		t.Fatalf("third lookup err=%v, want busy", err)
	}
	if got := reader.calls.Load(); got != 2 {
		t.Fatalf("database lookups=%d, want 2", got)
	}
	close(reader.block)
	wg.Wait()
	if _, err := c.LookupManagedKey(context.Background(), digestOf("flood-token-fourth-0000000")); err != nil {
		t.Fatalf("lookup after release err=%v", err)
	}
	// A remembered unknown digest needs no slot at all.
	reader.block = make(chan struct{})
	if _, err := c.LookupManagedKey(context.Background(), digestOf("flood-token-fourth-0000000")); err != nil {
		t.Fatalf("remembered lookup err=%v", err)
	}
}

// A caller that goes away while waiting is a cancellation, not load, and a
// non-SHA-256 digest still goes through the same bound.
func TestUnknownKeyLookupSlotEdgeCases(t *testing.T) {
	reader := &countingKeyReader{block: make(chan struct{}), entry: make(chan struct{}, 4)}
	c := newUnknownKeyCache(reader, 0) // clamps to one slot
	go func() { _, _ = c.LookupManagedKey(context.Background(), []byte("short")) }()
	<-reader.entry
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.LookupManagedKey(ctx, digestOf("edge-token-cancelled-00000")); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled waiter err=%v", err)
	}
	close(reader.block)
	for _, size := range []int32{0, 1, 2, 10, 1000} {
		if got := keyLookupSlots(size); got < 1 || (size >= 2 && got != int(size)/2) {
			t.Fatalf("keyLookupSlots(%d)=%d", size, got)
		}
	}
}

// Refused for capacity, the request gets 503 with Retry-After and no error
// log per request; a storage failure still logs.
func TestKeyLookupBusyAnswersRetryAfterWithoutLog(t *testing.T) {
	s := fixture(t)
	log, logs := gatewaytest.CaptureLogger()
	s.log = log
	reader := &countingKeyReader{block: make(chan struct{}), entry: make(chan struct{}, 1)}
	defer close(reader.block)
	cache := newUnknownKeyCache(reader, 1)
	s.keyReader = cache
	go func() { _, _ = cache.LookupManagedKey(context.Background(), digestOf("holder-token-0000000000000")) }()
	<-reader.entry
	got := call(s, "GET", "/v1/models", "gw_busy_token_that_matches_no_key_00", "")
	if got.Code != 503 || got.Header().Get("Retry-After") != "1" {
		t.Fatalf("busy lookup=%d retry-after=%q", got.Code, got.Header().Get("Retry-After"))
	}
	if got := logs.Find("key_lookup_failed"); len(got) != 0 {
		t.Fatalf("busy lookup logged as a failure: %s", logs.Dump())
	}
}

// size reports how many unknown digests this replica remembers; only tests
// look at it.
func (c *unknownKeyCache) size() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}
