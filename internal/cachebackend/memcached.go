package cachebackend

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/bradfitz/gomemcache/memcache"
	"github.com/m7gtw/gateway/internal/config"
)

type memcachedTransport struct {
	client      *memcache.Client
	mu          sync.Mutex
	connections []net.Conn
	stop        func() bool
}

func newMemcached(ctx context.Context, cfg config.CacheBackendConfig) (transport, error) {
	t := &memcachedTransport{client: memcache.New(cfg.Addresses...)}
	t.client.Timeout = cfg.Duration()
	t.client.MaxIdleConns = 1
	dialer := &net.Dialer{Timeout: cfg.Duration()}
	var td *tls.Dialer
	if cfg.TLS.Enabled {
		tc, err := tlsConfig(cfg.TLS)
		if err != nil {
			return nil, err
		}
		td = &tls.Dialer{NetDialer: dialer, Config: tc}
	}
	t.client.DialContext = func(_ context.Context, network, address string) (net.Conn, error) {
		var conn net.Conn
		var err error
		if td != nil {
			conn, err = td.DialContext(ctx, network, address)
		} else {
			conn, err = dialer.DialContext(ctx, network, address)
		}
		if err != nil {
			return nil, err
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		if ctx.Err() != nil {
			_ = conn.Close()
			return nil, ctx.Err()
		}
		conn = boundedConn(conn, "memcached", cfg.BodyLimit()+1024)
		t.connections = append(t.connections, conn)
		return conn, nil
	}
	t.stop = context.AfterFunc(ctx, func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		for _, conn := range t.connections {
			_ = conn.Close()
		}
	})
	return t, nil
}
func (t *memcachedTransport) get(ctx context.Context, key string) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	v, e := t.client.Get(key)
	if errors.Is(e, memcache.ErrCacheMiss) {
		return nil, errMissing
	}
	if e != nil {
		return nil, e
	}
	return v.Value, nil
}
func (t *memcachedTransport) add(ctx context.Context, key string, v []byte) (bool, error) {
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	e := t.client.Add(&memcache.Item{Key: key, Value: v})
	if errors.Is(e, memcache.ErrNotStored) {
		return false, nil
	}
	return e == nil, e
}
func (t *memcachedTransport) compare(ctx context.Context, key string, old, new []byte) (bool, error) {
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	item, e := t.client.Get(key)
	if errors.Is(e, memcache.ErrCacheMiss) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	if string(item.Value) != string(old) {
		return false, nil
	}
	item.Value = new
	e = t.client.CompareAndSwap(item)
	if errors.Is(e, memcache.ErrCASConflict) || errors.Is(e, memcache.ErrNotStored) {
		return false, nil
	}
	return e == nil, e
}
func (t *memcachedTransport) set(ctx context.Context, key string, v []byte, ttl time.Duration) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if ttl <= 0 {
		return nil
	}
	// Memcached counts a relative expiration on its own whole-second
	// clock: an item stored with N is gone once that clock has ticked N
	// times, which can be N-1 seconds and a fraction after the write, so a
	// one-second item could vanish before it was read back (the boot and
	// health checks' probe). The extra second makes every item live at
	// least its TTL; the expiry encoded in an entry still ends its hits on
	// time (Get), and the probe is a single key.
	seconds := int32((ttl+time.Second-1)/time.Second) + 1 // #nosec G115 -- Set bounds the expiry to five minutes
	return t.client.Set(&memcache.Item{Key: key, Value: v, Expiration: seconds})
}
func (t *memcachedTransport) ping(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return t.client.Ping()
}
func (t *memcachedTransport) close() error {
	t.stop()
	t.mu.Lock()
	for _, conn := range t.connections {
		_ = conn.Close()
	}
	t.mu.Unlock()
	return t.client.Close()
}
