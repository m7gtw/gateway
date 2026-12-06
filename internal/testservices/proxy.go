package testservices

import (
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Proxy is a TCP relay a test owns between its client and one of the
// fixture's services, to make that service far away, unreachable or lost
// while the test runs, and to count the client's round trips. It listens on
// a loopback port of its own and closes everything it opened when the test
// ends.
type Proxy struct {
	target   string
	listener net.Listener
	delay    atomic.Int64
	refusing atomic.Bool
	trips    atomic.Int64
	mu       sync.Mutex
	conns    map[net.Conn]bool
	wg       sync.WaitGroup
}

// NewProxy relays to the service at target (host:port).
func NewProxy(t testing.TB, target string) *Proxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &Proxy{target: target, listener: listener, conns: map[net.Conn]bool{}}
	p.wg.Add(1)
	go p.accept()
	t.Cleanup(p.close)
	return p
}

// DatabaseURL returns databaseURL with its host replaced by the proxy's.
func (p *Proxy) DatabaseURL(t testing.TB, databaseURL string) string {
	t.Helper()
	u, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("database URL invalid")
	}
	u.Host = p.listener.Addr().String()
	return u.String()
}

// Target is the host:port of a database URL, for NewProxy.
func Target(t testing.TB, databaseURL string) string {
	t.Helper()
	u, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("database URL invalid")
	}
	return u.Host
}

// SetDelay holds each round trip of the client for d before it reaches the
// service, as a database that many milliseconds away would.
func (p *Proxy) SetDelay(d time.Duration) { p.delay.Store(int64(d)) }

// Cut closes every relayed connection now and refuses new ones until Restore,
// as a database that restarts or a network that drops does.
func (p *Proxy) Cut() {
	p.refusing.Store(true)
	p.mu.Lock()
	for c := range p.conns {
		_ = c.Close()
	}
	p.mu.Unlock()
}

// Restore accepts connections again after Cut.
func (p *Proxy) Restore() { p.refusing.Store(false) }

// RoundTrips counts the times a client sent something after the service
// last answered it (its first message on a connection included): one per
// request the client waited for, however many statements it pipelined.
func (p *Proxy) RoundTrips() int64 { return p.trips.Load() }

// ResetRoundTrips starts the count again from zero.
func (p *Proxy) ResetRoundTrips() { p.trips.Store(0) }

func (p *Proxy) accept() {
	defer p.wg.Done()
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		if p.refusing.Load() {
			_ = client.Close()
			continue
		}
		server, err := net.Dial("tcp", p.target)
		if err != nil {
			_ = client.Close()
			continue
		}
		if !p.track(client, server) {
			return
		}
		var answered atomic.Bool
		answered.Store(true)
		p.wg.Add(2)
		go func() {
			defer p.wg.Done()
			p.relay(server, client, func() {
				if answered.Swap(false) {
					p.trips.Add(1)
					// Simulated distance, not synchronization.
					if d := time.Duration(p.delay.Load()); d > 0 {
						latency := time.NewTimer(d)
						<-latency.C
					}
				}
			})
		}()
		go func() {
			defer p.wg.Done()
			p.relay(client, server, func() { answered.Store(true) })
		}()
	}
}

// track records a relayed pair; false when the proxy is closing.
func (p *Proxy) track(conns ...net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conns == nil {
		for _, c := range conns {
			_ = c.Close()
		}
		return false
	}
	for _, c := range conns {
		p.conns[c] = true
	}
	return true
}

// relay copies from src to dst, calling before ahead of each chunk, and
// closes both ends when either side ends.
func (p *Proxy) relay(dst, src net.Conn, before func()) {
	defer func() {
		_ = dst.Close()
		_ = src.Close()
		p.mu.Lock()
		if p.conns != nil {
			delete(p.conns, dst)
			delete(p.conns, src)
		}
		p.mu.Unlock()
	}()
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			before()
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			// io.EOF or a closed connection: the relay ends either way.
			return
		}
	}
}

func (p *Proxy) close() {
	_ = p.listener.Close()
	p.mu.Lock()
	for c := range p.conns {
		_ = c.Close()
	}
	p.conns = nil
	p.mu.Unlock()
	p.wg.Wait()
}
