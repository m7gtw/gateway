package gateway

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func loginFrom(s *Server, remote string, edit func(*http.Request)) *http.Cookie {
	r := httptest.NewRequest("POST", "/api/v1/admin/login", strings.NewReader(`{"token":"`+tokenLoginAdminToken+`"}`))
	r.RemoteAddr = remote
	if edit != nil {
		edit(r)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(loginBodyRecorder{ResponseRecorder: w}, r)
	for _, c := range w.Result().Cookies() {
		if c.Name == adminCookie {
			return c
		}
	}
	return nil
}

func forwarded(proto string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", proto) }
}

// TestSessionCookieSecureBehindATLSProxy: with admin.allow_insecure_http the
// cookie is Secure when the request arrived over HTTPS, here or at a trusted
// proxy, and only then; without it the cookie is always Secure.
func TestSessionCookieSecureBehindATLSProxy(t *testing.T) {
	s, _ := adminFixture(t)
	if !s.base.Admin.AllowInsecureHTTP {
		t.Fatal("the fixture no longer allows plain HTTP")
	}
	trusted := *s.base
	trusted.Server.TrustedProxies = []string{"10.0.0.0/8"}
	s.sourceIP = newSourceIPPolicy(&trusted)
	const proxy, stranger = "10.1.2.3:4000", "203.0.113.9:4000"

	for name, tc := range map[string]struct {
		remote string
		edit   func(*http.Request)
		secure bool
	}{
		"direct plain HTTP keeps working without Secure": {stranger, nil, false},
		"a trusted proxy that received HTTPS":            {proxy, forwarded("https"), true},
		"a chain whose first hop was HTTPS":              {proxy, forwarded("https, http"), true},
		"a trusted proxy that received HTTP":             {proxy, forwarded("http"), false},
		"a trusted proxy that says nothing":              {proxy, nil, false},
		"the header from an untrusted peer":              {stranger, forwarded("https"), false},
		"a chain whose first hop was HTTP":               {proxy, forwarded("http, https"), false},
		"two headers": {proxy, func(r *http.Request) {
			r.Header.Add("X-Forwarded-Proto", "https")
			r.Header.Add("X-Forwarded-Proto", "https")
		}, false},
		"TLS on this listener": {stranger, func(r *http.Request) { r.TLS = &tls.ConnectionState{} }, true},
	} {
		c := loginFrom(s, tc.remote, tc.edit)
		if c == nil {
			t.Fatalf("%s: no session cookie", name)
		}
		if c.Secure != tc.secure {
			t.Fatalf("%s: Secure = %v, want %v", name, c.Secure, tc.secure)
		}
	}

	// No trusted proxy configured: the header is never believed.
	s.sourceIP = newSourceIPPolicy(s.base)
	if c := loginFrom(s, proxy, forwarded("https")); c == nil || c.Secure {
		t.Fatalf("X-Forwarded-Proto was believed without server.trusted_proxies: %+v", c)
	}

	// allow_insecure_http false: Secure whatever the request looks like.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.AllowInsecureHTTP = false })
	for _, edit := range []func(*http.Request){nil, forwarded("http")} {
		if c := loginFrom(s, stranger, edit); c == nil || !c.Secure {
			t.Fatalf("a cookie without Secure with allow_insecure_http false: %+v", c)
		}
	}
}
