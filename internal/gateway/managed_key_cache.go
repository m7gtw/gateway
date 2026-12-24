package gateway

import (
	"container/list"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/neterr"
	"io"
	"maps"
	"net"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/m7gtw/gateway/internal/config"
)

type managedKeyCacheStats struct {
	Entries   int    `json:"entries"`
	Bytes     int64  `json:"bytes"`
	Hits      uint64 `json:"hits"`
	Misses    uint64 `json:"misses"`
	StaleHits uint64 `json:"stale_hits"`
	Evictions uint64 `json:"evictions"`
}
type managedKeyCacheEntry struct {
	digest                          [sha256.Size]byte
	key                             config.Key
	started, freshUntil, staleUntil time.Time
	bytes                           int64
	element                         *list.Element
}
type managedKeyFlight struct {
	done       chan struct{}
	generation uint64
	superseded bool
}
type managedKeyCache struct {
	mu         sync.Mutex
	entries    map[[sha256.Size]byte]*managedKeyCacheEntry
	flights    map[[sha256.Size]byte]*managedKeyFlight
	lru        list.List
	identity   string
	revision   int64
	generation uint64
	policy     config.ManagedKeyCachePolicy
	active     bool
	maxFlights int
	waiters    int
	bytes      int64
	stats      managedKeyCacheStats
	now        func() time.Time
}

func newManagedKeyCache(slots int) *managedKeyCache {
	return &managedKeyCache{entries: map[[sha256.Size]byte]*managedKeyCacheEntry{}, flights: map[[sha256.Size]byte]*managedKeyFlight{}, maxFlights: max(1, slots), now: time.Now}
}
func managedKeyCacheProfile(c, base *config.Config) (config.ManagedKeyCachePolicy, bool, []string, string) {
	p := c.Security.ManagedKeyCachePolicy()
	ttl, stale := p.Durations()
	reasons := []string{}
	if !c.Features["managed_key_cache"] {
		reasons = append(reasons, "feature_disabled")
	}
	if ttl == 0 && stale == 0 {
		reasons = append(reasons, "zero_windows")
	}
	if c.Features["source_ip_controls"] {
		reasons = append(reasons, "source_ip_controls")
	}
	if c.Features["attribution_requirements"] {
		reasons = append(reasons, "attribution_requirements")
	}
	if c.Features["identity_ownership"] {
		reasons = append(reasons, "identity_ownership")
	}
	if c.Features["budget_limits"] || c.Features["tpm_limits"] {
		reasons = append(reasons, "quota_identity")
	}
	if c.Features["mcp_user_oauth"] {
		reasons = append(reasons, "mcp_user_oauth")
	}
	if c.ManagedKeyCacheOverride != nil && c.ManagedKeyCacheStoredBase != base.Security.ManagedKeyCacheFingerprint() {
		reasons = append(reasons, "base_mismatch")
	}
	raw, _ := json.Marshal(struct {
		Policy     config.ManagedKeyCachePolicy
		Reasons    []string
		StoredBase string
	}{p, reasons, c.ManagedKeyCacheStoredBase})
	return p, len(reasons) == 0, reasons, string(raw)
}

