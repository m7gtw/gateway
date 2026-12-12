package cachebackend

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	mrand "math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testservices"
	"github.com/redis/go-redis/v9"
)

// memorySemanticKV follows the Redis scripts' contract with a virtual clock.
type memorySemanticKV struct {
	mu      sync.Mutex
	data    map[string][]byte
	lists   map[string][][]byte
	expires map[string]time.Time
	now     time.Time
}

func newMemorySemanticKV() *memorySemanticKV {
	return &memorySemanticKV{data: map[string][]byte{}, lists: map[string][][]byte{}, expires: map[string]time.Time{}, now: time.Unix(1_800_000_000, 0)}
}

func (m *memorySemanticKV) clock() time.Time { m.mu.Lock(); defer m.mu.Unlock(); return m.now }

func (m *memorySemanticKV) expireLocked(key string) {
	if e, ok := m.expires[key]; ok && !m.now.Before(e) {
		delete(m.data, key)
		delete(m.lists, key)
		delete(m.expires, key)
	}
}

func (m *memorySemanticKV) liveLocked(key string) ([]byte, bool) {
	m.expireLocked(key)
	v, ok := m.data[key]
	return v, ok
}

func (m *memorySemanticKV) Generations(_ context.Context, keys, candidates []string, ttl time.Duration) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(keys))
	for i, k := range keys {
		v, ok := m.liveLocked(k)
		if !ok && candidates[i] != "" {
			v = []byte(candidates[i])
			m.data[k] = v
			if ttl > 0 {
				m.expires[k] = m.now.Add(ttl)
			}
		}
		out[i] = string(v)
	}
	return out, nil
}
func (m *memorySemanticKV) Rotate(_ context.Context, key, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = []byte(value)
	delete(m.expires, key)
	return nil
}
func (m *memorySemanticKV) Get(_ context.Context, key string) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.liveLocked(key)
	return append([]byte(nil), v...), ok, nil
}
func (m *memorySemanticKV) GetMany(ctx context.Context, keys []string) ([][]byte, error) {
	out := make([][]byte, len(keys))
	for i, k := range keys {
		if v, ok, _ := m.Get(ctx, k); ok {
			out[i] = v
		}
	}
	return out, nil
}
func (m *memorySemanticKV) Set(_ context.Context, key string, value []byte, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = append([]byte(nil), value...)
	m.expires[key] = m.now.Add(ttl)
	return nil
}
func (m *memorySemanticKV) Append(_ context.Context, key string, value []byte, keep int, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireLocked(key)
	list := append(m.lists[key], append([]byte(nil), value...))
	if len(list) > keep {
		list = list[len(list)-keep:]
	}
	m.lists[key] = list
	if e, ok := m.expires[key]; !ok || e.Before(m.now.Add(ttl)) {
		m.expires[key] = m.now.Add(ttl)
	}
	return nil
}
func (m *memorySemanticKV) List(_ context.Context, key string) ([][]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireLocked(key)
	out := make([][]byte, len(m.lists[key]))
	for i, v := range m.lists[key] {
		out[i] = append([]byte(nil), v...)
	}
	return out, nil
}

func randomUnit(r *mrand.Rand, dims int) []float32 {
	v := make([]float32, dims)
	n := 0.0
	for i := range v {
		x := r.NormFloat64()
		v[i], n = float32(x), n+x*x
	}
	for i := range v {
		v[i] = float32(float64(v[i]) / math.Sqrt(n))
	}
	return v
}

// near returns a unit vector at roughly the given cosine from v.
func near(r *mrand.Rand, v []float32, cosine float64) []float32 {
	noise := randomUnit(r, len(v))
	out := make([]float32, len(v))
	n := 0.0
	for i := range v {
		x := cosine*float64(v[i]) + math.Sqrt(1-cosine*cosine)*float64(noise[i])
		out[i], n = float32(x), n+x*x
	}
	for i := range out {
		out[i] = float32(float64(out[i]) / math.Sqrt(n))
	}
	return out
}

func dot(a, b []float32) float64 {
	s := 0.0
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}

