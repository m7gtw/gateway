package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/m7gtw/gateway/internal/config"
)

type providerNetworkUnavailable struct{}

func (*providerNetworkUnavailable) Error() string { return "provider network policy unavailable" }
func (*providerNetworkUnavailable) Unwrap() error { return errAttemptNotSent }
func networkUnavailable(err error) bool {
	var target *providerNetworkUnavailable
	return errors.As(err, &target)
}
func providerNotSent(err error) bool { return errors.Is(err, errAttemptNotSent) }

type providerNetworkPair struct {
	policy         *config.ProviderNetwork
	normal, forced *http.Client
}
type providerNetworkBundle struct {
	config  *config.Config
	enabled bool
	pairs   map[string]providerNetworkPair
	retired atomic.Bool
}
type providerNetworkContextKey struct{}

func newProviderNetworkBundle(c *config.Config) (*providerNetworkBundle, error) {
	b := &providerNetworkBundle{config: c, enabled: c.Features["provider_network"], pairs: map[string]providerNetworkPair{}}
	for _, p := range c.Providers {
		if p.Network == nil {
			continue
		}
		pair, err := constructProviderNetworkPair(c.Network, p.Network)
		if err != nil {
			b.retire()
			return nil, err
		}
		b.pairs[p.ID] = pair
	}
	return b, nil
}
func constructProviderNetworkPair(global config.Network, p *config.ProviderNetwork) (providerNetworkPair, error) {
	tc, err := p.CapturedTLS()
	if err != nil {
		return providerNetworkPair{}, &providerNetworkUnavailable{}
	}
	// Only the trust/proxy selectors are replaced. Numeric boot settings remain.
	global.CAFileEnv, global.ClientCertFileEnv, global.ClientKeyFileEnv, global.ProxyURLEnv = "", "", "", ""
	normal, _, err := constructUpstreamClientTLS(global, false, tc)
	if err != nil {
		return providerNetworkPair{}, &providerNetworkUnavailable{}
	}
	forced, _, err := constructUpstreamClientTLS(global, true, tc)
	if err != nil {
		normal.CloseIdleConnections()
		return providerNetworkPair{}, &providerNetworkUnavailable{}
	}
	policy := config.CloneProviderNetwork(p)
	normal.Transport.(*http.Transport).Proxy = policy.Proxy
	forced.Transport.(*http.Transport).Proxy = policy.Proxy
	if p.ProxyPool != "" {
		// A required pool: each member gets its own fixed-proxy transport
		// and the profile's single Proxy function is never used to dial.
		pool, ok := p.CapturedPool()
		if !ok {
			normal.CloseIdleConnections()
			forced.CloseIdleConnections()
			return providerNetworkPair{}, &providerNetworkUnavailable{}
		}
		normal.Transport = newProxyPoolTransport(normal.Transport.(*http.Transport), *pool, global.DialTimeout()+global.HandshakeTimeout())
		forced.Transport = newProxyPoolTransport(forced.Transport.(*http.Transport), *pool, global.DialTimeout()+global.HandshakeTimeout())
	}
	return providerNetworkPair{policy: policy, normal: normal, forced: forced}, nil
}
func (b *providerNetworkBundle) closeIdle() {
	if b == nil {
		return
	}
	for _, p := range b.pairs {
		p.normal.CloseIdleConnections()
		p.forced.CloseIdleConnections()
	}
}
func (b *providerNetworkBundle) retire() {
	if b == nil {
		return
	}
	b.retired.Store(true)
	b.closeIdle()
}

// Config and transport generation are one immutable published observation.
// Requests never wait for a control-plane database read or candidate build.
func (s *Server) withProviderNetworkSnapshot(r *http.Request) *http.Request {
	c, b := s.providerNetworkSnapshot()
	ctx := context.WithValue(r.Context(), configContextKey{}, c)
	ctx = context.WithValue(ctx, providerNetworkContextKey{}, b)
	return r.WithContext(ctx)
}

