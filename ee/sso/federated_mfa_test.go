package sso

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

func TestFederatedMFASignedOIDCProofBeforeJIT(t *testing.T) {
	key, e := rsa.GenerateKey(rand.Reader, 2048)
	if e != nil {
		t.Fatal(e)
	}
	f := &gatewaytest.FakeOIDC{Key: key}
	now := time.Unix(1700000000, 0)
	runtime := &oidcRuntime{verifier: oidc.NewVerifier("https://issuer.example", &oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{&key.PublicKey}}, &oidc.Config{ClientID: "gateway", Now: func() time.Time { return now }})}
	o := &config.OIDC{IssuerURL: "https://issuer.example"}
	p := &config.OIDCMFAProof{ContextClaim: "acr", AllowedACR: []string{"urn:strong"}, RequiredAMR: []string{"pwd", "otp"}}
	for _, kind := range []string{"strong", "password", "missing_context", "wrong_context", "duplicate_amr", "wrong_nonce"} {
		claims := map[string]any{"iss": o.IssuerURL, "sub": "new-subject", "aud": "gateway", "exp": now.Add(time.Hour).Unix(), "nonce": "nonce", "acr": "urn:strong", "amr": []any{"pwd", "otp"}}
		switch kind {
		case "password":
			claims["amr"] = []any{"pwd"}
		case "missing_context":
			delete(claims, "acr")
		case "wrong_context":
			claims["acr"] = "urn:weak"
		case "duplicate_amr":
			claims["amr"] = []any{"pwd", "otp", "otp"}
		case "wrong_nonce":
			claims["nonce"] = "foreign"
		}
		issued := 0
		_, e := verifyOIDCSubject(context.Background(), runtime, o, f.Sign(t, claims), "nonce", nil, func(*oidc.IDToken) (string, error) { issued++; return gatewaytest.OIDCTestUser, nil }, p)
		if (e == nil) != (kind == "strong") || issued != map[bool]int{true: 1, false: 0}[kind == "strong"] {
			t.Fatal("proof gate admitted weak evidence or ran JIT first", kind, e)
		}
	}
}
func TestFederatedMFAFreshnessContextsAndRequestSemantics(t *testing.T) {
	now := time.Unix(1700000000, 0)
	zero := int64(0)
	age := int64(300)
	for _, tc := range []struct {
		age  *int64
		at   any
		want bool
	}{{nil, nil, true}, {&zero, json.Number("1699999970"), true}, {&zero, json.Number("1699999969"), false}, {&age, json.Number("1699999670"), true}, {&age, json.Number("1699999669"), false}, {&age, json.Number("1700000030"), true}, {&age, json.Number("1700000031"), false}, {&age, nil, false}, {&age, "1700000000", false}} {
		if got := verifyFederatedMFAAge(tc.at, tc.age, now) == nil; got != tc.want {
			t.Fatal("auth_time boundary")
		}
	}
	p := &config.OIDCMFAProof{ContextClaim: "acrs", AllowedACR: []string{"c1"}, RequiredAMR: []string{}, MaxAuthAgeSeconds: &zero}
	for _, claims := range []string{`{"acrs":["c1"],"auth_time":1700000000}`, `{"acrs":"c1","auth_time":1700000000}`, `{"acr":"c1","auth_time":1700000000}`, `{"acrs":["c2"],"auth_time":1700000000}`, `{"acrs":["c1"],"iat":1700000000}`} {
		e := verifyOIDCMFAProof(base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))+"."+base64.RawURLEncoding.EncodeToString([]byte(claims))+".signature", p, now)
		if (e == nil) != (claims == `{"acrs":["c1"],"auth_time":1700000000}`) {
			t.Fatal("finite acr/acrs selector or auth_time substitution")
		}
	}
	a := store.FederatedMFAAuthority{ProviderID: "microsoft", Policy: &config.FederatedMFAPolicy{OIDC: p}}
	runtime := oidcRuntime{}
	runtime.oauth.Endpoint.AuthURL = "https://issuer.example/authorize"
	u, e := url.Parse(runtime.oauth.AuthCodeURL("state", federatedMFAOptions(a)...))
	if e != nil {
		t.Fatal(e)
	}
	if u.Query().Get("max_age") != "0" || u.Query().Get("claims") == "" {
		t.Fatal("zero freshness lost")
	}
	var request map[string]any
	if json.Unmarshal([]byte(u.Query().Get("claims")), &request) != nil {
		t.Fatal("typed request hints")
	}
	if !federatedMFAFlowMatches(nil, store.FederatedMFAAuthority{Epoch: 0}) || federatedMFAFlowMatches(nil, store.FederatedMFAAuthority{Epoch: 1}) {
		t.Fatal("old flow epoch protection")
	}
}