func testSemantic(t *testing.T, kv SemanticKV, now func() time.Time) *Semantic {
	t.Helper()
	s, err := NewSemantic(kv, "semantic", []byte(strings.Repeat("k", 32)), now)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func hashOf(i int) (h [32]byte) {
	copy(h[:], fmt.Sprintf("question-%023d", i))
	return h
}

func body(i int) []byte {
	return []byte(fmt.Sprintf(`{"choices":[{"message":{"content":"answer %d"}}]}`, i))
}

// A cache group's generation: read with the lookup and never created by
// it, so the names clients choose leave no key behind; a purge of the
// group renames that group's entries alone.
func TestSemanticGroupGenerations(t *testing.T) {
	kv := newMemorySemanticKV()
	s := testSemantic(t, kv, kv.clock)
	ctx := context.Background()
	plain, _ := s.Begin(ctx, "chat")
	a, b := [32]byte{1}, [32]byte{2}
	inA, err := s.BeginGroup(ctx, "chat", a)
	if err != nil || inA != plain {
		t.Fatalf("an unpurged group's generation: %+v, want the alias's %+v (%v)", inA, plain, err)
	}
	kv.mu.Lock()
	_, created := kv.data[s.groupKey(a)]
	kv.mu.Unlock()
	if created {
		t.Fatal("a lookup created the group's generation key")
	}
	var bucket [32]byte
	entry := SemanticEntry{Bucket: bucket, TextHash: hashOf(1), Vector: []float32{1, 0, 0}, Body: body(1), Provider: "p", TTL: time.Minute}
	if err := s.Store(ctx, inA, entry); err != nil {
		t.Fatal(err)
	}
	if err := s.PurgeGroup(ctx, a); err != nil {
		t.Fatal(err)
	}
	purged, _ := s.BeginGroup(ctx, "chat", a)
	if purged == inA || purged.group == "" {
		t.Fatal("a group purge kept the group's generation")
	}
	if _, found, _ := s.Exact(ctx, purged, bucket, hashOf(1)); found {
		t.Fatal("exact lookup read a purged group's entry")
	}
	if _, found, _ := s.Nearest(ctx, purged, bucket, entry.Vector, 0.5); found {
		t.Fatal("lookup by meaning read a purged group's entry")
	}
	// Another group, and a request without one, read what they read before.
	if inB, _ := s.BeginGroup(ctx, "chat", b); inB != plain {
		t.Fatal("purging one group changed another's generation")
	}
	if again, _ := s.Begin(ctx, "chat"); again != plain {
		t.Fatal("purging a group changed the alias generation")
	}
	if _, found, _ := s.Exact(ctx, plain, bucket, hashOf(1)); !found {
		t.Fatal("purging a group removed an entry stored outside it")
	}
	// A purge of the alias still reaches the group's entries.
	_ = s.Store(ctx, purged, entry)
	_ = s.Purge(ctx, "chat")
	if after, _ := s.BeginGroup(ctx, "chat", a); after == purged {
		t.Fatal("an alias purge kept the group's entries reachable")
	}
}

// The int8 bound never ranks a vector below its true similarity.
func TestSemanticQuantizationBoundsTheTrueScore(t *testing.T) {
	r := mrand.New(mrand.NewPCG(111, 1))
	for _, dims := range []int{8, 768, 1536, 3072} {
		for range 200 {
			v, q := randomUnit(r, dims), randomUnit(r, dims)
			if r.IntN(2) == 0 {
				q = near(r, v, 0.9+0.1*r.Float64())
			}
			values, scale, residual := quantize(v)
			approx := 0.0
			for i := range values {
				approx += float64(q[i]) * float64(values[i])
			}
			approx *= float64(scale)
			exact := dot(q, v)
			if math.Abs(exact-approx) > float64(residual)+1e-9 {
				t.Fatalf("dims %d: |%f - %f| exceeds residual %f", dims, exact, approx, residual)
			}
		}
	}
	values, scale, residual := quantize(make([]float32, 4))
	if scale != 0 || residual > 1e-6 || len(values) != 4 {
		t.Fatal("zero vector")
	}
}

// Nearest returns what an exact search over float32 vectors returns: the
// best score at or above the threshold, and nothing below it.
func TestSemanticNearestMatchesExactSearch(t *testing.T) {
	r := mrand.New(mrand.NewPCG(111, 2))
	kv := newMemorySemanticKV()
	s := testSemantic(t, kv, kv.clock)
	ctx := context.Background()
	for trial := range 20 {
		g, err := s.Begin(ctx, fmt.Sprintf("alias-%d", trial))
		if err != nil {
			t.Fatal(err)
		}
		var bucket [32]byte
		bucket[0] = byte(trial)
		anchor := randomUnit(r, 384)
		var stored [][]float32
		for i := range 40 {
			v := randomUnit(r, 384)
			if i%4 == 0 {
				v = near(r, anchor, 0.85+0.15*r.Float64())
			}
			stored = append(stored, v)
			if err := s.Store(ctx, g, SemanticEntry{Bucket: bucket, TextHash: hashOf(i), Vector: v, Body: body(i), Provider: "p", TTL: time.Hour}); err != nil {
				t.Fatal(err)
			}
		}
		query := near(r, anchor, 0.97)
		threshold := 0.85
		want, wantScore := -1, math.Inf(-1)
		for i, v := range stored {
			if sc := dot(query, v); sc >= threshold && sc > wantScore {
				want, wantScore = i, sc
			}
		}
		hit, found, err := s.Nearest(ctx, g, bucket, query, threshold)
		if err != nil {
			t.Fatal(err)
		}
		if want < 0 {
			if found {
				t.Fatalf("trial %d: served %f below the threshold", trial, hit.Score)
			}
			continue
		}
		if !found || string(hit.Body) != string(body(want)) || math.Abs(hit.Score-wantScore) > 1e-12 || hit.Exact {
			t.Fatalf("trial %d: got %v %f %s, want %d %f", trial, found, hit.Score, hit.Body, want, wantScore)
		}
		if _, found, _ := s.Nearest(ctx, g, bucket, query, math.Nextafter(wantScore, 2)); found {
			t.Fatalf("trial %d: served above the best exact score", trial)
		}
	}
}

func TestSemanticBucketsGenerationsAndExpiry(t *testing.T) {
	kv := newMemorySemanticKV()
	s := testSemantic(t, kv, kv.clock)
	ctx := context.Background()
	g, _ := s.Begin(ctx, "chat")
	other, _ := s.Begin(ctx, "other")
	var a, b [32]byte
	a[0], b[0] = 1, 2
	v := []float32{1, 0, 0}
	if err := s.Store(ctx, g, SemanticEntry{Bucket: a, TextHash: hashOf(1), Vector: v, Body: body(1), Provider: "p", TTL: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := s.Exact(ctx, g, a, hashOf(1)); !found {
		t.Fatal("exact miss")
	}
	if _, found, _ := s.Exact(ctx, g, b, hashOf(1)); found {
		t.Fatal("another bucket matched")
	}
	if _, found, _ := s.Nearest(ctx, g, b, v, 0.5); found {
		t.Fatal("another bucket matched by meaning")
	}
	if _, found, _ := s.Exact(ctx, other, a, hashOf(1)); found {
		t.Fatal("another alias generation matched")
	}
	// A value copied under another name does not open there.
	kv.mu.Lock()
	kv.data[s.entryKey(g, b, hashOf(1))] = kv.data[s.entryKey(g, a, hashOf(1))]
	kv.mu.Unlock()
	if _, found, _ := s.Exact(ctx, g, b, hashOf(1)); found {
		t.Fatal("moved entry opened")
	}
	// Purging another alias leaves this one; purging this alias or all
	// starts a new generation.
	if err := s.Purge(ctx, "other"); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.Begin(ctx, "chat"); again != g {
		t.Fatal("unrelated purge changed the generation")
	}
	_ = s.Purge(ctx, "chat")
	if again, _ := s.Begin(ctx, "chat"); again == g {
		t.Fatal("alias purge kept the generation")
	}
	g, _ = s.Begin(ctx, "chat")
	_ = s.Store(ctx, g, SemanticEntry{Bucket: a, TextHash: hashOf(2), Vector: v, Body: body(2), Provider: "p", TTL: time.Minute})
	_ = s.Purge(ctx, "")
	if again, _ := s.Begin(ctx, "chat"); again == g {
		t.Fatal("global purge kept the generation")
	}
	// Expiry is enforced from the sealed timestamp, not only by the server.
	g, _ = s.Begin(ctx, "chat")
	_ = s.Store(ctx, g, SemanticEntry{Bucket: a, TextHash: hashOf(3), Vector: v, Body: body(3), Provider: "p", TTL: time.Minute})
	kv.mu.Lock()
	for k := range kv.expires {
		delete(kv.expires, k) // a server that ignored the TTL
	}
	kv.now = kv.now.Add(time.Minute)
	kv.mu.Unlock()
	if _, found, _ := s.Exact(ctx, g, a, hashOf(3)); found {
		t.Fatal("expired entry served exactly")
	}
	if _, found, _ := s.Nearest(ctx, g, a, v, 0.5); found {
		t.Fatal("expired entry served by meaning")
	}
}

func TestSemanticListIsBoundedAndConcurrentWritersAllLand(t *testing.T) {
	kv := newMemorySemanticKV()
	s := testSemantic(t, kv, kv.clock)
	ctx := context.Background()
	g, _ := s.Begin(ctx, "chat")
	r := mrand.New(mrand.NewPCG(111, 3))
	count := func(bucket [32]byte, dims int) (n, size int) {
		elements, _ := kv.List(ctx, s.indexKey(g, bucket, dims))
		for _, e := range elements {
			plain, ok := s.open(s.indexKey(g, bucket, dims), e)
			if _, valid := decodeRecord(plain); !ok || !valid {
				t.Fatal("record does not open")
			}
			size += len(e) + semanticRecordFrame
		}
		return len(elements), size
	}
	var small, large, busy [32]byte
	small[0], large[0], busy[0] = 1, 2, 3
	for i := range SemanticBucketMax + 10 {
		if err := s.Store(ctx, g, SemanticEntry{Bucket: small, TextHash: hashOf(i), Vector: randomUnit(r, 16), Body: body(i), Provider: "p", TTL: time.Hour}); err != nil {
			t.Fatal(err)
		}
	}
	if n, _ := count(small, 16); n != SemanticBucketMax {
		t.Fatalf("list holds %d records", n)
	}
	// The oldest questions leave the list but still match exactly.
	if _, found, _ := s.Exact(ctx, g, small, hashOf(0)); !found {
		t.Fatal("trimmed entry lost its exact match")
	}
	for i := range 400 {
		_ = s.Store(ctx, g, SemanticEntry{Bucket: large, TextHash: hashOf(i), Vector: randomUnit(r, 3072), Body: body(i), Provider: "p", TTL: time.Hour})
	}
	if n, size := count(large, 3072); n != listKeep(3072) || n >= SemanticBucketMax || size > semanticListBudget {
		t.Fatalf("3072-dimension list holds %d records (%d bytes), keep %d", n, size, listKeep(3072))
	}
	// Concurrent writers on one bucket never lose a record.
	var wg sync.WaitGroup
	for i := range 64 {
		v := randomUnit(r, 64)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Store(ctx, g, SemanticEntry{Bucket: busy, TextHash: hashOf(i), Vector: v, Body: body(i), Provider: "p", TTL: time.Hour}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n, _ := count(busy, 64); n != 64 {
		t.Fatalf("concurrent writers left %d of 64 records", n)
	}
	// One bucket fed vectors of two sizes (an embeddings fallback across
	// providers) keeps one list per size, each within its own trim.
	var mixed [32]byte
	mixed[0] = 4
	for i := range listKeep(4096) + 40 {
		dims := 4096
		if i >= listKeep(4096) {
			dims = 768
		}
		_ = s.Store(ctx, g, SemanticEntry{Bucket: mixed, TextHash: hashOf(i), Vector: randomUnit(r, dims), Body: body(i), Provider: "p", TTL: time.Hour})
	}
	if n, size := count(mixed, 4096); n != listKeep(4096) || size > semanticListBudget {
		t.Fatalf("4096-dimension list: %d records, %d bytes", n, size)
	}
	if n, _ := count(mixed, 768); n != 40 {
		t.Fatalf("768-dimension list: %d records", n)
	}
	// A record appended by someone without the key is skipped, not fatal.
	_ = kv.Append(ctx, s.indexKey(g, small, 16), []byte("forged record"), SemanticBucketMax+1, time.Hour)
	if _, found, err := s.Nearest(ctx, g, small, randomUnit(r, 16), -1); err != nil || !found {
		t.Fatalf("a forged record hid the others: %v %v", found, err)
	}
	// Bounds of one entry.
	for name, e := range map[string]SemanticEntry{
		"body":     {Body: make([]byte, SemanticMaxBody+1), TTL: time.Minute},
		"ttl":      {Body: body(1), TTL: SemanticMaxTTL + time.Second},
		"dims":     {Body: body(1), Vector: make([]float32, SemanticMaxDims+1), TTL: time.Minute},
		"provider": {Body: body(1), Provider: strings.Repeat("p", 129), TTL: time.Minute},
	} {
		if err := s.Store(ctx, g, e); !errors.Is(err, ErrSemanticBounds) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// Against a real Redis (GATEWAY_TEST_REDIS_URL): the scripts, server TTLs,
// a full 1,536-dimension bucket within the frame bound, and a foreign
// oversized value read as a miss.
func TestSemanticRedisIntegration(t *testing.T) {
	endpoint := testservices.Redis(t)
	t.Setenv("TEST_SEMANTIC_KEY", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("r", 32))))
	t.Setenv("TEST_SEMANTIC_URL", endpoint)
	namespace := fmt.Sprintf("semantic_%d", time.Now().UnixNano())
	b, err := New(config.CacheBackendConfig{Backend: "redis", Namespace: namespace, KeyEnv: "TEST_SEMANTIC_KEY", URLEnv: "TEST_SEMANTIC_URL", Timeout: "1s", AllowInsecure: true})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	s := b.Semantic()
	ctx := context.Background()
	// Replicas booting together validate at the same time: each probe is
	// its own, so none fails because of another.
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Validate(ctx); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	options, _ := redis.ParseURL(endpoint)
	raw := redis.NewClient(options)
	defer raw.Close()
	defer func() {
		keys, _ := raw.Keys(ctx, namespace+":*").Result()
		if len(keys) > 0 {
			raw.Del(ctx, keys...)
		}
	}()
	g, err := s.Begin(ctx, "chat")
	if err != nil {
		t.Fatal(err)
	}
	r := mrand.New(mrand.NewPCG(111, 4))
	var bucket [32]byte
	vectors := make([][]float32, SemanticBucketMax)
	for i := range vectors {
		vectors[i] = randomUnit(r, 1536)
		if err := s.Store(ctx, g, SemanticEntry{Bucket: bucket, TextHash: hashOf(i), Vector: vectors[i], Body: body(i), Provider: "p", TTL: 90 * time.Second}); err != nil {
			t.Fatalf("store %d: %v", i, err)
		}
	}
	hit, found, err := s.Nearest(ctx, g, bucket, near(r, vectors[7], 0.98), 0.9)
	if err != nil || !found || string(hit.Body) != string(body(7)) {
		t.Fatalf("nearest: %v %v %s", err, found, hit.Body)
	}
	if hit, found, err := s.Exact(ctx, g, bucket, hashOf(499)); err != nil || !found || hit.Provider != "p" {
		t.Fatalf("exact: %v %v", err, found)
	}
	entryTTL, _ := raw.PTTL(ctx, s.entryKey(g, bucket, hashOf(0))).Result()
	indexTTL, _ := raw.PTTL(ctx, s.indexKey(g, bucket, 1536)).Result()
	elements, _ := raw.LRange(ctx, s.indexKey(g, bucket, 1536), 0, -1).Result()
	size := 0
	for _, e := range elements {
		size += len(e)
	}
	if entryTTL <= 0 || entryTTL > 90*time.Second || indexTTL <= 0 || indexTTL > 90*time.Second || len(elements) != SemanticBucketMax || size > semanticListBudget {
		t.Fatalf("entry TTL %v, index TTL %v, %d records of %d bytes", entryTTL, indexTTL, len(elements), size)
	}
	t.Logf("full 1,536-dimension bucket list: %d records, %d bytes", len(elements), size)
	// A list longer than any this gateway keeps is refused by the frame
	// guard before the client decodes it: an error (a miss), never a hang.
	foreign := s.indexKey(g, [32]byte{9}, 1536)
	for range semanticListMax + 1 {
		raw.RPush(ctx, foreign, "x")
	}
	raw.Expire(ctx, foreign, time.Minute)
	if _, _, err := s.Nearest(ctx, g, [32]byte{9}, vectors[0], 0.9); !errors.Is(err, ErrUnavailable) || !errors.Is(err, ErrSemanticUnreadable) {
		t.Fatalf("oversized foreign list: %v", err)
	}
	// A foreign writer's oversized or garbage value is a miss, not an error.
	raw.Set(ctx, s.entryKey(g, bucket, hashOf(3)), strings.Repeat("x", 2<<20), time.Minute)
	if _, found, err := s.Exact(ctx, g, bucket, hashOf(3)); err != nil || found {
		t.Fatalf("oversized foreign value: %v %v", err, found)
	}
	// An entry's origin (the record of the call that produced the answer)
	// comes back from the real Redis as it was stored, by an exact lookup
	// and by meaning, beside an entry stored without one.
	origin := []byte(`{"at":"2026-12-01T00:00:00Z","cost":"0.000005","ms":12}`)
	withOrigin := [32]byte{8}
	if err := s.Store(ctx, g, SemanticEntry{Bucket: withOrigin, TextHash: hashOf(1), Vector: vectors[1], Body: body(1), Provider: "p", Origin: origin, TTL: 90 * time.Second}); err != nil {
		t.Fatal(err)
	}
	if hit, found, err := s.Exact(ctx, g, withOrigin, hashOf(1)); err != nil || !found || string(hit.Origin) != string(origin) || string(hit.Body) != string(body(1)) {
		t.Fatalf("origin by an exact lookup: %v %v %q", err, found, hit.Origin)
	}
	if hit, found, err := s.Nearest(ctx, g, withOrigin, vectors[1], 0.99); err != nil || !found || string(hit.Origin) != string(origin) {
		t.Fatalf("origin by meaning: %v %v %q", err, found, hit.Origin)
	}
	if hit, found, err := s.Exact(ctx, g, bucket, hashOf(499)); err != nil || !found || hit.Origin != nil {
		t.Fatalf("an entry stored without an origin: %v %v %q", err, found, hit.Origin)
	}
	if err := s.Purge(ctx, "chat"); err != nil {
		t.Fatal(err)
	}
	next, _ := s.Begin(ctx, "chat")
	if _, found, _ := s.Exact(ctx, next, bucket, hashOf(499)); found || next == g {
		t.Fatal("purge kept the entry reachable")
	}
	// A cache group on the real scripts: a lookup creates no key for it,
	// and a purge of the group leaves the alias's other entries reachable.
	group := [32]byte{7}
	grouped, err := s.BeginGroup(ctx, "chat", group)
	if n, _ := raw.Exists(ctx, s.groupKey(group)).Result(); err != nil || n != 0 || grouped != next {
		t.Fatalf("a lookup in a group: %v, %d group keys, generation changed %v", err, n, grouped != next)
	}
	for _, g := range []SemanticGeneration{next, grouped} {
		if err := s.Store(ctx, g, SemanticEntry{Bucket: bucket, TextHash: hashOf(600), Body: body(600), Provider: "p", TTL: 90 * time.Second}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PurgeGroup(ctx, group); err != nil {
		t.Fatal(err)
	}
	purged, err := s.BeginGroup(ctx, "chat", group)
	if _, found, _ := s.Exact(ctx, purged, bucket, hashOf(600)); err != nil || found || purged == grouped {
		t.Fatalf("a purged group kept its entry reachable: %v", err)
	}
	if again, _ := s.Begin(ctx, "chat"); again != next {
		t.Fatal("a group purge changed the alias generation")
	}
	if _, found, _ := s.Exact(ctx, next, bucket, hashOf(600)); !found {
		t.Fatal("a group purge removed an entry outside the group")
	}
	if gen, _ := raw.PTTL(ctx, s.groupKey(group)).Result(); gen >= 0 {
		t.Fatalf("group generation TTL %v", gen)
	}
	// Generations have no TTL; only eviction can drop one, which is a miss.
	if gen, _ := raw.PTTL(ctx, s.aliasKey("chat")).Result(); gen >= 0 {
		t.Fatalf("generation TTL %v", gen)
	}
	if n, _ := raw.Exists(ctx, s.aliasKey("chat")).Result(); n != 1 {
		t.Fatal("generation missing")
	}
}

// An entry keeps the record of the call that produced its answer (origin),
// sealed with it. The oracle for the earlier layout is the byte sequence
// itself, written here by hand as the previous release wrote it: such an
// entry still opens, with no origin, and an entry stored without an origin
// is still written as exactly those bytes, so a replica of the previous
// release keeps reading it.
func TestSemanticEntryOriginAndEarlierLayout(t *testing.T) {
	kv := newMemorySemanticKV()
	s := testSemantic(t, kv, kv.clock)
	ctx := context.Background()
	g, _ := s.Begin(ctx, "chat")
	bucket := [32]byte{3}
	v := []float32{1, 0, 0}
	origin := []byte(`{"at":"2026-12-01T00:00:00Z","in":3,"out":1,"cost":"0.000005","ms":12}`)
	if err := s.Store(ctx, g, SemanticEntry{Bucket: bucket, TextHash: hashOf(1), Vector: v, Body: body(1), Provider: "p", Origin: origin, TTL: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if hit, found, err := s.Exact(ctx, g, bucket, hashOf(1)); err != nil || !found || !bytes.Equal(hit.Origin, origin) || !bytes.Equal(hit.Body, body(1)) || hit.Provider != "p" {
		t.Fatalf("exact: %v %v origin %q body %q", err, found, hit.Origin, hit.Body)
	}
	if hit, found, err := s.Nearest(ctx, g, bucket, v, 0.9); err != nil || !found || !bytes.Equal(hit.Origin, origin) || !bytes.Equal(hit.Body, body(1)) {
		t.Fatalf("nearest: %v %v origin %q body %q", err, found, hit.Origin, hit.Body)
	}
	// The earlier layout, by hand.
	expires := kv.clock().Add(time.Minute).UnixNano()
	old := []byte{1}
	old = append(old, bucket[:]...)
	question := hashOf(2)
	old = append(old, question[:]...)
	old = binary.BigEndian.AppendUint64(old, uint64(expires))
	old = binary.BigEndian.AppendUint16(old, 1)
	old = append(old, 'p')
	old = binary.BigEndian.AppendUint16(old, 0)
	old = append(old, body(2)...)
	key := s.entryKey(g, bucket, question)
	sealed, err := s.seal(key, old)
	if err != nil {
		t.Fatal(err)
	}
	if err := kv.Set(ctx, key, sealed, time.Minute); err != nil {
		t.Fatal(err)
	}
	if hit, found, err := s.Exact(ctx, g, bucket, question); err != nil || !found || hit.Origin != nil || !bytes.Equal(hit.Body, body(2)) || hit.Provider != "p" {
		t.Fatalf("an entry of the earlier layout: %v %v origin %q body %q", err, found, hit.Origin, hit.Body)
	}
	if now := encodeEntry(SemanticEntry{Bucket: bucket, TextHash: question, Body: body(2), Provider: "p"}, expires); !bytes.Equal(now, old) {
		t.Fatalf("an entry without an origin is no longer written in the earlier layout:\n%x\n%x", now, old)
	}
	// The origin is bounded, and a layout that names an origin it does not
	// hold is no entry.
	if err := s.Store(ctx, g, SemanticEntry{Bucket: bucket, TextHash: hashOf(3), Body: body(3), Provider: "p", Origin: bytes.Repeat([]byte("x"), SemanticOriginMax+1), TTL: time.Minute}); !errors.Is(err, ErrSemanticBounds) {
		t.Fatalf("an origin past its bound: %v", err)
	}
	if err := s.Store(ctx, g, SemanticEntry{Bucket: bucket, TextHash: hashOf(3), Body: body(3), Provider: "p", Origin: bytes.Repeat([]byte("x"), SemanticOriginMax), TTL: time.Minute}); err != nil {
		t.Fatalf("an origin at its bound: %v", err)
	}
	empty := append([]byte{2}, old[1:len(old)-len(body(2))]...)
	empty = binary.BigEndian.AppendUint16(empty, 0)
	short := append([]byte{2}, old[1:len(old)-len(body(2))]...)
	short = binary.BigEndian.AppendUint16(short, 9)
	short = append(short, "four"...)
	for name, plain := range map[string][]byte{"an empty origin": append(empty, body(2)...), "a truncated origin": short, "an unknown layout": append([]byte{3}, old[1:]...)} {
		if _, ok := decodeEntry(plain); ok {
			t.Fatalf("%s decoded", name)
		}
	}
}
