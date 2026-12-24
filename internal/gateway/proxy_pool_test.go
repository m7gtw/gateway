package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testwait"
)

// testForwardProxy is a minimal HTTP forward proxy: absolute-form requests
// are relayed, CONNECT is tunneled, and refuse answers CONNECT with 407.
type testForwardProxy struct {
	*httptest.Server
	hits   atomic.Int64
	refuse bool
}

func newTestForwardProxy(t *testing.T, refuse bool) *testForwardProxy {
	p := &testForwardProxy{refuse: refuse}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.hits.Add(1)
		if r.Method == http.MethodConnect {
			if p.refuse {
				w.WriteHeader(http.StatusProxyAuthRequired)
				return
			}
			upstream, err := net.Dial("tcp", r.Host)
			if err != nil {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.WriteHeader(http.StatusOK)
			conn, buffered, err := w.(http.Hijacker).Hijack()
			if err != nil {
				upstream.Close()
				return
			}
			// The server may already have read the client's first tunnel
			// bytes (the TLS ClientHello) into its buffer: reading the raw
			// conn instead lost them and failed the handshake with EOF,
			// intermittently on Linux.
			go func() { _, _ = io.Copy(upstream, buffered.Reader); upstream.Close() }()
			_, _ = io.Copy(conn, upstream)
			conn.Close()
			return
		}
		out, _ := http.NewRequest(r.Method, r.URL.String(), r.Body)
		out.Header = r.Header.Clone()
		resp, err := http.DefaultTransport.RoundTrip(out)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, v := range resp.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(resp.StatusCode)
		// Relay a streaming answer as it arrives.
		w.(http.Flusher).Flush()
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(p.Close)
	return p
}

// deadProxyURL is a local address nothing listens on: connecting fails
// before any byte of the request is written.
func deadProxyURL(t *testing.T) *url.URL {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	return &url.URL{Scheme: "http", Host: addr}
}

func testPool(t *testing.T, pool config.ProxyPool, urls ...*url.URL) *proxyPoolTransport {
	t.Helper()
	for i := range urls {
		pool.Members = append(pool.Members, config.ProxyPoolMember{ID: "m" + string(rune('a'+i)), ProxyURLEnv: "UNUSED"})
	}
	captured := config.CapturedProxyPool{Pool: pool, URLs: urls}
	copy(captured.Identity[:], []byte(t.Name()+strings.Repeat("x", 32)))
	transport := newProxyPoolTransport(&http.Transport{}, captured, 2*time.Second)
	transport.registry = &proxyPoolRegistry{members: map[string]*proxyPoolMemberHealth{}, slots: map[string]chan struct{}{}}
	t.Cleanup(transport.CloseIdleConnections)
	return transport
}

func mustURL(t *testing.T, raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestProxyPoolFailoverEjectionAndRecovery(t *testing.T) {
	var origin atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin.Add(1)
		body, _ := io.ReadAll(r.Body)
		w.Write(body)
	}))
	defer upstream.Close()
	live := newTestForwardProxy(t, false)
	pool := testPool(t, config.ProxyPool{ID: "pool", FailureThreshold: 2, CooldownSeconds: 60}, deadProxyURL(t), mustURL(t, live.URL))
	now := time.Unix(1_000_000, 0)
	pool.now = func() time.Time { return now }
	client := &http.Client{Transport: pool}
	for i := 0; i < 3; i++ {
		// A POST body is replayed on the next member: the dead member never
		// connected, so nothing was written.
		resp, err := client.Post(upstream.URL, "text/plain", strings.NewReader("payload"))
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(got) != "payload" {
			t.Fatalf("body not replayed: %q", got)
		}
	}
	dead := pool.registry.snapshot(pool.keys[0])
	// Two failures eject the dead member; the third request skips it.
	if dead.Errors != 2 || !dead.EjectedUntil.After(now) || live.hits.Load() != 3 || origin.Load() != 3 {
		t.Fatalf("dead=%+v live=%d origin=%d", dead, live.hits.Load(), origin.Load())
	}
	// After the cooldown the member is tried again on real traffic and,
	// still failing, is ejected at once.
	now = now.Add(61 * time.Second)
	resp, err := client.Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if h := pool.registry.snapshot(pool.keys[0]); h.Errors != 3 || !h.EjectedUntil.After(now) {
		t.Fatalf("recovery probe %+v", h)
	}
}

