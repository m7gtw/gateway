package gateway

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// varyUpstream is a real HTTP provider (so the response carries the request
// the gateway sent, as in production) answering embeddings with the given Vary.
func varyUpstream(t *testing.T, vary string, calls *atomic.Int64) *httptest.Server {
	t.Helper()
	body := `{"object":"list","data":[{"object":"embedding","embedding":[0.1],"index":0}],"usage":{"prompt_tokens":1,"total_tokens":1}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if vary != "" {
			w.Header().Set("Vary", vary)
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func varyCacheFixture(t *testing.T, base string) *Server {
	t.Helper()
	s := fixture(t, base+"/v1")
	c := s.config.Load()
	c.Features["exact_cache"] = true
	c.Models[0].Capabilities = []string{"embeddings", "moderations"}
	c.Models[0].Cache = &config.ExactCachePolicy{Enabled: true, TTL: "30s"}
	c.Providers[0].ForwardClientHeaders = []string{"X-Tenant-Route"}
	return s
}

func varyEmbed(s *Server, route string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"public","input":"synthetic"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("X-Gateway-Cache", "allow")
	if route != "" {
		r.Header.Set("X-Tenant-Route", route)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// OpenAI answers every embeddings call with Vary: Origin, and the exact
// cache refused any Vary, so on GKE every lookup was a miss and nothing was
// ever stored (three identical requests, three provider calls). A Vary is
// stored when each header it names is either absent from the request the
// gateway sent (Origin) or a forwarded client header, which the key holds;
// Vary: * and a header the gateway itself set (its value is not in the key)
// still refuse storage.
func TestExactCacheStoresVaryOnHeadersTheKeyCovers(t *testing.T) {
	for _, tc := range []struct {
		vary   string
		stored bool
	}{
		{"Origin", true},
		{"Origin, Accept-Encoding", true},
		{"origin", true},
		{"X-Tenant-Route", true},
		{"*", false},
		{"Origin, *", false},
		{"Content-Type", false},
	} {
		t.Run(tc.vary, func(t *testing.T) {
			var calls atomic.Int64
			s := varyCacheFixture(t, varyUpstream(t, tc.vary, &calls).URL)
			defer s.CloseIdleConnections()
			states := []string{}
			for i := 0; i < 3; i++ {
				w := varyEmbed(s, "blue")
				if w.Code != 200 {
					t.Fatalf("status %d: %s", w.Code, w.Body.String())
				}
				states = append(states, w.Header().Get("X-Gateway-Cache"))
			}
			want, wantCalls := "[miss hit hit]", int64(1)
			if !tc.stored {
				want, wantCalls = "[miss miss miss]", 3
			}
			if got := fmt.Sprint(states); got != want || calls.Load() != wantCalls {
				t.Fatalf("Vary %q: states %s, provider calls %d; want %s, %d", tc.vary, got, calls.Load(), want, wantCalls)
			}
			if tc.stored {
				// The forwarded header is in the key: another value is a new entry.
				if w := varyEmbed(s, "green"); w.Header().Get("X-Gateway-Cache") != "miss" || calls.Load() != 2 {
					t.Fatalf("a different forwarded header value reused the entry: %s calls=%d", w.Header().Get("X-Gateway-Cache"), calls.Load())
				}
			}
		})
	}
}

// The shared cache stores the same Vary: Origin answer, and its key holds the
// forwarded client headers as the process cache's does (it did not
// before). Runs against the owned test Redis (scripts/with-test-services.py).
func TestRemoteExactCacheStoresVaryOriginAndKeysForwardedHeaders(t *testing.T) {
	endpoint := os.Getenv("GATEWAY_TEST_REDIS_URL")
	if endpoint == "" {
		t.Skip("set GATEWAY_TEST_REDIS_URL for real-service integration")
	}
	t.Setenv("GATEWAY_CACHE_VARY_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	var calls atomic.Int64
	s := varyCacheFixture(t, varyUpstream(t, "Origin", &calls).URL)
	defer s.CloseIdleConnections()
	c := s.config.Load()
	c.Features["distributed_exact_cache"] = true
	c.CacheBackend = config.CacheBackendConfig{Backend: "redis", Namespace: fmt.Sprintf("vary_%d", time.Now().UnixNano()), URLEnv: "GATEWAY_TEST_REDIS_URL", KeyEnv: "GATEWAY_CACHE_VARY_KEY", Timeout: "1s", AllowInsecure: true}
	s.exactCache.Store(newConfiguredExactResponseCache(c))
	if err := s.ValidateCacheBackend(context.Background()); err != nil {
		t.Fatal(err)
	}
	states := []string{}
	for _, route := range []string{"blue", "blue", "green", "green"} {
		states = append(states, varyEmbed(s, route).Header().Get("X-Gateway-Cache"))
	}
	if got := fmt.Sprint(states); got != "[miss hit miss hit]" || calls.Load() != 2 {
		t.Fatalf("shared cache: states %s, provider calls %d", got, calls.Load())
	}
}
