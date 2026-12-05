package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	tokenLoginAdminToken  = "gw_admin_test_token_with_enough_entropy"
	tokenLoginViewerToken = "gw_viewer_test_token_with_enough_entropy"
)

func tokenLoginOff() *bool { off := false; return &off }

func tokenBearerOn() *bool { on := true; return &on }

// tokenLoginFixture is the admin fixture with a viewer token and an open
// shared-admin and shared-viewer console session.
func tokenLoginFixture(t *testing.T) (s *Server, adminCookie, viewerCookie string) {
	t.Helper()
	s, adminCookie = adminFixture(t)
	viewerHash := sha256.Sum256([]byte(tokenLoginViewerToken))
	t.Setenv("TEST_VIEWER_HASH", hex.EncodeToString(viewerHash[:]))
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.ViewerSHA256Env = "TEST_VIEWER_HASH" })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["admin_viewer"] = true })
	w := loginBodyCall(s, "/api/v1/admin/login", `{"token":"`+tokenLoginViewerToken+`"}`)
	if w.Code != 200 {
		t.Fatalf("viewer login = %d %s", w.Code, w.Body.String())
	}
	return s, adminCookie, w.Result().Cookies()[0].String()
}

func bearerCall(s *Server, method, path, token, origin string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(`{}`))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestTokenLoginOffRefusesSharedTokensLikeUnknownOnes(t *testing.T) {
	s, adminCookie, viewerCookie := tokenLoginFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.TokenLogin = tokenLoginOff() })
	unknown := loginBodyCall(s, "/api/v1/admin/login", `{"token":"gw_not_a_console_credential_at_all"}`)
	for name, token := range map[string]string{"admin": tokenLoginAdminToken, "viewer": tokenLoginViewerToken} {
		got := loginBodyCall(s, "/api/v1/admin/login", `{"token":"`+token+`"}`)
		// Same status and body as an unknown token: the answer never says
		// that the shared token was right.
		if got.Code != 401 || got.Body.String() != unknown.Body.String() || len(got.Result().Cookies()) != 0 {
			t.Fatalf("%s token login = %d %s, unknown = %d %s", name, got.Code, got.Body.String(), unknown.Code, unknown.Body.String())
		}
	}
	if unknown.Code != 401 || !strings.Contains(unknown.Body.String(), `"code":"unauthorized"`) || !strings.Contains(unknown.Body.String(), "Shared admin and viewer tokens cannot sign in to this console") {
		t.Fatalf("refusal message = %d %s", unknown.Code, unknown.Body.String())
	}
	// Sessions the shared tokens opened before the switch are revoked.
	for name, cookie := range map[string]string{"admin": adminCookie, "viewer": viewerCookie} {
		if got := adminGet(s, "/api/v1/admin/session", cookie); got.Code != 401 {
			t.Fatalf("%s token session after token_login false = %d", name, got.Code)
		}
	}
	// The switch is read from the configuration on every request, so turning
	// it back on (a restart in production) accepts the shared token again.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.TokenLogin = nil })
	if got := loginBodyCall(s, "/api/v1/admin/login", `{"token":"`+tokenLoginAdminToken+`"}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"role":"admin"`) {
		t.Fatalf("token_login true login = %d %s", got.Code, got.Body.String())
	}
	if got := loginBodyCall(s, "/api/v1/admin/login", `{"token":"gw_not_a_console_credential_at_all"}`); got.Code != 401 || !strings.Contains(got.Body.String(), "Invalid admin token") {
		t.Fatalf("token_login true unknown token = %d %s", got.Code, got.Body.String())
	}
}