func TestProxyPoolRefusesWithoutDirectEgress(t *testing.T) {
	var origin atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { origin.Add(1) }))
	defer upstream.Close()
	pool := testPool(t, config.ProxyPool{ID: "pool"}, deadProxyURL(t), deadProxyURL(t))
	_, err := (&http.Client{Transport: pool}).Get(upstream.URL)
	var unavailable *proxyPoolUnavailable
	if !errors.As(err, &unavailable) || unavailable.saturated || !providerNotSent(err) || !networkUnavailable(err) {
		t.Fatalf("expected a not-sent pool refusal, got %v", err)
	}
	if origin.Load() != 0 {
		t.Fatal("request reached the origin without a proxy")
	}
}

func TestProxyPoolTLSConnectFailoverAndRefusal(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "tls-ok") }))
	defer upstream.Close()
	refusing := newTestForwardProxy(t, true)
	live := newTestForwardProxy(t, false)
	base := upstream.Client().Transport.(*http.Transport).Clone()
	pool := config.CapturedProxyPool{Pool: config.ProxyPool{ID: "tls", Members: []config.ProxyPoolMember{{ID: "refusing"}, {ID: "live"}}}, URLs: []*url.URL{mustURL(t, refusing.URL), mustURL(t, live.URL)}}
	copy(pool.Identity[:], []byte("tls-pool-identity-0123456789abcdef"))
	transport := newProxyPoolTransport(base, pool, 2*time.Second)
	transport.registry = &proxyPoolRegistry{members: map[string]*proxyPoolMemberHealth{}, slots: map[string]chan struct{}{}}
	defer transport.CloseIdleConnections()
	resp, err := (&http.Client{Transport: transport}).Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	// A CONNECT refused by the proxy (407) never produced a connection, so
	// the next member carries the request.
	if string(body) != "tls-ok" || refusing.hits.Load() != 1 || live.hits.Load() != 1 {
		t.Fatalf("body=%q refusing=%d live=%d", body, refusing.hits.Load(), live.hits.Load())
	}
}

func TestProxyPoolRoundRobinAndBoundedInFlight(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hold" {
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			testwait.Hold(t, r, release, "release")
		}
	}))
	defer upstream.Close()
	a, b := newTestForwardProxy(t, false), newTestForwardProxy(t, false)
	pool := testPool(t, config.ProxyPool{ID: "rr", Strategy: "round_robin", MaxInFlight: 1}, mustURL(t, a.URL), mustURL(t, b.URL))
	client := &http.Client{Transport: pool}
	for i := 0; i < 4; i++ {
		resp, err := client.Get(upstream.URL)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if a.hits.Load() != 2 || b.hits.Load() != 2 {
		t.Fatalf("round robin a=%d b=%d", a.hits.Load(), b.hits.Load())
	}
	// A streaming response holds its slot until its body closes.
	held, err := client.Get(upstream.URL + "/hold")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Get(upstream.URL)
	var unavailable *proxyPoolUnavailable
	if !errors.As(err, &unavailable) || !unavailable.saturated {
		t.Fatalf("expected saturation, got %v", err)
	}
	close(release)
	held.Body.Close()
	resp, err := client.Get(upstream.URL)
	if err != nil {
		t.Fatal("slot not released", err)
	}
	resp.Body.Close()
}

// A body that cannot be replayed is never sent through a second member.
func TestProxyPoolUnreplayableBodyIsNotRetried(t *testing.T) {
	live := newTestForwardProxy(t, false)
	pool := testPool(t, config.ProxyPool{ID: "nobody"}, deadProxyURL(t), mustURL(t, live.URL))
	req, _ := http.NewRequest("POST", "http://example.invalid/", io.NopCloser(bytes.NewReader([]byte("x"))))
	req.GetBody = nil
	_, err := pool.RoundTrip(req)
	if !errors.As(err, new(*proxyPoolUnavailable)) || live.hits.Load() != 0 {
		t.Fatalf("unreplayable body: %v live=%d", err, live.hits.Load())
	}
}

