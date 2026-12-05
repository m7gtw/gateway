package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// proxyPoolUnavailable: no member of a required pool could connect, or every
// member is ejected. Nothing reached the provider and nothing is sent
// directly: the profile requires the pool.
type proxyPoolUnavailable struct{ saturated bool }

func (e *proxyPoolUnavailable) Error() string {
	if e.saturated {
		return "provider proxy pool saturated"
	}
	return "provider proxy pool unavailable"
}

// Unwrap keeps the provider-network not-sent contract: attempts, breakers,
// fallback and quota release treat it like any known-not-sent refusal.
func (e *proxyPoolUnavailable) Unwrap() error { return &providerNetworkUnavailable{} }

// proxyPoolMemberHealth is passive, process-local health of one member:
// consecutive connection failures eject it for the pool's cooldown. Only
// real requests feed it; nothing probes a member.
type proxyPoolMemberHealth struct {
	Failures     int       `json:"consecutive_failures"`
	EjectedUntil time.Time `json:"-"`
	Successes    uint64    `json:"successes"`
	Errors       uint64    `json:"connection_failures"`
	LastFailure  time.Time `json:"-"`
}

// proxyPoolRegistry holds member health keyed by pool, member and captured
// URL identity, so a changed proxy URL starts healthy. It is bounded: a
// published configuration retains only its own members.
type proxyPoolRegistry struct {
	mu      sync.Mutex
	members map[string]*proxyPoolMemberHealth
	// slots bound in-flight requests per pool across every provider and
	// HTTP-version transport that uses it, and across reloads that keep
	// the same members and bound.
	slots map[string]chan struct{}
}

var proxyPoolHealth = &proxyPoolRegistry{members: map[string]*proxyPoolMemberHealth{}, slots: map[string]chan struct{}{}}

func proxyPoolSlotsKey(pool config.CapturedProxyPool) string {
	return hex.EncodeToString(pool.Identity[:]) + "/" + strconv.Itoa(pool.Pool.EffectiveMaxInFlight())
}

func (r *proxyPoolRegistry) slotsFor(pool config.CapturedProxyPool) chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := proxyPoolSlotsKey(pool)
	if r.slots[key] == nil {
		r.slots[key] = make(chan struct{}, pool.Pool.EffectiveMaxInFlight())
	}
	return r.slots[key]
}

func proxyPoolMemberKey(pool config.CapturedProxyPool, i int) string {
	digest := sha256.Sum256([]byte(pool.URLs[i].String()))
	return pool.Pool.ID + "/" + pool.Pool.Members[i].ID + "/" + hex.EncodeToString(digest[:8])
}

func (r *proxyPoolRegistry) get(key string) *proxyPoolMemberHealth {
	h := r.members[key]
	if h == nil {
		h = &proxyPoolMemberHealth{}
		r.members[key] = h
	}
	return h
}

