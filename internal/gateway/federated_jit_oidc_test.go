package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// oidcLogin runs one full sign-in against the fake identity provider.
func oidcLogin(t *testing.T, s *Server, f *gatewaytest.FakeOIDC, code string) *httptest.ResponseRecorder {
	t.Helper()
	handler := s.Handler()
	start := httptest.NewRecorder()
	handler.ServeHTTP(start, httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/start", nil))
	// A refused start has no flow cookie; fail here instead of panicking on
	// the missing cookie, which would abort every later test in the package.
	if start.Code != http.StatusFound || len(start.Result().Cookies()) == 0 {
		t.Fatal("OIDC start", start.Code, start.Body.String())
	}
	location, _ := url.Parse(start.Header().Get("Location"))
	f.Nonce = location.Query().Get("nonce")
	f.Scope = location.Query().Get("scope")
	f.Challenge = location.Query().Get("code_challenge")
	callback := httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/callback?code="+code+"&state="+location.Query().Get("state"), nil)
	callback.AddCookie(start.Result().Cookies()[0])
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, callback)
	return w
}

// Over OIDC with PostgreSQL: only an allowlisted, verified identity
// gets a user; it is pending with the user role and no teams, whatever the
// IdP claims; approval plus a team in the console is what opens the console;
// a rejected identity stays out and is never created again.
func TestOIDCJITProvisioningWithPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	f := gatewaytest.NewFakeOIDC(t)
	s := oidcGateway(t, f)
	s.SetStore(db, 0)
	gatewaytest.InitFederatedMFAAuthority(t, s)
	c := s.config.Load()
	for _, flag := range []string{"federated_jit", "granular_rbac", "team_scoped_console", "team_management", "identity_management", "usage_analytics", "request_logs"} {
		c.Features[flag] = true
	}
	c.Admin.OIDC.SubjectUsers = map[string]string{}
	c.Admin.JIT = &config.JITProvisioning{AllowedEmailDomains: []string{"example.com"}, AllowedGroups: []string{"/gateway-users"}}
	ctx := context.Background()
	scope := func() string {
		start := httptest.NewRecorder()
		s.Handler().ServeHTTP(start, httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/start", nil))
		location, _ := url.Parse(start.Header().Get("Location"))
		return location.Query().Get("scope")
	}
	// Admitting by e-mail domain asks the IdP for the e-mail scope.
	if got := scope(); got != "openid email" {
		t.Fatal("JIT scopes", got)
	}
	users := func() int {
		list, err := db.ListConsoleUsers(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}

	for name, claims := range map[string]map[string]any{
		"other domain":         {"sub": "outsider", "email": "eve@other.org", "email_verified": true},
		"unverified e-mail":    {"sub": "unverified", "email": "eve@example.com", "email_verified": false},
		"look-alike domain":    {"sub": "lookalike", "email": "eve@example.com.evil", "email_verified": true},
		"other group":          {"sub": "grouped", "groups": []string{"/other"}},
		"malformed groups":     {"sub": "malformed", "groups": []any{"/gateway-users", 7}},
		"no e-mail, no groups": {"sub": "bare"},
	} {
		f.Extra = claims
		if w := oidcLogin(t, s, f, "deny-"+strings.ReplaceAll(name, " ", "-")); w.Code != 401 {
			t.Fatal(name, w.Code, w.Body.String())
		}
	}
	if users() != 0 {
		t.Fatal("a refused identity created a user")
	}

	// An allowlisted identity that also claims admin roles gets the user
	// role, no teams, and waits.
	f.Extra = map[string]any{"sub": "ana", "email": "ana@example.com", "email_verified": true, "roles": []string{"admin"}, "groups": []string{"/gateway-admins"}}
	w := oidcLogin(t, s, f, "ana-1")
	if w.Code != 403 || !strings.Contains(w.Body.String(), "jit_pending") {
		t.Fatal("first login", w.Code, w.Body.String())
	}
	if w := oidcLogin(t, s, f, "ana-2"); w.Code != 403 || users() != 1 {
		t.Fatal("second login", w.Code, users())
	}
	list, _ := db.ListConsoleUsers(ctx)
	ana := list[0]
	if ana.Role != "user" || len(ana.TeamIDs) != 0 || ana.Provisioning != "jit" || ana.Approval != "pending" || ana.Name != "ana@example.com" {
		t.Fatal("pending user", ana)
	}
	// A browser sees a page, not JSON, and no reason beyond "pending".
	f.Extra = map[string]any{"sub": "ana", "email": "ana@example.com", "email_verified": true}
	browser := func(code string) *httptest.ResponseRecorder {
		handler := s.Handler()
		start := httptest.NewRecorder()
		handler.ServeHTTP(start, httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/start", nil))
		location, _ := url.Parse(start.Header().Get("Location"))
		f.Nonce, f.Challenge = location.Query().Get("nonce"), location.Query().Get("code_challenge")
		r := httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/callback?code="+code+"&state="+location.Query().Get("state"), nil)
		r.Header.Set("Accept", "text/html")
		r.AddCookie(start.Result().Cookies()[0])
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, r)
		return out
	}
	if b := browser("ana-3"); b.Code != 303 || b.Header().Get("Location") != "/ui/#login=pending" {
		t.Fatal("browser pending", b.Code, b.Header().Get("Location"))
	}

	// Approval alone does not open the console: the user role needs a team.
	if err := db.DecideFederatedUser(ctx, ana.ID, true, "admin", "approve-ana"); err != nil {
		t.Fatal(err)
	}
	if w := oidcLogin(t, s, f, "ana-4"); w.Code != 401 {
		t.Fatal("approved user without a team reached the console", w.Code)
	}
	team, err := db.CreateTeam(ctx, "JIT team", "jit-team")
	if err != nil {
		t.Fatal(err)
	}
	current, err := db.GetActiveConsoleUser(ctx, ana.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpdateConsoleUser(ctx, ana.ID, current.Name, "user", []string{team.ID}, current.Version, "admin", "jit-membership"); err != nil {
		t.Fatal(err)
	}
	w = oidcLogin(t, s, f, "ana-5")
	if w.Code != 303 || w.Header().Get("Location") != "/ui" {
		t.Fatal("approved user with a team", w.Code, w.Body.String())
	}
	var session *http.Cookie
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name == adminCookie {
			session = cookie
		}
	}
	r := httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/session", nil)
	r.AddCookie(session)
	check := httptest.NewRecorder()
	s.Handler().ServeHTTP(check, r)
	if check.Code != 200 || !strings.Contains(check.Body.String(), `"role":"user"`) {
		t.Fatal("JIT session", check.Code, check.Body.String())
	}
	// Disabling the user ends the session, as for any user.
	if err := db.DisableConsoleUser(ctx, ana.ID, "admin", "disable-ana"); err != nil {
		t.Fatal(err)
	}
	check = httptest.NewRecorder()
	s.Handler().ServeHTTP(check, r.Clone(ctx))
	if check.Code != 401 {
		t.Fatal("disabled JIT session accepted", check.Code)
	}

	// A group admits too; a rejected identity is never created again.
	f.Extra = map[string]any{"sub": "bob", "groups": []string{"/gateway-users"}}
	if w := oidcLogin(t, s, f, "bob-1"); w.Code != 403 {
		t.Fatal("group admission", w.Code, w.Body.String())
	}
	list, _ = db.ListConsoleUsers(ctx)
	bob := ""
	for _, u := range list {
		if u.Name == "oidc:bob" {
			bob = u.ID
		}
	}
	if bob == "" {
		t.Fatal("group-admitted user missing")
	}
	if err := db.DecideFederatedUser(ctx, bob, false, "admin", "reject-bob"); err != nil {
		t.Fatal(err)
	}
	before := users()
	if w := oidcLogin(t, s, f, "bob-2"); w.Code != 401 || users() != before {
		t.Fatal("rejected identity", w.Code, users(), before)
	}

	// With the flag off, an unlinked identity is refused and nothing is created.
	c.Features["federated_jit"] = false
	if got := scope(); got != "openid" {
		t.Fatal("scopes without JIT", got)
	}
	f.Extra = map[string]any{"sub": "cy", "email": "cy@example.com", "email_verified": true}
	if w := oidcLogin(t, s, f, "cy-1"); w.Code != 401 || users() != before {
		t.Fatal("flag off", w.Code, users())
	}
}

// The console decides pending JIT users through the admin API: approve once,
// reject once, nothing else; the routes vanish with the flag.
func TestJITDecisionRoutesWithPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.SetStore(db, 0)
	t.Setenv("JIT_ROUTE_DATABASE_URL", databaseURL)
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "JIT_ROUTE_DATABASE_URL"
	for _, flag := range []string{"federated_jit", "console_users", "granular_rbac", "oidc_login"} {
		c.Features[flag] = true
	}
	c.Admin.JIT = &config.JITProvisioning{AllowedEmailDomains: []string{"example.com"}}
	csrf := strings.Split(cookie, ".")[1]
	ctx := context.Background()
	pending, _, err := db.CreateFederatedUser(ctx, "oidc", "https://idp.example", "route-a", "a@example.com", "a@example.com", true, 1000, "route-a")
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := db.CreateFederatedUser(ctx, "oidc", "https://idp.example", "route-b", "b@example.com", "b@example.com", true, 1000, "route-b")
	if err != nil {
		t.Fatal(err)
	}
	if w := adminProviderRequest(s, "POST", "/api/admin/users/"+pending+"/approve", cookie, "", ""); w.Code != 403 {
		t.Fatal("approval without CSRF", w.Code)
	}
	if w := adminProviderRequest(s, "POST", "/api/admin/users/"+pending+"/approve", cookie, csrf, ""); w.Code != 204 {
		t.Fatal("approve", w.Code, w.Body.String())
	}
	if w := adminProviderRequest(s, "POST", "/api/admin/users/"+pending+"/reject", cookie, csrf, ""); w.Code != 409 || !strings.Contains(w.Body.String(), "jit_not_pending") {
		t.Fatal("decide twice", w.Code, w.Body.String())
	}
	if w := adminProviderRequest(s, "POST", "/api/admin/users/"+other+"/reject", cookie, csrf, ""); w.Code != 204 {
		t.Fatal("reject", w.Code, w.Body.String())
	}
	if _, err := db.GetActiveConsoleUser(ctx, pending); err != nil {
		t.Fatal("approved user inactive", err)
	}
	if _, err := db.GetActiveConsoleUser(ctx, other); err == nil {
		t.Fatal("rejected user active")
	}
	if w := adminProviderRequest(s, "POST", "/api/admin/users/not-an-id/approve", cookie, csrf, ""); w.Code != 400 {
		t.Fatal("invalid id", w.Code)
	}
	c.Features["federated_jit"] = false
	if w := adminProviderRequest(s, "POST", "/api/admin/users/"+other+"/approve", cookie, csrf, ""); w.Code != 404 {
		t.Fatal("flag off", w.Code)
	}
}

