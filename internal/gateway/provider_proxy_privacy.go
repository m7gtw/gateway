package gateway

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

// Proxy-generated Basic auth is added inside net/http, outside req.Header.
// Whole error bodies/headers are withheld independent of password entropy or
// reflected payload, so this boundary cannot become a credential guess oracle.
type providerProxyPrivacyTransport struct {
	base     http.RoundTripper
	proxy    func(*http.Request) (*url.URL, error)
	protocol string
}
type providerProxyTransportError struct{ cause error }

func (e *providerProxyTransportError) Error() string { return "provider proxy transport unavailable" }
func (e *providerProxyTransportError) Unwrap() error { return e.cause }
func (e *providerProxyTransportError) Timeout() bool {
	var n net.Error
	return errors.As(e.cause, &n) && n.Timeout()
}
func (e *providerProxyTransportError) Temporary() bool {
	var n interface{ Temporary() bool }
	return errors.As(e.cause, &n) && n.Temporary()
}
func (t *providerProxyPrivacyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	proxy, err := t.proxy(req)
	if err != nil {
		return nil, &providerNetworkUnavailable{}
	}
	protected := proxy != nil && proxy.User != nil
	resp, err := t.base.RoundTrip(req)
	if !protected {
		return resp, err
	}
	if err != nil {
		return nil, &providerProxyTransportError{cause: err}
	}
	refusedUpgrade := strings.EqualFold(req.Header.Get("Upgrade"), "websocket") && resp.StatusCode != http.StatusSwitchingProtocols
	if resp.StatusCode >= 300 || refusedUpgrade {
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
		resp.Header = make(http.Header)
		resp.Trailer = nil
		resp.Header.Set("Content-Type", "application/json")
		resp.ContentLength = -1
		resp.Uncompressed = false
		resp.Status = fmt.Sprintf("%d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
		const message = "The authenticated proxy error answer is withheld; the gateway log has the request ID (provider_proxy_error_withheld)"
		resp.Body = io.NopCloser(bytes.NewReader(withheldProviderErrorBody(t.protocol, resp.StatusCode, message, "provider_proxy_error_withheld")))
	}
	return resp, nil
}
func (t *providerProxyPrivacyTransport) CloseIdleConnections() {
	if c, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}
func proxySafeProviderClient(client *http.Client, p *config.Provider) *http.Client {
	v := *client
	v.Transport = &providerProxyPrivacyTransport{base: client.Transport, proxy: p.Network.Proxy, protocol: p.Protocol}
	return &v
}

// The inherited case observes ONLY our successfully constructed normal/forced
// transport's captured Proxy function. It never resolves the ENV a second time
// or changes the dedicated legacy catalog client / opaque custom factories.
func (s *Server) globalProviderPrivacyClient(client *http.Client, protocol string) *http.Client {
	transport, ok := client.Transport.(*http.Transport)
	if !ok || transport == nil || (transport != s.networkBoot.normal && transport != s.networkBoot.forced) || transport.Proxy == nil {
		return client
	}
	v := *client
	v.Transport = &providerProxyPrivacyTransport{base: transport, proxy: transport.Proxy, protocol: protocol}
	return &v
}
