package sso

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
	"golang.org/x/oauth2"
)

func TestOIDCStartCookieStatePKCEAndCodeReplay(t *testing.T) {
	f := gatewaytest.NewFakeOIDC(t)
	s := gatewayOIDC(t, f)
	handler := s.Handler()
	// The real serving handler must now obtain current SQL MFA authority even
	// with no requirement. A protocol fixture cannot manufacture that authority.
	unavailable := httptest.NewRecorder()
	handler.ServeHTTP(unavailable, httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/start", nil))
	if unavailable.Code != 503 || f.Exchanges != 0 || len(unavailable.Result().Cookies()) != 0 {
		t.Fatal("no-store start bypassed live authority or exchanged a code")
	}
	startRuntime, e := moduleOf(s).getOIDC(context.Background(), gatewaytest.Running(s))
	if e != nil {
		t.Fatal(e)
	}
	start := httptest.NewRecorder()
	moduleOf(s).oidcProtocolStart(start, httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/start", nil), gatewaytest.Running(s), startRuntime, store.FederatedMFAAuthority{ProviderID: "oidc"})
	if start.Code != 302 {
		t.Fatal(start.Code, start.Body.String())
	}
	location, _ := url.Parse(start.Header().Get("Location"))
	q := location.Query()
	f.Nonce = q.Get("nonce")
	f.Challenge = q.Get("code_challenge")
	if q.Get("code_challenge_method") != "S256" || f.Challenge == "" || f.Nonce == "" || q.Get("state") == "" {
		t.Fatal("missing PKCE/state/nonce")
	}
	cookies := start.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode || strings.Contains(cookies[0].Value, f.Nonce) {
		t.Fatal("unsafe flow cookie")
	}
	flow, err := openOIDC(gatewaytest.Running(s), cookies[0].Value)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := moduleOf(s).getOIDC(context.Background(), gatewaytest.Running(s))
	if err != nil {
		t.Fatal(err)
	}
	// Real HTTP token endpoint enforces verifier and single-use code, as required by OIDC.
	token, err := runtime.oauth.Exchange(oidc.ClientContext(context.Background(), runtime.client), "one-use-code" /* verifier supplied below */, oauth2.VerifierOption(flow.Verifier))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(start.Body.String(), token.AccessToken) {
		t.Fatal("token leaked")
	}
	if _, err := runtime.oauth.Exchange(oidc.ClientContext(context.Background(), runtime.client), "one-use-code", oauth2.VerifierOption(flow.Verifier)); err == nil {
		t.Fatal("authorization code replay accepted")
	}
	before := f.Exchanges
	for _, kind := range []string{"wrong-state", "tampered-cookie", "expired", "missing-cookie"} {
		t.Run(kind, func(t *testing.T) {
			value := cookies[0].Value
			state := flow.State
			if kind == "wrong-state" {
				state = "wrong"
			}
			if kind == "tampered-cookie" {
				value = "tampered"
			}
			if kind == "expired" {
				expired := flow
				expired.Expires = time.Now().Add(-time.Minute).Unix()
				value, _ = sealOIDC(gatewaytest.Running(s), expired)
			}
			r := httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/callback?code=another&state="+state, nil)
			if kind != "missing-cookie" {
				r.AddCookie(&http.Cookie{Name: oidcStateCookie, Value: value})
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != 401 {
				t.Fatal(w.Code)
			}
			if strings.Contains(w.Body.String(), "secret") {
				t.Fatal("secret leaked")
			}
			if len(w.Result().Cookies()) == 0 || w.Result().Cookies()[0].MaxAge != -1 {
				t.Fatal("state not cleared")
			}
		})
	}
	if f.Exchanges != before {
		t.Fatal("invalid state reached token endpoint")
	}
}

func TestOIDCPublicMetadataAndNetworkTrust(t *testing.T) {
	f := gatewaytest.NewFakeOIDC(t)
	s := gatewayOIDC(t, f)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/providers", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Corporate login") {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, secret := range []string{"subject-one", "client-secret", "issuer_url", gatewaytest.OIDCTestUser} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatal("private OIDC config leaked")
		}
	}
	editConfig(s, func(cfg *config.Config) { cfg.Features["oidc_login"] = false })
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/providers", nil))
	if !strings.Contains(w.Body.String(), `"providers":[]`) {
		t.Fatal(w.Body.String())
	}
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/start", nil))
	if w.Code != 404 {
		t.Fatal("flag did not gate start")
	}
	editConfig(s, func(cfg *config.Config) { cfg.Features["oidc_login"] = true })
	r := httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/start", nil)
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("cross-site start accepted")
	}
	r = httptest.NewRequest("GET", "http://evil.example/api/v1/admin/auth/oidc/start", nil)
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 400 {
		t.Fatal("host mismatch accepted")
	}
	transport := oidcTransport{base: http.DefaultTransport, origins: map[string]bool{f.Server.URL: true}, loopback: true}
	blocked, _ := http.NewRequest("GET", "http://127.0.0.1:1/steal", nil)
	if _, err := transport.RoundTrip(blocked); err == nil {
		t.Fatal("untrusted endpoint accepted")
	}
	flow := oidcFlow{State: "s", Nonce: "n", Verifier: "v", Fingerprint: "f", Expires: time.Now().Add(time.Minute).Unix()}
	cookie, _ := sealOIDC(gatewaytest.Running(s), flow)
	editConfig(s, func(cfg *config.Config) {
		cfg.Admin.OIDC.RedirectURL = "http://localhost:9999/api/v1/admin/auth/oidc/callback"
	})
	if _, err := openOIDC(gatewaytest.Running(s), cookie); err == nil {
		t.Fatal("cookie not bound to redirect URL")
	}
}

