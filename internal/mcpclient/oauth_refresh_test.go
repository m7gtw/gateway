package mcpclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/testwait"
)

// The token endpoint's answer decides whether a refresh failure ends
// the grant. Only 400/401 (RFC 6749 section 5.2) do; everything else is
// transient and must leave the grant usable.
func TestRefreshClassifiesTokenEndpointFailures(t *testing.T) {
	var status int
	var contentType, body string
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			holdLimit := testwait.NewDeadline(t, r, "release")
			defer holdLimit.Stop()
			select {
			case <-release:
			case <-r.Context().Done():
			case <-holdLimit.C:
			}
			return
		}
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	defer srv.Close()
	defer close(release)
	p := NetworkPolicy{AllowedOrigins: []string{srv.URL}, AllowLoopbackHTTP: true}
	as := AuthServer{Issuer: srv.URL, TokenEndpoint: srv.URL + "/token"}
	for _, tc := range []struct {
		name               string
		status             int
		contentType, body  string
		revoked, transient bool
	}{
		{name: "invalid_grant", status: 400, contentType: "application/json", body: `{"error":"invalid_grant"}`, revoked: true},
		{name: "invalid_client", status: 401, contentType: "application/json", body: `{"error":"invalid_client"}`, revoked: true},
		{name: "400 without body", status: 400, revoked: true},
		{name: "temporarily_unavailable", status: 400, contentType: "application/json", body: `{"error":"temporarily_unavailable"}`, transient: true},
		{name: "slow_down", status: 400, contentType: "application/json; charset=utf-8", body: `{"error":"slow_down"}`, transient: true},
		{name: "500", status: 500, transient: true},
		{name: "502", status: 502, transient: true},
		{name: "503", status: 503, contentType: "application/json", body: `{"error":"invalid_grant"}`, transient: true},
		{name: "429", status: 429, transient: true},
		{name: "403", status: 403, transient: true},
		{name: "200 not JSON", status: 200, contentType: "text/html", body: "<html>", transient: true},
		{name: "200 without token", status: 200, contentType: "application/json", body: `{"token_type":"bearer"}`, transient: true},
		{name: "200 wrong type", status: 200, contentType: "application/json", body: `{"access_token":"a","token_type":"mac"}`, transient: true},
		{name: "ok", status: 200, contentType: "application/json", body: `{"access_token":"a","token_type":"Bearer","expires_in":60}`},
	} {
		status, contentType, body = tc.status, tc.contentType, tc.body
		token, err := Refresh(context.Background(), as, OAuthClient{ID: "c"}, "r", "", p)
		switch {
		case tc.revoked:
			if !errors.Is(err, ErrOAuthInvalidGrant) || !errors.Is(err, ErrOAuthGrant) || errors.Is(err, ErrOAuthUnavailable) {
				t.Fatal(tc.name, err)
			}
		case tc.transient:
			if !errors.Is(err, ErrOAuthUnavailable) || errors.Is(err, ErrOAuthInvalidGrant) {
				t.Fatal(tc.name, err)
			}
		default:
			if err != nil || token.AccessToken != "a" {
				t.Fatal(tc.name, token, err)
			}
		}
	}
	// A timeout and a refused connection are transient too.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := Refresh(ctx, AuthServer{TokenEndpoint: srv.URL + "/slow"}, OAuthClient{ID: "c"}, "r", "", p); !errors.Is(err, ErrOAuthUnavailable) {
		t.Fatal("timeout", err)
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	if _, err := Refresh(context.Background(), AuthServer{TokenEndpoint: closed.URL + "/token"}, OAuthClient{ID: "c"}, "r", "", NetworkPolicy{AllowedOrigins: []string{closed.URL}, AllowLoopbackHTTP: true}); !errors.Is(err, ErrOAuthUnavailable) {
		t.Fatal("connection refused", err)
	}
}
