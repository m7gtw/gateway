package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/cachebackend"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testservices"
)

// sharedKV is an in-memory stand-in for the Redis the replicas share:
// same contract as the Redis scripts, a virtual clock for TTLs and a switch
// that makes every call fail like an unreachable server.
type sharedKV struct {
	mu     sync.Mutex
	data   map[string]sharedValue
	now    time.Time
	down   atomic.Bool
	calls  atomic.Int64
	writes atomic.Int64
	// unreadable makes List fail like one key the frame guard refused;
	// genUnreadable does the same to the generations script.
	unreadable    atomic.Bool
	genUnreadable atomic.Bool
	// onCall runs before every call (to cancel a request mid-lookup).
	onCall func()
}

type sharedValue struct {
	value   []byte
	list    [][]byte
	expires time.Time // zero: no TTL
}

var errSharedDown = errors.New("dial tcp: connection refused")

func newSharedKV() *sharedKV {
	return &sharedKV{data: map[string]sharedValue{}, now: time.Unix(1_800_000_000, 0)}
}

func (k *sharedKV) clock() time.Time {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.now
}

func (k *sharedKV) advance(d time.Duration) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.now = k.now.Add(d)
}

func (k *sharedKV) live(key string) (sharedValue, bool) {
	v, ok := k.data[key]
	if ok && !v.expires.IsZero() && !k.now.Before(v.expires) {
		delete(k.data, key)
		return v, false
	}
	return v, ok
}

func (k *sharedKV) enter() error {
	k.calls.Add(1)
	if k.onCall != nil {
		k.onCall()
	}
	if k.down.Load() {
		return errSharedDown
	}
	return nil
}

func (k *sharedKV) Generations(_ context.Context, keys, candidates []string, ttl time.Duration) ([]string, error) {
	if err := k.enter(); err != nil {
		return nil, err
	}
	if k.genUnreadable.Load() {
		return nil, fmt.Errorf("reply outside the frame bounds: %w", cachebackend.ErrSemanticUnreadable)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	out := make([]string, len(keys))
	for i, key := range keys {
		v, ok := k.live(key)
		if !ok {
			v = sharedValue{value: []byte(candidates[i])}
			if ttl > 0 {
				v.expires = k.now.Add(ttl)
			}
			// An empty candidate only reads, as in the Redis script.
			if candidates[i] != "" {
				k.data[key] = v
			}
		}
		out[i] = string(v.value)
	}
	return out, nil
}

func (k *sharedKV) Rotate(_ context.Context, key, value string) error {
	if err := k.enter(); err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.data[key] = sharedValue{value: []byte(value)}
	return nil
}

func (k *sharedKV) Get(_ context.Context, key string) ([]byte, bool, error) {
	if err := k.enter(); err != nil {
		return nil, false, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	v, ok := k.live(key)
	return append([]byte(nil), v.value...), ok, nil
}

func (k *sharedKV) Set(_ context.Context, key string, value []byte, ttl time.Duration) error {
	if err := k.enter(); err != nil {
		return err
	}
	k.writes.Add(1)
	k.mu.Lock()
	defer k.mu.Unlock()
	k.data[key] = sharedValue{value: append([]byte(nil), value...), expires: k.now.Add(ttl)}
	return nil
}

func (k *sharedKV) GetMany(_ context.Context, keys []string) ([][]byte, error) {
	if err := k.enter(); err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	out := make([][]byte, len(keys))
	for i, key := range keys {
		if v, ok := k.live(key); ok && v.value != nil {
			out[i] = append([]byte(nil), v.value...)
		}
	}
	return out, nil
}

func (k *sharedKV) Append(_ context.Context, key string, value []byte, keep int, ttl time.Duration) error {
	if err := k.enter(); err != nil {
		return err
	}
	k.writes.Add(1)
	k.mu.Lock()
	defer k.mu.Unlock()
	v, _ := k.live(key)
	v.list = append(v.list, append([]byte(nil), value...))
	if len(v.list) > keep {
		v.list = v.list[len(v.list)-keep:]
	}
	if v.expires.Before(k.now.Add(ttl)) {
		v.expires = k.now.Add(ttl)
	}
	k.data[key] = v
	return nil
}

func (k *sharedKV) List(_ context.Context, key string) ([][]byte, error) {
	if err := k.enter(); err != nil {
		return nil, err
	}
	if k.unreadable.Load() {
		return nil, fmt.Errorf("reply outside the frame bounds: %w", cachebackend.ErrSemanticUnreadable)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	v, _ := k.live(key)
	out := make([][]byte, len(v.list))
	for i, e := range v.list {
		out[i] = append([]byte(nil), e...)
	}
	return out, nil
}

// keys lists every stored key, expired or not.
func (k *sharedKV) keys() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out []string
	for key := range k.data {
		out = append(out, key)
	}
	return out
}

// useSharedSemantic points a test server's chat cache at kv, as a Redis
// cache backend with distributed_semantic_cache on would.
func useSharedSemantic(t *testing.T, s *Server, kv *sharedKV, contentKey []byte) {
	t.Helper()
	sem, err := cachebackend.NewSemantic(kv, "semantic", contentKey, kv.clock)
	if err != nil {
		t.Fatal(err)
	}
	m := newExactResponseCache()
	m.semantic = sem
	s.exactCache.Store(m)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["distributed_semantic_cache"] = true })
}

