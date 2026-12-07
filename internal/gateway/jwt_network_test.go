package gateway

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testwait"
)

func TestJWTPrevalidationRejectsAmbiguousHeaderClaimsAndRemoteKeyReferences(t *testing.T) {
	trust := &config.JWTAuthConfig{IssuerURL: "https://issuer.example", Audience: "gateway", Algorithms: []string{"RS256", "ES256"}, MaxTTLSeconds: 900}
	now := time.Now()
	payload := fmt.Sprintf(`{"iss":"https://issuer.example","aud":"gateway","sub":"service","iat":%d,"nbf":%d,"exp":%d}`, now.Unix(), now.Unix(), now.Add(time.Minute).Unix())
	enc := func(value string) string { return base64.RawURLEncoding.EncodeToString([]byte(value)) }
	for _, header := range []string{`{"alg":"none","kid":"a","typ":"at+jwt"}`, `{"alg":"HS256","kid":"a","typ":"at+jwt"}`, `{"alg":"RS256","kid":"a","typ":"JWT"}`, `{"alg":"RS256","kid":"a","typ":"at+jwt","jku":"http://169.254.169.254"}`, `{"alg":"RS256","kid":"a","typ":"at+jwt","jwk":{}}`, `{"alg":"HS256","alg":"RS256","kid":"a","typ":"at+jwt"}`} {
		if _, err := parseInferenceJWT(enc(header)+"."+enc(payload)+".AA", trust, now); err == nil {
			t.Fatal("dangerous header accepted")
		}
	}
	payload = strings.Replace(payload, `"sub":"service"`, `"sub":"other","sub":"service"`, 1)
	if _, err := parseInferenceJWT(enc(`{"alg":"RS256","kid":"a","typ":"at+jwt"}`)+"."+enc(payload)+".AA", trust, now); err == nil {
		t.Fatal("duplicate claims accepted")
	}
}
func TestJWTJWKSRejectsRedirectOversizeDuplicateAndPrivateKeys(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	good := jose.JSONWebKey{Key: &key.PublicKey, KeyID: "one", Use: "sig", Algorithm: "ES256"}
	bad := jose.JSONWebKey{Key: key, KeyID: "one", Use: "sig", Algorithm: "ES256"}
	duplicate, _ := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{good, good}})
	private, _ := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{bad}})
	var leaks atomic.Int32
	trap := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leaks.Add(1) }))
	defer trap.Close()
	for name, body := range map[string]string{"duplicate-kid": string(duplicate), "private": string(private), "oversize": strings.Repeat("x", (256<<10)+1), "ambiguous-json": `{"keys":[],"keys":[]}`, "symmetric": `{"keys":[{"kty":"oct","k":"c2VjcmV0","kid":"one","use":"sig"}]}`, "redirect": ""} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if name == "redirect" {
					http.Redirect(w, r, trap.URL, 307)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, body)
			}))
			defer server.Close()
			c := &config.Config{Features: map[string]bool{"jwt_inference": true}, JWTAuth: &config.JWTAuthConfig{JWKSURL: server.URL, AllowedOrigins: []string{server.URL}, AllowLoopbackHTTP: true, Algorithms: []string{"ES256"}}}
			auth := newJWTAuthenticator(c)
			if _, err := auth.fetch(context.Background()); !errors.Is(err, ErrJWTUnavailable) {
				t.Fatalf("unsafe JWKS accepted: %v", err)
			}
		})
	}
	if leaks.Load() != 0 {
		t.Fatal("JWKS redirect followed")
	}
}

