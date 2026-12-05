package gateway

import (
	"encoding/binary"
	"net/http"

	"github.com/m7gtw/gateway/internal/cachebackend"
	"github.com/m7gtw/gateway/internal/config"
)

func (s *Server) prepareRemoteExactCache(r *http.Request, model *config.Model, capability string, payload []byte) (*exactCacheSession, bool, string) {
	m, c := s.exactCache.Load(), s.current(r)
	if providerBatchPass(r) {
		// A provider batch line is answered by the provider batch.
		return nil, false, "provider_batch"
	}
	if reason := cacheBypassReason(r, model, capability, payload); reason != "" {
		return nil, false, reason
	}
	if s.config.Load() != c.Snapshot() {
		return nil, false, cacheReasonConfigChanged
	}
	identity := m.snapshotIdentity(c)
	m.mu.Lock()
	changed := m.snapshot != nil && (m.snapshot != c.Snapshot() || m.identity != identity)
	if m.snapshot != c.Snapshot() || m.identity != identity {
		m.snapshot, m.identity = c.Snapshot(), identity
		m.epoch++
		m.counters.Resets++
	}
	epoch := m.epoch
	m.mu.Unlock()
	// Never hold the process mutex across bounded network I/O.
	if changed {
		if err := s.cacheBackendCall("purge", func() error { return m.remote.Purge(r.Context(), identity) }); err != nil {
			return nil, false, cacheReasonBackendError
		}
	}
	var token cachebackend.Token
	err := s.cacheBackendCall("generation", func() (err error) { token, err = m.remote.Capture(r.Context(), identity); return err })
	if reason := remoteLookupReason(r, err, s.config.Load() != c.Snapshot()); reason != "" {
		return nil, false, reason
	}
	u := usageFor(r)
	// Shared generation is part of the digest, as is every original identity
	// field. Version 2 adds the forwarded client headers below, so a
	// replica of each version never reads the other's entries during a
	// rolling upgrade; the price is one cold shared cache.
	var version [8]byte
	binary.BigEndian.PutUint64(version[:], 2)
	parts := [][]byte{identity[:], []byte(token), version[:], []byte(u.keyID), []byte(u.team), []byte(r.Header.Get("Authorization")), []byte(model.ID), []byte(capability), []byte(r.URL.RawQuery), payload}
	if eligible := eligibleTargetCacheIdentity(c, model); eligible != nil {
		parts = append(parts, eligible)
	}
	// As in the process cache: a forwarded client header can change
	// the answer, so it is part of the shared key too (it was missing
	// here, and Vary storage relies on it). Requests without one keep their keys.
	if forwarded := forwardedCacheKey(r); forwarded != nil {
		parts = append(parts, forwarded)
	}
	key := m.digest(parts...)
	session := &exactCacheSession{server: s, manager: m, request: r, snapshot: c.Snapshot(), identity: identity, key: key, epoch: epoch, ttl: model.Cache.Duration(), provider: model.Targets[0].Provider, capability: capability, remoteToken: token}
	var value cachebackend.Value
	var hit bool
	err = s.cacheBackendCall("get", func() (err error) { value, hit, err = m.remote.Get(r.Context(), token, key); return err })
	if reason := remoteLookupReason(r, err, s.config.Load() != c.Snapshot()); reason != "" {
		return nil, false, reason
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.snapshot != c.Snapshot() || m.epoch != epoch || m.identity != identity {
		return nil, false, cacheReasonConfigChanged
	}
	if hit {
		// Treat the cache as untrusted even after authenticated decryption.
		if value.Provider != session.provider || !validExactCacheBody(capability, value.Body) {
			return nil, false, cacheReasonInvalidEntry
		}
		session.hit = &exactCacheEntry{body: value.Body, contentType: value.ContentType, provider: value.Provider, expires: value.Expires}
		m.counters.Hits++
		return session, true, ""
	}
	m.counters.Misses++
	return session, false, ""
}

// remoteLookupReason orders the failures of a shared-backend call: the
// backend's error, then the client leaving, then a configuration published
// meanwhile.
func remoteLookupReason(r *http.Request, err error, changed bool) string {
	switch {
	case err != nil && r.Context().Err() == nil:
		return cacheReasonBackendError
	case r.Context().Err() != nil:
		return cacheReasonCanceled
	case changed:
		return cacheReasonConfigChanged
	}
	return ""
}

func (session *exactCacheSession) completeRemote(reader *exactCacheReader) {
	m := session.manager
	if session.request.Context().Err() != nil {
		session.skipped(cacheReasonIncomplete)
		return
	}
	if session.server.config.Load() != session.snapshot || m.snapshotIdentity(session.snapshot) != session.identity {
		session.skipped(cacheReasonConfigChanged)
		return
	}
	m.mu.Lock()
	valid := m.snapshot == session.snapshot && m.identity == session.identity && m.epoch == session.epoch && session.snapshot.Features["exact_cache"] && session.snapshot.Features["distributed_exact_cache"]
	m.mu.Unlock()
	if !valid {
		session.skipped(cacheReasonConfigChanged)
		return
	}
	value := cachebackend.Value{Body: reader.body, ContentType: reader.contentType, Provider: session.provider, Expires: m.now().Add(session.ttl)}
	if err := session.server.cacheBackendCall("set", func() error { return m.remote.Set(session.request.Context(), session.remoteToken, session.key, value) }); err != nil {
		session.server.metrics.ExactCacheStore("failed", cacheReasonBackendError)
		return
	}
	m.mu.Lock()
	m.counters.Stores++
	m.mu.Unlock()
	session.server.metrics.ExactCacheStore("stored", cacheReasonNone)
}
