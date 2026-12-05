package gateway

import (
	"context"
	"encoding/base64"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func requireSeries(t *testing.T, text string, series ...string) {
	t.Helper()
	for _, line := range series {
		if !strings.Contains(text, line) {
			t.Errorf("missing series %q", line)
		}
	}
}

// On GKE the exact cache missed on every request for hours and
// /metrics had no cache series at all. Every lookup of an embeddings or
// moderations request now counts by result and reason, every miss's answer
// by what became of it, every shared-backend call by operation and result,
// and the cache in use is a gauge.
func TestExactCacheMetricsHitMissBypassAndStore(t *testing.T) {
	var calls atomic.Int64
	s := varyCacheFixture(t, varyUpstream(t, "", &calls).URL)
	defer s.CloseIdleConnections()
	if got := varyEmbed(s, ""); got.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("first call %q", got.Header().Get("X-Gateway-Cache"))
	}
	if got := varyEmbed(s, ""); got.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("second call %q", got.Header().Get("X-Gateway-Cache"))
	}
	r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"public","input":"synthetic"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+testToken)
	s.Handler().ServeHTTP(httptest.NewRecorder(), r)
	text := scrape(t, s)
	requireSeries(t, text,
		`gateway_exact_cache_lookups_total{result="miss",reason="none"} 1`,
		`gateway_exact_cache_lookups_total{result="hit",reason="none"} 1`,
		`gateway_exact_cache_lookups_total{result="bypass",reason="not_requested"} 1`,
		`gateway_exact_cache_stores_total{result="stored",reason="none"} 1`,
		`gateway_exact_cache_backend{backend="memory"} 1`,
		`gateway_exact_cache_backend{backend="distributed"} 0`,
		"# TYPE gateway_cache_backend_operation_duration_seconds histogram",
	)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["exact_cache"] = false })
	requireSeries(t, scrape(t, s), `gateway_exact_cache_backend{backend="memory"} 0`)
}

// The always-miss itself: an answer the cache refuses shows as a
// skipped store with its reason, not only as one more miss.
func TestExactCacheMetricsSkippedStoreReason(t *testing.T) {
	var calls atomic.Int64
	s := varyCacheFixture(t, varyUpstream(t, "*", &calls).URL)
	defer s.CloseIdleConnections()
	varyEmbed(s, "")
	varyEmbed(s, "")
	requireSeries(t, scrape(t, s),
		`gateway_exact_cache_lookups_total{result="miss",reason="none"} 2`,
		`gateway_exact_cache_stores_total{result="skipped",reason="response_vary"} 2`,
	)
}

// A shared backend that cannot be reached: the lookup bypasses with
// backend_error and the failed call is counted by operation.
func TestExactCacheMetricsBackendFailure(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	t.Setenv("CACHE_METRICS_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	t.Setenv("CACHE_METRICS_URL", "redis://"+address+"/0")
	var calls atomic.Int64
	s := varyCacheFixture(t, varyUpstream(t, "", &calls).URL)
	defer s.CloseIdleConnections()
	c := s.config.Load()
	c.Features["distributed_exact_cache"] = true
	c.CacheBackend = config.CacheBackendConfig{Backend: "redis", Namespace: "metrics_probe", URLEnv: "CACHE_METRICS_URL", KeyEnv: "CACHE_METRICS_KEY", Timeout: "30ms", AllowInsecure: true}
	s.exactCache.Store(newConfiguredExactResponseCache(c))
	if s.ValidateCacheBackend(context.Background()) == nil {
		t.Fatal("unreachable backend validated")
	}
	if got := varyEmbed(s, ""); got.Code != http.StatusOK || got.Header().Get("X-Gateway-Cache") != "" || calls.Load() != 1 {
		t.Fatalf("outage changed the passthrough: %d %q calls=%d", got.Code, got.Header().Get("X-Gateway-Cache"), calls.Load())
	}
	text := scrape(t, s)
	requireSeries(t, text,
		`gateway_exact_cache_lookups_total{result="bypass",reason="backend_error"} 1`,
		`gateway_cache_backend_errors_total{operation="validate"} 1`,
		`gateway_cache_backend_errors_total{operation="generation"} 1`,
		`gateway_cache_backend_operation_duration_seconds_count{operation="generation",result="error"} 1`,
		`gateway_exact_cache_backend{backend="distributed"} 1`,
	)
	// The flag off with a shared backend configured bypasses every lookup:
	// the reason names it.
	c.Features["distributed_exact_cache"] = false
	varyEmbed(s, "")
	requireSeries(t, scrape(t, s),
		`gateway_exact_cache_lookups_total{result="bypass",reason="distributed_disabled"} 1`,
		`gateway_exact_cache_backend{backend="distributed"} 0`,
	)
}
