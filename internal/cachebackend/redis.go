package cachebackend

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/securefile"
	"github.com/redis/go-redis/v9"
)

func tlsConfig(cfg config.CacheTLSConfig) (*tls.Config, error) {
	t := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: cfg.ServerName}
	if cfg.CAFile != "" || len(cfg.CAPEM) > 0 {
		data := cfg.CAPEM
		if cfg.CAFile != "" {
			var err error
			if data, err = securefile.Read(cfg.CAFile, 1<<20); err != nil {
				return nil, tlsFileError(err)
			}
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(data) {
			return nil, ErrUnavailable
		}
		t.RootCAs = pool
	}
	if cfg.CertFile != "" {
		certPEM, err := securefile.Read(cfg.CertFile, 1<<20)
		if err != nil {
			return nil, tlsFileError(err)
		}
		keyPEM, err := securefile.Read(cfg.KeyFile, 1<<20)
		if err != nil {
			return nil, tlsFileError(err)
		}
		cert, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			return nil, ErrUnavailable
		}
		t.Certificates = []tls.Certificate{cert}
	}
	return t, nil
}

// tlsFileError keeps the backend's opaque failure, but says why a file whose
// access control lets untrusted accounts change it was refused.
func tlsFileError(err error) error {
	if errors.Is(err, securefile.ErrUnsafe) {
		return fmt.Errorf("%w: TLS file: %w", ErrUnavailable, err)
	}
	return ErrUnavailable
}

type redisTransport struct {
	client *redis.Client
	// options builds the one-off client of a retry (see idempotent).
	options  redis.Options
	maxValue int
}

func newRedis(cfg config.CacheBackendConfig) (transport, error) {
	options, err := redisOptions(cfg, cfg.BodyLimit()+1024, 64)
	if err != nil {
		return nil, err
	}
	pristine := *options
	return &redisTransport{client: redis.NewClient(options), options: pristine, maxValue: cfg.BodyLimit() + 1024}, nil
}

// newRedisClient builds a client whose replies are framed against
// maxValue before the decoder allocates.
func newRedisClient(cfg config.CacheBackendConfig, maxValue, maxAggregate int) (*redis.Client, error) {
	options, err := redisOptions(cfg, maxValue, maxAggregate)
	if err != nil {
		return nil, err
	}
	return redis.NewClient(options), nil
}

// dialFailure marks an error from dialing a new connection (TCP or the TLS
// handshake), so a retry never follows one: it is the server refusing, not
// a pooled connection gone stale.
type dialFailure struct{ err error }

func (d dialFailure) Error() string { return d.err.Error() }
func (d dialFailure) Unwrap() error { return d.err }

func redisOptions(cfg config.CacheBackendConfig, maxValue, maxAggregate int) (*redis.Options, error) {
	options, err := redis.ParseURL(cfg.RedisURL())
	if err != nil {
		return nil, ErrUnavailable
	}
	options.MaxRetries = -1
	options.DialerRetries = 1
	options.MaxActiveConns = cfg.ConcurrencyLimit()
	options.MaxConcurrentDials = cfg.ConcurrencyLimit()
	options.PoolSize = cfg.ConcurrencyLimit()
	options.MinIdleConns = 0
	options.MaxIdleConns = cfg.ConcurrencyLimit()
	options.PoolTimeout = cfg.Duration()
	options.DialTimeout = cfg.Duration()
	options.ReadTimeout = cfg.Duration()
	options.WriteTimeout = cfg.Duration()
	options.ContextTimeoutEnabled = true
	if cfg.TLS.Enabled || options.TLSConfig != nil {
		options.TLSConfig, err = tlsConfig(cfg.TLS)
		if err != nil {
			return nil, err
		}
	}
	dialer := &net.Dialer{Timeout: cfg.Duration()}
	options.Dialer = func(ctx context.Context, network, address string) (net.Conn, error) {
		var conn net.Conn
		var err error
		if options.TLSConfig != nil {
			td := &tls.Dialer{NetDialer: dialer, Config: options.TLSConfig}
			conn, err = td.DialContext(ctx, network, address)
		} else {
			conn, err = dialer.DialContext(ctx, network, address)
		}
		if err != nil {
			return nil, dialFailure{err}
		}
		return boundedListConn(conn, "redis", maxValue, maxAggregate), nil
	}
	return options, nil
}

// staleConnection is a failure of a connection that was open: the server
// closed or reset it (a Redis restart, a Pod deleted and back), so the
// command never ran or its reply was lost. Not a reply from Redis (an ACL or
// script error), not a dial or TLS handshake failure, and not a timeout: a
// timeout has already spent the operation's deadline, and a paused server
// must not cost twice the wait.
func staleConnection(err error) bool {
	var dial dialFailure
	var reply redis.Error
	if err == nil || errors.As(err, &dial) || errors.As(err, &reply) {
		return false
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) || errors.Is(err, net.ErrClosed)
}

// idempotent runs a command that can run twice with the same effect (a
// bounded read, SET NX) and, when its pooled connection turns out stale,
// once more on a connection dialed for it. After a restart every idle
// connection may be stale; the pool's own check spots a closed plain-TCP
// socket (checkableReplyConn) but cannot look under TLS, so without this the
// first lookup on each one was a bypass counted as a backend error. The
// retry's client keeps no connection: a second pooled one could be stale
// too. A failure of the retry is returned and counted as before. CAS and
// slot writes never come here.
func (t *redisTransport) idempotent(ctx context.Context, run func(*redis.Client) error) error {
	err := run(t.client)
	if !staleConnection(err) || ctx.Err() != nil {
		return err
	}
	options := t.options
	options.PoolSize, options.MaxActiveConns, options.MaxConcurrentDials, options.MaxIdleConns = 1, 1, 1, 1
	fresh := redis.NewClient(&options)
	defer func() { _ = fresh.Close() }()
	return run(fresh)
}

func (t *redisTransport) get(ctx context.Context, key string) ([]byte, error) {
	var v []byte
	e := t.idempotent(ctx, func(c *redis.Client) error {
		var err error
		v, err = c.GetRange(ctx, key, 0, int64(t.maxValue)).Bytes()
		return err
	})
	if errors.Is(e, redis.Nil) || e == nil && len(v) == 0 {
		return nil, errMissing
	}
	if len(v) > t.maxValue {
		return nil, ErrUnavailable
	}
	return v, e
}
func (t *redisTransport) add(ctx context.Context, key string, value []byte) (bool, error) {
	var ok bool
	err := t.idempotent(ctx, func(c *redis.Client) error {
		var err error
		ok, err = c.SetNX(ctx, key, value, 0).Result()
		return err
	})
	return ok, err
}

var compareScript = redis.NewScript(`if redis.call('GET',KEYS[1]) == ARGV[1] then redis.call('SET',KEYS[1],ARGV[2]);return 1 else return 0 end`)

func (t *redisTransport) compare(ctx context.Context, key string, old, new []byte) (bool, error) {
	n, e := compareScript.Run(ctx, t.client, []string{key}, old, new).Int()
	return n == 1, e
}
func (t *redisTransport) set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return t.client.Set(ctx, key, value, ttl).Err()
}
func (t *redisTransport) ping(ctx context.Context) error { return t.client.Ping(ctx).Err() }
func (t *redisTransport) close() error                   { return t.client.Close() }
