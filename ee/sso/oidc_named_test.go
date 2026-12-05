package sso

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/oauth2"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

func namedClaimsToken(claims string) string {
	return "header." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".signature"
}
func TestNamedOIDCStrictAudienceAndAuthorizedParty(t *testing.T) {
	for _, v := range []string{`{"aud":"client"}`, `{"aud":["client"]}`, `{"aud":"client","azp":"client"}`} {
		if e := validateNamedOIDCTokenClaims(namedClaimsToken(v), "client"); e != nil {
			t.Fatal(e)
		}
	}
	for _, v := range []string{`{"aud":["client","other"]}`, `{"aud":"client","azp":"other"}`, `{"aud":"client","azp":null}`, `{"aud":"client","azp":5}`, `{"aud":"other","aud":"client"}`, `{"aud":null}`, `{"aud":[]}`} {
		if validateNamedOIDCTokenClaims(namedClaimsToken(v), "client") == nil {
			t.Fatal("audience/authorized party ambiguity accepted")
		}
	}
}
func TestNamedOIDCCallbackIssuerBinding(t *testing.T) {
	issuer := "https://issuer.example"
	for _, tc := range []struct {
		q              url.Values
		required, want bool
	}{{nil, false, true}, {nil, true, false}, {url.Values{"iss": {issuer}}, true, true}, {url.Values{"iss": {issuer, "https://other.example"}}, false, false}, {url.Values{"iss": {""}}, false, false}, {url.Values{"iss": {"https://other.example"}}, false, false}} {
		if got := namedOIDCCallbackIssuer(tc.q, issuer, tc.required); got != tc.want {
			t.Fatal("callback issuer mixup boundary")
		}
	}
}
func TestNamedOIDCFlowDomainAndImmutableCapture(t *testing.T) {
	c := &config.Config{Admin: config.Admin{}}
	t.Setenv("NAMED_CAPTURE_SECRET", "synthetic-client-secret")
	t.Setenv("GATEWAY_UI_SESSION_KEY", "synthetic-session-key-for-testing-long")
	c.Admin.SessionKeyEnv = "GATEWAY_UI_SESSION_KEY"
	p := config.NamedOIDCProvider{ID: "first", OIDC: config.OIDC{Label: "First", SessionEpoch: "v1", ClientSecretEnv: "NAMED_CAPTURE_SECRET", RedirectURL: "https://gateway.example/api/v1/admin/auth/oidc/first/callback", SubjectUsers: map[string]string{"subject": gatewaytest.OIDCTestUser}}}
	c.Admin.OIDCProviders = []config.NamedOIDCProvider{p}
	s := &testServer{base: c}
	first, _, e := ssoOf(s).namedOIDCIdentity(p, 1, false)
	if e != nil {
		t.Fatal(e)
	}
	t.Setenv("NAMED_CAPTURE_SECRET", "rotated-client-secret")
	again, _, e := ssoOf(s).namedOIDCIdentity(p, 1, false)
	if e != nil || again != first {
		t.Fatal("generation recaptured material")
	}
	next, _, e := ssoOf(s).namedOIDCIdentity(p, 2, false)
	if e != nil || next.fingerprint == first.fingerprint {
		t.Fatal("new generation did not capture material")
	}
	if _, _, e = ssoOf(s).namedOIDCIdentity(p, 1, false); e == nil {
		t.Fatal("late old generation reinstalled")
	}
	flow := oidcFlow{State: "synthetic", Nonce: "nonce", Verifier: "verifier", Fingerprint: first.fingerprint}
	sealed, e := sealNamedOIDC(c, p, namedOIDCFlow{oidcFlow: flow})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = openNamedOIDC(c, p, sealed); e != nil {
		t.Fatal(e)
	}
	other := p
	other.ID = "second"
	if _, e = openNamedOIDC(c, other, sealed); e == nil {
		t.Fatal("foreign profile opened flow")
	}
	c.Admin.OIDC = &p.OIDC
	if _, e = openOIDC(c, sealed); e == nil {
		t.Fatal("legacy domain opened named flow")
	}
	raw, _ := json.Marshal(p)
	if string(raw) == "" {
		t.Fatal("invalid fixture")
	}
}

func TestNamedOIDCExchangeErrorsHaveFinitePrivacySafeCauses(t *testing.T) {
	secret := "synthetic-secret-echo"
	for _, e := range []error{&oauth2.RetrieveError{Response: &http.Response{StatusCode: 400}, ErrorCode: secret, ErrorDescription: secret, Body: []byte(secret)}, fmt.Errorf("malicious transport %s", secret), &url.Error{Op: "Post", URL: "https://user:" + secret + "@origin.invalid?token=" + secret, Err: errors.New(secret)}} {
		raw, _ := json.Marshal(oidcExchangeCause(e))
		if strings.Contains(string(raw), secret) {
			t.Fatal("untrusted endpoint error escaped finite classifier")
		}
	}
	raw, _ := json.Marshal(oidcExchangeCause(&oauth2.RetrieveError{ErrorCode: "invalid_grant"}))
	if !strings.Contains(string(raw), "invalid_grant") {
		t.Fatal("known finite OAuth code lost")
	}
}

func TestOIDCExchangeErrorPrivacyActualHTTP(t *testing.T) {
	secret := "synthetic-short-secret"
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if e := r.ParseForm(); e != nil || r.Form.Get("client_secret") != secret {
			t.Error("expected fixture credential was not received")
		}
		code := secret
		if r.URL.Path == "/known" {
			code = "invalid_grant"
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": secret})
	}))
	defer server.Close()
	for _, path := range []string{"/echo", "/known"} {
		cfg := oauth2.Config{ClientID: "client", ClientSecret: secret, Endpoint: oauth2.Endpoint{TokenURL: server.URL + path, AuthStyle: oauth2.AuthStyleInParams}}
		_, e := cfg.Exchange(t.Context(), "synthetic-code")
		if e == nil {
			t.Fatal("token failure fixture succeeded")
		}
		raw, _ := json.Marshal(oidcExchangeCause(e))
		if strings.Contains(string(raw), secret) {
			t.Fatal("OAuth endpoint echoed credential into diagnostic")
		}
		if path == "/known" && !strings.Contains(string(raw), "invalid_grant") {
			t.Fatal("finite known cause lost")
		}
	}
	if calls != 2 {
		t.Fatal("unexpected exchange replay")
	}
}
