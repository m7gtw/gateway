package gateway

import (
	"container/list"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/cachebackend"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

const exactCacheMaxBody = 64 << 10
const exactCacheEntryOverhead = 512 // key, list/map pointers and bounded string metadata; not a heap guarantee.

type exactCacheCounters struct {
	Hits      uint64 `json:"hits"`
	Misses    uint64 `json:"misses"`
	Stores    uint64 `json:"stores"`
	Evictions uint64 `json:"evictions"`
	Expired   uint64 `json:"expired"`
	Purges    uint64 `json:"purges"`
	Resets    uint64 `json:"resets"`
}

type exactCacheEntry struct {
	key                   [32]byte
	body                  []byte
	contentType, provider string
	expires               time.Time
	cost                  int
}

type exactResponseCache struct {
	remote *cachebackend.Backend
	// semantic is the shared chat cache on the same connection: nil
	// for memory and Memcached. It is swapped with the manager, so a
	// console change of backend moves the chat cache too.
	semantic    *cachebackend.Semantic
	initErr     error
	fingerprint string
	limits      config.CacheBackendConfig
	mu          sync.Mutex
	secret      [32]byte
	entries     map[[32]byte]*list.Element
	lru         *list.List
	bytes       int
	snapshot    *config.Config
	identity    [32]byte
	epoch       uint64
	counters    exactCacheCounters
	now         func() time.Time
	configMemo  atomic.Pointer[configDigest]
}

func newExactResponseCache() *exactResponseCache {
	m := &exactResponseCache{entries: map[[32]byte]*list.Element{}, lru: list.New(), now: time.Now}
	if _, err := rand.Read(m.secret[:]); err != nil {
		panic("cannot initialize exact cache identity")
	}
	return m
}

// newConfiguredExactResponseCache constructs clients without network calls.
func newConfiguredExactResponseCache(c *config.Config) *exactResponseCache {
	m := newExactResponseCache()
	m.limits = c.CacheBackend
	m.fingerprint = cacheFingerprint(c.CacheBackend)
	if c.CacheBackend.Kind() != "memory" {
		m.remote, m.initErr = cachebackend.New(c.CacheBackend)
		if m.remote != nil {
			m.secret = m.remote.Secret()
			m.semantic = m.remote.Semantic()
		}
	}
	return m
}

// ValidateCacheBackend proves configured connectivity at boot; errors omit endpoints and secrets.
func (s *Server) ValidateCacheBackend(ctx context.Context) error {
	m := s.exactCache.Load()
	if m == nil {
		return nil
	}
	// The causes come from cachebackend, which reduces them to a fixed
	// class (timeout, connection refused, TLS...) without endpoint or secret.
	if m.initErr != nil {
		return fmt.Errorf("exact cache backend configuration invalid: %w", m.initErr)
	}
	c := s.config.Load()
	if m.remote != nil && c.Features["distributed_exact_cache"] {
		if err := s.cacheBackendCall("validate", func() error { return m.remote.Validate(ctx, m.snapshotIdentity(c)) }); err != nil {
			return fmt.Errorf("exact cache backend connectivity/read/write/CAS check failed: %w", err)
		}
	}
	if c.Features["semantic_cache"] && c.Features["distributed_semantic_cache"] {
		if m.semantic == nil {
			return errors.New("semantic cache backend unavailable: distributed_semantic_cache requires a Redis cache backend")
		}
		if err := m.semantic.Validate(ctx); err != nil {
			return fmt.Errorf("semantic cache backend connectivity/read/write/CAS check failed: %w", err)
		}
	}
	return nil
}

func (m *exactResponseCache) digest(parts ...[]byte) [32]byte {
	h := hmac.New(sha256.New, m.secret[:])
	var size [8]byte
	for _, part := range parts {
		binary.BigEndian.PutUint64(size[:], uint64(len(part)))
		_, _ = h.Write(size[:])
		_, _ = h.Write(part)
	}
	var result [32]byte
	copy(result[:], h.Sum(nil))
	return result
}

// configDigest is the hash of one configuration snapshot's JSON.
type configDigest struct {
	config *config.Config
	sum    [32]byte
}

// configSum hashes the whole configuration once per snapshot. Snapshots are
// immutable and replaced by pointer, so the pointer identifies the version;
// marshalling the full configuration on every cacheable request (twice per
// miss) was the dominant cost of a lookup.
func (m *exactResponseCache) configSum(c *config.Config) [32]byte {
	if d := m.configMemo.Load(); d != nil && d.config == c.Snapshot() {
		return d.sum
	}
	// A request configuration with organization aliases hashes as its
	// published snapshot: every cache key also covers the key and the
	// canonical model.
	data, _ := json.Marshal(c.Snapshot())
	d := &configDigest{config: c.Snapshot(), sum: sha256.Sum256(data)}
	m.configMemo.Store(d)
	return d.sum
}

// Includes effective credentials without retaining or exposing any plaintext.
// Credentials are read on every call: an environment or file secret can
// rotate while the configuration snapshot stays the same.
func (m *exactResponseCache) snapshotIdentity(c *config.Config) [32]byte {
	sum := m.configSum(c)
	parts := [][]byte{sum[:]}
	for _, p := range c.Providers {
		parts = append(parts, []byte(p.ID), providerCredentialIdentity(&p))
	}
	return m.digest(parts...)
}

func (m *exactResponseCache) clearLocked() {
	m.entries = map[[32]byte]*list.Element{}
	m.lru.Init()
	m.bytes = 0
	m.epoch++
}

func (m *exactResponseCache) reconcileLocked(c *config.Config, identity [32]byte) {
	if m.snapshot != c.Snapshot() || m.identity != identity || !c.Features["exact_cache"] && len(m.entries) > 0 {
		m.clearLocked()
		m.snapshot, m.identity = c.Snapshot(), identity
		m.counters.Resets++
	}
	m.expireLocked()
}

func (m *exactResponseCache) removeLocked(element *list.Element) {
	entry := element.Value.(*exactCacheEntry)
	delete(m.entries, entry.key)
	m.bytes -= entry.cost
	m.lru.Remove(element)
}
func (m *exactResponseCache) expireLocked() {
	now := m.now()
	for element := m.lru.Back(); element != nil; {
		previous := element.Prev()
		if !now.Before(element.Value.(*exactCacheEntry).expires) {
			m.removeLocked(element)
			m.counters.Expired++
		}
		element = previous
	}
}

type exactCacheSession struct {
	server      *Server
	manager     *exactResponseCache
	request     *http.Request
	snapshot    *config.Config
	identity    [32]byte
	key         [32]byte
	epoch       uint64
	ttl         time.Duration
	provider    string
	capability  string
	hit         *exactCacheEntry
	reader      *exactCacheReader
	remoteToken cachebackend.Token
}

// The fixed reasons of gateway_exact_cache_lookups_total (bypass) and
// gateway_exact_cache_stores_total (skipped, failed), documented in
// the metrics reference. A hit, a miss and a stored answer carry "none".
const (
	cacheReasonNone                = "none"
	cacheReasonFeatureDisabled     = "feature_disabled"
	cacheReasonDistributedDisabled = "distributed_disabled"
	cacheReasonBackendUnavailable  = "backend_unavailable"
	cacheReasonProviderNetwork     = "provider_network"
	cacheReasonAliasDisabled       = "alias_disabled"
	cacheReasonNotRequested        = "not_requested"
	cacheReasonClientDirective     = "client_directive"
	cacheReasonUncacheableRequest  = "uncacheable_request"
	cacheReasonNoKey               = "no_key"
	cacheReasonConfigChanged       = "config_changed"
	cacheReasonCanceled            = "canceled"
	cacheReasonBackendError        = "backend_error"
	cacheReasonInvalidEntry        = "invalid_entry"
	cacheReasonResponseStatus      = "response_status"
	cacheReasonResponseVary        = "response_vary"
	cacheReasonResponseHeaders     = "response_headers"
	cacheReasonContentType         = "content_type"
	cacheReasonTooLarge            = "too_large"
	cacheReasonIncomplete          = "incomplete"
	cacheReasonInvalidBody         = "invalid_body"
)

// Caller must already have validated identity, policy, RPM, model and capability.
//
// Every embeddings and moderations lookup is counted by result and reason:
// on GKE a cache that never stored anything answered miss after
// miss with no series to show it.
func (s *Server) prepareExactCache(r *http.Request, model *config.Model, capability string, payload []byte) (*exactCacheSession, bool) {
	// A shadow copy neither reads nor writes a cache: its answer
	// must never reach a caller.
	if shadowCall(r) || providerBatchPass(r) {
		return nil, false
	}
	// An answer produced with one person's plan credential is never
	// stored or served from a cache, whatever the cache settings.
	if u := usageFor(r); u != nil && u.subscription != "" || s.current(r).SubscriptionModel(model) {
		return nil, false
	}
	session, hit, reason := s.lookupExactCache(r, model, capability, payload)
	if capability == "embeddings" || capability == "moderations" {
		switch {
		case hit:
			s.metrics.ExactCacheLookup("hit", cacheReasonNone)
		case session != nil:
			s.metrics.ExactCacheLookup("miss", cacheReasonNone)
		default:
			s.metrics.ExactCacheLookup("bypass", reason)
		}
	}
	return session, hit
}

// cacheBackendCall times one call to the shared cache backend for
// gateway_cache_backend_operation_duration_seconds.
func (s *Server) cacheBackendCall(operation string, call func() error) error {
	started := time.Now()
	err := call()
	s.metrics.CacheBackendOperation(operation, time.Since(started), err != nil)
	return err
}

// exactCacheBackendInUse is gateway_exact_cache_backend's value: the cache
// that serves the current configuration, or "" when none does.
func (s *Server) exactCacheBackendInUse() string {
	m, c := s.exactCache.Load(), s.config.Load()
	if m == nil || c == nil || !c.Features["exact_cache"] || m.initErr != nil {
		return ""
	}
	if m.remote != nil {
		if c.Features["distributed_exact_cache"] {
			return "distributed"
		}
		return ""
	}
	return "memory"
}

func (s *Server) lookupExactCache(r *http.Request, model *config.Model, capability string, payload []byte) (*exactCacheSession, bool, string) {
	m, c := s.exactCache.Load(), s.current(r)
	if !modelProviderNetworkReady(c, model) {
		return nil, false, cacheReasonProviderNetwork
	}
	if m == nil {
		return nil, false, cacheReasonBackendUnavailable
	}
	if !c.Features["exact_cache"] {
		m.mu.Lock()
		if s.config.Load() == c.Snapshot() && (m.snapshot != c.Snapshot() || len(m.entries) > 0) {
			m.clearLocked()
			m.snapshot, m.identity = c.Snapshot(), [32]byte{}
			m.counters.Resets++
		}
		m.mu.Unlock()
		return nil, false, cacheReasonFeatureDisabled
	}
	if m.remote != nil {
		// A shared backend with distributed_exact_cache off bypasses every
		// lookup; the reason is what tells an operator so.
		if !c.Features["distributed_exact_cache"] {
			return nil, false, cacheReasonDistributedDisabled
		}
		return s.prepareRemoteExactCache(r, model, capability, payload)
	}
	if m.initErr != nil {
		return nil, false, cacheReasonBackendUnavailable
	}
	// Bypassed operations never hash their bodies or the complete configuration.
	if model.Cache == nil || (capability != "embeddings" && capability != "moderations") {
		return nil, false, cacheReasonAliasDisabled
	}
	identity := m.snapshotIdentity(c)
	m.mu.Lock()
	defer m.mu.Unlock()
	// A request admitted on an older snapshot cannot restore a previous cache.
	if s.config.Load() != c.Snapshot() {
		return nil, false, cacheReasonConfigChanged
	}
	m.reconcileLocked(c, identity)
	if reason := cacheBypassReason(r, model, capability, payload); reason != "" {
		return nil, false, reason
	}
	target := model.Targets[0]
	var encoded [8]byte
	binary.BigEndian.PutUint64(encoded[:], m.epoch)
	key := m.requestDigest(r, c, model, capability, payload, identity[:], encoded[:])
	session := &exactCacheSession{server: s, manager: m, request: r, snapshot: c.Snapshot(), identity: identity, key: key, epoch: m.epoch, ttl: model.Cache.Duration(), provider: target.Provider, capability: capability}
	if element := m.entries[key]; element != nil {
		m.lru.MoveToFront(element)
		entry := element.Value.(*exactCacheEntry)
		// A copy prevents concurrent eviction/purge from invalidating active readers.
		copyEntry := *entry
		copyEntry.body = append([]byte(nil), entry.body...)
		session.hit = &copyEntry
		m.counters.Hits++
		return session, true, ""
	}
	m.counters.Misses++
	return session, false, ""
}

func (m *exactResponseCache) requestDigest(r *http.Request, c *config.Config, model *config.Model, capability string, payload []byte, prefix ...[]byte) [32]byte {
	u := usageFor(r)
	var keyParts [14][]byte
	parts := append(keyParts[:0], prefix...)
	parts = append(parts, []byte(u.organization), []byte(u.team), []byte(u.projectID), []byte(u.keyID),
		[]byte(r.Header.Get("Authorization")), []byte(model.ID), []byte(capability), []byte(r.URL.RawQuery), payload)
	if eligible := eligibleTargetCacheIdentity(c, model); eligible != nil {
		parts = append(parts, eligible)
	}
	if forwarded := forwardedCacheKey(r); forwarded != nil {
		parts = append(parts, forwarded)
	}
	return m.digest(parts...)
}

func (session *exactCacheSession) responseHeaders(w http.ResponseWriter) {
	if session == nil {
		return
	}
	state := "miss"
	if session.hit != nil {
		state = "hit"
	}
	w.Header().Set("X-Gateway-Cache", state)
	w.Header().Set("Cache-Control", "private, no-store")
}
func (s *Server) serveExactCacheHit(w http.ResponseWriter, r *http.Request, session *exactCacheSession) {
	if session == nil || session.hit == nil {
		return
	}
	session.responseHeaders(w)
	w.Header().Set("Content-Type", session.hit.contentType)
	w.Header().Set("X-Gateway-Provider", session.hit.provider)
	if u := usageFor(r); u != nil {
		u.provider = session.hit.provider
		u.inputTokens, u.outputTokens, u.cachedInput = nil, nil, nil
		u.cacheKind = "exact"
		u.avoidedInput, u.avoidedOutput = usageTokens(session.hit.body)
		u.valuation = &valuationAttempt{reason: cacheHitZeroCost}
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(session.hit.body)
}

// No upstream headers except Content-Type are retained in the entry.
//
// Set-Cookie alone does not refuse storage (every OpenAI answer
// sets a cookie): the gateway never sends a provider a client's cookie or one
// the provider set (no cookie jar, Cookie is neither forwardable nor a
// configurable fixed header; a connection whose own auth header is Cookie
// sends its constant credential, which is part of the cache identity), so the
// answer cannot depend on one. The cache routes do not relay the cookie to
// the client, and it is never stored or replayed. Every other refusal stands.
func (session *exactCacheSession) wrapResponse(response *http.Response) {
	if session == nil || session.hit != nil {
		return
	}
	if reason := session.storeRefusal(response); reason != "" {
		session.skipped(reason)
		return
	}
	h := response.Header
	reader := &exactCacheReader{ReadCloser: response.Body, response: response, contentType: h.Get("Content-Type"), expected: response.ContentLength, maxBody: session.manager.limits.BodyLimit()}
	session.reader = reader
	response.Body = reader
}

// varyKeyed reports whether every request header a response's Vary names is
// already part of the cache key. OpenAI answers every embeddings call
// with Vary: Origin, and refusing any Vary meant no OpenAI answer was ever
// stored: every lookup was a miss. What a provider's answer can vary on is
// the request the gateway sent it, and the only client values that request
// carries are the body, the query and the forwarded client headers, all in
// the key; everything else it sends is the configuration and credential the
// cache identity covers. So a Vary naming a header the upstream request did
// not carry (Origin: the gateway never sends one unless an operator forwards
// it) or a forwarded client header is safe to store. Refused: Vary: *, a
// header the gateway itself set on the upstream request (its value is not in
// the key), and any Vary when the upstream request is unknown.
func varyKeyed(response *http.Response, client *http.Request) bool {
	values := response.Header.Values("Vary")
	if len(values) == 0 {
		return true
	}
	if response.Request == nil {
		return false
	}
	forwarded, _ := client.Context().Value(clientHeadersKey{}).(http.Header)
	for _, value := range values {
		for _, name := range strings.Split(value, ",") {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			if name == "*" {
				return false
			}
			key := http.CanonicalHeaderKey(name)
			if len(response.Request.Header.Values(key)) == 0 {
				continue
			}
			if len(forwarded.Values(key)) == 0 {
				return false
			}
		}
	}
	return true
}

// storeRefusal is the fixed reason an answer is not kept, or "".
func (session *exactCacheSession) storeRefusal(response *http.Response) string {
	if response == nil || response.Body == nil || response.StatusCode != http.StatusOK {
		return cacheReasonResponseStatus
	}
	if response.ContentLength > int64(session.manager.limits.BodyLimit()) {
		return cacheReasonTooLarge
	}
	h := response.Header
	if !varyKeyed(response, session.request) {
		return cacheReasonResponseVary
	}
	if h.Get("Cache-Control") != "" || h.Get("Pragma") != "" || h.Get("Cookie") != "" || h.Get("Authorization") != "" || h.Get("Proxy-Authorization") != "" || h.Get("Content-Encoding") != "" || h.Get("Content-Range") != "" || h.Get("Trailer") != "" || len(response.Trailer) > 0 {
		return cacheReasonResponseHeaders
	}
	contentType := strings.ToLower(strings.TrimSpace(strings.Split(h.Get("Content-Type"), ";")[0]))
	if contentType != "application/json" || len(h.Get("Content-Type")) > 128 {
		return cacheReasonContentType
	}
	for _, name := range []string{"Set-Cookie2", "WWW-Authenticate", "Proxy-Authenticate", "Authentication-Info", "Proxy-Authentication-Info"} {
		if h.Get(name) != "" {
			return cacheReasonResponseHeaders
		}
	}
	return ""
}

func (session *exactCacheSession) skipped(reason string) {
	session.server.metrics.ExactCacheStore("skipped", reason)
}

type exactCacheReader struct {
	io.ReadCloser
	response     *http.Response
	body         []byte
	contentType  string
	expected     int64
	read         int64
	maxBody      int
	eof, invalid bool
}

func (r *exactCacheReader) limit() int {
	if r.maxBody == 0 {
		return exactCacheMaxBody
	}
	return r.maxBody
}

func (r *exactCacheReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	r.read += int64(n)
	if !r.invalid {
		if len(r.body)+n > r.limit() {
			r.body = nil
			r.invalid = true
		} else {
			r.body = append(r.body, p[:n]...)
		}
	}
	if err == io.EOF {
		r.eof = true
	} else if err != nil {
		r.body = nil
		r.invalid = true
	}
	return n, err
}

// Called only after io.Copy returns; failed writes and incomplete/cancelled reads
// never populate the cache. It does not own admission or upstream-body Close.
func (session *exactCacheSession) complete(copyErr error) {
	if session == nil || session.reader == nil {
		return
	}
	reader := session.reader
	session.reader = nil
	if reader.invalid && copyErr == nil && reader.eof && reader.read > int64(reader.limit()) {
		session.skipped(cacheReasonTooLarge)
		return
	}
	if copyErr != nil || reader.invalid || !reader.eof || session.request.Context().Err() != nil || len(reader.response.Trailer) > 0 || reader.expected > 0 && reader.expected != reader.read {
		session.skipped(cacheReasonIncomplete)
		return
	}
	if !validExactCacheBody(session.capability, reader.body) {
		session.skipped(cacheReasonInvalidBody)
		return
	}
	if session.manager.remote != nil {
		session.completeRemote(reader)
		return
	}
	m := session.manager
	identity := m.snapshotIdentity(session.snapshot)
	m.mu.Lock()
	defer m.mu.Unlock()
	if session.server.config.Load() != session.snapshot || m.snapshot != session.snapshot || m.epoch != session.epoch || m.identity != session.identity || identity != session.identity || !session.snapshot.Features["exact_cache"] {
		session.skipped(cacheReasonConfigChanged)
		return
	}
	m.expireLocked()
	cost := len(reader.body) + len(reader.contentType) + len(session.provider) + exactCacheEntryOverhead
	if cost > m.limits.ByteLimit() {
		session.skipped(cacheReasonTooLarge)
		return
	}
	if old := m.entries[session.key]; old != nil {
		m.removeLocked(old)
	}
	for len(m.entries) >= m.limits.EntryLimit() || m.bytes+cost > m.limits.ByteLimit() {
		m.removeLocked(m.lru.Back())
		m.counters.Evictions++
	}
	entry := &exactCacheEntry{key: session.key, body: append([]byte(nil), reader.body...), contentType: reader.contentType, provider: session.provider, expires: m.now().Add(session.ttl), cost: cost}
	m.entries[session.key] = m.lru.PushFront(entry)
	m.bytes += cost
	m.counters.Stores++
	session.server.metrics.ExactCacheStore("stored", cacheReasonNone)
}

// Shape validation decides storage only. Provider status and bytes remain untouched.
func validExactCacheBody(capability string, body []byte) bool {
	var envelope map[string]json.RawMessage
	if json.Unmarshal(body, &envelope) != nil || envelope == nil {
		return false
	}
	if _, exists := envelope["error"]; exists {
		return false
	}
	if _, exists := envelope["errors"]; exists {
		return false
	}
	field := ""
	switch capability {
	case "embeddings":
		field = "data"
	case "moderations":
		field = "results"
	default:
		return false
	}
	var items []json.RawMessage
	return json.Unmarshal(envelope[field], &items) == nil && items != nil
}

// cacheCandidate is shared by entitlement admission and cache lookup.
func cacheCandidate(r *http.Request, model *config.Model, capability string, payload []byte) bool {
	return cacheBypassReason(r, model, capability, payload) == ""
}

// cacheBypassReason is the fixed reason a request is not a cache candidate,
// or "" when it is one.
func cacheBypassReason(r *http.Request, model *config.Model, capability string, payload []byte) string {
	if model.Cache == nil || !model.Cache.Enabled || (capability != "embeddings" && capability != "moderations") {
		return cacheReasonAliasDisabled
	}
	if len(r.Header.Values("X-Gateway-Cache")) != 1 || r.Header.Get("X-Gateway-Cache") != "allow" {
		return cacheReasonNotRequested
	}
	if r.Header.Get("Cache-Control") != "" || r.Header.Get("Pragma") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Range") != "" {
		return cacheReasonClientDirective
	}
	if r.Context().Err() != nil {
		return cacheReasonCanceled
	}
	if len(model.Targets) != 1 {
		return cacheReasonUncacheableRequest
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(payload, &body) != nil || body == nil || body["stream"] != nil {
		return cacheReasonUncacheableRequest
	}
	if capability == "moderations" && !moderationInputCacheable(body["input"]) {
		return cacheReasonUncacheableRequest
	}
	if u := usageFor(r); u == nil || u.keyID == "" {
		return cacheReasonNoKey
	}
	return ""
}

// moderationInputCacheable reports whether the request bytes hold everything
// a moderation verdict depends on: text, and images only as data URLs.
// A remote image URL names content the provider downloads at call time, so
// the same bytes can later point at a different image, and a stored verdict
// would approve an image that was never checked. Shapes this does not know
// are not cached either. The input is forwarded as sent, so a repeated or
// case-varied member name ({"url": "https://...", "URL": "data:..."}) could
// make this check read a value the provider never reads: such input is not
// cached, and the image URL must be under the exact key "url".
func moderationInputCacheable(raw json.RawMessage) bool {
	if repeatsMember(raw) {
		return false
	}
	var text *string
	if json.Unmarshal(raw, &text) == nil && text != nil {
		return true
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil || len(items) == 0 {
		return false
	}
	for _, item := range items {
		if json.Unmarshal(item, &text) == nil && text != nil {
			continue
		}
		var part map[string]json.RawMessage
		var kind string
		if json.Unmarshal(item, &part) != nil || part == nil || json.Unmarshal(part["type"], &kind) != nil {
			return false
		}
		if kind != "text" && kind != "image_url" {
			return false
		}
		if raw, present := part["image_url"]; present || kind == "image_url" {
			var image map[string]json.RawMessage
			var url string
			if json.Unmarshal(raw, &image) != nil || json.Unmarshal(image["url"], &url) != nil || len(url) < 5 || !strings.EqualFold(url[:5], "data:") {
				return false
			}
		}
	}
	return true
}