func sharedContentKey(b byte) []byte { return []byte(strings.Repeat(string(rune('a'+b)), 32)) }

// sharedReplicas are two gateways on one upstream and one shared cache.
func sharedReplicas(t *testing.T, policy config.SemanticCachePolicy) (*semanticFixture, *Server, *sharedKV) {
	t.Helper()
	f := &semanticFixture{}
	url := f.semanticUpstream(t) + "/v1"
	f.s = fixture(t, url)
	enableSemanticCache(t, f.s, policy)
	b := fixture(t, url)
	enableSemanticCache(t, b, policy)
	kv := newSharedKV()
	useSharedSemantic(t, f.s, kv, sharedContentKey(0))
	useSharedSemantic(t, b, kv, sharedContentKey(0))
	return f, b, kv
}

func askShared(t *testing.T, s *Server, token, question string) *httptest.ResponseRecorder {
	t.Helper()
	w := call(s, "POST", "/v1/chat/completions", token, chatBody(user(question)))
	if err := s.WaitSemanticCacheWrites(context.Background()); err != nil {
		t.Fatal(err)
	}
	return w
}

// askNoStore looks up without storing, so a miss cannot plant the entry a
// later lookup of the same check would find.
func askNoStore(t *testing.T, s *Server, token, question string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(chatBody(user(question))))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Cache-Control", "no-store")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestSharedSemanticCacheReplicaServesWhatAnotherStored(t *testing.T) {
	f, b, kv := sharedReplicas(t, semanticPolicy())
	if w := askShared(t, f.s, testToken, "write a python function"); w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("replica A: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if kv.writes.Load() != 2 {
		t.Fatalf("expected the entry and its index, got %d writes", kv.writes.Load())
	}
	exact := askShared(t, b, testToken, "write a python function")
	if exact.Header().Get("X-Gateway-Cache") != "hit" || exact.Header().Get("X-Gateway-Cache-Kind") != "exact" || !strings.Contains(exact.Body.String(), "write a python function") {
		t.Fatalf("replica B exact: %v %s", exact.Header(), exact.Body)
	}
	similar := askShared(t, b, testToken, "fix this function")
	if similar.Header().Get("X-Gateway-Cache-Kind") != "semantic" || similar.Header().Get("X-Gateway-Cache-Similarity") != "1.0000" || !strings.Contains(similar.Body.String(), "write a python function") {
		t.Fatalf("replica B similar: %v %s", similar.Header(), similar.Body)
	}
	if different := askShared(t, b, testToken, "will it rain tomorrow"); different.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("an unrelated question matched: %v", different.Header())
	}
	if f.chats.Load() != 2 {
		t.Fatalf("provider chats = %d, want 2 (two misses)", f.chats.Load())
	}
	// PostgreSQL (here the store-less test cache) is neither read nor written.
	for _, s := range []*Server{f.s, b} {
		if n := s.semanticMem.counts(time.Now()); len(n) != 0 {
			t.Fatalf("the per-process cache was used: %v", n)
		}
	}
	// Nothing in the shared store names the question or the answer.
	for _, key := range kv.keys() {
		if strings.Contains(key, "python") || strings.Contains(key, "public") {
			t.Fatalf("key leaks request data: %s", key)
		}
		v, _, _ := kv.Get(context.Background(), key)
		list, _ := kv.List(context.Background(), key)
		for _, value := range append(list, v) {
			if strings.Contains(string(value), "python") || strings.Contains(string(value), "answer") {
				t.Fatalf("value stored in clear under %s", key)
			}
		}
	}
}

