package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

type networkBootObservation struct {
	normalIdentity, forcedIdentity [32]byte
	known                          bool
	values                         config.NetworkApplied
	normal, forced                 *http.Transport
}

// NetworkSettingsObservation returns immutable facts from owned construction,
// not guesses about opaque custom dial functions or current live connections.
func (s *Server) NetworkSettingsObservation() (config.NetworkApplied, bool) {
	if s == nil || !s.networkBoot.known || s.client == nil || s.clientHTTP1 == nil || s.client.Timeout != 0 || s.clientHTTP1.Timeout != 0 {
		return config.NetworkApplied{}, false
	}
	normal, ok := s.client.Transport.(*http.Transport)
	forced, okForced := s.clientHTTP1.Transport.(*http.Transport)
	if !ok || !okForced || normal == nil || forced == nil || normal != s.networkBoot.normal || forced != s.networkBoot.forced {
		return config.NetworkApplied{}, false
	}
	want := s.networkBoot.values
	for _, transport := range []*http.Transport{normal, forced} {
		if transport.ResponseHeaderTimeout != want.ResponseHeaderTimeout || transport.TLSHandshakeTimeout != want.TLSHandshakeTimeout || transport.IdleConnTimeout != want.IdleConnectionTimeout || transport.MaxIdleConns != want.MaxIdleConnections || transport.MaxIdleConnsPerHost != want.MaxIdleConnectionsPerHost {
			return config.NetworkApplied{}, false
		}
	}
	return want, true
}

// TransportConnectionCeiling observes the successfully constructed normal and
// forced-HTTP/1 transports. Each owns its own per-host connection ceiling.
func (s *Server) TransportConnectionCeiling() (int, bool) {
	if s == nil || s.client == nil || s.clientHTTP1 == nil {
		return 0, false
	}
	normal, ok := s.client.Transport.(*http.Transport)
	if !ok || normal == nil {
		return 0, false
	}
	forced, ok := s.clientHTTP1.Transport.(*http.Transport)
	if !ok || forced == nil || normal.MaxConnsPerHost != forced.MaxConnsPerHost {
		return 0, false
	}
	return normal.MaxConnsPerHost, true
}

func constructUpstreamClientCaptured(n config.Network, http1 bool) (*http.Client, config.NetworkApplied, [32]byte, error) {
	tc, stamp, e := n.TLSConfigIdentity()
	if e != nil {
		return nil, config.NetworkApplied{}, [32]byte{}, e
	}
	client, facts, e := constructUpstreamClientTLS(n, http1, tc)
	if e != nil {
		return client, facts, [32]byte{}, e
	}
	h := sha256.New()
	h.Write(stamp[:])
	if http1 {
		h.Write([]byte("http1"))
	}
	transport := client.Transport.(*http.Transport)
	if transport.Proxy != nil {
		proxy, _ := transport.Proxy(&http.Request{URL: &url.URL{Scheme: "https", Host: "capture.invalid"}})
		if proxy != nil {
			h.Write([]byte(proxy.String()))
		}
	}
	copy(stamp[:], h.Sum(nil))
	return client, facts, stamp, nil
}

func constructUpstreamClientTLS(n config.Network, http1 bool, tlsConfig *tls.Config) (*http.Client, config.NetworkApplied, error) {
	dialer := &net.Dialer{Timeout: n.DialTimeout(), KeepAlive: 30 * time.Second}
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		if n.ForceIPv4 {
			network = "tcp4"
		}
		return dialer.DialContext(ctx, network, address)
	}
	// ForceAttemptHTTP2: a custom DialContext or TLSClientConfig silently
	// turns HTTP/2 off in net/http. Without it every provider ran on
	// HTTP/1.1, one stream per connection, so max_connections_per_host was
	// a hidden cap on concurrent streams and connections beyond the idle
	// pool paid a new TLS handshake on the time to first token.
	// timeout-policy:outbound ExpectContinueTimeout is the wait for a provider's 100 Continue; network.* has no such setting and one second is net/http's usual value
	transport := &http.Transport{DialContext: dial, TLSClientConfig: tlsConfig, ForceAttemptHTTP2: true, TLSHandshakeTimeout: n.HandshakeTimeout(), MaxIdleConns: n.IdleConnections(), MaxIdleConnsPerHost: n.IdlePerHost(), MaxConnsPerHost: n.MaxConnectionsPerHost, IdleConnTimeout: n.IdleTimeout(), ResponseHeaderTimeout: n.HeaderTimeout(), ExpectContinueTimeout: time.Second}
	if http1 {
		transport.ForceAttemptHTTP2 = false
		// A non-nil empty map is how net/http is told never to upgrade.
		transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
		if transport.TLSClientConfig != nil {
			transport.TLSClientConfig = transport.TLSClientConfig.Clone()
			transport.TLSClientConfig.NextProtos = []string{"http/1.1"}
		}
	}
	if n.ProxyURLEnv != "" {
		u, err := url.Parse(config.Secret(n.ProxyURLEnv))
		if err != nil || u.Hostname() == "" {
			return nil, config.NetworkApplied{}, errors.New("invalid upstream proxy configuration")
		}
		transport.Proxy = http.ProxyURL(u)
	}
	facts := config.NetworkApplied{ResponseHeaderTimeout: transport.ResponseHeaderTimeout, ConnectTimeout: dialer.Timeout, TLSHandshakeTimeout: transport.TLSHandshakeTimeout, IdleConnectionTimeout: transport.IdleConnTimeout, MaxIdleConnections: transport.MaxIdleConns, MaxIdleConnectionsPerHost: transport.MaxIdleConnsPerHost, ForceIPv4: n.ForceIPv4}
	return &http.Client{Transport: transport}, facts, nil
}

