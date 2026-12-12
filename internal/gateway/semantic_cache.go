package gateway

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/cachebackend"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Semantic chat cache. Only the last user message is compared by
// meaning; everything before it, the parameters, the caller's scope and the
// alias configuration are hashed into the bucket and must match exactly, so
// a cached answer never crosses keys, teams or conversations.

const (
	semanticCacheMaxBody = 256 << 10
)

var (
	semanticKeyOnce sync.Once
	semanticKeyVal  []byte
)

// semanticKey keys the bucket HMAC and seals stored answers. Replicas share
// it through the session secret; without one, each process has its own, and
// entries another process wrote simply never match.
func (s *Server) semanticKey() []byte {
	if key := s.base.SessionSigningKey(); len(key) > 0 {
		return derivedSessionKey(key, "gateway-semantic-cache:")
	}
	if s.base.Features["session_key_rotation"] {
		return nil
	}

	semanticKeyOnce.Do(func() {
		semanticKeyVal = make([]byte, 32)
		_, _ = rand.Read(semanticKeyVal)
	})
	return semanticKeyVal
}

// semanticDigestWith is the bucket and question digest under key: the
// session-derived key for PostgreSQL, the cache content key for the shared
// Redis backend.
func semanticDigestWith(key []byte, parts ...[]byte) [32]byte {
	h := hmac.New(sha256.New, key)
	var size [8]byte
	for _, part := range parts {
		binary.BigEndian.PutUint64(size[:], uint64(len(part)))
		h.Write(size[:])
		h.Write(part)
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

func (s *Server) semanticAEAD() cipher.AEAD {
	key := s.semanticKey()
	if len(key) == 0 {
		return nil
	}
	block, _ := aes.NewCipher(key)
	aead, _ := cipher.NewGCM(block)
	return aead
}

// sealedEntry is what the store keeps, sealed with the bucket as associated
// data: a row moved to another bucket does not open.
//
// Origin is what the entry keeps about the provider call that produced the
// answer (cache_hit_savings); an entry stored without one, by an earlier
// release or with the flag off, has none and opens as before.
type sealedEntry struct {
	Body   []byte          `json:"b"`
	Origin json.RawMessage `json:"o,omitempty"`
}

func (s *Server) sealSemantic(bucket [32]byte, body, origin []byte) []byte {
	aead := s.semanticAEAD()
	if aead == nil {
		return nil
	}
	nonce := make([]byte, aead.NonceSize())
	_, _ = rand.Read(nonce)
	plain, _ := json.Marshal(sealedEntry{Body: body, Origin: origin})
	return aead.Seal(nonce, nonce, plain, bucket[:])
}

func (s *Server) openSemantic(bucket [32]byte, sealed []byte) (body, origin []byte, ok bool) {
	aead := s.semanticAEAD()
	if aead == nil || len(sealed) <= aead.NonceSize() {
		return nil, nil, false
	}
	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], bucket[:])
	var e sealedEntry
	if err != nil || json.Unmarshal(plain, &e) != nil {
		return nil, nil, false
	}
	return e.Body, e.Origin, true
}

// storeLessSemanticCache is the chat cache of an in-process server built
// without a store. Only tests provide one (semantic_cache_memory_test.go sets
// newStoreLessSemanticCache); the binary always has PostgreSQL,
// so in production this stays nil and the store is the only backend.
type storeLessSemanticCache interface {
	lookup(bucket, textHash [32]byte, vector []float32, threshold float64, now time.Time) (*semanticMemoryEntry, float64)
	store(e *semanticMemoryEntry)
	purge(model string) int64
	purgeGroup(group [32]byte) int64
	counts(now time.Time) map[string]int64
}

var newStoreLessSemanticCache func() storeLessSemanticCache

// semanticMemoryEntry is one cached answer handed to a store-less cache.
type semanticMemoryEntry struct {
	model string
	// group is the entry's cache group tag, nil outside a group.
	group            *[32]byte
	bucket, textHash [32]byte
	vector           []float32
	body             []byte
	// origin is the record of the call that produced the answer, nil
	// without cache_hit_savings.
	origin   []byte
	provider string
	expires  time.Time
}

// --- request path ---

