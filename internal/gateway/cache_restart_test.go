package gateway

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/m7gtw/gateway/internal/config"
)

// restartableProxy stands between the gateway and a real Redis so a test can
// drop every connection at once, as a Redis Pod that is deleted and comes
// back does: the server closes its sockets and the client's pooled
// connections are left half-closed. With a TLS config it terminates TLS,
// as a production Redis does.
type restartableProxy struct {
	listener net.Listener
	mu       sync.Mutex
	conns    []net.Conn
}

func newRestartableProxy(t *testing.T, target string, server *tls.Config) *restartableProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if server != nil {
		listener = tls.NewListener(listener, server)
	}
	p := &restartableProxy{listener: listener}
	t.Cleanup(func() { _ = listener.Close(); p.drop() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			upstream, err := net.Dial("tcp", target)
			if err != nil {
				_ = client.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, client, upstream)
			p.mu.Unlock()
			go func() { _, _ = io.Copy(upstream, client); _ = upstream.Close() }()
			go func() { _, _ = io.Copy(client, upstream); _ = client.Close() }()
		}
	}()
	return p
}

func (p *restartableProxy) drop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		_ = c.Close()
	}
	p.conns = nil
}

// restartTLS is a self-signed server certificate for cache.local and the
// CA file that trusts it.
func restartTLS(t *testing.T) (*tls.Config, string) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "cache.local"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: []string{"cache.local"}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	pair, err := tls.X509KeyPair(certPEM, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
	if err != nil {
		t.Fatal(err)
	}
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}, caFile
}

// Measured on GKE: after the Redis Pod was deleted and came back empty,
// the first exact-cache request bypassed with backend_error and counted a
// generation error; only the next one missed and stored. A backend emptied
// under the gateway (a flush, or a restart without persistence) is a miss
// that recreates the generation marker, then a hit, with no backend error,
// over plain TCP and over TLS.
func TestExactCacheSurvivesAnEmptiedRedis(t *testing.T) {
	endpoint := os.Getenv("GATEWAY_TEST_REDIS_URL")
	if endpoint == "" {
		t.Skip("set GATEWAY_TEST_REDIS_URL for real-service integration")
	}
	for _, transport := range []string{"tcp", "tls"} {
		t.Run(transport, func(t *testing.T) {
			options, err := redis.ParseURL(endpoint)
			if err != nil {
				t.Fatal(err)
			}
			direct := redis.NewClient(options)
			defer direct.Close()
			proxied, err := url.Parse(endpoint)
			if err != nil {
				t.Fatal(err)
			}
			var trust config.CacheTLSConfig
			var server *tls.Config
			if transport == "tls" {
				var caFile string
				server, caFile = restartTLS(t)
				trust = config.CacheTLSConfig{Enabled: true, CAFile: caFile, ServerName: "cache.local"}
				proxied.Scheme = "rediss"
			}
			proxy := newRestartableProxy(t, options.Addr, server)
			proxied.Host = proxy.listener.Addr().String()
			t.Setenv("CACHE_RESTART_URL", proxied.String())
			t.Setenv("CACHE_RESTART_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
			var calls atomic.Int64
			s := varyCacheFixture(t, varyUpstream(t, "", &calls).URL)
			defer s.CloseIdleConnections()
			c := s.config.Load()
			c.Features["distributed_exact_cache"] = true
			namespace := fmt.Sprintf("restart_%s_%d", transport, time.Now().UnixNano())
			c.CacheBackend = config.CacheBackendConfig{Backend: "redis", Namespace: namespace, URLEnv: "CACHE_RESTART_URL", KeyEnv: "CACHE_RESTART_KEY", Timeout: "1s", AllowInsecure: transport == "tcp", TLS: trust}
			s.exactCache.Store(newConfiguredExactResponseCache(c))
			if err := s.ValidateCacheBackend(context.Background()); err != nil {
				t.Fatal(err)
			}
			// Only this test's namespace is removed: the service may be shared by
			// other packages running at the same time.
			empty := func() {
				t.Helper()
				ctx := context.Background()
				keys, err := direct.Keys(ctx, namespace+":*").Result()
				if err != nil || len(keys) == 0 {
					t.Fatal("namespace keys", keys, err)
				}
				if err := direct.Del(ctx, keys...).Err(); err != nil {
					t.Fatal(err)
				}
			}
			expect := func(step, want string) {
				t.Helper()
				if got := varyEmbed(s, ""); got.Code != 200 || got.Header().Get("X-Gateway-Cache") != want {
					t.Fatalf("%s: %d cache=%q, want %q", step, got.Code, got.Header().Get("X-Gateway-Cache"), want)
				}
			}
			expect("first", "miss")
			expect("second", "hit")
			// Flushed under a live connection: the marker is absent, nothing else.
			empty()
			expect("after flush", "miss")
			expect("after flush, again", "hit")
			// Restarted empty: the marker is absent and every pooled connection the
			// gateway holds was closed by the server.
			empty()
			proxy.drop()
			expect("after restart", "miss")
			expect("after restart, again", "hit")
			text := scrape(t, s)
			requireSeries(t, text,
				`gateway_exact_cache_lookups_total{result="miss",reason="none"} 3`,
				`gateway_exact_cache_lookups_total{result="hit",reason="none"} 3`,
				`gateway_exact_cache_stores_total{result="stored",reason="none"} 3`,
			)
			for _, absent := range []string{`reason="backend_error"`, "gateway_cache_backend_errors_total{"} {
				if strings.Contains(text, absent) {
					t.Errorf("emptied backend counted as an error: %s present", absent)
				}
			}
			if calls.Load() != 3 {
				t.Fatalf("upstream calls %d, want 3", calls.Load())
			}
		})
	}
}
