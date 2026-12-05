package sso

import (
	"context"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// A slow POST must occupy an admitted slot before its body is read. Otherwise
// the four-operation limit and subsequent timeout do not bound this public path.
func TestOIDCLogoutReviewAdmissionBoundsBodyReads(t *testing.T) {
	f := gatewaytest.NewFakeOIDC(t)
	s := gatewayOIDC(t, f)
	editConfig(s, func(cfg *config.Config) { cfg.Features["oidc_backchannel_logout"] = true })
	release := make(chan struct{})
	var wg sync.WaitGroup
	defer func() { close(release); wg.Wait() }()
	start := func() (<-chan struct{}, <-chan int) {
		body := &gatewaytest.ReviewLogoutBody{Started: make(chan struct{}), Release: release, Reader: strings.NewReader("logout_token=garbage")}
		done := make(chan int, 1)
		r := httptest.NewRequest("POST", "/api/v1/admin/auth/oidc/backchannel-logout", io.NopCloser(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(gatewaytest.LogoutRecorder{ResponseRecorder: w}, r)
			done <- w.Code
		}()
		return body.Started, done
	}
	for range cap(moduleOf(s).st().oidcLogoutLimit) {
		started, _ := start()
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("admitted POST did not begin reading body")
		}
	}
	started, done := start()
	select {
	case status := <-done:
		if status != http.StatusServiceUnavailable {
			t.Fatalf("saturated POST status=%d", status)
		}
	case <-started:
		t.Fatal("public logout request beyond concurrency limit entered unbounded body read")
	case <-time.After(time.Second):
		t.Fatal("saturated POST did not reject promptly")
	}
}

func TestOIDCLogoutReviewConcurrentCallbackAdmissionAcrossReplicas(t *testing.T) {
	s, f, db, _, userID := oidcLogoutFixture(t)
	replica := newGateway(t, gatewaytest.Running(s), gatewaytest.Host(s).Log())
	replica.SetStore(db, 0)
	if _, err := moduleOf(replica).getOIDC(context.Background(), gatewaytest.Running(replica)); err != nil {
		t.Fatal(err)
	}
	for iteration := 0; iteration < 12; iteration++ {
		started, err := db.OIDCSessionClock(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		sid := fmt.Sprintf("review-race-session-%d", iteration)
		loginClaims := f.Claims("review-nonce")
		loginClaims["sid"] = sid
		logout := gatewaytest.LogoutClaims(f)
		logout["sid"] = sid
		loginToken, logoutToken := f.Sign(t, loginClaims), f.Sign(t, logout)
		gate := make(chan struct{})
		admitted := make(chan struct {
			marker string
			err    error
		}, 1)
		revoked := make(chan int, 1)
		go func() {
			<-gate
			marker, err := moduleOf(s).recordVerifiedOIDCSession(context.Background(), gatewaytest.Running(s), loginToken, userID, started, time.Now().Add(time.Hour))
			admitted <- struct {
				marker string
				err    error
			}{marker, err}
		}()
		go func() { <-gate; revoked <- gatewaytest.SendOIDCLogout(replica, logoutToken).Code }()
		close(gate)
		result := <-admitted
		status := <-revoked
		if status != http.StatusOK {
			t.Fatalf("iteration %d logout=%d", iteration, status)
		}
		if errors.Is(result.err, store.ErrOIDCSessionRevoked) {
			continue
		}
		if result.err != nil {
			t.Fatal(result.err)
		}
		cookie := &http.Cookie{Name: eehooks.AdminCookie, Value: gatewaytest.SignSession(s, fmt.Sprintf("%d.%s.%s", time.Now().Add(time.Hour).Unix(), result.marker, "review-csrf"), gatewaytest.Running(s))}
		if got := gatewaytest.OIDCSessionRequest(s, cookie); got.Code != http.StatusUnauthorized {
			t.Fatalf("iteration %d concurrent callback revived revoked session=%d", iteration, got.Code)
		}
	}
}
