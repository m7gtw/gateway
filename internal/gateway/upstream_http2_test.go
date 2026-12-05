package gateway

import (
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// A TLS provider that speaks HTTP/2 must be reached over HTTP/2: a custom
// dialer or TLS config turns it off in net/http unless forced, and on
// HTTP/1.1 each concurrent stream needs its own connection.
func TestUpstreamClientUsesHTTP2AndMultiplexes(t *testing.T) {
	var conns atomic.Int64
	var maxStreams, current atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			w.WriteHeader(505)
			return
		}
		n := current.Add(1)
		for {
			old := maxStreams.Load()
			if n <= old || maxStreams.CompareAndSwap(old, n) {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
		current.Add(-1)
	}))
	srv.EnableHTTP2 = true
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			conns.Add(1)
		}
	}
	srv.StartTLS()
	defer srv.Close()
	// One connection allowed: only multiplexing can serve 200 at once.
	client, err := upstreamClient(config.Network{MaxConnectionsPerHost: 1})
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	client.Transport.(*http.Transport).TLSClientConfig.RootCAs = pool
	var wg sync.WaitGroup
	var failures atomic.Int64
	start := time.Now()
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := client.Get(srv.URL)
			if err != nil || resp.StatusCode != 200 || resp.ProtoMajor != 2 {
				failures.Add(1)
				return
			}
			resp.Body.Close()
		}()
	}
	wg.Wait()
	if failures.Load() != 0 {
		t.Fatalf("%d requests failed or used HTTP/1.1", failures.Load())
	}
	// net/http may race a second dial while the first connection's
	// SETTINGS arrive; 200 concurrent streams over at most two connections
	// is still only possible by multiplexing.
	if conns.Load() > 2 || maxStreams.Load() < 50 || time.Since(start) > 2*time.Second {
		t.Fatalf("connections %d, max concurrent streams %d, took %s", conns.Load(), maxStreams.Load(), time.Since(start))
	}
}
