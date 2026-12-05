package gateway

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestRemoteExactCacheRealHTTPReplicasAuthorizationAndPurge(t *testing.T) {
	for _, kind := range []string{"redis", "memcached"} {
		t.Run(kind, func(t *testing.T) {
			endpointEnv := "GATEWAY_TEST_REDIS_URL"
			if kind == "memcached" {
				endpointEnv = "GATEWAY_TEST_MEMCACHED_ADDRESS"
			}
			endpoint := os.Getenv(endpointEnv)
			if endpoint == "" {
				t.Skip("set " + endpointEnv + " for real-service HTTP integration")
			}
			t.Setenv("GATEWAY_CACHE_TEST_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
			backend := config.CacheBackendConfig{Backend: kind, Namespace: fmt.Sprintf("http_%s_%d", kind, time.Now().UnixNano()), KeyEnv: "GATEWAY_CACHE_TEST_KEY", Timeout: "1s", AllowInsecure: true}
			if kind == "redis" {
				backend.URLEnv = endpointEnv
			} else {
				backend.Addresses = []string{endpoint}
			}
			first := cacheFixture(t)
			editLiveConfig(first, func(cfg *liveConfig) { cfg.CacheBackend = backend })
			editLiveConfig(first, func(cfg *liveConfig) { cfg.Features["distributed_exact_cache"] = true })
			first.exactCache.Store(newConfiguredExactResponseCache(first.config.Load()))
			defer first.CloseIdleConnections()
			next, err := cloneConfig(first.config.Load())
			if err != nil {
				t.Fatal(err)
			}
			second := New(next, first.log)
			defer second.CloseIdleConnections()
			for _, s := range []*Server{first, second} {
				if err = s.ValidateCacheBackend(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			var upstream atomic.Int64
			for _, s := range []*Server{first, second} {
				s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
					upstream.Add(1)
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[{"embedding":[0.1]}]}`)), ContentLength: -1}, nil
				})
			}
			managed := "gw_managed_shared_cache_test_123456789"
			key := &config.Key{ID: "managed-cache", Principal: "cache-test", Team: "team-one", AllowedModels: []string{"public"}, Scopes: []string{"route:embeddings"}}
			first.keyReader = fakeKeyReader{key: key}
			second.keyReader = fakeKeyReader{key: key}
			request := func(s *Server, token string) *httptest.ResponseRecorder {
				r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"public","input":"synthetic"}`))
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Authorization", "Bearer "+token)
				r.Header.Set("X-Gateway-Cache", "allow")
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, r)
				return w
			}
			one := request(first, managed)
			if one.Code != 200 || one.Header().Get("X-Gateway-Cache") != "miss" {
				t.Fatalf("initial response %d %s", one.Code, one.Body.String())
			}
			two := request(second, managed)
			if two.Code != 200 || two.Header().Get("X-Gateway-Cache") != "hit" || upstream.Load() != 1 {
				t.Fatalf("cross replica response %d cache=%s upstream=%d", two.Code, two.Header().Get("X-Gateway-Cache"), upstream.Load())
			}
			// Authorization remains live even when the remote answer exists.
			second.keyReader = fakeKeyReader{}
			if denied := request(second, managed); denied.Code != 401 || upstream.Load() != 1 {
				t.Fatal("revoked key used shared cache", denied.Code)
			}
			second.keyReader = fakeKeyReader{err: errors.New("database down")}
			if denied := request(second, managed); denied.Code != 503 || upstream.Load() != 1 {
				t.Fatal("authorization outage bypassed", denied.Code)
			}
			second.keyReader = fakeKeyReader{key: key}
			status, err := second.cacheStatusContext(context.Background(), next, true)
			if err != nil || status.Scope != "shared" || status.UsageKnown || status.Entries != -1 {
				t.Fatal("shared purge/status invalid", status, err)
			}
			if response := request(first, managed); response.Code != 200 || response.Header().Get("X-Gateway-Cache") != "miss" || upstream.Load() != 2 {
				t.Fatal("remote purge did not invalidate other replica", response.Code)
			}
			// A changed identity is always a miss, even with the same submitted credential.
			copied := *key
			copied.Team = "team-two"
			second.keyReader = fakeKeyReader{key: &copied}
			if response := request(second, managed); response.Code != 200 || response.Header().Get("X-Gateway-Cache") != "miss" || upstream.Load() != 3 {
				t.Fatal("cross team cached response used", response.Code)
			}
		})
	}
}

func TestRemoteCacheFailureIsBoundedFailOpenWithoutAuthorizationBypass(t *testing.T) {
	for _, kind := range []string{"redis", "memcached"} {
		t.Run(kind, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			address := listener.Addr().String()
			_ = listener.Close()
			t.Setenv("CACHE_UNAVAILABLE_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
			t.Setenv("CACHE_UNAVAILABLE_URL", "redis://"+address+"/0")
			s := cacheFixture(t)
			c := s.config.Load()
			c.Features["distributed_exact_cache"] = true
			c.CacheBackend = config.CacheBackendConfig{Backend: kind, Namespace: "failure_probe", KeyEnv: "CACHE_UNAVAILABLE_KEY", Timeout: "30ms", AllowInsecure: true}
			if kind == "redis" {
				c.CacheBackend.URLEnv = "CACHE_UNAVAILABLE_URL"
			} else {
				c.CacheBackend.Addresses = []string{address}
			}
			s.exactCache.Store(newConfiguredExactResponseCache(c))
			defer s.CloseIdleConnections()
			if s.ValidateCacheBackend(context.Background()) == nil {
				t.Fatal("bootstrap accepted unavailable configured backend")
			}
			var calls atomic.Int64
			s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls.Add(1)
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[]}`)), ContentLength: -1}, nil
			})
			start := time.Now()
			for i := 0; i < 2; i++ {
				r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"public","input":"synthetic"}`))
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Authorization", "Bearer "+testToken)
				r.Header.Set("X-Gateway-Cache", "allow")
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, r)
				if w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "" {
					t.Fatal("cache outage changed authorized upstream passthrough", w.Code)
				}
			}
			if calls.Load() != 2 || time.Since(start) > time.Second {
				t.Fatal("outage triggered unbounded wait or lost request")
			}
			status, purgeErr := s.cacheStatusContext(context.Background(), c, true)
			if purgeErr == nil || status.Available {
				t.Fatal("unconfirmed purge reported successful")
			}
		})
	}
}
