package gateway

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/m7gtw/gateway/internal/config"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func jwtReviewVerifier(t *testing.T, delayUntil time.Time) (*jwtAuthenticator, string) {
	t.Helper()
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !delayUntil.IsZero() {
			timer := time.NewTimer(time.Until(delayUntil))
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/jwk-set+json")
		json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "review-key", Use: "sig", Algorithm: "ES256"}}})
	}))
	t.Cleanup(server.Close)
	c := &config.Config{Features: map[string]bool{"jwt_inference": true}, JWTAuth: &config.JWTAuthConfig{IssuerURL: "https://review-issuer.example", Audience: "review-inference", JWKSURL: server.URL, AllowedOrigins: []string{server.URL}, AllowLoopbackHTTP: true, Algorithms: []string{"ES256"}, MaxTTLSeconds: 900}}
	issued := time.Now().Unix()
	expiry := issued + 60
	if !delayUntil.IsZero() {
		expiry = delayUntil.Unix()
	}
	claims := map[string]any{"iss": c.JWTAuth.IssuerURL, "aud": c.JWTAuth.Audience, "sub": "review-subject", "iat": issued, "nbf": issued - 1, "exp": expiry}
	return newJWTAuthenticator(c), signedJWT(t, key, "review-key", "at+jwt", claims)
}

// Independent regression: an access token must still be valid when asynchronous
// JWKS work and cryptographic verification finish, not only before network I/O.
func TestJWTReviewRejectsTokenExpiredDuringJWKSRefresh(t *testing.T) {
	expiry := time.Unix(time.Now().Unix()+2, 0)
	auth, token := jwtReviewVerifier(t, expiry.Add(50*time.Millisecond))
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	subject, e := auth.verify(ctx, token)
	if time.Now().Before(expiry) {
		t.Fatal("fixture did not cross expiration")
	}
	if !errors.Is(e, errJWTInvalid) || subject != "" {
		t.Fatalf("expired-during-refresh token authorized: subject=%q err=%v", subject, e)
	}
}
func TestJWTReviewCancelledCallerCannotUseWarmJWKS(t *testing.T) {
	auth, token := jwtReviewVerifier(t, time.Time{})
	if _, e := auth.verify(context.Background(), token); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	subject, e := auth.verify(ctx, token)
	if e == nil || subject != "" {
		t.Fatalf("canceled verifier returned identity from warm cache: %q %v", subject, e)
	}
}