type semanticSession struct {
	alias            string
	policy           *config.SemanticCachePolicy
	bucket, textHash [32]byte
	vector           []float32
	noStore          bool
	hit              []byte
	// hitOrigin is the hit entry's record of the call that produced it,
	// nil for an entry stored without one.
	hitOrigin   []byte
	hitProvider string
	score       float64
	exact       bool
	// shared is the Redis chat cache and gen the generations this
	// lookup read; the answer is stored under the same ones.
	shared *cachebackend.Semantic
	gen    cachebackend.SemanticGeneration
	// unavailable: the shared backend failed during this request. The
	// request proceeds as a miss, without an embedding or a store.
	unavailable bool
	requestID   string
	// sharedOn records distributed_semantic_cache at lookup time.
	sharedOn bool
	// ttl is the client's lifetime for the stored answer
	// (exact_chat_cache), capped by the alias's; zero: the alias's.
	ttl time.Duration
	// group tags the request's cache group (cache_groups), nil outside
	// one: the answer is stored with it, so a purge by group finds it.
	group *[32]byte
	// savings records cache_hit_savings at lookup time and usage is the
	// request's usage state: with the flag on, the answer is stored once
	// the request's usage is valued, together with that valuation, and a
	// hit records what its entry kept.
	savings bool
	usage   *usageState
}

type semanticControls struct {
	noCache, noStore bool
	ttl              time.Duration
}

// semanticCacheControls reads the client's opt-outs: Cache-Control,
// X-Gateway-Cache: bypass and the body field cache, which is removed
// so it never reaches the provider.
func semanticCacheControls(r *http.Request, body map[string]json.RawMessage) semanticControls {
	var c semanticControls
	for _, field := range r.Header.Values("Cache-Control") {
		for _, d := range strings.Split(field, ",") {
			switch strings.ToLower(strings.TrimSpace(d)) {
			case "no-cache":
				c.noCache = true
			case "no-store":
				c.noStore = true
			}
		}
	}
	if strings.EqualFold(r.Header.Get("X-Gateway-Cache"), "bypass") {
		c.noCache, c.noStore = true, true
	}
	if raw, ok := body["cache"]; ok {
		var opts map[string]any
		if json.Unmarshal(raw, &opts) == nil {
			if v, _ := opts["no-cache"].(bool); v {
				c.noCache = true
			}
			if v, _ := opts["no-store"].(bool); v {
				c.noStore = true
			}
		}
		delete(body, "cache")
		c.ttl = requestedCacheTTL(r, opts)
	} else {
		c.ttl = requestedCacheTTL(r, nil)
	}
	return c
}