func TestSharedTokenBearerAuthenticatesAdminAPI(t *testing.T) {
	for _, tokenLogin := range []bool{true, false} {
		s, _, _ := tokenLoginFixture(t)
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.TokenBearer = tokenBearerOn() })
		if !tokenLogin {
			editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.TokenLogin = tokenLoginOff() })
		}
		got := bearerCall(s, "GET", "/api/v1/admin/config", tokenLoginAdminToken, "")
		if got.Code != 200 || !strings.Contains(got.Body.String(), `"can_manage":true`) {
			t.Fatalf("token_login %v: admin Bearer config = %d %s", tokenLogin, got.Code, got.Body.String())
		}
		var config struct {
			Infrastructure struct {
				ConsoleLogin struct {
					TokenLogin bool     `json:"token_login"`
					Source     string   `json:"source"`
					Methods    []string `json:"methods"`
				} `json:"admin"`
			} `json:"infrastructure"`
		}
		if err := json.Unmarshal(got.Body.Bytes(), &config); err != nil || config.Infrastructure.ConsoleLogin.TokenLogin != tokenLogin {
			t.Fatalf("token_login %v: console_login = %+v (%v)", tokenLogin, config.Infrastructure.ConsoleLogin, err)
		}
		wantSource, wantMethods := "default", "token"
		if !tokenLogin {
			wantSource, wantMethods = "yaml", ""
		}
		if config.Infrastructure.ConsoleLogin.Source != wantSource || strings.Join(config.Infrastructure.ConsoleLogin.Methods, ",") != wantMethods {
			t.Fatalf("token_login %v: console_login = %+v", tokenLogin, config.Infrastructure.ConsoleLogin)
		}
		// The /api/admin alias goes through the same check.
		if got := bearerCall(s, "GET", "/api/admin/session", tokenLoginAdminToken, ""); got.Code != 200 || !strings.Contains(got.Body.String(), `"role":"admin"`) || len(got.Result().Cookies()) != 0 {
			t.Fatalf("token_login %v: admin Bearer session = %d %s", tokenLogin, got.Code, got.Body.String())
		}
		// A write needs no CSRF token: the request reaches the handler, whose
		// own flag check answers. A cross-site Origin is still refused.
		if got := bearerCall(s, "PUT", "/api/v1/admin/features/model_test", tokenLoginAdminToken, ""); got.Code != 404 || !strings.Contains(got.Body.String(), "feature_disabled") {
			t.Fatalf("token_login %v: admin Bearer write = %d %s", tokenLogin, got.Code, got.Body.String())
		}
		if got := bearerCall(s, "PUT", "/api/v1/admin/features/model_test", tokenLoginAdminToken, "https://attacker.example"); got.Code != 403 || !strings.Contains(got.Body.String(), `"forbidden"`) {
			t.Fatalf("token_login %v: cross-site Bearer write = %d %s", tokenLogin, got.Code, got.Body.String())
		}
		// The viewer token reads and cannot write.
		if got := bearerCall(s, "GET", "/api/v1/admin/config", tokenLoginViewerToken, ""); got.Code != 200 || !strings.Contains(got.Body.String(), `"can_manage":false`) {
			t.Fatalf("token_login %v: viewer Bearer config = %d %s", tokenLogin, got.Code, got.Body.String())
		}
		if got := bearerCall(s, "PUT", "/api/v1/admin/features/model_test", tokenLoginViewerToken, ""); got.Code != 403 || !strings.Contains(got.Body.String(), "role_forbidden") {
			t.Fatalf("token_login %v: viewer Bearer write = %d %s", tokenLogin, got.Code, got.Body.String())
		}
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["admin_viewer"] = false })
		if got := bearerCall(s, "GET", "/api/v1/admin/config", tokenLoginViewerToken, ""); got.Code != 401 {
			t.Fatalf("token_login %v: viewer Bearer without admin_viewer = %d", tokenLogin, got.Code)
		}
		for _, header := range []string{"Bearer gw_not_a_console_credential_at_all", "Basic " + tokenLoginAdminToken, "Bearer short", tokenLoginAdminToken} {
			r := httptest.NewRequest("GET", "/api/v1/admin/config", nil)
			r.Header.Set("Authorization", header)
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, r)
			if w.Code != 401 {
				t.Fatalf("token_login %v: Authorization %q = %d", tokenLogin, strings.Fields(header)[0], w.Code)
			}
		}
		// A console cookie wins over the header: a stale cookie is not
		// rescued by a valid token.
		r := httptest.NewRequest("GET", "/api/v1/admin/config", nil)
		r.Header.Set("Authorization", "Bearer "+tokenLoginAdminToken)
		r.Header.Set("Cookie", adminCookie+"=1.stale.cookie")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 401 {
			t.Fatalf("token_login %v: stale cookie with Bearer = %d", tokenLogin, w.Code)
		}
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["ui"] = false })
		if got := bearerCall(s, "GET", "/api/v1/admin/config", tokenLoginAdminToken, ""); got.Code != 404 {
			t.Fatalf("token_login %v: Bearer with ui off = %d", tokenLogin, got.Code)
		}
	}
}

