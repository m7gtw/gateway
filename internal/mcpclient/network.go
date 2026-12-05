package mcpclient

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

var ErrTrust = errors.New("MCP destination is outside boot trust")

type NetworkPolicy struct {
	AllowedOrigins      []string
	AllowedPrivateCIDRs []string
	AllowLoopbackHTTP   bool
}

var forbiddenNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"),
}

func (p NetworkPolicy) allowsIP(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.Zone() != "" || a.IsUnspecified() || a.IsMulticast() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() {
		return false
	}
	if a.IsLoopback() {
		return p.AllowLoopbackHTTP
	}
	for _, prefix := range forbiddenNetworks {
		if prefix.Contains(a) {
			return false
		}
	}
	if a.IsPrivate() {
		for _, raw := range p.AllowedPrivateCIDRs {
			prefix, e := netip.ParsePrefix(raw)
			if e == nil && prefix.Contains(a) {
				return true
			}
		}
		return false
	}
	return a.IsGlobalUnicast() && (a.Is4() || netip.MustParsePrefix("2000::/3").Contains(a))
}

// NewHTTPClient validates every DNS answer and dials a validated address directly.
// This prevents a second DNS resolution from rebinding the connection.
func NewHTTPClient(endpoint string, p NetworkPolicy) (*http.Client, error) {
	return newHTTPClient(endpoint, p, net.DefaultResolver.LookupNetIP, (&net.Dialer{Timeout: 5 * time.Second}).DialContext)
}
func newHTTPClient(endpoint string, p NetworkPolicy, lookup func(context.Context, string, string) ([]netip.Addr, error), dial func(context.Context, string, string) (net.Conn, error)) (*http.Client, error) {
	u, e := url.Parse(endpoint)
	if e != nil || u == nil || u.User != nil || u.Hostname() == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" || strings.ContainsAny(endpoint, "\\\r\n") {
		return nil, ErrTrust
	}
	allowed := false
	for _, o := range p.AllowedOrigins {
		if o == u.Scheme+"://"+u.Host {
			allowed = true
		}
	}
	if !allowed {
		return nil, ErrTrust
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && p.AllowLoopbackHTTP && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback())) {
		return nil, ErrTrust
	}
	tr := &http.Transport{Proxy: nil, MaxIdleConns: 1, MaxIdleConnsPerHost: 1, MaxConnsPerHost: 1, IdleConnTimeout: time.Second, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 30 * time.Second, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, ServerName: u.Hostname()}}
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, e := net.SplitHostPort(address)
		if e != nil || host != u.Hostname() {
			return nil, ErrTrust
		}
		expected := u.Port()
		if expected == "" {
			if u.Scheme == "https" {
				expected = "443"
			} else {
				expected = "80"
			}
		}
		if port != expected {
			return nil, ErrTrust
		}
		ips, e := lookup(ctx, "ip", host)
		if e != nil || len(ips) == 0 || len(ips) > 32 {
			return nil, ErrTrust
		}
		for _, ip := range ips {
			if !p.allowsIP(ip) {
				return nil, ErrTrust
			}
		}
		return dial(ctx, network, net.JoinHostPort(ips[0].String(), port))
	}
	return &http.Client{Transport: tr, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}

// DialGuarded resolves host, rejects the destination unless every answer is
// allowed, and dials the first validated address directly (no second lookup).
func DialGuarded(ctx context.Context, host, port string, p NetworkPolicy) (net.Conn, error) {
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 || len(ips) > 32 {
		return nil, ErrTrust
	}
	for _, ip := range ips {
		if !p.allowsIP(ip) {
			return nil, ErrTrust
		}
	}
	return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(ips[0].String(), port))
}