// ValidateNetwork runs before the listener starts; an invalid TLS/proxy
// configuration never silently falls back to a less restrictive transport.
func (s *Server) ValidateNetwork() error { return errors.Join(s.networkInitErr, s.admissionInitErr) }

type failedNetworkTransport struct{}

func (failedNetworkTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("upstream transport unavailable")
}

// upstreamErrorStatus is the status a transport failure is recorded as. A
// caller that went away (client disconnect, cancelled batch) is 499, not a
// provider failure: it is answered, logged and counted apart from 502/504.
func upstreamErrorStatus(ctx context.Context, err error) int {
	if providerNotSent(err) && ctx.Err() == nil {
		return http.StatusServiceUnavailable
	}
	if winningClock(err) != nil {
		return http.StatusGatewayTimeout
	}
	if stoppedByPanic(ctx) {
		return http.StatusServiceUnavailable
	}
	if clockCause(ctx) != nil {
		return http.StatusGatewayTimeout
	}
	if clientCanceled(ctx) {
		return corekit.StatusClientClosedRequest
	}
	var timeout net.Error
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
		return http.StatusGatewayTimeout
	}
	return http.StatusBadGateway
}

// upstreamResult is the attempt metric label for a transport failure.
func upstreamResult(ctx context.Context) string {
	if stoppedByPanic(ctx) {
		return "gateway_panic"
	}
	if clientCanceled(ctx) {
		return "client_cancelled"
	}
	return "transport_error"
}

// writeUpstreamProblem answers a transport failure without logging it; the
// caller logged the attempt with its cause (see upstreamFailed).
func writeUpstreamProblem(w http.ResponseWriter, ctx context.Context, err error) {
	var pool *proxyPoolUnavailable
	if errors.As(err, &pool) && ctx.Err() == nil {
		code := "provider_proxy_pool_unavailable"
		if pool.saturated {
			code = "provider_proxy_pool_saturated"
		}
		// gateway:problem-policy a required proxy pool refuses before any send
		problem(w, 503, code, "No member of the required proxy pool can take the request")
		return
	}
	if networkUnavailable(err) && ctx.Err() == nil {
		// gateway:problem-policy provider network policy refuses before any send
		problem(w, 503, "provider_network_unavailable", "Provider network policy is unavailable")
		return
	}
	if unavailable := credentialUnavailable(err); unavailable != nil && ctx.Err() == nil {
		if unavailable.retryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(unavailable.retryAfter))
		}
		// gateway:problem-policy unavailable provider credentials refuse before any send
		problem(w, http.StatusServiceUnavailable, "provider_credentials_unavailable", "No provider credential is currently available")
		return
	}

	noteTimeout(ctx, err)
	switch upstreamErrorStatus(ctx, err) {
	case corekit.StatusClientClosedRequest:
		// gateway:problem-client client cancellation is mapped only to status 499
		problem(w, corekit.StatusClientClosedRequest, "client_closed_request", "The client closed the request")
	case http.StatusServiceUnavailable:
		// The emergency stop cut the call: the same answer a request gets
		// when it arrives while the stop is engaged.
		// gateway:problem-policy operator emergency stop intentionally refuses new work
		problem(w, http.StatusServiceUnavailable, "gateway_panic", "The gateway is stopped by an administrator")
	case http.StatusGatewayTimeout:
		// gateway:problem-logged upstreamFailed or logAttemptFailure already owns this transport cause
		problem(w, 504, "request_timeout", "Upstream operation timed out")
	default:
		// gateway:problem-logged upstreamFailed or logAttemptFailure already owns this transport cause
		problem(w, 502, "upstream_error", "Provider unavailable")
	}
}
