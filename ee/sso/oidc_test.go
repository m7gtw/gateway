package sso

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

func TestOIDCIdentityVerification(t *testing.T) {
	f := gatewaytest.NewFakeOIDC(t)
	s := oidcGateway(t, f)
	runtime, err := ssoOf(s).getOIDC(context.Background(), s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	token := f.Sign(t, f.Claims("nonce-one"))
	id, err := verifyOIDCSubject(context.Background(), runtime, s.config.Load().Admin.OIDC, token, "nonce-one", nil, nil)
	if err != nil || id != gatewaytest.OIDCTestUser {
		t.Fatalf("verified mapping failed: %v", err)
	}
	for _, kind := range []string{"issuer", "audience", "expired", "nonce", "subject", "signature"} {
		t.Run(kind, func(t *testing.T) {
			claims := f.Claims("nonce-one")
			switch kind {
			case "issuer":
				claims["iss"] = "https://evil.example"
			case "audience":
				claims["aud"] = "different-client"
			case "expired":
				claims["exp"] = time.Now().Add(-time.Hour).Unix()
			case "nonce":
				claims["nonce"] = "other"
			case "subject":
				claims["sub"] = "unknown-admin"
			}
			raw := f.Sign(t, claims)
			if kind == "signature" {
				p := strings.Split(raw, ".")
				p[2] = base64.RawURLEncoding.EncodeToString(make([]byte, 256))
				raw = strings.Join(p, ".")
			}
			if _, err := verifyOIDCSubject(context.Background(), runtime, s.config.Load().Admin.OIDC, raw, "nonce-one", nil, nil); err == nil {
				t.Fatal("invalid identity accepted")
			}
		})
	}
}
func TestOIDCDiscoveryRejectsUntrustedEndpointsRedirectAndOversize(t *testing.T) {
	for _, kind := range []string{"foreign-token", "redirect", "oversize"} {
		t.Run(kind, func(t *testing.T) {
			var issuer *httptest.Server
			issuer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if kind == "redirect" {
					http.Redirect(w, r, "http://127.0.0.1:1/steal", 302)
					return
				}
				if kind == "oversize" {
					io.WriteString(w, strings.Repeat("x", (1<<20)+1))
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"issuer": issuer.URL, "authorization_endpoint": issuer.URL + "/auth", "token_endpoint": "https://evil.example/steal", "jwks_uri": issuer.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
			}))
			defer issuer.Close()
			f := gatewaytest.NewFakeOIDC(t)
			s := oidcGateway(t, f)
			editLiveConfig(t, s, func(cfg *config.Config) { cfg.Admin.OIDC.IssuerURL = issuer.URL })
			if _, err := ssoOf(s).getOIDC(context.Background(), s.config.Load()); err == nil {
				t.Fatal("unsafe discovery accepted")
			}
		})
	}
}

func TestOIDCDiscoveryContentionAndCancellationAreBounded(t *testing.T) {
	f := gatewaytest.NewFakeOIDC(t)
	s := oidcGateway(t, f)
	ssoOf(s).st().oidcMu.Lock()
	started := time.Now()
	if _, err := ssoOf(s).getOIDC(context.Background(), s.config.Load()); err == nil {
		t.Fatal("concurrent initialization should be rejected")
	}
	ssoOf(s).st().oidcMu.Unlock()
	if time.Since(started) > 100*time.Millisecond {
		t.Fatal("OIDC initialization queued without a bound")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ssoOf(s).getOIDC(ctx, s.config.Load()); err == nil {
		t.Fatal("canceled request initialized OIDC")
	}
}