func TestSharedSemanticCacheIsolatesKeysAndTeams(t *testing.T) {
	f, b, _ := sharedReplicas(t, semanticPolicy())
	askShared(t, f.s, testToken, "write a python function")
	if w := askShared(t, b, semOtherToken, "write a python function"); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("another key received a cached answer: %v", w.Header())
	}
	p := semanticPolicy()
	p.Scope = "team"
	f, b, _ = sharedReplicas(t, p)
	for _, s := range []*Server{f.s, b} {
		c := s.config.Load()
		c.Keys[0].Team, c.Keys[1].Team = "blue", "red"
	}
	askShared(t, f.s, testToken, "write a python function")
	if w := askNoStore(t, b, semOtherToken, "write a python function"); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("another team received the answer: %v", w.Header())
	}
	if w := askNoStore(t, b, semOtherToken, "fix this function"); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("another team matched by meaning: %v", w.Header())
	}
	editLiveConfig(b, func(cfg *liveConfig) { cfg.Keys[1].Team = "blue" })
	if w := askShared(t, b, semOtherToken, "write a python function"); w.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("team scope did not share across replicas: %v", w.Header())
	}
}

func TestSharedSemanticCacheExpiresWithTheAliasTTL(t *testing.T) {
	p := semanticPolicy()
	p.TTL = "2m"
	f, b, kv := sharedReplicas(t, p)
	askShared(t, f.s, testToken, "write a python function")
	kv.advance(119 * time.Second)
	if w := askShared(t, b, testToken, "fix this function"); w.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("live entry missed: %v", w.Header())
	}
	kv.advance(2 * time.Second)
	for _, q := range []string{"write a python function", "fix this function"} {
		if w := askNoStore(t, b, testToken, q); w.Header().Get("X-Gateway-Cache") != "miss" {
			t.Fatalf("%s: expired entry served: %v", q, w.Header())
		}
	}
}

func TestSharedSemanticCacheBackendDownIsAMiss(t *testing.T) {
	f, b, kv := sharedReplicas(t, semanticPolicy())
	askShared(t, f.s, testToken, "write a python function")
	kv.down.Store(true)
	embeds, chats := f.embeddings.Load(), f.chats.Load()
	w := askShared(t, b, testToken, "write a python function")
	if w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "miss" || !strings.Contains(w.Body.String(), "write a python function") {
		t.Fatalf("down backend: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if f.embeddings.Load() != embeds || f.chats.Load() != chats+1 {
		t.Fatalf("down backend spent an embedding (%d) or skipped the provider (%d)", f.embeddings.Load()-embeds, f.chats.Load()-chats)
	}
	if !strings.Contains(metricsText(b), `gateway_semantic_cache_total{model="public",result="error"} 1`) {
		t.Fatal("the failure was not counted")
	}
	// The breaker is open: the next request does not even try the backend,
	// and is counted as skipped, not as another failure.
	calls := kv.calls.Load()
	kv.down.Store(false)
	if w := askShared(t, b, testToken, "write a python function"); w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "miss" || kv.calls.Load() != calls {
		t.Fatalf("open breaker: %d %v, %d backend calls", w.Code, w.Header(), kv.calls.Load()-calls)
	}
	if m := metricsText(b); !strings.Contains(m, `result="skipped"} 1`) || !strings.Contains(m, `result="error"} 1`) {
		t.Fatal("skipped request counted as a failure")
	}
	// Once its window elapses one request probes and closes it.
	b.semanticOutage.mu.Lock()
	b.semanticOutage.openUntil = time.Now().Add(-time.Millisecond)
	b.semanticOutage.mu.Unlock()
	if w := askShared(t, b, testToken, "write a python function"); w.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("recovered backend did not serve: %v", w.Header())
	}
	if w := askShared(t, b, testToken, "write a python function"); w.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("closed breaker: %v", w.Header())
	}
	// No backend installed in this process (a failed hot swap): a miss too.
	b.exactCache.Store(newExactResponseCache())
	if w := askShared(t, b, testToken, "write a python function"); w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("missing backend: %d %v", w.Code, w.Header())
	}
}

