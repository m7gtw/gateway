package communitybuild_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
)

// A gateway with no Enterprise module linked: every registry the
// modules fill is empty, the Enterprise routes do not exist even with
// every flag on, and the Community gateway still serves.
func TestEnterpriseModulesAbsent(t *testing.T) {
	registries := map[string]int{
		"AdminRoutes": len(eehooks.AdminRoutes), "PromptRoutes": len(eehooks.PromptRoutes), "OrganizationRoutes": len(eehooks.OrganizationRoutes),
		"AttributionRoutes": len(eehooks.AttributionRoutes), "GuardrailRoutes": len(eehooks.GuardrailRoutes), "CustomRolesRoutes": len(eehooks.CustomRolesRoutes),
		"SCIMRoutes": len(eehooks.SCIMRoutes), "SSORoutes": len(eehooks.SSORoutes), "KeyRotationRoutes": len(eehooks.KeyRotationRoutes),
		"OrganizationAdminRoutes": len(eehooks.OrganizationAdminRoutes), "AuditExplorerRoutes": len(eehooks.AuditExplorerRoutes),
		"PromptDelegationRoutes": len(eehooks.PromptDelegationRoutes), "ReplayRoutes": len(eehooks.ReplayRoutes), "MCPAuditRoutes": len(eehooks.MCPAuditRoutes),
		"EvalRoutes": len(eehooks.EvalRoutes), "RouteExperimentRoutes": len(eehooks.RouteExperimentRoutes), "ReviewRoutes": len(eehooks.ReviewRoutes),
		"EvalCommentsRoutes": len(eehooks.EvalCommentsRoutes), "TopicsRoutes": len(eehooks.TopicsRoutes), "BackgroundJobs": len(eehooks.BackgroundJobs),
	}
	for name, n := range registries {
		if n != 0 {
			t.Errorf("eehooks.%s has %d entries: an Enterprise module is linked into the Community build", name, n)
		}
	}
	if eehooks.RedactStoredContent != nil || eehooks.AdmitAttribution != nil || eehooks.CompressChat != nil {
		t.Error("an Enterprise hook is set in the Community build")
	}
	features := map[string]bool{}
	for _, feature := range config.FeatureCatalog {
		features[feature.ID] = true
	}
	h := gateway.New(&config.Config{Features: features}, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler()
	call := func(method, path string) (int, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader("{}")))
		return rec.Code, rec.Body.String()
	}
	unknownCode, unknown := call(http.MethodGet, "/api/admin/no-such-route")
	for _, route := range [][2]string{
		{http.MethodGet, "/api/admin/audit-chain"},
		{http.MethodGet, "/api/admin/guardrail-policies"},
		{http.MethodGet, "/api/admin/custom-roles"},
		{http.MethodGet, "/scim/v2/Users"},
		{http.MethodGet, "/api/admin/saml/metadata"},
		{http.MethodGet, "/api/admin/oidc-providers"},
		{http.MethodGet, "/api/admin/secret-manager"},
		{http.MethodGet, "/api/admin/audit"},
		{http.MethodGet, "/api/admin/prompt-delegations"},
		{http.MethodGet, "/api/admin/mcp/executions"},
		{http.MethodPut, "/api/admin/keys/vk_1/require"},
	} {
		if code, body := call(route[0], route[1]); code != unknownCode || body != unknown {
			t.Errorf("%s %s is served without the Enterprise modules: %d %s", route[0], route[1], code, body)
		}
	}
	if code, _ := call(http.MethodGet, "/health/live"); code != http.StatusOK {
		t.Errorf("the Community gateway does not serve its health check: %d", code)
	}
}
