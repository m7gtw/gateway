package gateway

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// ApplyCacheBackend read the current manager before taking its lock, so
// concurrent applies of the same change each built (and validated) a manager
// and the earlier ones were replaced without ever being closed.
func TestCacheBackendConcurrentApplyBuildsOnce(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	logs := &lockedBuffer{}
	s.log = slog.New(slog.NewTextHandler(logs, nil))
	before := s.exactCache.Load()
	c := *s.config.Load()
	c.CacheBackend = config.CacheBackendConfig{Backend: "memory", MaxEntries: 17}
	ctx := context.Background()
	// Every caller reaches the lock while another holds it: the interleaving
	// that used to let each one act on the manager it read before waiting.
	s.cacheApply.mu.Lock()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.applyCacheBackend(ctx, &c)
		}()
	}
	time.Sleep(100 * time.Millisecond)
	s.cacheApply.mu.Unlock()
	wg.Wait()
	if n := strings.Count(logs.text(), "cache_backend_applied"); n != 1 {
		t.Fatalf("one change was applied %d times", n)
	}
	after := s.exactCache.Load()
	if after == before || after.fingerprint != cacheFingerprint(c.CacheBackend) {
		t.Fatal("change not applied")
	}
	// Applying the running connection again is a no-op.
	s.applyCacheBackend(ctx, &c)
	if s.exactCache.Load() != after || strings.Count(logs.text(), "cache_backend_applied") != 1 {
		t.Fatal("unchanged connection rebuilt")
	}
}

// The exact cache marshalled the whole configuration on every cacheable
// request. The hash is now computed once per snapshot; credentials, which can
// rotate under the same snapshot, are still read on every call.
func TestExactCacheIdentityHashesConfigOncePerSnapshot(t *testing.T) {
	t.Setenv("TEST_PROVIDER_KEY", "first-secret")
	s := fixture(t, "http://localhost:12345/v1")
	t.Setenv("TEST_PROVIDER_KEY", "first-secret")
	m := newExactResponseCache()
	c := s.config.Load()
	first := m.snapshotIdentity(c)
	memo := m.configMemo.Load()
	if memo == nil || memo.config != c {
		t.Fatal("configuration hash not memoized")
	}
	if m.snapshotIdentity(c) != first || m.configMemo.Load() != memo {
		t.Fatal("same snapshot hashed again")
	}
	t.Setenv("TEST_PROVIDER_KEY", "rotated-secret")
	rotated := m.snapshotIdentity(c)
	if rotated == first {
		t.Fatal("rotated credential did not change the identity")
	}
	next := *c
	next.Models = append([]config.Model{}, c.Models...)
	next.Models[0].ID = "renamed"
	if m.snapshotIdentity(&next) == rotated {
		t.Fatal("new snapshot reused the previous hash")
	}
	// Two snapshots alternating from many goroutines keep their own identity.
	var wg sync.WaitGroup
	var wrong atomic.Int64
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				if i%2 == 0 && m.snapshotIdentity(c) != rotated || i%2 == 1 && m.snapshotIdentity(&next) == rotated {
					wrong.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	if wrong.Load() != 0 {
		t.Fatal("identity mixed snapshots under concurrency", wrong.Load())
	}
}

// Each chat cache write was its own unbounded goroutine, never awaited
// at shutdown. Writes are now bounded, dropped when the bound is reached, and
// awaited.
func TestSemanticWriterBoundsDropsAndDrains(t *testing.T) {
	var w semanticWriter
	release := make(chan struct{})
	var running, peak atomic.Int64
	write := func() {
		n := running.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		<-release
		running.Add(-1)
	}
	baseline := runtime.NumGoroutine()
	var started, dropped atomic.Int64
	var wg sync.WaitGroup
	for range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if w.goWrite(write) {
				started.Add(1)
			} else {
				dropped.Add(1)
			}
		}()
	}
	wg.Wait()
	if started.Load() != semanticCacheMaxWriters || dropped.Load() != 64-semanticCacheMaxWriters {
		t.Fatalf("started %d, dropped %d", started.Load(), dropped.Load())
	}
	short, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := w.wait(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("wait returned while writes were in flight", err)
	}
	// A failed wait gives its slots back: in-flight writes still finish.
	close(release)
	done, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if err := w.wait(done); err != nil {
		t.Fatal(err)
	}
	if peak.Load() > semanticCacheMaxWriters {
		t.Fatal("more writes in flight than the bound", peak.Load())
	}
	for deadline := time.Now().Add(2 * time.Second); runtime.NumGoroutine() > baseline && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
	}
	if n := runtime.NumGoroutine(); n > baseline {
		t.Fatalf("writer goroutines left behind: %d > %d", n, baseline)
	}
	// After a drain the writer accepts work again; a zero writer waits at once.
	ran := make(chan struct{})
	if !w.goWrite(func() { close(ran) }) {
		t.Fatal("writer refused work after a drain")
	}
	<-ran
	var idle semanticWriter
	if err := idle.wait(done); err != nil {
		t.Fatal(err)
	}
}