// finalUserText returns the text of the last message when it is a user
// message made only of text; anything else (tool results, images) is not
// cacheable.
func finalUserText(messages []json.RawMessage) (string, bool) {
	if len(messages) == 0 {
		return "", false
	}
	var last struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(messages[len(messages)-1], &last) != nil || last.Role != "user" {
		return "", false
	}
	var text string
	if json.Unmarshal(last.Content, &text) == nil {
		return text, strings.TrimSpace(text) != ""
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(last.Content, &parts) != nil || len(parts) == 0 {
		return "", false
	}
	texts := make([]string, 0, len(parts))
	for _, p := range parts {
		if p.Type != "text" {
			return "", false
		}
		texts = append(texts, p.Text)
	}
	text = strings.Join(texts, "\n")
	return text, strings.TrimSpace(text) != ""
}

// semanticBucket hashes everything that must match exactly: the scope, the
// cache group when the request has one, the alias and its configuration,
// the output guardrails that shaped the stored answer, every parameter and
// every message but the last.
func (s *Server) semanticBucket(r *http.Request, k *config.Key, alias string, model *config.Model, body map[string]json.RawMessage, messages []json.RawMessage, digestKey []byte, group *[32]byte) ([32]byte, bool) {
	c := s.current(r)
	u := usageFor(r)
	if u == nil || u.keyID == "" {
		return [32]byte{}, false
	}
	scope := "key:" + u.keyID
	if model.SemanticCache.EffectiveScope() == "team" && k.Team != "" {
		scope = "team:" + k.Team
	}
	params := map[string]json.RawMessage{}
	for name, value := range body {
		switch name {
		case "messages", "stream", "stream_options", "model":
		default:
			params[name] = value
		}
	}
	paramsJSON, _ := json.Marshal(params)
	history, _ := json.Marshal(messages[:len(messages)-1])
	// exact_chat_cache: the key begins with the organization and
	// team, and covers the whole normalized request.
	exact := c.Features["exact_chat_cache"]
	var tenant []string
	if exact {
		tenant = exactCacheScope(c, u, k, model.SemanticCache)
		paramsJSON, history = canonicalCacheJSON(paramsJSON), canonicalCacheJSON(history)
	}
	modelJSON, _ := json.Marshal(model)
	var embedJSON, embedConnections []byte
	if e, _ := c.ResolveModel(model.SemanticCache.EmbeddingModel); e != nil && model.SemanticCache.EmbeddingModel != "" {
		embedJSON, _ = json.Marshal(e)
		embedConnections = targetConnections(c, e)
	}
	guardJSON, _ := json.Marshal(s.outputGuardrails(r, alias))
	// The alias only names its providers; the answer came from their
	// connections, so repointing one (base URL, protocol, API version,
	// headers, auth) must not keep serving what the old endpoint said.
	// A cache group follows the scope, inside it, as two more parts: a
	// request without a group keeps the key it had.
	parts := [][]byte{[]byte("semantic-cache-v2"), []byte(scope)}
	if exact {
		parts = [][]byte{[]byte("chat-cache-v3")}
		for _, t := range tenant {
			parts = append(parts, []byte(t))
		}
	}
	if group != nil {
		parts = append(parts, []byte("cache-group"), group[:])
	}
	parts = append(parts, []byte(alias), modelJSON, targetConnections(c, model), embedJSON, embedConnections, guardJSON, paramsJSON, history)
	if exact {
		parts = append(parts, lastMessageMeta(messages[len(messages)-1], model.SemanticCache.EmbeddingModel == ""))
	}
	if model.HasRequestPolicy() {
		// The stored policy is in modelJSON, but whether it applied depends
		// on the runtime flag: an answer produced under one state must not
		// be served under the other. Aliases without a policy keep
		// their existing keys.
		parts = append(parts, []byte("request_parameter_policy="+strconv.FormatBool(c.Features["request_parameter_policy"])))
	}
	// A forwarded client header can change the answer (a tenant
	// route, a feature opt-in); requests without one keep their keys.
	if forwarded := forwardedCacheKey(r); forwarded != nil {
		parts = append(parts, forwarded)
	}
	return semanticDigestWith(digestKey, parts...), true
}

// targetConnections serializes the non-secret connection of every provider
// a model's targets name, in target order; an unknown provider is recorded
// as such so that adding it later also changes the result.
func targetConnections(c *config.Config, m *config.Model) []byte {
	providers := make(map[string]*config.Provider, len(c.Providers))
	for i := range c.Providers {
		providers[c.Providers[i].ID] = &c.Providers[i]
	}
	connections := make([]*config.Provider, 0, len(m.Targets))
	for _, t := range m.Targets {
		connections = append(connections, providers[t.Provider])
	}
	out, _ := json.Marshal(connections)
	// Only profiled providers add private material identity; legacy namespaces
	// remain byte-for-byte identical. This data is hashed, never projected.
	for _, p := range connections {
		if p != nil && p.Network != nil {
			stamp, err := p.Network.NetworkCaptureIdentity()
			out = append(out, 0)
			if err != nil {
				out = append(out, []byte("unavailable-provider-network")...)
			} else {
				out = append(out, stamp[:]...)
			}
		}
	}
	return out
}

// prepareSemanticCache looks the request up. It returns nil when the cache
// does not apply; a session without hit records what to store on success.
// No failure here fails the request: the call proceeds uncached.
//
// cacheOnly is a cache-only request (cache_only_requests): it is matched
// exactly, never by meaning, because the question's embedding is a provider
// call, and its misses are counted by the caller as only_if_cached_miss
// instead of here.
//
// cacheGroup is the request's cache group (cache_groups), "" for none: the
// lookup and the store then stay in that group.
func (s *Server) prepareSemanticCache(r *http.Request, k *config.Key, alias string, model *config.Model, body map[string]json.RawMessage, messages []json.RawMessage, cacheOnly bool, cacheGroup string) *semanticSession {
	// A shadow copy neither reads nor writes a cache.
	if shadowCall(r) || providerBatchPass(r) {
		return nil
	}
	p := model.SemanticCache
	c := s.current(r)
	declared, _ := c.ResolveModel(model.ID)
	if modelHasProviderNetwork(c, model) || modelHasProviderNetwork(c, declared) || config.ModelHasSystemPrompt(model) || config.ModelHasSystemPrompt(declared) || config.ModelHasTargetWhen(model) || config.ModelHasTargetWhen(declared) {
		return nil
	}
	if p != nil && p.EmbeddingModel != "" {
		if embedding, _ := c.ResolveModel(p.EmbeddingModel); modelHasProviderNetwork(c, embedding) || config.ModelHasTargetWhen(embedding) {
			return nil
		}
	}
	// Pool dispatch can change accounts between preparation and completion.
	// Semantic entries have no captured-attempt identity fence, so pooled
	// answer or embedding connections deliberately bypass this cache.
	if modelHasCredentialPool(c, model) {
		return nil
	}
	if p != nil && p.EmbeddingModel != "" {
		if embedding, _ := c.ResolveModel(p.EmbeddingModel); embedding != nil && modelHasCredentialPool(c, embedding) {
			return nil
		}
	}

	// With distributed_semantic_cache the entries live in the Redis cache
	// backend only; PostgreSQL is neither read nor written.
	sharedOn := c.Features["distributed_semantic_cache"]
	// Without any backend (no store, no test cache) nothing could hit or be
	// stored, so neither embed nor count a miss.
	if p == nil || !c.Features["semantic_cache"] || !sharedOn && s.store == nil && s.semanticMem == nil {
		return nil
	}
	controls := semanticCacheControls(r, body)
	if !p.Enabled {
		return nil
	}
	count := func(result string) {
		if !cacheOnly {
			s.metrics.SemanticCache(alias, result)
		}
	}
	if controls.noCache && controls.noStore {
		count("bypass")
		return nil
	}
	text, ok := finalUserText(messages)
	if !ok {
		count("bypass")
		return nil
	}
	var shared *cachebackend.Semantic
	digestKey := s.semanticKey()
	if !sharedOn && len(digestKey) == 0 {
		return nil
	}
	if sharedOn {
		if shared = s.sharedSemantic(); shared != nil {
			digestKey = shared.DigestKey()
		}
	}
	var group *[32]byte
	if cacheGroup != "" {
		u := usageFor(r)
		if u == nil {
			return nil
		}
		tag := cacheGroupTag(digestKey, u.organization, k.Team, cacheGroup)
		group = &tag
	}
	bucket, ok := s.semanticBucket(r, k, alias, model, body, messages, digestKey, group)
	if !ok {
		return nil
	}
	sess := &semanticSession{alias: alias, policy: p, group: group, bucket: bucket, textHash: semanticDigestWith(digestKey, bucket[:], []byte(text)), noStore: controls.noStore, requestID: requestIDOf(r), sharedOn: sharedOn}
	if c.Features["exact_chat_cache"] {
		sess.ttl = controls.ttl
	}
	if c.Features[cacheHitSavingsFlag] {
		sess.savings, sess.usage = true, usageFor(r)
	}
	// The cache step runs before the provider is called: its own 5 s, or
	// admission_timeout when that is larger. It fails open (a miss), and
	// the shared backend and the question's embedding share its budget, so
	// the cache never holds a request longer than its database step could.
	ctx, cancel := s.admissionStepContext(r.Context(), "semantic_cache", 5*time.Second)
	defer cancel()
	finish := func() *semanticSession {
		if controls.noCache {
			count("bypass")
		} else {
			count("miss")
		}
		return sess
	}
	if sharedOn {
		// One bounded round trip decides whether the backend is usable:
		// when it is not, the request goes on as a miss and spends no
		// embedding on an answer that could not be stored.
		var err error = errSharedSemanticMissing
		if shared != nil && s.semanticOutage.skip() {
			// The breaker is open: no round trip until its window elapses.
			// Counted apart from error, which counts actual failures.
			sess.unavailable = true
			s.metrics.SemanticCache(alias, "skipped")
			return finish()
		}
		if shared != nil {
			// The generation belongs to the declared models[] entry, so a
			// purge of a wildcard alias or of one of its concrete names
			// reaches every answer it served.
			owner, ok := c.DeclaringModelID(alias)
			if !ok {
				owner = alias
			}
			if group != nil {
				sess.gen, err = shared.BeginGroup(ctx, owner, *group)
			} else {
				sess.gen, err = shared.Begin(ctx, owner)
			}
		}
		if err != nil {
			s.sharedSemanticFailed(ctx, sess, err)
			// Without generations nothing can be read or stored, whatever
			// the cause.
			sess.unavailable = true
			return finish()
		}
		s.semanticOutage.ok()
		sess.shared = shared
	}
	if !controls.noCache && s.semanticLookup(ctx, sess, nil) {
		return sess
	}
	if sess.unavailable {
		return finish()
	}
	// Long questions stay exact: a truncated embedding would let two of
	// them match on a shared prefix.
	if !cacheOnly && p.EmbeddingModel != "" && utf8.RuneCountInString(text) <= p.EffectiveMaxInputChars() {
		vectors, err := s.embedAs(withCountedParent(asHelper(ctx, helperCacheEmbedding, requestIDOf(r)), r), k, p.EmbeddingModel, []string{text}, requestIDOf(r)+".cache")
		if err != nil {
			s.metrics.SemanticCache(alias, "error")
			s.log.WarnContext(r.Context(), "semantic_cache_embedding_failed", "request_id", requestIDOf(r), "model", alias, "error", err.Error())
		} else {
			sess.vector = make([]float32, len(vectors[0]))
			for i, v := range vectors[0] {
				sess.vector[i] = float32(v)
			}
			if !controls.noCache && s.semanticLookup(ctx, sess, sess.vector) {
				return sess
			}
		}
	}
	return finish()
}

var errSharedSemanticMissing = errors.New("distributed_semantic_cache is on but this process has no Redis cache backend installed")

// sharedSemantic is the chat cache of the installed cache backend manager,
// nil when that backend cannot hold one or failed to build.
func (s *Server) sharedSemantic() *cachebackend.Semantic {
	if m := s.exactCache.Load(); m != nil {
		return m.semantic
	}
	return nil
}

// sharedSemanticFailed turns a shared backend failure into a miss for this
// request: counted, logged at most every 30 seconds, never returned.
func (s *Server) sharedSemanticFailed(ctx context.Context, sess *semanticSession, err error) {
	// A request the client abandoned says nothing about the backend.
	if errors.Is(ctx.Err(), context.Canceled) {
		sess.unavailable = true
		return
	}
	s.metrics.SemanticCache(sess.alias, "error")
	// One key the cache cannot read (a reply past the frame bounds, a key
	// of another type) is a miss for its bucket; it must not stop the
	// cache for every alias and team of the process.
	if errors.Is(err, cachebackend.ErrSemanticUnreadable) {
		s.semanticOutage.note(ctx, s.log, sess.requestID, sess.alias, err, false)
		return
	}
	sess.unavailable = true
	s.semanticOutage.note(ctx, s.log, sess.requestID, sess.alias, err, true)
}

// semanticOutageWindow spaces the warnings of an unavailable backend: a
// Redis outage under load would otherwise log once per request.
const semanticOutageWindow = 30 * time.Second

// semanticBreakerWindow is how long the shared cache is skipped after a
// backend failure. A black-holed Redis would otherwise cost every chat
// request its operation timeout; one request per window probes again.
const semanticBreakerWindow = 2 * time.Second

// semanticOutageLog is the shared backend's short breaker and its
// aggregated warning.
type semanticOutageLog struct {
	mu         sync.Mutex
	last       time.Time
	suppressed int
	openUntil  time.Time
}

// skip reports whether the breaker is open. Once its window elapses one
// caller passes to probe and the window restarts for the others.
func (o *semanticOutageLog) skip() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := time.Now()
	if o.openUntil.IsZero() {
		return false
	}
	if !now.Before(o.openUntil) {
		o.openUntil = now.Add(semanticBreakerWindow) // this caller probes
		return false
	}
	return true
}

