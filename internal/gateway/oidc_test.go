package gateway

import (
	"context"
	"crypto/sha256"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/gatewaytest"
)

func TestOIDCLoginAndRevocationWithPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	f := gatewaytest.NewFakeOIDC(t)
	s := oidcGateway(t, f)
	s.SetStore(db, 0)
	gatewaytest.InitFederatedMFAAuthority(t, s)
	digest := sha256.Sum256([]byte("local-user-token-not-for-browser"))
	user, err := db.CreateConsoleUser(context.Background(), "Federated test", "admin", nil, digest[:], "test", "oidc-create")
	if err != nil {
		t.Fatal(err)
	}
	c := s.config.Load()
	c.Admin.OIDC.SubjectUsers["subject-one"] = user.ID
	handler := s.Handler()
	start := httptest.NewRecorder()
	handler.ServeHTTP(start, httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/start", nil))
	if start.Code != http.StatusFound || len(start.Result().Cookies()) == 0 {
		t.Fatal("OIDC start", start.Code, start.Body.String())
	}
	location, _ := url.Parse(start.Header().Get("Location"))
	f.Nonce = location.Query().Get("nonce")
	f.Challenge = location.Query().Get("code_challenge")
	callback := httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/callback?code=login-code&state="+location.Query().Get("state"), nil)
	callback.AddCookie(start.Result().Cookies()[0])
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, callback)
	if w.Code != 303 || w.Header().Get("Location") != "/ui" {
		t.Fatal(w.Code, w.Body.String())
	}
	var session *http.Cookie
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name == adminCookie {
			session = cookie
		}
	}
	if session == nil || !session.HttpOnly || strings.Contains(session.Value, "never-expose") {
		t.Fatal("invalid session")
	}
	replay := httptest.NewRecorder()
	handler.ServeHTTP(replay, callback.Clone(context.Background()))
	if replay.Code != 401 {
		t.Fatal("callback authorization-code replay accepted")
	}

	// A second replica validates the cookie and database identity independently.
	replica := New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	replica.SetStore(db, 0)
	request := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/session", nil)
		r.AddCookie(session)
		response := httptest.NewRecorder()
		replica.Handler().ServeHTTP(response, r)
		return response
	}
	if request().Code != 200 {
		t.Fatal("replica did not accept session")
	}
	user, err = db.UpdateConsoleUser(context.Background(), user.ID, user.Name, "viewer", nil, user.Version, "test", "oidc-downgrade")
	if err != nil {
		t.Fatal(err)
	}
	response := request()
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"role":"viewer"`) {
		t.Fatal("role downgrade not reflected", response.Body.String())
	}
	c.Features["oidc_login"] = false
	if request().Code != 401 {
		t.Fatal("flag off accepted federated session")
	}
	c.Features["oidc_login"] = true
	c.Admin.OIDC.SubjectUsers["another-subject"] = user.ID
	if request().Code != 401 {
		t.Fatal("mapping revision did not invalidate session")
	}
	delete(c.Admin.OIDC.SubjectUsers, "another-subject")
	if err := db.DisableConsoleUser(context.Background(), user.ID, "test", "oidc-disable"); err != nil {
		t.Fatal(err)
	}
	if request().Code != 401 {
		t.Fatal("disabled user session accepted")
	}
}

// A browser coming back from the IdP is sent to the console with a fixed,
// detail-free fragment; API clients keep the JSON 401.
func TestOIDCCallbackFailureReturnsBrowserToConsole(t *testing.T) {
	f := gatewaytest.NewFakeOIDC(t)
	s := oidcGateway(t, f)
	for _, accept := range []string{"text/html,application/xhtml+xml", "application/json", ""} {
		r := httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/callback?state=x&code=y", nil)
		if accept != "" {
			r.Header.Set("Accept", accept)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if strings.Contains(accept, "text/html") {
			if w.Code != 303 || w.Header().Get("Location") != "/ui/#login=failed" || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("browser failure: %d %q", w.Code, w.Header().Get("Location"))
			}
			continue
		}
		if w.Code != 401 || !strings.Contains(w.Body.String(), "oidc_login_failed") {
			t.Fatalf("API failure must stay JSON 401: %d %s", w.Code, w.Body)
		}
	}
}