// A write that finds every slot taken is dropped and counted, never queued.
func TestSemanticCacheWriteDroppedWhenWritersBusy(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	s.store = &store.Store{} // never reached: every slot is taken
	release := make(chan struct{})
	defer close(release)
	for range semanticCacheMaxWriters {
		if !s.semanticWrites.goWrite(func() { <-release }) {
			t.Fatal("slot refused")
		}
	}
	policy := config.SemanticCachePolicy{Enabled: true, TTL: "1h"}
	sess := &semanticSession{alias: "public", policy: &policy}
	s.completeSemanticCache(sess, "a", []byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"hi"}}]}`))
	if !strings.Contains(metricsText(s), `gateway_semantic_cache_total{model="public",result="dropped"} 1`) {
		t.Fatal("dropped write not counted", metricsText(s))
	}
}

// The semantic bucket hashed the alias but not the connection of its
// providers; repointing a provider kept serving what the old endpoint said.
func TestSemanticCacheBucketFollowsProviderConnection(t *testing.T) {
	f := semanticCacheFixture(t, config.SemanticCachePolicy{Enabled: true, TTL: "1h"})
	body := chatBody(user("what is the capital of France?"))
	if got := call(f.s, "POST", "/v1/chat/completions", testToken, body); got.Code != 200 || got.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatal("first call", got.Code, got.Header())
	}
	if got := call(f.s, "POST", "/v1/chat/completions", testToken, body); got.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatal("repeat was not a hit", got.Header())
	}
	moved := &semanticFixture{}
	c := f.s.config.Load()
	c.Providers[0].BaseURL = moved.semanticUpstream(t) + "/v1"
	if got := call(f.s, "POST", "/v1/chat/completions", testToken, body); got.Code != 200 || got.Header().Get("X-Gateway-Cache") != "miss" || moved.chats.Load() != 1 {
		t.Fatal("answer of the old endpoint served after repointing the provider", got.Header(), moved.chats.Load())
	}
	if got := call(f.s, "POST", "/v1/chat/completions", testToken, body); got.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatal("new connection does not cache", got.Header())
	}
	// Non-endpoint connection fields count too.
	before := targetConnections(c, &c.Models[0])
	c.Providers[0].Headers = map[string]string{"OpenAI-Project": "proj_2"}
	if bytes.Equal(before, targetConnections(c, &c.Models[0])) {
		t.Fatal("provider headers not part of the connection")
	}
}

// The auto-route index was keyed by the routes only, so retargeting the
// embedding alias kept comparing new query vectors with old utterance
// vectors; and every configuration left a build lock behind.
func TestAutoRouteIndexFollowsEmbeddingAliasAndPrunesBuildLocks(t *testing.T) {
	s, embeddings, _ := autoRouteFixture(t)
	if got := autoChat(s, "Write a Python function that sorts"); got.Header().Get("X-Gateway-Auto-Route") != "code" {
		t.Fatal(got.Header())
	}
	if embeddings.Load() != 2 {
		t.Fatal("index build and query", embeddings.Load())
	}
	c := s.config.Load()
	for i := range c.Models {
		if c.Models[i].ID == "embed" {
			c.Models[i].Targets[0].Model = "embedder-v2"
			addTestTextPrices(c, c.Models[i].Targets[0].Provider, "embedder-v2")
		}
	}
	before := embeddings.Load()
	if got := autoChat(s, "Write a Python function that sorts"); got.Header().Get("X-Gateway-Auto-Route") != "code" {
		t.Fatal(got.Header())
	}
	if embeddings.Load() != before+2 {
		t.Fatal("index not rebuilt after the embedding alias changed", embeddings.Load()-before)
	}
	auto := &c.Models[len(c.Models)-1]
	key := autoRouteIndexKey(c, auto)
	c.Providers[0].APIVersion = "2026-01-01"
	if autoRouteIndexKey(c, auto) == key {
		t.Fatal("embedding provider connection not part of the index key")
	}
	c.Providers[0].APIVersion = ""
	// Several configurations, built concurrently: no lock outlives its build.
	for i := range 5 {
		auto.AutoRoute.Routes[1].Utterances = []string{"weather forecast " + strings.Repeat("x", i)}
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				autoChat(s, "what is the weather")
			}()
		}
		wg.Wait()
	}
	locks := 0
	s.autoRouteBuilds.Range(func(any, any) bool { locks++; return true })
	if locks != 0 {
		t.Fatalf("%d build locks left behind", locks)
	}
}