// Called under controlMu, after all other fallible candidate preparation.
func (s *Server) publishProviderNetworkSnapshot(c *config.Config) error {
	b, err := newProviderNetworkBundle(c)
	if err != nil {
		return err
	}
	s.suspendUnlicensedEnterprise(c)
	s.config.Store(c)
	old := s.providerNetworks.Swap(b)
	old.retire()
	proxyPoolHealth.retain(c)
	select {
	case s.modelListingChanged <- struct{}{}:
	default:
	}
	return nil
}
func (s *Server) providerNetworkCheck(ctx context.Context, p *config.Provider) error {
	if p == nil || p.Network == nil {
		return nil
	}
	b, ok := ctx.Value(providerNetworkContextKey{}).(*providerNetworkBundle)
	if !ok || b == nil {
		b = s.providerNetworks.Load()
	}
	if b == nil || !b.enabled {
		return &providerNetworkUnavailable{}
	}
	if p.Network.ProxyPool != "" && !b.config.Features["proxy_pools"] {
		// A profile that requires a pool refuses while pools are off; it
		// never falls back to a direct or single-proxy transport.
		return &proxyPoolUnavailable{}
	}
	if _, err := p.Network.CapturedTLS(); err != nil {
		return &providerNetworkUnavailable{}
	}
	return nil
}

// The context owns an immutable bundle, not a later policy lookup by provider
// ID. Workers with an older captured provider use a short-lived owned pair.
func (s *Server) providerNetworkClient(ctx context.Context, p *config.Provider) (*http.Client, func(), error) {
	noop := func() {}
	if p == nil || p.Network == nil {
		if p != nil && p.UsesHTTP1() {
			return s.globalProviderPrivacyClient(s.clientHTTP1, p.Protocol), noop, nil
		}
		if p != nil {
			return s.globalProviderPrivacyClient(s.client, p.Protocol), noop, nil
		}
		return s.client, noop, nil
	}
	if err := s.providerNetworkCheck(ctx, p); err != nil {
		return nil, noop, err
	}
	b, _ := ctx.Value(providerNetworkContextKey{}).(*providerNetworkBundle)
	if b == nil {
		b = s.providerNetworks.Load()
	}
	if b != nil {
		if pair, ok := b.pairs[p.ID]; ok && p.Network.SameCapture(pair.policy) {
			client := pair.normal
			if p.UsesHTTP1() {
				client = pair.forced
			}
			return proxySafeProviderClient(client, p), func() {
				if b.retired.Load() {
					b.closeIdle()
				}
			}, nil
		}
	}
	pair, err := constructProviderNetworkPair(s.base.Network, p.Network)
	if err != nil {
		return nil, noop, err
	}
	client := pair.normal
	if p.UsesHTTP1() {
		client = pair.forced
	}
	return proxySafeProviderClient(client, p), func() { pair.normal.CloseIdleConnections(); pair.forced.CloseIdleConnections() }, nil
}

type providerNetworkBody struct {
	io.ReadCloser
	once    sync.Once
	release func()
}

func (b *providerNetworkBody) Close() error {
	var err error
	b.once.Do(func() { defer b.release(); err = b.ReadCloser.Close() })
	return err
}

type providerNetworkDuplexBody struct {
	*providerNetworkBody
	writer io.Writer
}

func (b *providerNetworkDuplexBody) Write(p []byte) (int, error) { return b.writer.Write(p) }
func holdProviderNetwork(resp *http.Response, release func()) {
	b := &providerNetworkBody{ReadCloser: resp.Body, release: release}
	if rw, ok := resp.Body.(io.ReadWriteCloser); ok {
		resp.Body = &providerNetworkDuplexBody{providerNetworkBody: b, writer: rw}
	} else {
		resp.Body = b
	}
}

func modelHasProviderNetwork(c *config.Config, m *config.Model) bool {
	if m == nil {
		return false
	}
	for _, t := range m.Targets {
		for _, p := range c.Providers {
			if p.ID == t.Provider && p.Network != nil {
				return true
			}
		}
	}
	return false
}
func modelProviderNetworkReady(c *config.Config, m *config.Model) bool {
	if m == nil {
		return true
	}
	for _, t := range m.Targets {
		for _, p := range c.Providers {
			if p.ID == t.Provider && p.Network != nil {
				if !c.Features["provider_network"] || p.Network.ProxyPool != "" && !c.Features["proxy_pools"] {
					return false
				}
				if _, err := p.Network.CapturedTLS(); err != nil {
					return false
				}
			}
		}
	}
	return true
}