// ok closes the breaker after a successful round trip.
func (o *semanticOutageLog) ok() {
	o.mu.Lock()
	o.openUntil = time.Time{}
	o.mu.Unlock()
}

// note logs a failure, aggregated, and opens the breaker when trip is set:
// lookups trip it, background writes and single unreadable keys do not.
func (o *semanticOutageLog) note(ctx context.Context, log *slog.Logger, requestID, alias string, err error, trip bool) {
	o.mu.Lock()
	now := time.Now()
	if trip {
		o.openUntil = now.Add(semanticBreakerWindow)
	}
	if !o.last.IsZero() && now.Sub(o.last) < semanticOutageWindow {
		o.suppressed++
		o.mu.Unlock()
		return
	}
	suppressed := o.suppressed
	o.last, o.suppressed = now, 0
	o.mu.Unlock()
	// The cause comes from cachebackend, already reduced to a fixed class
	// without endpoint or credential.
	log.WarnContext(ctx, "semantic_cache_backend_unavailable", "request_id", requestID, "model", alias, "backend", "redis", "error", err.Error(), "suppressed_since_last", suppressed)
}

// semanticLookup searches exactly (vector nil) or by meaning.
func (s *Server) semanticLookup(ctx context.Context, sess *semanticSession, vector []float32) bool {
	if sess.sharedOn && sess.shared == nil {
		// The flag selected Redis for this request: the per-process cache
		// and PostgreSQL are never read in its place.
		return false
	}
	if sess.shared != nil {
		var hit cachebackend.SemanticHit
		var found bool
		var err error
		if vector == nil {
			hit, found, err = sess.shared.Exact(ctx, sess.gen, sess.bucket, sess.textHash)
		} else {
			hit, found, err = sess.shared.Nearest(ctx, sess.gen, sess.bucket, vector, sess.policy.Threshold)
		}
		if err != nil {
			s.sharedSemanticFailed(ctx, sess, err)
			return false
		}
		// Authenticated decryption is not trusted either.
		if !found || !validChatCompletion(hit.Body) {
			return false
		}
		sess.hit, sess.hitOrigin, sess.hitProvider, sess.score, sess.exact = hit.Body, hit.Origin, hit.Provider, hit.Score, hit.Exact
		return true
	}
	if s.store == nil {
		if s.semanticMem == nil {
			return false
		}
		e, score := s.semanticMem.lookup(sess.bucket, sess.textHash, vector, sess.policy.Threshold, time.Now())
		if e == nil {
			return false
		}
		sess.hit, sess.hitOrigin, sess.hitProvider, sess.score, sess.exact = e.body, e.origin, e.provider, score, e.textHash == sess.textHash
		return true
	}
	var hit store.SemanticCacheHit
	var found bool
	var err error
	if vector == nil {
		hit, found, err = s.store.LookupSemanticCacheExact(ctx, sess.bucket[:], sess.textHash[:])
	} else {
		hit, found, err = s.store.LookupSemanticCacheNearest(ctx, sess.bucket[:], vector, sess.policy.Threshold)
	}
	if err != nil {
		s.metrics.SemanticCache(sess.alias, "error")
		s.log.WarnContext(ctx, "semantic_cache_lookup_failed", "model", sess.alias, "error", err.Error())
		return false
	}
	if !found {
		return false
	}
	body, origin, ok := s.openSemantic(sess.bucket, hit.Sealed)
	if !ok || !validChatCompletion(body) {
		return false
	}
	sess.hit, sess.hitOrigin, sess.hitProvider, sess.score, sess.exact = body, origin, hit.Provider, hit.Score, hit.Exact
	return true
}

