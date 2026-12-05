package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func mcpHealthFixture(t *testing.T) (*Server, string, string) {
	t.Helper()
	s, _, _ := mcpExecutionFixture(t)
	token := "gw_admin_test_token_with_enough_entropy"
	hash := sha256.Sum256([]byte(token))
	t.Setenv("TEST_ADMIN_HASH", hex.EncodeToString(hash[:]))
	t.Setenv("TEST_SESSION_KEY", strings.Repeat("x", 40))
	c := s.config.Load()
	c.Admin = config.Admin{TokenSHA256Env: "TEST_ADMIN_HASH", SessionKeyEnv: "TEST_SESSION_KEY", AllowInsecureHTTP: true}
	c.Features["ui"] = true
	r := httptest.NewRequest("POST", "/api/admin/login", strings.NewReader(`{"token":"`+token+`"}`))
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(loginBodyRecorder{ResponseRecorder: w}, r)
	if w.Code != 200 {
		t.Fatalf("login: %d %s", w.Code, w.Body.String())
	}
	cookie := w.Result().Cookies()[0].String()
	return s, cookie, strings.Split(cookie, ".")[1]
}

func TestMCPHealthCheckExplicitAndTrustBound(t *testing.T) {
	s, cookie, csrf := mcpHealthFixture(t)
	c := s.config.Load()
	// Flag off: neither route exists.
	if got := adminWrite(s, "/api/admin/mcp/servers/internal/health", cookie, csrf, ""); got.Code != 404 {
		t.Fatal("check with flag off", got.Code)
	}
	c.Features["mcp_health_checks"] = true
	if got := adminGet(s, "/api/admin/mcp/health", cookie); got.Code != 200 || !strings.Contains(got.Body.String(), `"items":[]`) {
		t.Fatal("no check may run on read", got.Code, got.Body.String())
	}
	if got := adminWrite(s, "/api/admin/mcp/servers/internal/health", cookie, "wrong", ""); got.Code != 403 {
		t.Fatal("CSRF", got.Code)
	}
	// Grant a tool the server does not offer to exercise missing_tools.
	c.MCPExecution.Servers[0].Tools = append(c.MCPExecution.Servers[0].Tools, config.MCPToolGrant{Name: "gone", AllowedKeyIDs: []string{"test"}})
	got := adminWrite(s, "/api/admin/mcp/servers/internal/health", cookie, csrf, "")
	var result mcpHealthResult
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &result) != nil {
		t.Fatal(got.Code, got.Body.String())
	}
	if !result.Reachable || result.ToolCount != 2 || result.GrantedTools != 1 || len(result.MissingTools) != 1 || result.MissingTools[0] != "gone" || result.ErrorClass != "" {
		t.Fatalf("result %+v", result)
	}
	for _, secret := range []string{"synthetic-mcp-upstream-credential", "private-mcp-session", "Untrusted tool description"} {
		if strings.Contains(got.Body.String(), secret) {
			t.Fatal("leaked", secret)
		}
	}
	metrics := httptest.NewRecorder()
	s.metrics.ServeHTTP(metrics, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(metrics.Body.String(), `gateway_mcp_health_checks_total{server="internal",outcome="reachable"} 1`) {
		t.Fatal("health metric", metrics.Body.String())
	}
	list := adminGet(s, "/api/admin/mcp/health", cookie)
	if list.Code != 200 || !strings.Contains(list.Body.String(), `"server_id":"internal"`) || !strings.Contains(list.Body.String(), `"stale":false`) {
		t.Fatal(list.Code, list.Body.String())
	}
	// Results age into stale; nothing re-checks automatically.
	old := result
	old.CheckedAt = time.Now().Add(-time.Hour)
	s.mcpHealth.Store("internal", old)
	if list := adminGet(s, "/api/admin/mcp/health", cookie); !strings.Contains(list.Body.String(), `"stale":true`) {
		t.Fatal("stale", list.Body.String())
	}
	// Missing credential is classified without contacting the server.
	t.Setenv("TEST_MCP_SECRET", "")
	got = adminWrite(s, "/api/admin/mcp/servers/internal/health", cookie, csrf, "")
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"error_class":"credentials_unavailable"`) || !strings.Contains(got.Body.String(), `"reachable":false`) {
		t.Fatal(got.Code, got.Body.String())
	}
	// A registry URL that differs from boot trust is never contacted.
	c.MCP[0].URL = "http://127.0.0.1:1/other"
	if got := adminWrite(s, "/api/admin/mcp/servers/internal/health", cookie, csrf, ""); got.Code != 409 {
		t.Fatal("untrusted URL", got.Code)
	}
	if list := adminGet(s, "/api/admin/mcp/health", cookie); !strings.Contains(list.Body.String(), `"items":[]`) {
		t.Fatal("result for untrusted server listed", list.Body.String())
	}
	if got := adminWrite(s, "/api/admin/mcp/servers/Bad!/health", cookie, csrf, ""); got.Code != 400 && got.Code != 404 {
		t.Fatal("invalid id", got.Code)
	}
}

func TestMCPHealthPermissionsAndDependencies(t *testing.T) {
	for role, want := range map[string][2]bool{"admin": {true, true}, "viewer": {true, false}, "operator": {true, true}, "team_admin": {false, false}} {
		p := consolePermissions(role)
		if p["mcp:read"] != want[0] || p["mcp:manage"] != want[1] {
			t.Fatal(role, p["mcp:read"], p["mcp:manage"])
		}
	}
	s, _, _ := mcpHealthFixture(t)
	c, _ := cloneConfig(s.config.Load())
	c.Features["mcp_health_checks"], c.Features["mcp_execution"] = true, false
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "mcp_health_checks") {
		t.Fatal("dependency not enforced", err)
	}
	if !config.RuntimeMutableFeature("mcp_health_checks") {
		t.Fatal("health checks should be runtime-mutable")
	}
}

func TestMCPHealthToolDrift(t *testing.T) {
	s, cookie, csrf := mcpHealthFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["mcp_health_checks"] = true })
	check := func() mcpHealthResult {
		t.Helper()
		got := adminWrite(s, "/api/admin/mcp/servers/internal/health", cookie, csrf, "")
		var r mcpHealthResult
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &r) != nil {
			t.Fatal(got.Code, got.Body.String())
		}
		return r
	}
	first := check()
	if !first.Baseline || len(first.AddedTools)+len(first.ChangedTools)+len(first.RemovedTools) != 0 {
		t.Fatalf("first check is the baseline, not drift: %+v", first)
	}
	if again := check(); len(again.AddedTools)+len(again.ChangedTools)+len(again.RemovedTools) != 0 {
		t.Fatalf("unchanged server reported drift: %+v", again)
	}
	// Pretend the previous check saw a different schema for lookup, no
	// "forbidden" tool and an extra tool that is now gone.
	prior, _ := s.mcpHealth.Load("internal")
	old := prior.(mcpHealthResult)
	old.schemas = map[string]string{"lookup": "different", "retired": "x"}
	s.mcpHealth.Store("internal", old)
	drift := check()
	if strings.Join(drift.ChangedTools, ",") != "lookup" || strings.Join(drift.AddedTools, ",") != "forbidden" || strings.Join(drift.RemovedTools, ",") != "retired" {
		t.Fatalf("drift %+v", drift)
	}
	// A failed check keeps the baseline for the next successful one.
	t.Setenv("TEST_MCP_SECRET", "")
	if failed := check(); failed.Reachable || !failed.Baseline {
		t.Fatalf("failed check lost baseline: %+v", failed)
	}
}