// Only publication/setup calls configure. Requests cannot restore an older policy.
func (s *Server) applyManagedKeyCache(c *config.Config, version int64) {
	if s.managedKeys == nil {
		return
	}
	p, active, _, identity := managedKeyCacheProfile(c, s.base)
	s.managedKeys.configure(p, active, identity, version)
}
func (c *managedKeyCache) configure(p config.ManagedKeyCachePolicy, active bool, identity string, version int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if version < c.revision {
		return
	}
	if version == c.revision && identity == c.identity {
		return
	}
	c.revision = version
	c.identity = identity
	c.policy = p
	c.active = active
	c.generation++
	clear(c.entries)
	c.lru.Init()
	c.bytes = 0
}
func (c *managedKeyCache) resetAuthority() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	c.revision = -1
	c.identity = ""
	c.active = false
	clear(c.entries)
	c.lru.Init()
	c.bytes = 0
}
func (c *managedKeyCache) reset() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	clear(c.entries)
	c.lru.Init()
	c.bytes = 0
}
func (c *managedKeyCache) snapshot() managedKeyCacheStats {
	if c == nil {
		return managedKeyCacheStats{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	v := c.stats
	v.Entries = len(c.entries)
	v.Bytes = c.bytes
	return v
}
func (c *managedKeyCache) remove(id [sha256.Size]byte) {
	if e := c.entries[id]; e != nil {
		c.bytes -= e.bytes
		c.lru.Remove(e.element)
		delete(c.entries, id)
		c.stats.Evictions++
	}
}

// observeAuthority invalidates a prior proof and fences any older same-key fill.
// Caller holds mu. No per-digest tombstone outlives an active bounded flight.
func (c *managedKeyCache) observeAuthority(id [sha256.Size]byte, flight *managedKeyFlight) {
	c.remove(id)
	if flight == nil {
		if pending := c.flights[id]; pending != nil {
			pending.superseded = true
		}
	}
}
func cloneManagedKey(k *config.Key) *config.Key {
	if k == nil {
		return nil
	}
	out := *k
	out.Owner = config.CloneKeyOwner(k.Owner)
	out.AllowedModels = slices.Clone(k.AllowedModels)
	out.AllowedSourceCIDRs = slices.Clone(k.AllowedSourceCIDRs)
	out.Scopes = slices.Clone(k.Scopes)
	out.Require = k.Require.Clone()
	out.TeamRequire = k.TeamRequire.Clone()
	out.GroupRefs = maps.Clone(k.GroupRefs)
	out.TeamExcluded = slices.Clone(k.TeamExcluded)
	out.GuardrailCall = false
	out.SHA256 = ""
	out.SHA256Env = ""
	return &out
}
func managedKeyWeight(k *config.Key) int64 {
	n := int64(464 + len(k.ID) + len(k.Principal) + len(k.Team) + len(k.Kind) + len(k.OrganizationID) + len(k.ProjectID) + len(k.CreatedBy))
	for _, a := range [][]string{k.AllowedSourceCIDRs, k.AllowedModels, k.Scopes, k.Require.Tags, k.TeamRequire.Tags, k.TeamExcluded} {
		n += int64(len(a)) * 24
		for _, s := range a {
			n += int64(len(s))
		}
	}
	if k.Owner != nil {
		n += 64 + int64(len(k.Owner.Kind)+len(k.Owner.ID))
	}
	for key := range k.GroupRefs {
		n += 64 + int64(len(key))
	}
	return n
}

// Both comparisons matter: monotonic time protects rollback; stripped wall time
// expires entries after a host suspend on systems whose monotonic clock pauses.
func beforeManagedDeadline(now, deadline time.Time) bool {
	return now.Before(deadline) && now.Round(0).Before(deadline.Round(0))
}
func validManagedEntry(e *managedKeyCacheEntry, now, deadline time.Time) bool {
	return e != nil && !beforeManagedDeadline(now, e.started) && beforeManagedDeadline(now, deadline)
}
func managedKeyDeadlines(k *config.Key, start time.Time, p config.ManagedKeyCachePolicy) (time.Time, time.Time, bool) {
	if k == nil || !k.ManagedCredentialProof || k.ManagedObservedAt.IsZero() {
		return time.Time{}, time.Time{}, false
	}
	ttl, stale := p.Durations()
	life := ttl + stale
	if !k.ManagedNotAfter.IsZero() {
		remaining := k.ManagedNotAfter.Sub(k.ManagedObservedAt)
		if remaining <= 0 {
			return time.Time{}, time.Time{}, true
		}
		life = min(life, remaining)
	}
	return start.Add(min(ttl, life)), start.Add(life), true
}
func transientManagedKeyError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, errKeyLookupBusy) {
		return false
	}
	var certErr x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var invalidCert x509.CertificateInvalidError
	var verifyErr *tls.CertificateVerificationError
	var recordErr tls.RecordHeaderError
	if errors.As(err, &certErr) || errors.As(err, &hostErr) || errors.As(err, &invalidCert) || errors.As(err, &verifyErr) || errors.As(err, &recordErr) {
		return false
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code {
		case "08000", "08001", "08003", "08006", "08007", "53300", "57P01", "57P02", "57P03":
			return true
		default:
			return false
		}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, pgconn.ErrConnClosed) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	for _, code := range []syscall.Errno{syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.ECONNABORTED, syscall.ETIMEDOUT, syscall.ENETUNREACH, syscall.EHOSTUNREACH, syscall.EPIPE} {
		if neterr.Is(err, code) {
			return true
		}
	}
	var timeout net.Error
	return errors.As(err, &timeout) && timeout.Timeout()
}
func (c *managedKeyCache) lookup(ctx context.Context, digest []byte, identity string, load func() (*config.Key, error)) (*config.Key, error) {
	if len(digest) != sha256.Size {
		return load()
	}
	id := [sha256.Size]byte(digest)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		c.mu.Lock()
		if err := ctx.Err(); err != nil {
			c.mu.Unlock()
			return nil, err
		}
		if !c.active || c.identity != identity {
			c.mu.Unlock()
			return load()
		}
		now := c.now()
		entry := c.entries[id]
		if entry != nil && validManagedEntry(entry, now, entry.freshUntil) {
			c.stats.Hits++
			c.lru.MoveToFront(entry.element)
			key := cloneManagedKey(&entry.key)
			c.mu.Unlock()
			return key, nil
		}
		if entry != nil && !validManagedEntry(entry, now, entry.staleUntil) {
			c.remove(id)
			entry = nil
		}
		if flight := c.flights[id]; flight != nil && flight.generation == c.generation && !flight.superseded && c.waiters < c.maxFlights {
			c.waiters++
			c.mu.Unlock()
			select {
			case <-ctx.Done():
				c.mu.Lock()
				c.waiters--
				c.mu.Unlock()
				return nil, ctx.Err()
			case <-flight.done:
				c.mu.Lock()
				c.waiters--
				c.mu.Unlock()
				continue
			}
		}
		generation := c.generation
		p := c.policy
		started := now
		var flight *managedKeyFlight
		existingFlight := c.flights[id]
		if (existingFlight == nil || existingFlight.generation != generation || existingFlight.superseded) && (existingFlight != nil || len(c.flights) < min(c.maxFlights, p.MaxEntries)) {
			flight = &managedKeyFlight{done: make(chan struct{}), generation: generation}
			c.flights[id] = flight
		}
		c.stats.Misses++
		c.mu.Unlock()
		key, err := load()
		c.mu.Lock()
		finished := c.now()
		if flight != nil {
			if c.flights[id] == flight {
				delete(c.flights, id)
			}
			close(flight.done)
		}
		current := generation == c.generation && c.identity == identity && c.active && (flight == nil || !flight.superseded)
		if ctx.Err() != nil {
			if current && err == nil {
				c.observeAuthority(id, flight)
			}
			c.mu.Unlock()
			return nil, ctx.Err()
		}
		if !current {
			c.mu.Unlock()
			return nil, errKeyLookupBusy
		}
		if err != nil {
			if current && transientManagedKeyError(err) && entry != nil && c.entries[id] == entry && validManagedEntry(entry, finished, entry.staleUntil) {
				c.stats.StaleHits++
				c.lru.MoveToFront(entry.element)
				out := cloneManagedKey(&entry.key)
				c.mu.Unlock()
				return out, nil
			}
			if current && !transientManagedKeyError(err) && !errors.Is(err, errKeyLookupBusy) && !errors.Is(err, context.Canceled) {
				c.observeAuthority(id, flight)
			}
			c.mu.Unlock()
			return nil, err
		}
		// Every authoritative live result supersedes an older proof, even when
		// the new credential is absent or its known deadline has already passed.
		c.observeAuthority(id, flight)
		if key == nil {
			c.mu.Unlock()
			return nil, nil
		}
		fresh, stale, proof := managedKeyDeadlines(key, started, p)
		if proof && (stale.IsZero() || !beforeManagedDeadline(finished, stale)) {
			// A zero cache window still returns a live valid credential; a known hard
			// expiry crossed during the lookup never does.
			if !key.ManagedNotAfter.IsZero() && !beforeManagedDeadline(finished, started.Add(key.ManagedNotAfter.Sub(key.ManagedObservedAt))) {
				c.mu.Unlock()
				return nil, nil
			}
		}
		if current && flight != nil && proof && beforeManagedDeadline(finished, stale) {
			weight := managedKeyWeight(key)
			maximum := int64(p.MaxBytesMiB) << 20
			if weight <= maximum {
				for len(c.entries) >= p.MaxEntries || c.bytes+weight > maximum {
					old := c.lru.Back()
					if old == nil {
						break
					}
					c.remove(old.Value.([sha256.Size]byte))
				}
				owned := cloneManagedKey(key)
				e := &managedKeyCacheEntry{digest: id, key: *owned, started: started, freshUntil: fresh, staleUntil: stale, bytes: weight}
				e.element = c.lru.PushFront(id)
				c.entries[id] = e
				c.bytes += weight
			}
		}
		c.mu.Unlock()
		return cloneManagedKey(key), nil
	}
}
func (s *Server) lookupManagedKey(rctx context.Context, c *config.Config, reader KeyReader, digest []byte, allowCache bool) (*config.Key, error) {
	load := func() (*config.Key, error) {
		ctx, cancel := s.admissionContext(rctx)
		defer cancel()
		return reader.LookupManagedKey(ctx, digest)
	}
	if !allowCache || s.managedKeys == nil {
		return load()
	}
	_, active, _, identity := managedKeyCacheProfile(c, s.base)
	if !active {
		return load()
	}
	return s.managedKeys.lookup(rctx, digest, identity, load)
}
