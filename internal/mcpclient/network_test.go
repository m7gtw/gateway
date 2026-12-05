package mcpclient

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"
)

func TestNetworkDeniesSpecialAndMixedDNSBeforeDial(t *testing.T) {
	p := NetworkPolicy{AllowedOrigins: []string{"https://mcp.example"}, AllowedPrivateCIDRs: []string{"10.0.0.0/8"}}
	for _, raw := range []string{"127.0.0.1", "169.254.169.254", "100.100.100.200", "0.0.0.0", "::1", "fe80::1", "224.0.0.1", "2001:db8::1", "64:ff9b::a00:1", "192.168.1.1"} {
		if p.allowsIP(netip.MustParseAddr(raw)) {
			t.Fatalf("allowed %s", raw)
		}
	}
	if !p.allowsIP(netip.MustParseAddr("10.2.3.4")) || !p.allowsIP(netip.MustParseAddr("8.8.8.8")) {
		t.Fatal("explicit private/public denied")
	}
	var dialed atomic.Int32
	client, e := newHTTPClient("https://mcp.example/mcp", p, func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("169.254.169.254")}, nil
	}, func(context.Context, string, string) (net.Conn, error) { dialed.Add(1); return nil, ErrTrust })
	if e != nil {
		t.Fatal(e)
	}
	if _, e = client.Get("https://mcp.example/mcp"); e == nil || dialed.Load() != 0 {
		t.Fatal("mixed DNS was dialed")
	}
}
func TestNetworkPinsResolvedIPWithoutSecondLookup(t *testing.T) {
	lookups := 0
	var address string
	client, e := newHTTPClient("https://mcp.example:8443/mcp", NetworkPolicy{AllowedOrigins: []string{"https://mcp.example:8443"}}, func(context.Context, string, string) ([]netip.Addr, error) {
		lookups++
		return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
	}, func(_ context.Context, _ string, a string) (net.Conn, error) { address = a; return nil, ErrTrust })
	if e != nil {
		t.Fatal(e)
	}
	_, _ = client.Get("https://mcp.example:8443/mcp")
	if lookups != 1 || address != "8.8.8.8:8443" {
		t.Fatal(lookups, address)
	}
	for _, raw := range []string{"https://other.example/mcp", "http://mcp.example/mcp", "https://u:p@mcp.example/mcp", "https://mcp.example/mcp?token=x"} {
		if _, e := NewHTTPClient(raw, NetworkPolicy{AllowedOrigins: []string{"https://mcp.example"}}); e == nil {
			t.Fatalf("trusted %s", raw)
		}
	}
	var _ http.RoundTripper = client.Transport
}

// The header wait must not cut the 30-second operation short; at
// 10 s a slow tool failed with a generic error long before its deadline.
func TestNetworkHeaderWaitCoversTheOperationBudget(t *testing.T) {
	c, e := NewHTTPClient("http://127.0.0.1:1", NetworkPolicy{AllowedOrigins: []string{"http://127.0.0.1:1"}, AllowLoopbackHTTP: true})
	if e != nil {
		t.Fatal(e)
	}
	if tr, ok := c.Transport.(*http.Transport); !ok || tr.ResponseHeaderTimeout < 30*time.Second {
		t.Fatalf("header wait %v", c.Transport)
	}
}