// With backchannel logout, an approved JIT user signs in and its session is
// recorded like any other: the approved link resolves the subject.
func TestOIDCJITWithBackchannelLogout(t *testing.T) {
	s, f, db, _, _ := oidcLogoutFixture(t)
	c := s.config.Load()
	for _, flag := range []string{"federated_jit", "granular_rbac", "team_scoped_console", "team_management", "identity_management", "usage_analytics", "request_logs"} {
		c.Features[flag] = true
	}
	c.Admin.JIT = &config.JITProvisioning{AllowedEmailDomains: []string{"example.com"}}
	ctx := context.Background()
	id, _, err := db.CreateFederatedUser(ctx, "oidc", f.Server.URL, "jit-backchannel", "dee@example.com", "dee@example.com", false, 1000, "bc")
	if err != nil {
		t.Fatal(err)
	}
	team, err := db.CreateTeam(ctx, "Backchannel JIT", "bc-team")
	if err != nil {
		t.Fatal(err)
	}
	user, err := db.GetActiveConsoleUser(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpdateConsoleUser(ctx, id, user.Name, "user", []string{team.ID}, user.Version, "admin", "bc-member"); err != nil {
		t.Fatal(err)
	}
	f.Extra = map[string]any{"sub": "jit-backchannel", "sid": "sid-jit", "email": "dee@example.com", "email_verified": true}
	w := oidcLogin(t, s, f, "bc-1")
	if w.Code != 303 || w.Header().Get("Location") != "/ui" {
		t.Fatal("JIT login with backchannel logout", w.Code, w.Body.String())
	}
	var session *http.Cookie
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name == adminCookie {
			session = cookie
		}
	}
	if gatewaytest.OIDCSessionRequest(s, session).Code != 200 {
		t.Fatal("JIT session not accepted")
	}
	// The IdP's logout token for that subject revokes the JIT session.
	claims := gatewaytest.LogoutClaims(f)
	claims["sub"] = "jit-backchannel"
	if gatewaytest.SendOIDCLogout(s, f.Sign(t, claims)).Code != 200 || gatewaytest.OIDCSessionRequest(s, session).Code != 401 {
		t.Fatal("backchannel logout did not revoke the JIT session")
	}
}
