package gateway

import (
	"context"
	"github.com/m7gtw/gateway/internal/config"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestEntitlementExactCacheIsCheckedBeforeWarmHitAndDoesNotGrantScope(t *testing.T) {
	f := entitlementFixture(t)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"embedding":[0.1]}],"usage":{"prompt_tokens":10,"total_tokens":10}}`))
	}))
	defer upstream.Close()
	f.server.base.Providers[0].BaseURL = upstream.URL
	f.server.base.Models[0].Capabilities = []string{"embeddings"}
	f.server.base.Models[0].Cache = &config.ExactCachePolicy{Enabled: true, TTL: "30s"}
	f.server.base.Features["exact_cache"] = true
	f.server.config.Store(f.server.base) // Fixture boot changes require a fresh immutable snapshot.
	if err := f.server.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	request := func(optIn bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"public","input":"synthetic"}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		if optIn {
			r.Header.Set("X-Gateway-Cache", "allow")
		}
		w := httptest.NewRecorder()
		f.server.Handler().ServeHTTP(w, r)
		return w
	}
	if got := request(true); got.Code != 403 || calls.Load() != 0 {
		t.Fatalf("cache request without plan contacted upstream: %d", got.Code)
	}
	if got := request(false); got.Code != 200 || calls.Load() != 1 {
		t.Fatalf("ordinary inference incorrectly required cache right: %d", got.Code)
	}
	if _, err := f.db.SetTeamEntitlement(context.Background(), f.server.base.PlanEntitlements, config.TeamPlanBinding{TeamID: "platform", PlanID: "premium"}, 0, false, "", "grant-cache"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if got := request(true); got.Code != 200 {
			t.Fatalf("entitled cache %d %s", got.Code, got.Body.String())
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("expected one uncached and one cached upstream request, got %d", calls.Load())
	}
	if _, err := f.db.SetTeamEntitlement(context.Background(), f.server.base.PlanEntitlements, config.TeamPlanBinding{TeamID: "platform", PlanID: "premium", Disabled: true}, 1, false, "", "disable-cache"); err != nil {
		t.Fatal(err)
	}
	if got := request(true); got.Code != 403 || calls.Load() != 2 || strings.Contains(got.Body.String(), "embedding") {
		t.Fatal("warm cache bypassed revoked entitlement")
	}
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["plan_entitlements"] = false })
	if got := request(true); got.Code != 200 {
		t.Fatalf("flag-off legacy compatibility failed: %d", got.Code)
	}
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["plan_entitlements"] = true })
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Keys[0].Scopes = []string{"route:chat"} })
	if got := request(true); got.Code != 403 || !strings.Contains(got.Body.String(), "scope_forbidden") {
		t.Fatal("plan replaced route scope authorization")
	}
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Keys[0].Scopes = []string{"route:*"} })
	beforeFailure := calls.Load()
	f.db.Close()
	if got := request(true); got.Code != 503 || calls.Load() != beforeFailure {
		t.Fatal("DB failure served a warm cache or contacted upstream")
	}
}
func TestEntitlementMCPRemainsCumulativeWithScopesToolAllowlistAndFlags(t *testing.T) {
	f := entitlementFixture(t)
	s, calls, _ := mcpExecutionFixture(t)
	s.base.PlanEntitlements = f.server.base.PlanEntitlements
	s.base.Features["plan_entitlements"] = true
	s.base.Storage = f.server.base.Storage
	s.SetStore(f.db, 0)
	request := func() *httptest.ResponseRecorder {
		return mcpExecutionCall(s, "GET", "/v1/mcp/servers/internal/tools", testToken, "")
	}
	if got := request(); got.Code != 200 {
		t.Fatalf("YAML MCP plan %d %s", got.Code, got.Body.String())
	}
	before := calls.Load()
	if _, err := f.db.SetTeamEntitlement(context.Background(), s.base.PlanEntitlements, config.TeamPlanBinding{TeamID: "platform", PlanID: "base", Disabled: true}, 0, false, "", "disable-mcp"); err != nil {
		t.Fatal(err)
	}
	if got := request(); got.Code != 403 || calls.Load() != before {
		t.Fatal("disabled plan executed MCP")
	}
	if _, err := f.db.SetTeamEntitlement(context.Background(), s.base.PlanEntitlements, config.TeamPlanBinding{TeamID: "platform"}, 1, true, "", "restore-mcp"); err != nil {
		t.Fatal(err)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].Scopes = []string{"route:*"} })
	if got := request(); got.Code != 403 || calls.Load() != before {
		t.Fatal("plan or route wildcard granted MCP scopes")
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].Scopes = []string{"mcp:read", "mcp:execute"} })
	s.base.MCPExecution.Servers[0].Tools[0].AllowedKeyIDs = []string{"other-key"}
	if got := request(); got.Code != 404 || calls.Load() != before {
		t.Fatal("plan bypassed tool allowlist")
	}
	s.base.MCPExecution.Servers[0].Tools[0].AllowedKeyIDs = []string{"test"}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["mcp_execution"] = false })
	if got := request(); got.Code != 404 || calls.Load() != before {
		t.Fatal("plan enabled disabled operational feature")
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["mcp_execution"] = true })
	f.db.Close()
	if got := request(); got.Code != 503 || calls.Load() != before {
		t.Fatal("MCP DB failure widened access")
	}
}