func TestSharedSemanticCacheRejectsTamperedAndForeignEntries(t *testing.T) {
	f, b, kv := sharedReplicas(t, semanticPolicy())
	askShared(t, f.s, testToken, "write a python function")
	// A replica with another content key computes other buckets and names.
	stranger := fixture(t, f.s.config.Load().Providers[0].BaseURL)
	enableSemanticCache(t, stranger, semanticPolicy())
	useSharedSemantic(t, stranger, kv, sharedContentKey(1))
	if w := askShared(t, stranger, testToken, "write a python function"); w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("another content key: %d %v", w.Code, w.Header())
	}
	// Flipping a byte of every stored value (an attacker with write access
	// to Redis but without the key) only produces misses.
	kv.mu.Lock()
	for key, v := range kv.data {
		if strings.Contains(key, ":sc:e:") {
			v.value[len(v.value)-1] ^= 1
		}
		for _, record := range v.list {
			record[len(record)-1] ^= 1
		}
		kv.data[key] = v
	}
	kv.mu.Unlock()
	for _, q := range []string{"write a python function", "fix this function"} {
		if w := askNoStore(t, b, testToken, q); w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "miss" {
			t.Fatalf("%s: tampered entry: %d %v", q, w.Code, w.Header())
		}
	}
	if f.chats.Load() != 4 {
		t.Fatalf("provider chats = %d", f.chats.Load())
	}
}

func TestSharedSemanticCacheStatusAndPurgeReachEveryReplica(t *testing.T) {
	f, b, _ := sharedReplicas(t, semanticPolicy())
	token := "gw_admin_test_token_with_enough_entropy"
	hash := sha256.Sum256([]byte(token))
	t.Setenv("TEST_ADMIN_HASH", hex.EncodeToString(hash[:]))
	t.Setenv("TEST_SESSION_KEY", strings.Repeat("x", 40))
	editLiveConfig(f.s, func(cfg *config.Config) {
		cfg.Admin = config.Admin{TokenSHA256Env: "TEST_ADMIN_HASH", SessionKeyEnv: "TEST_SESSION_KEY", AllowInsecureHTTP: true}
	})
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Features["ui"] = true })
	login := adminProviderRequest(f.s, "POST", "/api/admin/login", "", "", `{"token":"`+token+`"}`)
	if login.Code != 200 {
		t.Fatalf("login: %d %s", login.Code, login.Body)
	}
	admin := login.Result().Cookies()[0].String()
	csrf := strings.Split(admin, ".")[1]
	askShared(t, f.s, testToken, "write a python function")
	status := adminProviderRequest(f.s, "GET", "/api/admin/semantic-cache", admin, "", "")
	if status.Code != 200 || !strings.Contains(status.Body.String(), `"backend":"redis"`) || !strings.Contains(status.Body.String(), `"entries_known":false`) || !strings.Contains(status.Body.String(), `"entries":-1`) {
		t.Fatalf("status: %d %s", status.Code, status.Body)
	}
	purge := adminProviderRequest(f.s, "DELETE", "/api/admin/semantic-cache?model=public", admin, csrf, "")
	if purge.Code != 200 || !strings.Contains(purge.Body.String(), `"purged":-1`) {
		t.Fatalf("purge: %d %s", purge.Code, purge.Body)
	}
	if w := askShared(t, b, testToken, "write a python function"); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("replica B served a purged entry: %v", w.Header())
	}
	// B stored a new answer under the new generation; a global purge
	// hides it from A as well.
	if w := askShared(t, f.s, testToken, "write a python function"); w.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("new generation not shared: %v", w.Header())
	}
	if purge := adminProviderRequest(f.s, "DELETE", "/api/admin/semantic-cache", admin, csrf, ""); purge.Code != 200 {
		t.Fatalf("global purge: %d %s", purge.Code, purge.Body)
	}
	if w := askShared(t, b, testToken, "fix this function"); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("globally purged entry matched by meaning: %v", w.Header())
	}
	// A purge made while the flag is off still reaches Redis, so turning
	// the flag back on does not bring the purged answers back.
	// (B just stored its answer to "fix this function".)
	if w := askNoStore(t, f.s, testToken, "fix this function"); w.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("B's new answer is not shared: %v", w.Header())
	}
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Features["distributed_semantic_cache"] = false })
	if purge := adminProviderRequest(f.s, "DELETE", "/api/admin/semantic-cache?model=public", admin, csrf, ""); purge.Code != 200 || !strings.Contains(purge.Body.String(), `"backend":"memory"`) {
		t.Fatalf("purge with the flag off: %d %s", purge.Code, purge.Body)
	}
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Features["distributed_semantic_cache"] = true })
	if w := askNoStore(t, b, testToken, "write a python function"); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("purge with the flag off did not reach Redis: %v", w.Header())
	}
	// Answers live under the canonical model: purging an alias_of
	// name purges them.
	askShared(t, b, testToken, "write a python function")
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Features["model_aliases"] = true })
	editLiveConfig(f.s, func(cfg *config.Config) {
		cfg.Models = append(f.s.config.Load().Models, config.Model{ID: "public-alias", AliasOf: "public"})
	})
	if purge := adminProviderRequest(f.s, "DELETE", "/api/admin/semantic-cache?model=public-alias", admin, csrf, ""); purge.Code != 200 {
		t.Fatalf("alias purge: %d %s", purge.Code, purge.Body)
	}
	if w := askNoStore(t, b, testToken, "write a python function"); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("purging the alias_of name left the canonical answers: %v", w.Header())
	}
	// With the flag on and no Redis backend installed the route says so.
	f.s.exactCache.Store(newExactResponseCache())
	if got := adminProviderRequest(f.s, "GET", "/api/admin/semantic-cache", admin, "", ""); got.Code != 503 {
		t.Fatalf("missing backend status: %d %s", got.Code, got.Body)
	}
}