// retain drops health of members no longer configured.
func (r *proxyPoolRegistry) retain(c *config.Config) {
	keep := map[string]bool{}
	for _, p := range c.ProxyPools {
		if pool, ok := c.CapturedProxyPool(p.ID); ok {
			for i := range pool.URLs {
				keep[proxyPoolMemberKey(pool, i)] = true
			}
			keep[proxyPoolSlotsKey(pool)] = true
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for k := range r.members {
		if !keep[k] {
			delete(r.members, k)
		}
	}
	// Requests still holding a dropped channel release into it as usual.
	for k := range r.slots {
		if !keep[k] {
			delete(r.slots, k)
		}
	}
}

func (r *proxyPoolRegistry) snapshot(key string) proxyPoolMemberHealth {
	r.mu.Lock()
	defer r.mu.Unlock()
	if h := r.members[key]; h != nil {
		return *h
	}
	return proxyPoolMemberHealth{}
}

// proxyPoolTransport sends each request through one member transport,
// failing over to the next healthy member only when the previous one never
// produced a connection (so the request was never written).
type proxyPoolTransport struct {
	pool     config.CapturedProxyPool
	members  []*http.Transport
	keys     []string
	slots    chan struct{}
	next     atomic.Uint64
	registry *proxyPoolRegistry
	now      func() time.Time
	// connectTimeout bounds one member's connection phase (TCP to the
	// proxy, CONNECT and the tunnel's TLS handshake). net/http applies no
	// deadline of its own to a CONNECT reply, so a member that accepts and
	// never answers would otherwise hold every request until its deadline.
	connectTimeout time.Duration
}

type proxyConnectStatusKey struct{}

func newProxyPoolTransport(base *http.Transport, pool config.CapturedProxyPool, connectTimeout time.Duration) *proxyPoolTransport {
	t := &proxyPoolTransport{pool: pool, slots: proxyPoolHealth.slotsFor(pool), registry: proxyPoolHealth, now: time.Now, connectTimeout: connectTimeout}
	for i, u := range pool.URLs {
		member := base.Clone()
		fixed := *u
		member.Proxy = http.ProxyURL(&fixed)
		member.MaxConnsPerHost = pool.Pool.EffectiveMaxConnectionsPerMember(base.MaxConnsPerHost)
		// Record the CONNECT status so a refusal by the destination or the
		// proxy's policy (403, 502...) is told apart from a member fault.
		member.OnProxyConnectResponse = func(ctx context.Context, _ *url.URL, _ *http.Request, resp *http.Response) error {
			if status, ok := ctx.Value(proxyConnectStatusKey{}).(*atomic.Int32); ok {
				status.Store(int32(resp.StatusCode)) // #nosec G115 -- an HTTP status code
			}
			return nil
		}
		t.members = append(t.members, member)
		t.keys = append(t.keys, proxyPoolMemberKey(pool, i))
	}
	return t
}

var errProxyPoolConnectTimeout = errors.New("proxy pool member connect timeout")

// order lists the members to try: healthy ones only, in strategy order.
func (t *proxyPoolTransport) order() []int {
	now := t.now()
	start := 0
	if t.pool.Pool.EffectiveStrategy() == "round_robin" {
		start = int((t.next.Add(1) - 1) % uint64(len(t.members))) // #nosec G115 -- the remainder is below len(t.members)
	}
	out := []int{}
	t.registry.mu.Lock()
	defer t.registry.mu.Unlock()
	for n := range t.members {
		i := (start + n) % len(t.members)
		if h := t.registry.get(t.keys[i]); h.EjectedUntil.After(now) {
			continue
		}
		out = append(out, i)
	}
	return out
}

func (t *proxyPoolTransport) record(i int, ok bool) {
	t.registry.mu.Lock()
	defer t.registry.mu.Unlock()
	h := t.registry.get(t.keys[i])
	if ok {
		h.Failures, h.EjectedUntil = 0, time.Time{}
		h.Successes++
		return
	}
	now := t.now()
	h.Failures++
	h.Errors++
	h.LastFailure = now
	if h.Failures >= t.pool.Pool.EffectiveFailureThreshold() {
		h.EjectedUntil = now.Add(time.Duration(t.pool.Pool.EffectiveCooldownSeconds()) * time.Second)
	}
}

func (t *proxyPoolTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	select {
	case t.slots <- struct{}{}:
	default:
		// Bounded: one more request than max_in_flight is refused at once
		// rather than queued behind the pool.
		closeRequestBody(req)
		return nil, &proxyPoolUnavailable{saturated: true}
	}
	var once sync.Once
	release := func() { once.Do(func() { <-t.slots }) }
	for attempt, i := range t.order() {
		r := req
		if attempt > 0 {
			if req.Body != nil && req.Body != http.NoBody {
				if req.GetBody == nil {
					break
				}
				body, err := req.GetBody()
				if err != nil {
					break
				}
				r = req.Clone(req.Context())
				r.Body = body
			}
		}
		var connected atomic.Bool
		var status atomic.Int32
		trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }}
		ctx, cancel := context.WithCancelCause(context.WithValue(httptrace.WithClientTrace(r.Context(), trace), proxyConnectStatusKey{}, &status))
		var timer *time.Timer
		if t.connectTimeout > 0 {
			timer = time.AfterFunc(t.connectTimeout, func() {
				if !connected.Load() {
					cancel(errProxyPoolConnectTimeout)
				}
			})
		}
		resp, err := t.members[i].RoundTrip(r.WithContext(ctx))
		if timer != nil {
			timer.Stop()
		}
		if err == nil {
			t.record(i, true)
			// The attempt context lives as long as the answer it carries.
			holdProxyPoolSlot(resp, func() { cancel(nil); release() })
			return resp, nil
		}
		cancel(nil)
		if connected.Load() || req.Context().Err() != nil {
			// The connection existed, so the request may have been written:
			// never replay it through another member.
			release()
			return nil, err
		}
		// Nothing was written, so the next member may carry the request.
		// Only a fault of the member itself counts against its health: no
		// connection to it, no CONNECT answer (including the connect
		// timeout), or 407. A CONNECT refused for the destination (403,
		// 5xx) or a TLS failure after a successful CONNECT belongs to this
		// provider, and must not eject a member other providers rely on.
		if code := status.Load(); code == 0 || code == http.StatusProxyAuthRequired {
			t.record(i, false)
		}
	}
	release()
	closeRequestBody(req)
	return nil, &proxyPoolUnavailable{}
}