// validChatCompletion is checked before storing and again after reading:
// the cache is treated as untrusted even after authenticated decryption.
func validChatCompletion(body []byte) bool {
	var v struct {
		Error   json.RawMessage   `json:"error"`
		Choices []json.RawMessage `json:"choices"`
	}
	return len(body) <= semanticCacheMaxBody && json.Unmarshal(body, &v) == nil && v.Error == nil && len(v.Choices) > 0
}

// completeSemanticCache stores a successful answer. It runs after the
// response was written, off the request path. With cache_hit_savings the
// answer waits for the request's usage to be valued, so that it is stored
// together with what the call that produced it measured and cost
// (settleCacheSavings); otherwise it is stored at once, as before.
func (s *Server) completeSemanticCache(sess *semanticSession, provider string, body []byte) {
	if sess == nil || sess.hit != nil || sess.noStore || sess.unavailable || !validChatCompletion(body) {
		return
	}
	body = append([]byte(nil), body...)
	if sess.savings && sess.usage != nil {
		sess.usage.savingState().store = func(origin []byte) { s.storeSemanticAnswer(sess, provider, body, origin) }
		return
	}
	s.storeSemanticAnswer(sess, provider, body, nil)
}

// storeSemanticAnswer writes a validated answer to the request's backend,
// with origin, the record of the call that produced it, when there is one.
func (s *Server) storeSemanticAnswer(sess *semanticSession, provider string, body, origin []byte) {
	if sess.sharedOn && sess.shared == nil {
		// The flag selected Redis for this request: an answer is never
		// written to PostgreSQL instead.
		return
	}
	if sess.shared != nil {
		started := s.semanticWrites.goWrite(func() {
			// timeout-policy:outbound the shared semantic cache backend (Redis), written off the request path
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := sess.shared.Store(ctx, sess.gen, cachebackend.SemanticEntry{Bucket: sess.bucket, TextHash: sess.textHash, Vector: sess.vector, Body: body, Provider: provider, Origin: origin, TTL: sess.cacheTTL()})
			switch {
			case errors.Is(err, cachebackend.ErrSemanticBounds):
				// An answer the shared cache does not hold (a vector or
				// provider name past its bounds): not stored, nothing wrong.
				s.metrics.SemanticCache(sess.alias, "dropped")
			case err != nil:
				s.metrics.SemanticCache(sess.alias, "error")
				s.semanticOutage.note(ctx, s.log, sess.requestID, sess.alias, err, false)
			default:
				s.metrics.SemanticCache(sess.alias, "store")
			}
		})
		if !started {
			s.metrics.SemanticCache(sess.alias, "dropped")
		}
		return
	}
	expires := time.Now().Add(sess.cacheTTL())
	if s.store == nil {
		if s.semanticMem != nil {
			s.semanticMem.store(&semanticMemoryEntry{model: sess.alias, group: sess.group, bucket: sess.bucket, textHash: sess.textHash, vector: sess.vector, body: body, origin: origin, provider: provider, expires: expires})
			s.metrics.SemanticCache(sess.alias, "store")
		}
		return
	}
	var group []byte
	if sess.group != nil {
		group = sess.group[:]
	}
	started := s.semanticWrites.goWrite(func() {
		ctx, cancel := s.backgroundStoreContext(context.Background(), 5*time.Second)
		defer cancel()
		err := s.store.StoreSemanticCache(ctx, store.SemanticCacheEntry{Model: sess.alias, Group: group, Bucket: sess.bucket[:], TextHash: sess.textHash[:], Vector: sess.vector, Sealed: s.sealSemantic(sess.bucket, body, origin), Provider: provider, Expires: expires})
		if err != nil {
			s.metrics.SemanticCache(sess.alias, "error")
			s.log.Warn("semantic_cache_store_failed", "model", sess.alias, "error", err.Error())
			return
		}
		s.metrics.SemanticCache(sess.alias, "store")
	})
	if !started {
		// A cache write is an optimisation: under a slow database it is
		// dropped, never queued without bound or charged to the request.
		s.metrics.SemanticCache(sess.alias, "dropped")
	}
}