func TestOIDCExchangeAdmissionHasNoQueue(t *testing.T) {
	f := gatewaytest.NewFakeOIDC(t)
	s := gatewayOIDC(t, f)
	runtime, err := moduleOf(s).getOIDC(context.Background(), gatewaytest.Running(s))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		runtime.exchangeLimit <- struct{}{}
	}
	flow := oidcFlow{State: "test-state", Nonce: "test-nonce", Verifier: oauth2.GenerateVerifier(), Fingerprint: runtime.fingerprint, Expires: time.Now().Add(time.Minute).Unix()}
	sealed, err := sealOIDC(gatewaytest.Running(s), flow)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/callback?code=test-code&state=test-state", nil)
	request.AddCookie(&http.Cookie{Name: oidcStateCookie, Value: sealed})
	// Without live SQL authority the serving callback refuses before any
	// exchange; with explicit authority the exchange admission is reached.
	refused := httptest.NewRecorder()
	s.Handler().ServeHTTP(refused, request)
	if refused.Code != 401 || f.Exchanges != 0 {
		t.Fatal("callback without live assurance authority", refused.Code)
	}
	response := httptest.NewRecorder()
	failed := false
	moduleOf(s).oidcCallbackAuthorized(response, request, gatewaytest.Running(s), context.Background(), flow, "test-code", store.FederatedMFAAuthority{ProviderID: "oidc"}, func() { failed = true })
	if response.Code != 503 || failed || f.Exchanges != 0 {
		t.Fatal("excess login was queued or exchanged", response.Code)
	}
}

// TestLoginPageReportsUnreadableSSOProvidersPostgres: when a named OIDC
// provider's state cannot be read (its table locked past the bound), the
// public sign-in metadata says so (sso_unavailable) instead of silently
// dropping the provider's button; a provider that is turned off is left
// out without being counted, and the legacy provider, which needs no
// database, stays listed.
func TestLoginPageReportsUnreadableSSOProvidersPostgres(t *testing.T) {
	f := gatewaytest.NewFakeOIDC(t)
	s := gatewayOIDC(t, f)
	db, databaseURL := isolatedPostgresStore(t)
	s.SetStore(db, 0)
	named := config.NamedOIDCProvider{ID: "work", OIDC: *gatewaytest.Running(s).Admin.OIDC}
	named.Label = "Work account"
	named.RedirectURL = "http://localhost:8080/api/v1/admin/auth/oidc/work/callback"
	off := named
	off.ID, off.Label, off.Disabled = "retired", "Retired account", true
	for _, c := range []*config.Config{gatewaytest.Base(s), gatewaytest.Running(s)} {
		c.Features["oidc_providers"] = true
		c.Admin.OIDCProviders = []config.NamedOIDCProvider{named, off}
	}
	providers := func() string {
		t.Helper()
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/providers", nil))
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	// The named providers' base is recorded once, as a boot does.
	if e := db.EnsureOIDCProviderBase(context.Background(), gatewaytest.Base(s).Admin.OIDCProviders, 0, gatewaytest.Base(s).Features); e != nil {
		t.Fatal(e)
	}
	if body := providers(); !strings.Contains(body, "Work account") || strings.Contains(body, "sso_unavailable") || strings.Contains(body, "Retired account") {
		t.Fatal("before the stall", body)
	}
	release := lockTable(t, databaseURL, "gateway_named_oidc_generations")
	body := providers()
	release()
	if !strings.Contains(body, `"sso_unavailable":1`) || strings.Contains(body, "Work account") || !strings.Contains(body, "Corporate login") {
		t.Fatal("unreadable provider not reported", body)
	}
	if body := providers(); !strings.Contains(body, "Work account") || strings.Contains(body, "sso_unavailable") {
		t.Fatal("after the stall", body)
	}
}