func closeRequestBody(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}

// holdProxyPoolSlot keeps the in-flight slot until the response body is
// closed, so a long stream counts against max_in_flight while it runs. An
// upgraded (WebSocket) body stays writable.
func holdProxyPoolSlot(resp *http.Response, release func()) {
	if resp.Body == nil {
		release()
		return
	}
	b := &providerNetworkBody{ReadCloser: resp.Body, release: release}
	if rw, ok := resp.Body.(io.ReadWriteCloser); ok {
		resp.Body = &providerNetworkDuplexBody{providerNetworkBody: b, writer: rw}
	} else {
		resp.Body = b
	}
}

func (t *proxyPoolTransport) CloseIdleConnections() {
	for _, m := range t.members {
		m.CloseIdleConnections()
	}
}

// proxyPoolStatus is the operator view of one pool: configuration and the
// passive health this replica observed. It never includes proxy URLs,
// hosts or credentials.
type proxyPoolStatus struct {
	ID                      string                  `json:"id"`
	Strategy                string                  `json:"strategy"`
	MaxInFlight             int                     `json:"max_in_flight"`
	MaxConnectionsPerMember int                     `json:"max_connections_per_member"`
	FailureThreshold        int                     `json:"failure_threshold"`
	CooldownSeconds         int                     `json:"cooldown_seconds"`
	Providers               []string                `json:"providers"`
	Members                 []proxyPoolMemberStatus `json:"members"`
}
type proxyPoolMemberStatus struct {
	ID            string `json:"id"`
	Authenticated bool   `json:"authenticated"`
	Scheme        string `json:"scheme"`
	Ejected       bool   `json:"ejected"`
	proxyPoolMemberHealth
	EjectedUntilAt *time.Time `json:"ejected_until,omitempty"`
	LastFailureAt  *time.Time `json:"last_failure_at,omitempty"`
}

func proxyPoolStatuses(c *config.Config, now time.Time) []proxyPoolStatus {
	out := []proxyPoolStatus{}
	for _, p := range c.ProxyPools {
		pool, ok := c.CapturedProxyPool(p.ID)
		if !ok {
			continue
		}
		s := proxyPoolStatus{ID: p.ID, Strategy: p.EffectiveStrategy(), MaxInFlight: p.EffectiveMaxInFlight(), MaxConnectionsPerMember: p.EffectiveMaxConnectionsPerMember(c.Network.MaxConnectionsPerHost), FailureThreshold: p.EffectiveFailureThreshold(), CooldownSeconds: p.EffectiveCooldownSeconds(), Providers: []string{}, Members: []proxyPoolMemberStatus{}}
		for _, provider := range c.Providers {
			if provider.Network != nil && provider.Network.ProxyPool == p.ID {
				s.Providers = append(s.Providers, provider.ID)
			}
		}
		sort.Strings(s.Providers)
		for i, m := range p.Members {
			h := proxyPoolHealth.snapshot(proxyPoolMemberKey(pool, i))
			member := proxyPoolMemberStatus{ID: m.ID, Authenticated: pool.URLs[i].User != nil, Scheme: pool.URLs[i].Scheme, Ejected: h.EjectedUntil.After(now), proxyPoolMemberHealth: h}
			if member.Ejected {
				at := h.EjectedUntil.UTC()
				member.EjectedUntilAt = &at
			}
			if !h.LastFailure.IsZero() {
				at := h.LastFailure.UTC()
				member.LastFailureAt = &at
			}
			s.Members = append(s.Members, member)
		}
		out = append(out, s)
	}
	return out
}

// proxyPoolsStatus lists the configured pools and this replica's passive
// member health. Health is per process, not cluster-wide, and never
// names proxy URLs, hosts or reference names.
func (s *Server) proxyPoolsStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	c := s.current(r)
	if !c.Features["proxy_pools"] {
		problem(w, 404, "feature_disabled", "Proxy pools are disabled")
		return
	}
	now := time.Now().UTC()
	w.Header().Set("Cache-Control", "no-store")
	corekit.WriteJSON(w, 200, map[string]any{"observed_at": now, "proxy_pools": proxyPoolStatuses(c, now)})
}