// End to end: a provider whose profile requires a pool reaches its origin
// through a member, and refuses with 503 when pools are off or every member
// is down, without calling the origin.
func TestProxyPoolProviderEndToEnd(t *testing.T) {
	var origin atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin.Add(1)
		io.WriteString(w, `{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer upstream.Close()
	live := newTestForwardProxy(t, false)
	t.Setenv("PROXY_POOL_DEAD", deadProxyURL(t).String())
	t.Setenv("PROXY_POOL_LIVE", live.URL)
	for _, tc := range []struct {
		name    string
		members []config.ProxyPoolMember
		flag    bool
		code    int
		reached bool
	}{
		{"failover", []config.ProxyPoolMember{{ID: "dead", ProxyURLEnv: "PROXY_POOL_DEAD"}, {ID: "live", ProxyURLEnv: "PROXY_POOL_LIVE"}}, true, 200, true},
		{"all_down", []config.ProxyPoolMember{{ID: "dead", ProxyURLEnv: "PROXY_POOL_DEAD"}}, true, 503, false},
		{"flag_off", []config.ProxyPoolMember{{ID: "live", ProxyURLEnv: "PROXY_POOL_LIVE"}}, false, 503, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, hits := origin.Load(), live.hits.Load()
			s := proxyPoolServer(t, upstream.URL+"/v1", config.ProxyPool{ID: "egress-" + strings.ReplaceAll(tc.name, "_", "-"), Members: tc.members}, tc.flag)
			got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
			if got.Code != tc.code || (origin.Load() > before) != tc.reached {
				t.Fatalf("code=%d body=%s origin=%d", got.Code, got.Body.String(), origin.Load()-before)
			}
			if tc.code == 503 && !strings.Contains(got.Body.String(), "provider_proxy_pool_unavailable") {
				t.Fatalf("refusal code: %s", got.Body.String())
			}
			if tc.name == "flag_off" && live.hits.Load() != hits {
				t.Fatal("flag off still used the pool")
			}
		})
	}
}

// A member that accepts TCP and never answers CONNECT is cut at the
// connect timeout, counted against its health and failed over.
func TestProxyPoolHungMemberFailsOver(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	defer upstream.Close()
	hung, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer hung.Close()
	var held []net.Conn
	var mu sync.Mutex
	go func() {
		for {
			c, err := hung.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	defer func() {
		mu.Lock()
		for _, c := range held {
			c.Close()
		}
		mu.Unlock()
	}()
	live := newTestForwardProxy(t, false)
	base := upstream.Client().Transport.(*http.Transport).Clone()
	// One connection per member: the second request waits for the first
	// tunnel to be idle instead of racing it with a second CONNECT.
	pool := config.CapturedProxyPool{Pool: config.ProxyPool{ID: "hung", FailureThreshold: 1, MaxConnectionsPerMember: 1, Members: []config.ProxyPoolMember{{ID: "hung"}, {ID: "live"}}}, URLs: []*url.URL{{Scheme: "http", Host: hung.Addr().String()}, mustURL(t, live.URL)}}
	copy(pool.Identity[:], []byte("hung-pool-identity-0123456789abcdef"))
	transport := newProxyPoolTransport(base, pool, 150*time.Millisecond)
	transport.registry = &proxyPoolRegistry{members: map[string]*proxyPoolMemberHealth{}, slots: map[string]chan struct{}{}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	for i := 0; i < 2; i++ {
		resp, err := client.Get(upstream.URL)
		if err != nil {
			t.Fatal(err)
		}
		// A body read to its end returns the tunnel to the idle pool.
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	h := transport.registry.snapshot(transport.keys[0])
	// One timeout ejects the hung member; the second request skips it.
	// The live tunnel is kept alive, so one CONNECT carries both requests.
	if h.Errors != 1 || h.EjectedUntil.IsZero() || live.hits.Load() != 1 {
		t.Fatalf("hung=%+v live=%d", h, live.hits.Load())
	}
}

// A CONNECT refused for the destination (502 here) belongs to the
// provider, not the member: it is failed over but never ejects a member
// other providers rely on.
func TestProxyPoolDestinationRefusalDoesNotEject(t *testing.T) {
	live := newTestForwardProxy(t, false)
	pool := testPool(t, config.ProxyPool{ID: "dest", FailureThreshold: 1}, mustURL(t, live.URL))
	// Nothing listens on this destination: the proxy answers CONNECT 502.
	dead := deadProxyURL(t)
	for i := 0; i < 3; i++ {
		_, err := (&http.Client{Transport: pool}).Get("https://" + dead.Host + "/")
		if !errors.As(err, new(*proxyPoolUnavailable)) {
			t.Fatalf("expected a not-sent refusal, got %v", err)
		}
	}
	if h := pool.registry.snapshot(pool.keys[0]); h.Errors != 0 || !h.EjectedUntil.IsZero() {
		t.Fatalf("destination failure ejected the member: %+v", h)
	}
	// The 407 of an authenticating proxy is the member's own fault.
	refusing := newTestForwardProxy(t, true)
	auth := testPool(t, config.ProxyPool{ID: "auth", FailureThreshold: 1}, mustURL(t, refusing.URL))
	_, _ = (&http.Client{Transport: auth}).Get("https://" + dead.Host + "/")
	if h := auth.registry.snapshot(auth.keys[0]); h.Errors != 1 {
		t.Fatalf("407 not counted: %+v", h)
	}
}

// The status view names members and health only: never URLs, hosts,
// credentials or reference names.
func TestProxyPoolStatusesRedactMaterial(t *testing.T) {
	t.Setenv("PROXY_POOL_STATUS_A", "http://status-user:status-secret@proxy-host.internal:3128")
	c := &config.Config{ProxyPools: []config.ProxyPool{{ID: "status", Members: []config.ProxyPoolMember{{ID: "ma", ProxyURLEnv: "PROXY_POOL_STATUS_A"}}}}, Providers: []config.Provider{{ID: "p", Network: &config.ProviderNetwork{ProxyPool: "status"}}}}
	if err := c.CaptureProxyPools(); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(proxyPoolStatuses(c, time.Now()))
	for _, secret := range []string{"status-user", "status-secret", "proxy-host", "PROXY_POOL_STATUS_A", "3128"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("status leaked %q: %s", secret, raw)
		}
	}
	if !strings.Contains(string(raw), `"authenticated":true`) || !strings.Contains(string(raw), `"providers":["p"]`) {
		t.Fatalf("status %s", raw)
	}
}

func proxyPoolServer(t *testing.T, base string, pool config.ProxyPool, flag bool) *Server {
	t.Helper()
	t.Setenv("TEST_PROVIDER_KEY", "upstream-secret")
	hash := sha256.Sum256([]byte(testToken))
	// Pools are boot trust: New captures them with the provider profiles.
	c := &config.Config{Version: 1, Features: map[string]bool{"chat_completions": true, "provider_network": true, "proxy_pools": flag}, ProxyPools: []config.ProxyPool{pool}, Keys: []config.Key{{ID: "test", Team: "platform", Principal: "app", Kind: "service_account", SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}}}, Providers: []config.Provider{{ID: "a", Protocol: "openai", BaseURL: base, APIKeyEnv: "TEST_PROVIDER_KEY", Network: &config.ProviderNetwork{ProxyPool: pool.ID}}}, Models: []config.Model{{ID: "public", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "upstream-model"}}}}}
	addTestTextPrices(c, "a", "upstream-model")
	s := New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(s.CloseIdleConnections)
	if err := s.ValidateNetwork(); err != nil {
		t.Fatal(err)
	}
	return s
}