func TestLoginProvidersAdvertiseTokenLogin(t *testing.T) {
	s, _ := adminFixture(t)
	for _, c := range []struct {
		off   bool
		users bool
		want  string
	}{{false, false, `"personal_tokens":false,"providers":[],"token_login":true`}, {true, true, `"personal_tokens":true,"providers":[],"token_login":false`}} {
		if c.off {
			editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.TokenLogin = tokenLoginOff() })
		}
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["console_users"] = c.users })
		got := adminGet(s, "/api/v1/admin/auth/providers", "")
		if got.Code != 200 || strings.TrimSpace(got.Body.String()) != "{"+c.want+"}" {
			t.Fatalf("providers = %d %s", got.Code, got.Body.String())
		}
	}
}

func TestTokenLoginOffKeepsNamedUsersWithPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, _ := adminFixture(t)
	s.SetStore(db, 0)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["console_users"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.TokenLogin = tokenLoginOff() })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.TokenBearer = tokenBearerOn() })
	// The first named user is created through the API with the shared
	// token as Bearer: no console session and no CSRF token exist yet.
	r := httptest.NewRequest("POST", "/api/v1/admin/users", strings.NewReader(`{"name":"First admin","role":"admin"}`))
	r.Header.Set("Authorization", "Bearer "+tokenLoginAdminToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	var created struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
		Secret string `json:"secret"`
	}
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &created) != nil || !strings.HasPrefix(created.Secret, "gw_console_") {
		t.Fatalf("Bearer user creation = %d %s", w.Code, w.Body.String())
	}
	audit := adminGetBearer(s, "/api/v1/admin/users", tokenLoginAdminToken)
	if audit.Code != 200 || !strings.Contains(audit.Body.String(), created.User.ID) {
		t.Fatalf("Bearer user list = %d %s", audit.Code, audit.Body.String())
	}
	login := loginBodyCall(s, "/api/v1/admin/login", `{"token":"`+created.Secret+`"}`)
	if login.Code != 200 || !strings.Contains(login.Body.String(), created.User.ID) {
		t.Fatalf("named user login with token_login false = %d %s", login.Code, login.Body.String())
	}
	if got := adminGet(s, "/api/v1/admin/session", login.Result().Cookies()[0].String()); got.Code != 200 || !strings.Contains(got.Body.String(), created.User.ID) {
		t.Fatalf("named user session = %d %s", got.Code, got.Body.String())
	}
	// A personal token is a console credential, not an API Bearer one.
	if got := adminGetBearer(s, "/api/v1/admin/config", created.Secret); got.Code != 401 {
		t.Fatalf("personal token as Bearer = %d", got.Code)
	}
	if got := loginBodyCall(s, "/api/v1/admin/login", `{"token":"`+tokenLoginAdminToken+`"}`); got.Code != 401 {
		t.Fatalf("shared token with console_users = %d", got.Code)
	}
}

func adminGetBearer(s *Server, path, token string) *httptest.ResponseRecorder {
	return bearerCall(s, "GET", path, token, "")
}
