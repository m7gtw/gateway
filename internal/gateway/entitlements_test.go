package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"net/http/httptest"
	"strings"
	"testing"
)

func entitlementFixture(t *testing.T) rotationFixture {
	f := newRotationFixture(t)
	f.server.base.Features["plan_entitlements"] = true
	f.server.base.Features["entitlement_management"] = true
	f.server.base.PlanEntitlements = config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "base", Name: "Base", Rights: []string{"mcp_execution"}}, {ID: "premium", Name: "Premium", Rights: []string{"mcp_execution", "exact_cache"}}}, TeamBindings: []config.TeamPlanBinding{{TeamID: "platform", PlanID: "base"}}}
	f.server.config.Store(f.server.base) // Fixture boot changes require a fresh immutable snapshot.
	if err := f.server.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	return f
}
func entitlementBody(t *testing.T, f rotationFixture, fields map[string]any) string {
	t.Helper()
	fields["base_fingerprint"] = f.server.config.Load().PlanEntitlements.Fingerprint()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
func entitlementCheck(f rotationFixture, team, right string) int {
	r := httptest.NewRequest("POST", "/synthetic", nil)
	w := httptest.NewRecorder()
	f.server.requireEntitlement(w, r, &config.Key{Team: team}, right)
	return w.Code
}

func entitlementConsoleUser(t *testing.T, f rotationFixture, role string, teams []string) struct {
	User         store.ConsoleUser
	Cookie, CSRF string
} {
	t.Helper()
	var out struct {
		User         store.ConsoleUser
		Cookie, CSRF string
	}
	raw, _ := json.Marshal(map[string]any{"name": "Entitlement " + role, "role": role, "team_ids": teams})
	created := adminProviderRequest(f.server, "POST", "/api/v1/admin/users", f.cookie, f.csrf, string(raw))
	if created.Code != 201 {
		t.Fatalf("create %s=%d %s", role, created.Code, created.Body.String())
	}
	var result struct {
		User   store.ConsoleUser `json:"user"`
		Secret string            `json:"secret"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	login := adminProviderRequest(f.server, "POST", "/api/v1/admin/login", "", "", fmt.Sprintf(`{"token":%q}`, result.Secret))
	if login.Code != 200 {
		t.Fatalf("named login %d", login.Code)
	}
	cookie := login.Result().Cookies()[0]
	out.User = result.User
	out.Cookie = cookie.String()
	out.CSRF = strings.Split(cookie.Value, ".")[2]
	return out
}
