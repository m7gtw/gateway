package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// The previous remote client keeps serving admitted requests for this long
// after a swap; a late operation on a closed client fails into cache bypass.
const cacheSwapDrain = 30 * time.Second

// A connection that failed validation is retried after this backoff, so a
// broken override does not reconnect on every five-second control refresh.
const cacheRetryBackoff = time.Minute

type cacheApplyState struct {
	mu          sync.Mutex
	failedPrint string
	failedAt    time.Time
	status      cacheApplyStatus
}

// cacheApplyStatus is per process. It reports whether this replica runs the
// effective connection; it never contains endpoints or credentials.
type cacheApplyStatus struct {
	Source       string     `json:"source"`
	Backend      string     `json:"backend"`
	State        string     `json:"state"` // applied, pending_retry, invalid
	Fingerprint  string     `json:"fingerprint"`
	AppliedAt    *time.Time `json:"applied_at,omitempty"`
	LastError    string     `json:"last_error,omitempty"`
	LastFailedAt *time.Time `json:"last_failed_at,omitempty"`
}

// cacheFingerprint identifies every field that changes the connection,
// including secret material, without exposing it.
func cacheFingerprint(b config.CacheBackendConfig) string {
	h := sha256.New()
	shape, _ := json.Marshal(struct {
		Backend, Namespace, KeyEnv, URLEnv, Timeout, Source string
		Addresses                                           []string
		Limits                                              [4]int
		Insecure                                            bool
		TLS                                                 config.CacheTLSConfig
	}{b.Backend, b.Namespace, b.KeyEnv, b.URLEnv, b.Timeout, b.Source, b.Addresses, [4]int{b.MaxEntries, b.MaxBytes, b.MaxResponseBytes, b.MaxConcurrency}, b.AllowInsecure, b.TLS})
	h.Write(shape)
	h.Write(b.TLS.CAPEM)
	h.Write([]byte{0})
	h.Write(b.ContentKey())
	h.Write([]byte{0})
	h.Write([]byte(b.RedisURL()))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// buildCacheManager constructs and, for remote backends, proves connectivity,
// read, write and CAS before the manager can be published.
func (s *Server) buildCacheManager(ctx context.Context, c *config.Config) (*exactResponseCache, error) {
	m := newConfiguredExactResponseCache(c)
	if m.initErr != nil {
		return nil, errors.New("cache backend configuration invalid")
	}
	if m.remote != nil {
		// timeout-policy:outbound the cache server's connectivity, read, write and CAS check
		validateCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if err := s.cacheBackendCall("validate", func() error { return m.remote.Validate(validateCtx, m.snapshotIdentity(c)) }); err != nil {
			_ = m.remote.Close()
			return nil, errors.New("cache backend connectivity/read/write/CAS check failed")
		}
		// A chat cache on this connection proves its own primitives too:
		// they use scripts and larger values than the exact cache.
		if m.semantic != nil && c.Features["semantic_cache"] && c.Features["distributed_semantic_cache"] {
			if err := m.semantic.Validate(validateCtx); err != nil {
				_ = m.remote.Close()
				return nil, errors.New("cache backend semantic connectivity/read/write/CAS check failed")
			}
		}
	}
	return m, nil
}

// applyCacheBackend publishes the effective connection when it changed. A
// failure keeps the current manager: an unreachable or invalid connection never
// replaces the last valid one.
func (s *Server) applyCacheBackend(ctx context.Context, c *config.Config) {
	b := c.CacheBackend
	print := cacheFingerprint(b)
	source := b.Source
	if source == "" {
		source = "yaml"
	}
	s.cacheApply.mu.Lock()
	defer s.cacheApply.mu.Unlock()
	// Read under the lock: a manager loaded before it may already have been
	// replaced by a concurrent apply, which would then be built and
	// validated twice, and the first new client would never be closed.
	current := s.exactCache.Load()
	if current != nil && current.fingerprint == print {
		if s.cacheApply.failedPrint != "" || s.cacheApply.status.State == "pending_retry" {
			appliedAt := s.cacheApply.status.AppliedAt
			s.cacheApply.failedPrint, s.cacheApply.failedAt = "", time.Time{}
			s.cacheApply.status = cacheApplyStatus{Source: source, Backend: b.Kind(), State: "applied", Fingerprint: print, AppliedAt: appliedAt}
		}
		return
	}
	if s.cacheApply.failedPrint == print && time.Since(s.cacheApply.failedAt) < cacheRetryBackoff {
		return
	}
	next, err := s.buildCacheManager(ctx, c)
	now := time.Now().UTC()
	if err != nil {
		s.cacheApply.failedPrint, s.cacheApply.failedAt = print, now
		s.cacheApply.status.State, s.cacheApply.status.LastError, s.cacheApply.status.LastFailedAt = "pending_retry", err.Error(), &now
		s.log.ErrorContext(ctx, "cache_backend_apply_failed", "source", source, "backend", b.Kind(), "fingerprint", print, "error", err)
		return
	}
	s.exactCache.Store(next)
	s.cacheApply.failedPrint = ""
	s.cacheApply.status = cacheApplyStatus{Source: source, Backend: b.Kind(), State: "applied", Fingerprint: print, AppliedAt: &now}
	if current != nil && current.remote != nil {
		old := current.remote
		time.AfterFunc(cacheSwapDrain, func() { _ = old.Close() })
	}
	s.log.InfoContext(ctx, "cache_backend_applied", "source", source, "backend", b.Kind(), "fingerprint", print)
}

func (s *Server) cacheApplySnapshot() cacheApplyStatus {
	s.cacheApply.mu.Lock()
	defer s.cacheApply.mu.Unlock()
	status := s.cacheApply.status
	if status.State == "" {
		m := s.exactCache.Load()
		source := m.limits.Source
		if source == "" {
			source = "yaml"
		}
		status = cacheApplyStatus{Source: source, Backend: m.limits.Kind(), State: "applied", Fingerprint: m.fingerprint}
	}
	return status
}