func TestJWTVerifierRS256SingleRefreshAndCancellationRecovery(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		time.Sleep(20 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "rsa-one", Use: "sig", Algorithm: "RS256"}}})
	}))
	defer server.Close()
	c := &config.Config{Features: map[string]bool{"jwt_inference": true}, JWTAuth: &config.JWTAuthConfig{IssuerURL: "https://issuer.example", Audience: "gateway", JWKSURL: server.URL, AllowedOrigins: []string{server.URL}, AllowLoopbackHTTP: true, Algorithms: []string{"RS256"}, MaxTTLSeconds: 900}}
	auth := newJWTAuthenticator(c)
	claims := map[string]any{"iss": c.JWTAuth.IssuerURL, "aud": c.JWTAuth.Audience, "sub": "rsa-service", "iat": time.Now().Unix(), "nbf": time.Now().Add(-time.Second).Unix(), "exp": time.Now().Add(time.Minute).Unix()}
	token := signedJWT(t, key, "rsa-one", "at+jwt", claims)
	canceled, stop := context.WithCancel(context.Background())
	stop()
	if _, err = auth.verify(canceled, token); !errors.Is(err, ErrJWTUnavailable) {
		t.Fatal("canceled refresh succeeded")
	}
	results := make(chan error, 8)
	for range 8 {
		go func() {
			subject, err := auth.verify(context.Background(), token)
			if err == nil && subject != "rsa-service" {
				err = fmt.Errorf("wrong subject")
			}
			results <- err
		}()
	}
	for range 8 {
		if err = <-results; err != nil {
			t.Fatal("cancellation poisoned refresh or verification failed", err)
		}
	}
	if requests.Load() != 1 {
		t.Fatalf("JWKS refresh not singleflight: %d", requests.Load())
	}
}

func TestJWTCanceledLeaderCannotPoisonOrBypassSharedRefresh(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	started, release := make(chan struct{}), make(chan struct{})
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			close(started)
		}
		holdLimit := testwait.NewDeadline(t, r, "release")
		defer holdLimit.Stop()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		case <-holdLimit.C:
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "one", Use: "sig", Algorithm: "ES256"}}})
	}))
	defer server.Close()
	c := &config.Config{Features: map[string]bool{"jwt_inference": true}, JWTAuth: &config.JWTAuthConfig{IssuerURL: "https://issuer.example", Audience: "gateway", JWKSURL: server.URL, AllowedOrigins: []string{server.URL}, AllowLoopbackHTTP: true, Algorithms: []string{"ES256"}, MaxTTLSeconds: 900}}
	auth := newJWTAuthenticator(c)
	claims := map[string]any{"iss": c.JWTAuth.IssuerURL, "aud": c.JWTAuth.Audience, "sub": "service", "iat": time.Now().Unix(), "nbf": time.Now().Add(-time.Second).Unix(), "exp": time.Now().Add(time.Minute).Unix()}
	token := signedJWT(t, key, "one", "at+jwt", claims)
	leader, cancel := context.WithCancel(context.Background())
	results := make(chan error, 2)
	go func() {
		subject, err := auth.verify(leader, token)
		if subject != "" {
			err = fmt.Errorf("canceled leader authenticated")
		}
		results <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("fetch did not start")
	}
	cancel()
	go func() {
		subject, err := auth.verify(context.Background(), token)
		if err == nil && subject != "service" {
			err = fmt.Errorf("waiter lost subject")
		}
		results <- err
	}()
	close(release)
	unavailable, valid := 0, 0
	for range 2 {
		select {
		case err := <-results:
			if errors.Is(err, ErrJWTUnavailable) {
				unavailable++
			} else if err == nil {
				valid++
			} else {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("shared refresh did not complete")
		}
	}
	if unavailable != 1 || valid != 1 || requests.Load() != 1 {
		t.Fatal("caller cancellation changed shared trust fetch", unavailable, valid, requests.Load())
	}
	if _, err := auth.verify(context.Background(), signedJWT(t, key, "unrecognized", "at+jwt", claims)); !errors.Is(err, errJWTInvalid) || requests.Load() != 1 {
		t.Fatal("canceled leader bypassed refresh cooldown")
	}
	for range cap(auth.limit) {
		auth.limit <- struct{}{}
	}
	defer func() {
		for range cap(auth.limit) {
			<-auth.limit
		}
	}()
	if _, err := auth.verify(context.Background(), token); !errors.Is(err, ErrJWTUnavailable) {
		t.Fatal("verification admission did not fail closed")
	}
}