// semanticCacheMaxWriters bounds the chat cache writes in flight per
// process. Each holds a pool connection for up to five seconds.
const semanticCacheMaxWriters = 16

// semanticWriter runs cache writes off the request path, at most
// semanticCacheMaxWriters at a time. Its zero value is ready to use.
type semanticWriter struct {
	once  sync.Once
	slots chan struct{}
}

func (w *semanticWriter) init() {
	w.once.Do(func() { w.slots = make(chan struct{}, semanticCacheMaxWriters) })
}

// goWrite starts write in its own goroutine when a slot is free and reports
// whether it did; it never blocks.
func (w *semanticWriter) goWrite(write func()) bool {
	w.init()
	select {
	case w.slots <- struct{}{}:
	default:
		return false
	}
	go func() {
		defer corekit.RecoverWorker(nil, "semanticCacheWrite")
		defer func() { <-w.slots }()
		write()
	}()
	return true
}

// wait returns once no write is in flight, or with ctx's error. While it
// waits it holds the free slots, so writes that arrive meanwhile are dropped
// rather than started against a store that is about to close.
func (w *semanticWriter) wait(ctx context.Context) error {
	w.init()
	held := 0
	defer func() {
		for ; held > 0; held-- {
			<-w.slots
		}
	}()
	for held < cap(w.slots) {
		select {
		case w.slots <- struct{}{}:
			held++
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// WaitSemanticCacheWrites lets the chat cache writes already started finish
// before the process closes the database pool.
func (s *Server) WaitSemanticCacheWrites(ctx context.Context) error {
	return s.semanticWrites.wait(ctx)
}

// serveSemanticHit answers from the cache, as JSON or as an SSE stream. The
// id is new on every hit, so two requests never share one.
func (s *Server) serveSemanticHit(w http.ResponseWriter, r *http.Request, sess *semanticSession, stream, includeUsage bool) {
	if r.Context().Err() != nil {
		s.upstreamFailed(w, r, r.Context(), "", context.Cause(r.Context()))
		return
	}
	kind := "semantic"
	if sess.exact {
		kind = "exact"
	}
	s.metrics.SemanticCache(sess.alias, kind+"_hit")
	var answer map[string]json.RawMessage
	_ = json.Unmarshal(sess.hit, &answer)
	idBytes := make([]byte, 12)
	_, _ = rand.Read(idBytes)
	id := "chatcmpl-gwc" + hex.EncodeToString(idBytes)
	created := time.Now().Unix()
	answer["id"], _ = json.Marshal(id)
	answer["created"], _ = json.Marshal(created)
	// The entry is shared by a model and its aliases. A gateway-built
	// answer stored the name its writer sent; this reader gets its own, so
	// an alias-only key never sees the canonical name. A provider's own model
	// name is left as stored.
	var stored string
	if json.Unmarshal(answer["model"], &stored) == nil && servedByName(s.current(r), stored, sess.alias) {
		answer["model"], _ = json.Marshal(clientModel(r, sess.alias))
	}
	h := w.Header()
	h.Set("X-Gateway-Cache", "hit")
	h.Set("X-Gateway-Cache-Kind", kind)
	if !sess.exact {
		h.Set("X-Gateway-Cache-Similarity", strconv.FormatFloat(sess.score, 'f', 4, 64))
	}
	h.Set("X-Gateway-Provider", sess.hitProvider)
	h.Set("Cache-Control", "private, no-store")
	if u := usageFor(r); u != nil {
		u.provider = sess.hitProvider
		u.inputTokens, u.outputTokens = nil, nil
		u.cacheKind = kind
		u.avoidedInput, u.avoidedOutput = usageTokens(sess.hit)
		u.valuation = &valuationAttempt{reason: "cache_hit"}
		if s.current(r).Features["exact_chat_cache"] {
			// No provider was called: a known zero.
			u.valuation.reason = cacheHitZeroCost
		}
		if sess.savings {
			u.noteCacheHit(sess.alias, sess.hitOrigin)
		}
	}
	if s.current(r).Features["exact_chat_cache"] {
		s.log.InfoContext(r.Context(), "chat_cache_hit", "request_id", requestIDOf(r), "model", sess.alias, "kind", kind, "provider", sess.hitProvider, "stream", stream)
	}
	if !stream {
		h.Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		out, _ := json.Marshal(answer)
		_, _ = w.Write(out)
		return
	}
	h.Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	stall := newWriteStall(w, r.Context())
	// A lowering header also bounds a legacy cached stream. Apply only its
	// existing operation deadline; no provider idle/first-byte clock is involved.
	if stall.d == 0 {
		if deadline, ok := r.Context().Deadline(); ok {
			stall.d = max(time.Until(deadline), time.Nanosecond)
		}
	}
	send := func(frame []byte) {
		if _, err := stall.write(w, frame); err != nil {
			noteTimeout(r.Context(), err)
			s.logStreamCopy(r, sess.hitProvider, streamCopy{writeErr: err})
			panic(http.ErrAbortHandler)
		}
	}
	for _, chunk := range cachedChunks(answer, id, created, includeUsage) {
		frame := make([]byte, len(chunk)+8)
		copy(frame, "data: ")
		copy(frame[6:], chunk)
		copy(frame[len(frame)-2:], "\n\n")
		send(frame)
	}
	send([]byte("data: [DONE]\n\n"))

}

// cachedChunks replays a stored completion as chat.completion.chunk events:
// per choice, one delta with the whole message and one with finish_reason.
func cachedChunks(answer map[string]json.RawMessage, id string, created int64, includeUsage bool) [][]byte {
	var choices []struct {
		Index        int                        `json:"index"`
		Message      map[string]json.RawMessage `json:"message"`
		FinishReason json.RawMessage            `json:"finish_reason"`
	}
	_ = json.Unmarshal(answer["choices"], &choices)
	base := func(choices any) []byte {
		chunk := map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": answer["model"], "choices": choices}
		out, _ := json.Marshal(chunk)
		return out
	}
	var out [][]byte
	for _, c := range choices {
		delta := map[string]json.RawMessage{}
		for k, v := range c.Message {
			delta[k] = v
		}
		// Stream deltas index each tool call.
		if raw, ok := delta["tool_calls"]; ok {
			var calls []map[string]json.RawMessage
			if json.Unmarshal(raw, &calls) == nil {
				for i := range calls {
					calls[i]["index"], _ = json.Marshal(i)
				}
				delta["tool_calls"], _ = json.Marshal(calls)
			}
		}
		out = append(out, base([]map[string]any{{"index": c.Index, "delta": delta, "finish_reason": nil}}))
		out = append(out, base([]map[string]any{{"index": c.Index, "delta": map[string]any{}, "finish_reason": c.FinishReason}}))
	}
	if includeUsage && answer["usage"] != nil {
		chunk := map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": answer["model"], "choices": []any{}, "usage": answer["usage"]}
		b, _ := json.Marshal(chunk)
		out = append(out, b)
	}
	return out
}

// semanticBuffer keeps a copy of the answer up to the storable size; past
// it, the answer is simply not stored.
type semanticBuffer struct {
	buf      []byte
	overflow bool
}

func (b *semanticBuffer) Write(p []byte) (int, error) {
	if !b.overflow {
		if len(b.buf)+len(p) > semanticCacheMaxBody {
			b.buf, b.overflow = nil, true
		} else {
			b.buf = append(b.buf, p...)
		}
	}
	return len(p), nil
}

func (b *semanticBuffer) Bytes() []byte { return b.buf }
