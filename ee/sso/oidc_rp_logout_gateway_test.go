package sso

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func rpLogout(s *gateway.Server, cookie *http.Cookie) *httptest.ResponseRecorder {
	parts := strings.Split(cookie.Value, ".")
	r := httptest.NewRequest("POST", "http://localhost:8080/api/v1/admin/logout", nil)
	r.AddCookie(cookie)
	r.Header.Set("Origin", "http://localhost:8080")
	r.Header.Set("X-CSRF-Token", parts[2])
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestOIDCRPInitiatedLogoutPostgres(t *testing.T) {
	s, f, db, _, userID := oidcLogoutFixture(t)
	c := gatewaytest.Running(s)
	// The session start must come from the database clock, as in login.
	federated := func() *http.Cookie {
		started, err := db.OIDCSessionClock(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return storedOIDCCookie(t, s, f, "subject-one", "sid-1", userID, started)
	}
	// Flag off: local logout only.
	if got := rpLogout(s, federated()); got.Code != 204 {
		t.Fatal("flag off", got.Code, got.Body.String())
	}
	c.Features["oidc_rp_logout"] = true
	c.Admin.OIDC.PostLogoutRedirectURL = "http://localhost:8080/ui/"
	got := rpLogout(s, federated())
	var body struct {
		URL string `json:"end_session_url"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &body) != nil {
		t.Fatal(got.Code, got.Body.String())
	}
	u, err := url.Parse(body.URL)
	if err != nil || u.Scheme+"://"+u.Host+u.Path != f.Server.URL+"/logout" || u.Query().Get("client_id") != "gateway" || u.Query().Get("post_logout_redirect_uri") != "http://localhost:8080/ui/" {
		t.Fatal("end session URL", body.URL)
	}
	if !strings.Contains(got.Header().Get("Set-Cookie"), "Max-Age=0") {
		t.Fatal("local cookie must still be cleared", got.Header())
	}
	// A local (non-federated) session never gets a provider hop.
	local := &http.Cookie{Name: eehooks.AdminCookie, Value: gatewaytest.SignSession(s, fmt.Sprintf("%d.%s.%s", time.Now().Add(time.Hour).Unix(), userID, corekit.RandomHex(24)), c)}
	if got := rpLogout(s, local); got.Code != 204 {
		t.Fatal("local session", got.Code, got.Body.String())
	}
}
