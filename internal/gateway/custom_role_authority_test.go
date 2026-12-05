package gateway

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"github.com/m7gtw/gateway/internal/store"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCustomRoleGateIntersectsEveryExceptionAndBuiltin(t *testing.T) {
	session := adminSession{Role: "user", CustomRoleID: "rotator", CustomPermissions: []string{"session:read", "config:read", "keys:read", "keys:rotate"}}
	for pattern := range controlRoutePermissions {
		r := httptest.NewRequest("GET", "/api/admin/session", nil)
		r.Pattern = pattern
		allowed := consoleRouteAllowed(session.Role, r) && customRouteAllowed(session, r)
		if allowed {
			p := controlRoutePermissions[pattern]
			if a := customKeyRouteActions[pattern]; a != "" {
				p = a
			}
			if !customPermission(session, p) {
				t.Fatal("ceiling bypass", pattern)
			}
		}
	}
	for _, pattern := range []string{"PUT /api/admin/keys/{id}/tags", "POST /api/admin/keys/{id}/rotation-schedule", "POST /api/admin/keys/{id}/rotation-schedule/confirm", "DELETE /api/admin/keys/{id}/rotation-schedule"} {
		r := httptest.NewRequest("POST", "/", nil)
		r.Pattern = pattern
		if !consoleRouteAllowed(session.Role, r) || !customRouteAllowed(session, r) {
			t.Fatal("qualifiedrotation refused", pattern)
		}
	}
	for _, pattern := range []string{"POST /api/admin/keys", "POST /api/admin/keys/{id}/revoke", "PUT /api/admin/keys/{id}/require", "PUT /api/admin/keys/{id}/source-cidrs", "PUT /api/admin/teams/{id}/member-permissions", "POST /api/admin/content-captures/{id}/reveal", "GET /api/admin/content-captures"} {
		r := httptest.NewRequest("POST", "/", nil)
		r.Pattern = pattern
		if customRouteAllowed(session, r) {
			t.Fatal("unqualifiedroute", pattern)
		}
	}
	effective := effectiveConsolePermissions(session)
	if effective["keys:manage"] || !effective["keys:rotate"] || effective["keys:create"] {
		t.Fatal("fineactions widened")
	}
	for _, base := range []string{"viewer", "operator", "user", "team_viewer", "team_admin"} {
		for _, p := range config.CustomRolePermissionCatalog() {
			if p.Kind == "read" && config.CustomRolePermissionAllowed(base, p.ID) && !consolePermissions(base)[p.ID] {
				t.Fatal("catalog widensbuiltin", base, p.ID)
			}
		}
	}
}

func TestCustomRoleKeyDenialIsFiniteForbidden(t *testing.T) {
	w := httptest.NewRecorder()
	if !notDelegated(w, store.ErrCustomRoleDenied) || w.Code != 403 {
		t.Fatal("custom denial misclassified", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"code":"custom_role_forbidden"`) {
		t.Fatal("wrong finite denial", w.Body.String())
	}
}

type customRoleLoginReader struct {
	identityrepo.Repository
	user *identityrepo.ConsoleUser
	err  error
}

func (f *customRoleLoginReader) LookupConsoleUserByToken(context.Context, []byte) (*identityrepo.ConsoleUser, error) {
	return f.user, f.err
}
func TestCustomRoleDeniedLoginIsUnauthorizedNotStorageFailure(t *testing.T) {
	s, _ := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["console_users"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["custom_roles"] = true })
	f := &customRoleLoginReader{user: &identityrepo.ConsoleUser{ID: "usr_selected", Role: "viewer", CustomRoleID: "readonly-role", CustomRoleChecked: true}}
	s.SetIdentityRepository(f, 0)
	denied := loginBodyCall(s, "/api/v1/admin/login", `{"token":"gw_console_synthetic_denied_role_token"}`)
	if denied.Code != 401 || len(denied.Result().Cookies()) != 0 || strings.Contains(denied.Body.String(), "storage_unavailable") {
		t.Fatal("policy denial became storage failure", denied.Code, denied.Body.String())
	}
	f.user.CustomRoleValid = true
	f.user.CustomPermissions = []string{"session:read"}
	allowed := loginBodyCall(s, "/api/v1/admin/login", `{"token":"gw_console_synthetic_denied_role_token"}`)
	if allowed.Code != 200 || len(allowed.Result().Cookies()) != 1 {
		t.Fatal("valid restrictive login refused", allowed.Code, allowed.Body.String())
	}
	f.err = errors.New("synthetic identity unavailable")
	failed := loginBodyCall(s, "/api/v1/admin/login", `{"token":"gw_console_synthetic_denied_role_token"}`)
	if failed.Code != 503 || len(failed.Result().Cookies()) != 0 {
		t.Fatal("real storage failure misclassified", failed.Code)
	}
}
