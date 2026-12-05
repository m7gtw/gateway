package gateway

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// One admin call reports each cache step and 503s when one fails.
func TestCachePingReportsEveryStepPostgres(t *testing.T) {
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:9/v1")
	csrf := strings.Split(admin, ".")[1]
	c := s.config.Load()
	ping := func() (*httptest.ResponseRecorder, cachePing) {
		w := adminProviderRequest(s, "POST", "/api/v1/admin/cache/ping", admin, csrf, ``)
		var out cachePing
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w, out
	}
	// In-process cache plus, with the chat answer cache on, its database.
	c.Features["semantic_cache"] = true
	w, out := ping()
	if w.Code != 200 || out.Status != "healthy" || out.Backend != "memory" || len(out.Checks) != 2 || out.Checks[0].Name != "in_process" || out.Checks[1].Name != "semantic_store" || !out.Checks[1].OK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	c.Features["semantic_cache"] = false
	if endpoint := os.Getenv("GATEWAY_TEST_REDIS_URL"); endpoint != "" {
		t.Setenv("PING_CACHE_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
		t.Setenv("PING_CACHE_URL", endpoint)
		c.Features["distributed_exact_cache"] = true
		c.CacheBackend = config.CacheBackendConfig{Backend: "redis", Namespace: fmt.Sprintf("ping_%d", time.Now().UnixNano()), KeyEnv: "PING_CACHE_KEY", URLEnv: "PING_CACHE_URL", Timeout: "1s", AllowInsecure: true}
		s.exactCache.Store(newConfiguredExactResponseCache(c))
		if w, out = ping(); w.Code != 200 || out.Backend != "redis" || len(out.Checks) != 5 {
			t.Fatalf("redis %d %s", w.Code, w.Body.String())
		}
	}
	// An unreachable backend stops at the ping and answers 503.
	listener, _ := net.Listen("tcp", "127.0.0.1:0")
	address := listener.Addr().String()
	_ = listener.Close()
	t.Setenv("PING_CACHE_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	t.Setenv("PING_DOWN_URL", "redis://"+address+"/0")
	c.Features["distributed_exact_cache"] = true
	c.CacheBackend = config.CacheBackendConfig{Backend: "redis", Namespace: "ping_down", KeyEnv: "PING_CACHE_KEY", URLEnv: "PING_DOWN_URL", Timeout: "50ms", AllowInsecure: true}
	s.exactCache.Store(newConfiguredExactResponseCache(c))
	defer s.CloseIdleConnections()
	if w, out = ping(); w.Code != 503 || out.Status != "unhealthy" || len(out.Checks) != 1 || out.Checks[0].OK {
		t.Fatalf("down %d %s", w.Code, w.Body.String())
	}
}
