package gateway

import (
	"context"
	"encoding/base64"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Configuring a replacement adapter is separate from activating its boot flag.
// The inverse proves that the trap is reachable, so zero calls with the flag
// off cannot be explained by a broken listener or unavailable test service.
func TestCacheDefaultsReviewRemoteAdapterDoesNotDialUntilOptIn(t *testing.T) {
	for _, kind := range []string{"redis", "memcached"} {
		t.Run(kind, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int64
			done := make(chan struct{})
			go func() {
				defer close(done)
				for {
					c, e := listener.Accept()
					if e != nil {
						return
					}
					calls.Add(1)
					_ = c.Close()
				}
			}()
			t.Cleanup(func() { _ = listener.Close(); <-done })
			t.Setenv("CACHE_DEFAULT_REVIEW_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
			t.Setenv("CACHE_DEFAULT_REVIEW_URL", "redis://"+listener.Addr().String()+"/0")
			s := cacheFixture(t)
			c := s.config.Load()
			c.Features["distributed_exact_cache"] = false
			c.CacheBackend = config.CacheBackendConfig{Backend: kind, Namespace: "review_opt_in", KeyEnv: "CACHE_DEFAULT_REVIEW_KEY", Timeout: "30ms", AllowInsecure: true}
			if kind == "redis" {
				c.CacheBackend.URLEnv = "CACHE_DEFAULT_REVIEW_URL"
			} else {
				c.CacheBackend.Addresses = []string{listener.Addr().String()}
			}
			if err = c.ValidateCacheBackend(); err != nil {
				t.Fatal("valid inactive adapter rejected", err)
			}
			s.exactCache.Store(newConfiguredExactResponseCache(c))
			t.Cleanup(s.CloseIdleConnections)
			if err = s.ValidateCacheBackend(context.Background()); err != nil || calls.Load() != 0 {
				t.Fatalf("inactive adapter performed network I/O: calls=%d err=%v", calls.Load(), err)
			}
			c.Features["distributed_exact_cache"] = true
			c.Features["exact_cache"] = false
			if err = c.ValidateCacheBackend(); err == nil {
				t.Fatal("distributed cache accepted without exact_cache prerequisite")
			}
			c.Features["exact_cache"] = true
			if err = c.ValidateCacheBackend(); err != nil {
				t.Fatal("explicit adapter prerequisites rejected", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			if err = s.ValidateCacheBackend(ctx); err == nil || calls.Load() == 0 {
				t.Fatalf("enabled inverse did not connect/fail closed: calls=%d err=%v", calls.Load(), err)
			}
		})
	}
}

func TestCacheDefaultsReviewOmittedAndExplicitMemoryNeedNoRemoteSecrets(t *testing.T) {
	for _, backend := range []string{"", "memory"} {
		s := cacheFixture(t)
		c := s.config.Load()
		c.CacheBackend = config.CacheBackendConfig{Backend: backend}
		t.Setenv("GATEWAY_CACHE_URL", "not-a-usable-remote-url")
		t.Setenv("GATEWAY_CACHE_KEY", "not-a-base64-key")
		if err := c.ValidateCacheBackend(); err != nil {
			t.Fatal("memory cache acquired remote secret dependency", err)
		}
		s.exactCache.Store(newConfiguredExactResponseCache(c))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := s.ValidateCacheBackend(ctx); err != nil {
			t.Fatal("memory startup required network I/O", err)
		}
		payload := `{"model":"public","input":"standalone synthetic"}`
		candidate, hit := prepareCache(t, s, cacheRequest(s, payload, "review-key", "review-team"), payload)
		if hit || candidate == nil {
			t.Fatal("local cache miss did not create candidate")
		}
		populateCache(t, candidate, `{"data":[{"embedding":[0.125]}]}`, nil)
		if _, hit = prepareCache(t, s, cacheRequest(s, payload, "review-key", "review-team"), payload); !hit {
			t.Fatal("standalone memory cache not functional")
		}
	}
}
