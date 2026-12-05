package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAdminViewerSessionCannotMutateControlPlane(t *testing.T) {
	s, adminCookie := adminFixture(t)
	viewerToken := "gw_viewer_test_token_with_enough_entropy"
	viewerHash := sha256.Sum256([]byte(viewerToken))
	t.Setenv("TEST_VIEWER_HASH", hex.EncodeToString(viewerHash[:]))
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.ViewerSHA256Env = "TEST_VIEWER_HASH" })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["admin_viewer"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["admin_model_editor"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["feature_management"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["identity_management"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["team_management"] = true })
	login := httptest.NewRequest("POST", "/api/admin/login", strings.NewReader(`{"token":"`+viewerToken+`"}`))
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(loginBodyRecorder{ResponseRecorder: w}, login)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"role":"viewer"`) {
		t.Fatalf("viewer login = %d %s", w.Code, w.Body.String())
	}
	var result struct {
		CSRF string `json:"csrf_token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.CSRF == "" {
		t.Fatalf("viewer csrf = %v", err)
	}
	viewerCookie := w.Result().Cookies()[0].String()
	if got := adminGet(s, "/api/admin/session", viewerCookie); got.Code != 200 || !strings.Contains(got.Body.String(), `"role":"viewer"`) {
		t.Fatalf("viewer session = %d %s", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/admin/config", viewerCookie); got.Code != 200 || !strings.Contains(got.Body.String(), `"can_manage":false`) {
		t.Fatalf("viewer read = %d %s", got.Code, got.Body.String())
	}
	for _, tc := range []struct{ method, path string }{
		{"PUT", "/api/admin/models/public"},
		{"DELETE", "/api/admin/models/public"},
		{"PUT", "/api/admin/providers/example"},
		{"DELETE", "/api/admin/providers/example"},
		{"PUT", "/api/admin/features/admin_model_editor"},
		{"PUT", "/api/admin/rate-policies/example"},
		{"PUT", "/api/admin/mcp/servers/example"},
		{"POST", "/api/admin/keys"},
		{"DELETE", "/api/admin/keys/vk_example"},
		{"POST", "/api/admin/teams"},
		{"DELETE", "/api/admin/teams/platform"},
	} {
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		r.Header.Set("Cookie", viewerCookie)
		r.Header.Set("X-CSRF-Token", result.CSRF)
		got := httptest.NewRecorder()
		s.Handler().ServeHTTP(got, r)
		if got.Code != 403 || !strings.Contains(got.Body.String(), "role_forbidden") {
			t.Errorf("viewer %s %s = %d %s", tc.method, tc.path, got.Code, got.Body.String())
		}
	}
	if got := adminGet(s, "/api/admin/config", strings.Replace(viewerCookie, ".viewer.", ".admin.", 1)); got.Code != 401 {
		t.Fatalf("tampered role = %d", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["admin_viewer"] = false })
	if got := adminGet(s, "/api/admin/config", viewerCookie); got.Code != 401 {
		t.Fatalf("disabled viewer session = %d", got.Code)
	}
	if got := adminGet(s, "/api/admin/config", adminCookie); got.Code != 200 || !strings.Contains(got.Body.String(), `"can_manage":true`) {
		t.Fatalf("admin session after viewer disable = %d %s", got.Code, got.Body.String())
	}
	// The console learns where documentation links go, and that an
	// operator build is linked under /docs/ when no published address is set.
	for _, c := range []struct{ url, dir, want string }{{"", "", `"docs_site_url":""`}, {"", "/srv/docs", `"docs_site_url":"/docs/"`}, {"https://docs.example.com/", "/srv/docs", `"docs_site_url":"https://docs.example.com/"`}} {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.DocsSite = config.DocsSite{URL: c.url, Dir: c.dir} })
		if got := adminGet(s, "/api/admin/config", adminCookie); got.Code != 200 || !strings.Contains(got.Body.String(), c.want) {
			t.Fatalf("config documentation root %q: %d", c.want, got.Code)
		}
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.DocsSite = config.DocsSite{} })
}

func TestAdminViewerLogoutStillRequiresCSRF(t *testing.T) {
	s, _ := adminFixture(t)
	token := "gw_viewer_test_token_for_logout"
	h := sha256.Sum256([]byte(token))
	t.Setenv("TEST_VIEWER_HASH", hex.EncodeToString(h[:]))
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.ViewerSHA256Env = "TEST_VIEWER_HASH" })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["admin_viewer"] = true })
	login := httptest.NewRequest("POST", "/api/admin/login", strings.NewReader(`{"token":"`+token+`"}`))
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(loginBodyRecorder{ResponseRecorder: w}, login)
	if w.Code != 200 {
		t.Fatalf("login = %d", w.Code)
	}
	cookie := w.Result().Cookies()[0].String()
	csrf := strings.Split(w.Result().Cookies()[0].Value, ".")[2]
	request := func(csrfHeader string) int {
		r := httptest.NewRequest("POST", "/api/admin/logout", nil)
		r.Header.Set("Cookie", cookie)
		r.Header.Set("X-CSRF-Token", csrfHeader)
		out := httptest.NewRecorder()
		s.Handler().ServeHTTP(out, r)
		return out.Code
	}
	if got := request("wrong"); got != 403 {
		t.Fatalf("missing csrf = %d", got)
	}
	if got := request(csrf); got != 204 {
		t.Fatalf("viewer logout = %d", got)
	}
}
