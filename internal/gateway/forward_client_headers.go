package gateway

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

// Client header forwarding. providers[].forward_client_headers is an
// explicit allowlist per provider: the gateway copies those headers, as the
// client sent them, to the calls it makes to that provider while serving the
// request, and nothing else the client sends. Configuration validation
// refuses every name the gateway owns (credentials, cookies, hop-by-hop,
// framing, tracing, gateway and AWS signing headers), so a forwarded header
// can never replace the connection's credential or the request's framing.

type clientHeadersKey struct{}

// maxForwardedHeaderBytes bounds what one forwarded header may carry: a
// value larger than any legitimate routing or feature header is dropped
// rather than relayed to every attempt of the request.
const maxForwardedHeaderBytes = 8 << 10

// maxForwardedTotalBytes bounds all forwarded headers of one request
// together, below the header limits common load balancers enforce in front
// of providers (often 8-16 KiB with the gateway's own headers), so a client
// cannot turn an oversized header block into provider 4xx/5xx answers that
// trigger retries and fallbacks.
const maxForwardedTotalBytes = 8 << 10

// withForwardedClientHeaders keeps, for the request's lifetime, the client
// headers that some provider of the request's configuration snapshot
// forwards. Only inference routes (/v1/, /v1beta/) from a client carry them: an
// internal call (playground, batch, evaluation) has no client headers to
// forward, and the admin API never calls providers on a client's behalf.
// Copying them here keeps the values stable while handlers run attempts
// concurrently, and costs nothing when no provider forwards any header.
func withForwardedClientHeaders(r *http.Request, c *config.Config) *http.Request {
	if c == nil || !(strings.HasPrefix(r.URL.Path, "/v1/") || strings.HasPrefix(r.URL.Path, "/v1beta/")) || isInternalCall(r) {
		return r
	}
	var picked http.Header
	total := 0
	for i := range c.Providers {
		for _, name := range c.Providers[i].ForwardClientHeaders {
			if c.Features["source_ip_controls"] && config.SourceIdentityHeader(name) {
				continue
			}
			key := http.CanonicalHeaderKey(name)
			if _, done := picked[key]; done {
				continue
			}
			values := r.Header.Values(key)
			size := 0
			for _, v := range values {
				size += len(v)
			}
			if len(values) == 0 || size > maxForwardedHeaderBytes || total+len(key)+size > maxForwardedTotalBytes {
				continue
			}
			total += len(key) + size
			if picked == nil {
				picked = http.Header{}
			}
			picked[key] = slices.Clone(values)
		}
	}
	if picked == nil {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), clientHeadersKey{}, picked))
}

// forwardClientHeaders sets on an upstream request the client headers its
// provider forwards. It runs before the credential is set, so the credential
// always wins even if validation were bypassed.
func forwardClientHeaders(ctx context.Context, req *http.Request, p *config.Provider) {
	if len(p.ForwardClientHeaders) == 0 {
		return
	}
	picked, _ := ctx.Value(clientHeadersKey{}).(http.Header)
	for _, name := range p.ForwardClientHeaders {
		if source, ok := ctx.Value(sourceIPContextKey{}).(requestSourceIP); ok && source.enabled && config.SourceIdentityHeader(name) {
			continue
		}
		key := http.CanonicalHeaderKey(name)
		if values := picked[key]; len(values) > 0 {
			req.Header[key] = slices.Clone(values)
		}
	}
}

// withoutClientHeaders hides the request's forwarded client headers from
// calls whose result is shared beyond the request (catalog discovery).
func withoutClientHeaders(ctx context.Context) context.Context {
	if picked, _ := ctx.Value(clientHeadersKey{}).(http.Header); picked == nil {
		return ctx
	}
	return context.WithValue(ctx, clientHeadersKey{}, http.Header(nil))
}

// forwardedCacheKey serializes the request's forwarded client headers for an
// answer cache key, in a stable order; nil when there are none.
func forwardedCacheKey(r *http.Request) []byte {
	picked, _ := r.Context().Value(clientHeadersKey{}).(http.Header)
	if len(picked) == 0 {
		return nil
	}
	names := make([]string, 0, len(picked))
	for name := range picked {
		names = append(names, name)
	}
	slices.Sort(names)
	var b strings.Builder
	b.WriteString("forwarded-client-headers")
	for _, name := range names {
		for _, v := range picked[name] {
			b.WriteString("\x00" + name + "\x00" + v)
		}
	}
	return []byte(b.String())
}

// stripRealtimeClientHeaders filters the realtime handshake, which
// relays the client's headers (a WebSocket upgrade carries feature headers
// such as OpenAI-Beta): credentials of any provider, cookies, the gateway's
// own and AWS signing headers never travel, and neither does the
// connection's own auth header.
func stripRealtimeClientHeaders(h http.Header, p *config.Provider) {
	for name := range h {
		if config.ClientCredentialHeader(name) || (p.Auth != nil && strings.EqualFold(p.Auth.Header, name)) {
			delete(h, name)
		}
	}
}