// The rules hold on the shared backend: a refused answer and one that
// passed only because the check failed open are never stored.
func TestSharedSemanticCacheNeverStoresRefusedOrFailedOpenAnswers(t *testing.T) {
	lab := newOutputLab(t)
	c := lab.s.config.Load()
	c.Features["semantic_cache"] = true
	c.Models[0].SemanticCache = &config.SemanticCachePolicy{Enabled: true, TTL: "1h"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Guardrails[0].Provider.OnError = "allow"
	kv := newSharedKV()
	useSharedSemantic(t, lab.s, kv, sharedContentKey(0))
	ask := func(question string) *httptest.ResponseRecorder {
		got := lab.send("/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"`+question+`"}]}`)
		if err := lab.s.WaitSemanticCacheWrites(context.Background()); err != nil {
			t.Fatal(err)
		}
		return got
	}
	lab.answer.Store(flaggedWord)
	if got := ask("first question"); got.Code != 200 || !strings.Contains(got.Body.String(), "content_filter") {
		t.Fatalf("refused: %d %s", got.Code, got.Body)
	}
	lab.answer.Store("MODERATION-DOWN")
	if got := ask("second question"); got.Code != 200 || !strings.Contains(got.Body.String(), "MODERATION-DOWN") {
		t.Fatalf("fail open: %d %s", got.Code, got.Body)
	}
	if kv.writes.Load() != 0 {
		t.Fatalf("a refused or unchecked answer reached the shared cache: %d writes", kv.writes.Load())
	}
	lab.answer.Store("a calm answer")
	for _, q := range []string{"first question", "second question"} {
		if got := ask(q); got.Header().Get("X-Gateway-Cache") == "hit" || !strings.Contains(got.Body.String(), "a calm answer") {
			t.Fatalf("%s: %v %s", q, got.Header(), got.Body)
		}
	}
	if got := ask("first question"); got.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("a checked answer was not shared: %v", got.Header())
	}
}

func TestDistributedSemanticCacheConfigValidation(t *testing.T) {
	c := &config.Config{Version: 1, Features: map[string]bool{"distributed_semantic_cache": true}}
	if err := c.ValidateCacheBackend(); err == nil || !strings.Contains(err.Error(), "requires semantic_cache") {
		t.Fatalf("without semantic_cache: %v", err)
	}
	c.Features["semantic_cache"] = true
	if err := c.ValidateCacheBackend(); err == nil || !strings.Contains(err.Error(), "Redis") {
		t.Fatalf("over memory: %v", err)
	}
	t.Setenv("SEMANTIC_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	c.CacheBackend = config.CacheBackendConfig{Backend: "memcached", Namespace: "semantic", KeyEnv: "SEMANTIC_KEY", Addresses: []string{"127.0.0.1:11211"}, AllowInsecure: true}
	if err := c.ValidateCacheBackend(); err == nil || !strings.Contains(err.Error(), "Redis") {
		t.Fatalf("over memcached: %v", err)
	}
	t.Setenv("SEMANTIC_URL", "redis://127.0.0.1:6379/0")
	c.CacheBackend = config.CacheBackendConfig{Backend: "redis", Namespace: "semantic", KeyEnv: "SEMANTIC_KEY", URLEnv: "SEMANTIC_URL", AllowInsecure: true}
	if err := c.ValidateCacheBackend(); err != nil {
		t.Fatalf("over redis: %v", err)
	}
	m := newConfiguredExactResponseCache(c)
	defer m.remote.Close()
	if m.semantic == nil {
		t.Fatal("a Redis backend did not provide the shared chat cache")
	}
	c.CacheBackend = config.CacheBackendConfig{Backend: "memcached", Namespace: "semantic", KeyEnv: "SEMANTIC_KEY", Addresses: []string{"127.0.0.1:11211"}, AllowInsecure: true}
	if m := newConfiguredExactResponseCache(c); m.semantic != nil {
		t.Fatal("Memcached offered a shared chat cache")
	}
}

// Two gateways on a real Redis (GATEWAY_TEST_REDIS_URL), through the
// configured backend exactly as the binary builds it, and a third whose
// Redis is unreachable.
func TestSharedSemanticCacheRealRedisReplicas(t *testing.T) {
	endpoint := testservices.Redis(t)
	t.Setenv("SEMANTIC_CACHE_KEY", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("s", 32))))
	t.Setenv("SEMANTIC_CACHE_URL", endpoint)
	t.Setenv("SEMANTIC_DEAD_URL", "redis://127.0.0.1:1/0")
	namespace := fmt.Sprintf("semantic_http_%d", time.Now().UnixNano())
	f := &semanticFixture{}
	url := f.semanticUpstream(t) + "/v1"
	replica := func(urlEnv string) *Server {
		s := fixture(t, url)
		enableSemanticCache(t, s, semanticPolicy())
		c := s.config.Load()
		c.Features["distributed_semantic_cache"] = true
		c.CacheBackend = config.CacheBackendConfig{Backend: "redis", Namespace: namespace, KeyEnv: "SEMANTIC_CACHE_KEY", URLEnv: urlEnv, Timeout: "250ms", AllowInsecure: true}
		if err := c.ValidateCacheBackend(); err != nil {
			t.Fatal(err)
		}
		m := newConfiguredExactResponseCache(c)
		t.Cleanup(func() { _ = m.remote.Close() })
		s.exactCache.Store(m)
		return s
	}
	a, b := replica("SEMANTIC_CACHE_URL"), replica("SEMANTIC_CACHE_URL")
	for _, s := range []*Server{a, b} {
		if err := s.ValidateCacheBackend(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if w := askShared(t, a, testToken, "write a python function"); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("A: %v %s", w.Header(), w.Body)
	}
	if w := askShared(t, b, testToken, "fix this function"); w.Header().Get("X-Gateway-Cache-Kind") != "semantic" || !strings.Contains(w.Body.String(), "write a python function") {
		t.Fatalf("B: %v %s", w.Header(), w.Body)
	}
	if f.chats.Load() != 1 {
		t.Fatalf("provider chats = %d", f.chats.Load())
	}
	dead := replica("SEMANTIC_DEAD_URL")
	if err := dead.ValidateCacheBackend(context.Background()); err == nil {
		t.Fatal("boot validation accepted an unreachable Redis")
	}
	started := time.Now()
	if w := askShared(t, dead, testToken, "write a python function"); w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("unreachable Redis: %d %v", w.Code, w.Header())
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("unreachable Redis held the request for %v", elapsed)
	}
}

