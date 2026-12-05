package sso

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/gatewaytest"
)

func TestOIDCLogoutJWTValidationOfficialClaims(t *testing.T) {
	f := gatewaytest.NewFakeOIDC(t)
	s := oidcGateway(t, f)
	runtime, e := ssoOf(s).getOIDC(context.Background(), s.config.Load())
	if e != nil {
		t.Fatal(e)
	}
	for _, test := range []struct {
		name   string
		mutate func(map[string]any)
		valid  bool
	}{
		{"subject", func(c map[string]any) {}, true}, {"sid-only", func(c map[string]any) { delete(c, "sub"); c["sid"] = "idp-session-one" }, true}, {"both", func(c map[string]any) { c["sid"] = "idp-session-one" }, true}, {"aud-array", func(c map[string]any) { c["aud"] = []string{"gateway", "another-rp"} }, true},
		{"wrong-issuer", func(c map[string]any) { c["iss"] = "https://other.example" }, false}, {"wrong-audience", func(c map[string]any) { c["aud"] = "inference-api" }, false}, {"nonce", func(c map[string]any) { c["nonce"] = "not-a-logout" }, false}, {"nonce-null", func(c map[string]any) { c["nonce"] = nil }, false},
		{"missing-events", func(c map[string]any) { delete(c, "events") }, false}, {"wrong-event", func(c map[string]any) { c["events"] = map[string]any{"other": map[string]any{}} }, false}, {"event-null", func(c map[string]any) { c["events"] = map[string]any{oidcLogoutEventName: nil} }, false}, {"missing-sub-sid", func(c map[string]any) { delete(c, "sub") }, false}, {"sid-number", func(c map[string]any) { c["sid"] = 1 }, false},
		{"missing-jti", func(c map[string]any) { delete(c, "jti") }, false}, {"jti-number", func(c map[string]any) { c["jti"] = 42 }, false}, {"old-iat", func(c map[string]any) { c["iat"] = time.Now().Add(-6 * time.Minute).Unix() }, false}, {"future-iat", func(c map[string]any) { c["iat"] = time.Now().Add(time.Minute).Unix() }, false}, {"missing-iat", func(c map[string]any) { delete(c, "iat") }, false}, {"fractional-iat", func(c map[string]any) { c["iat"] = 123.4 }, false},
		{"expired", func(c map[string]any) { c["exp"] = time.Now().Add(-time.Minute).Unix() }, false}, {"missing-exp", func(c map[string]any) { delete(c, "exp") }, false}, {"long-exp", func(c map[string]any) { c["exp"] = time.Now().Add(10 * time.Minute).Unix() }, false}, {"future-nbf", func(c map[string]any) { c["nbf"] = time.Now().Add(time.Minute).Unix() }, false}, {"wrong-azp", func(c map[string]any) { c["azp"] = "another-client" }, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			claims := gatewaytest.LogoutClaims(f)
			test.mutate(claims)
			token := f.Sign(t, claims)
			_, e := oidcLogoutPreflight(token)
			if e != nil {
				t.Fatal(e)
			}
			event, e := verifyOIDCLogout(context.Background(), runtime, s.config.Load().Admin.OIDC, token)
			if (e == nil) != test.valid {
				t.Fatalf("valid=%t err=%v", test.valid, e)
			}
			if test.valid && (event.IssuerKey == "" || event.JTIHash == "" || strings.Contains(fmt.Sprint(event), "subject-one")) {
				t.Fatal("event binding missing or PII present")
			}
		})
	}
	rogue, e := rsa.GenerateKey(rand.Reader, 2048)
	if e != nil {
		t.Fatal(e)
	}
	old := f.Key
	f.Key = rogue
	token := f.Sign(t, gatewaytest.LogoutClaims(f))
	f.Key = old
	_, _ = oidcLogoutPreflight(token)
	if _, e = verifyOIDCLogout(context.Background(), runtime, s.config.Load().Admin.OIDC, token); e == nil {
		t.Fatal("untrusted signing key accepted")
	}
	for _, raw := range []string{`{"iss":"wrong","iss":"right"}`, `{"events":{"x":{},"x":{}}}`, `{"x":` + strings.Repeat(`[`, 50) + `0` + strings.Repeat(`]`, 50) + `}`} {
		if _, e := oidcStrictObject([]byte(raw)); e == nil {
			t.Fatal("ambiguous/deep JWT accepted")
		}
	}
	for _, header := range []string{`{"alg":"none"}`, `{"alg":"HS256"}`, `{"alg":"RS256","typ":"at+jwt"}`, `{"alg":"RS256","alg":"PS256"}`, `{"alg":"RS256","jku":"https://attacker.invalid/keys"}`} {
		token := base64.RawURLEncoding.EncodeToString([]byte(header)) + "." + base64.RawURLEncoding.EncodeToString([]byte(`{}`)) + ".signature"
		if _, e := oidcLogoutPreflight(token); e == nil {
			t.Fatal("unsafe header accepted")
		}
	}
}
