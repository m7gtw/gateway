package sso

import (
	"context"
	"crypto"
	"testing"

	"github.com/coreos/go-oidc/v3/oidc"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

func TestNamedVendorOIDCSignedIssuerAndTenant(t *testing.T) {
	f := gatewaytest.NewFakeOIDC(t)
	tenant := "12345678-1234-1234-1234-123456789abc"
	for _, issuer := range []string{config.GoogleOIDCIssuer, "https://login.microsoftonline.com/" + tenant + "/v2.0"} {
		o := &config.OIDC{IssuerURL: issuer, ClientID: "gateway", SubjectUsers: map[string]string{"subject-one": gatewaytest.OIDCTestUser}}
		rt := &oidcRuntime{named: true, verifier: oidc.NewVerifier(issuer, &oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{&f.Key.PublicKey}}, &oidc.Config{ClientID: "gateway", SupportedSigningAlgs: []string{"RS256"}})}
		for _, test := range []string{"valid", "bare", "bad-signature", "bad-nonce", "foreign-issuer", "missing-tid", "wrong-tid", "null-tid", "numeric-tid"} {
			claims := f.Claims("vendor-nonce")
			claims["iss"] = issuer
			claims["tid"] = tenant
			switch test {
			case "bare":
				claims["iss"] = "accounts.google.com"
			case "bad-nonce":
				claims["nonce"] = "other"
			case "foreign-issuer":
				claims["iss"] = "https://foreign.example"
			case "missing-tid":
				delete(claims, "tid")
			case "wrong-tid":
				claims["tid"] = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
			case "null-tid":
				claims["tid"] = nil
			case "numeric-tid":
				claims["tid"] = 5
			}
			raw := f.Sign(t, claims)
			if test == "bad-signature" {
				other := gatewaytest.NewFakeOIDC(t)
				raw = other.Sign(t, claims)
			}
			_, e := verifyOIDCSubject(context.Background(), rt, o, raw, "vendor-nonce", nil, nil)
			valid := test == "valid" || issuer == config.GoogleOIDCIssuer && (test == "bare" || test == "missing-tid" || test == "wrong-tid" || test == "null-tid" || test == "numeric-tid")
			if (e == nil) != valid {
				t.Fatalf("%s %s accepted=%v", issuer, test, e == nil)
			}
			if valid && !verifiedNamedIssuer(config.NamedOIDCProvider{OIDC: *o}, claims["iss"]) {
				t.Fatal("verified session recording lost issuer alias")
			}
		}
		if issuer == config.GoogleOIDCIssuer {
			rt.named = false
			claims := f.Claims("vendor-nonce")
			claims["iss"] = "accounts.google.com"
			if _, e := verifyOIDCSubject(context.Background(), rt, o, f.Sign(t, claims), "vendor-nonce", nil, nil); e == nil {
				t.Fatal("legacy admitted named-only bare alias")
			}
		}
	}
}