// Breaker properties: one probe per elapsed window, a cancelled request or
// one unreadable bucket never opens it, and background writes do not either.
func TestSharedSemanticCacheBreakerOpensOnlyForBackendFailures(t *testing.T) {
	var o semanticOutageLog
	o.openUntil = time.Now().Add(-time.Millisecond)
	var passed atomic.Int64
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !o.skip() {
				passed.Add(1)
			}
		}()
	}
	wg.Wait()
	if passed.Load() != 1 {
		t.Fatalf("%d requests probed one elapsed window", passed.Load())
	}

	f, b, kv := sharedReplicas(t, semanticPolicy())
	askShared(t, f.s, testToken, "write a python function")
	open := func() bool {
		b.semanticOutage.mu.Lock()
		defer b.semanticOutage.mu.Unlock()
		return !b.semanticOutage.openUntil.IsZero()
	}
	// A client that disconnects during the lookup: no error, no breaker.
	ctx, cancel := context.WithCancel(context.Background())
	kv.onCall = func() { cancel(); kv.down.Store(true) }
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(chatBody(user("write a python function")))).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+testToken)
	b.Handler().ServeHTTP(httptest.NewRecorder(), r)
	kv.onCall = nil
	kv.down.Store(false)
	if open() || strings.Contains(metricsText(b), `result="error"`) {
		t.Fatal("a cancelled request opened the breaker or counted an error")
	}
	// One unreadable bucket list: a miss for that request, counted, but the
	// breaker stays closed for every other bucket.
	kv.unreadable.Store(true)
	if w := askNoStore(t, b, testToken, "fix this function"); w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("unreadable list: %d %v", w.Code, w.Header())
	}
	kv.unreadable.Store(false)
	if open() || !strings.Contains(metricsText(b), `result="error"} 1`) {
		t.Fatal("an unreadable key opened the breaker or was not counted")
	}
	if w := askShared(t, b, testToken, "write a python function"); w.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("other lookups stopped: %v", w.Header())
	}
	// A failed background write is counted and logged, breaker closed.
	sess := &semanticSession{alias: "public", policy: &config.SemanticCachePolicy{Enabled: true, TTL: "1m"}, shared: b.sharedSemantic(), requestID: "write"}
	sess.gen, _ = sess.shared.Begin(context.Background(), "public")
	kv.down.Store(true)
	b.completeSemanticCache(sess, "a", []byte(`{"choices":[{"message":{"content":"x"}}]}`))
	if err := b.WaitSemanticCacheWrites(context.Background()); err != nil {
		t.Fatal(err)
	}
	kv.down.Store(false)
	if open() || !strings.Contains(metricsText(b), `result="error"} 2`) {
		t.Fatal("a background write opened the breaker or was not counted")
	}
}

// Whatever makes the generations fail, the answer is never written to the
// per-process cache or PostgreSQL in place of Redis: the store found in the
// live run (a paused Redis classified as an unreadable reply).
func TestSharedSemanticCacheNeverFallsBackToTheDatabase(t *testing.T) {
	f, b, kv := sharedReplicas(t, semanticPolicy())
	_ = f
	kv.genUnreadable.Store(true)
	if w := askShared(t, b, testToken, "write a python function"); w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	if n := b.semanticMem.counts(time.Now()); len(n) != 0 || kv.writes.Load() != 0 || strings.Contains(metricsText(b), `result="store"`) {
		t.Fatalf("stored elsewhere: memory %v, shared writes %d", n, kv.writes.Load())
	}
	// Flag on with no backend installed: the same.
	kv.genUnreadable.Store(false)
	b.exactCache.Store(newExactResponseCache())
	askShared(t, b, testToken, "will it rain tomorrow")
	if n := b.semanticMem.counts(time.Now()); len(n) != 0 {
		t.Fatalf("stored in the per-process cache: %v", n)
	}
}
