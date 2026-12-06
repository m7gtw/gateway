package gateway

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"slices"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/mcpclient"
)

type jwtAuthenticator struct {
	limit                chan struct{}
	trust                *config.JWTAuthConfig
	fingerprint          string
	client               *http.Client
	mu                   sync.Mutex
	keys                 []jose.JSONWebKey
	expires, lastRefresh time.Time
	lastError            error
	flight               chan struct{}
}

func newJWTAuthenticator(c *config.Config) *jwtAuthenticator {
	if !c.Features["jwt_inference"] || c.JWTAuth == nil {
		return nil
	}
	trust := c.JWTAuth
	client, err := mcpclient.NewHTTPClient(trust.JWKSURL, mcpclient.NetworkPolicy{AllowedOrigins: trust.AllowedOrigins, AllowedPrivateCIDRs: trust.AllowedPrivateCIDRs, AllowLoopbackHTTP: trust.AllowLoopbackHTTP})
	if err != nil {
		return nil
	}
	client.Timeout = 5 * time.Second // timeout-policy:outbound the identity provider's key set
	if transport, ok := client.Transport.(*http.Transport); ok {
		transport.MaxResponseHeaderBytes = 64 << 10
	}
	return &jwtAuthenticator{trust: trust, fingerprint: trust.TrustFingerprint(), client: client, limit: make(chan struct{}, 32)}
}

// One refresh at a time, at most once per 30s (including failures), and a strict
// 5min usable lifetime. No stale key authorizes after expiry or an issuer change.
func (a *jwtAuthenticator) key(ctx context.Context, kid, alg string) (jose.JSONWebKey, error) {
	for {
		a.mu.Lock()
		now := time.Now()
		if now.Before(a.expires) {
			for _, key := range a.keys {
				if key.KeyID == kid && key.Algorithm == alg {
					a.mu.Unlock()
					return key, nil
				}
			}
		}
		if flight := a.flight; flight != nil {
			a.mu.Unlock()
			select {
			case <-ctx.Done():
				return jose.JSONWebKey{}, ErrJWTUnavailable
			case <-flight:
				continue
			}
		}
		if now.Sub(a.lastRefresh) < 30*time.Second {
			err := a.lastError
			if err == nil {
				err = errJWTInvalid
			}
			a.mu.Unlock()
			return jose.JSONWebKey{}, err
		}
		flight := make(chan struct{})
		a.flight = flight
		a.lastRefresh = now
		a.mu.Unlock()
		// timeout-policy:outbound one shared refresh of the identity provider's key set
		refreshCtx, stopRefresh := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		keys, err := a.fetch(refreshCtx)
		stopRefresh()
		a.mu.Lock()
		a.lastError = err
		if err == nil {
			a.keys = keys
			a.expires = time.Now().Add(5 * time.Minute)
		}
		a.flight = nil
		close(flight)
		a.mu.Unlock()
		if err != nil {
			return jose.JSONWebKey{}, err
		}
	}
}

func (a *jwtAuthenticator) fetch(ctx context.Context) ([]jose.JSONWebKey, error) {
	// timeout-policy:outbound the identity provider's key set
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, a.trust.JWKSURL, nil)
	if err != nil {
		return nil, ErrJWTUnavailable
	}
	request.Header.Set("Accept", "application/json, application/jwk-set+json")
	response, err := a.client.Do(request)
	if err != nil {
		return nil, ErrJWTUnavailable
	}
	defer response.Body.Close()
	media, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if response.StatusCode != 200 || err != nil || (media != "application/json" && media != "application/jwk-set+json") {
		return nil, ErrJWTUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, (256<<10)+1))
	if err != nil || len(raw) > 256<<10 {
		return nil, ErrJWTUnavailable
	}
	object, err := jwtJSONObject(raw)
	if err != nil {
		return nil, ErrJWTUnavailable
	}
	entries, ok := object["keys"].([]any)
	if !ok || len(entries) == 0 || len(entries) > 32 {
		return nil, ErrJWTUnavailable
	}
	for _, entry := range entries {
		key, ok := entry.(map[string]any)
		if !ok {
			return nil, ErrJWTUnavailable
		}
		if ops, present := key["key_ops"]; present {
			list, ok := ops.([]any)
			if !ok || len(list) != 1 || list[0] != "verify" {
				return nil, ErrJWTUnavailable
			}
		}
	}
	var set jose.JSONWebKeySet
	if json.Unmarshal(raw, &set) != nil || len(set.Keys) == 0 || len(set.Keys) > 32 {
		return nil, ErrJWTUnavailable
	}
	keys := []jose.JSONWebKey{}
	seen := map[string]bool{}
	for _, key := range set.Keys {
		if !validJWTKeyID(key.KeyID) || seen[key.KeyID] {
			return nil, ErrJWTUnavailable
		}
		seen[key.KeyID] = true
		if !key.Valid() || !key.IsPublic() || key.Use != "sig" {
			return nil, ErrJWTUnavailable
		}
		algorithm := ""
		switch public := key.Key.(type) {
		case *rsa.PublicKey:
			if public.N.BitLen() < 2048 || public.N.BitLen() > 8192 || public.E < 3 || public.E%2 == 0 {
				return nil, ErrJWTUnavailable
			}
			algorithm = "RS256"
		case *ecdsa.PublicKey:
			if public.Curve != elliptic.P256() {
				return nil, ErrJWTUnavailable
			}
			algorithm = "ES256"
		default:
			return nil, ErrJWTUnavailable
		}
		if key.Algorithm != "" && key.Algorithm != algorithm {
			return nil, ErrJWTUnavailable
		}
		key.Algorithm = algorithm
		if slices.Contains(a.trust.Algorithms, algorithm) {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil, ErrJWTUnavailable
	}
	return keys, nil
}
