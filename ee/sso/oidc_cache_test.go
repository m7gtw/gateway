package sso

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"golang.org/x/oauth2"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// GetOIDC took TryLock before looking at the ready runtime, so a
// login or back-channel logout that arrived while another request held the
// lock was told "busy" even though nothing needed initializing.
func TestOIDCReadyRuntimeIsServedWhileTheLockIsHeld(t *testing.T) {
	f := gatewaytest.NewFakeOIDC(t)
	s := oidcGateway(t, f)
	first, err := ssoOf(s).getOIDC(context.Background(), s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	ssoOf(s).st().oidcMu.Lock()
	got, err := ssoOf(s).getOIDC(context.Background(), s.config.Load())
	ssoOf(s).st().oidcMu.Unlock()
	if err != nil || got != first {
		t.Fatal("ready runtime refused while the lock was held:", err)
	}
	// Many concurrent callers all get the same runtime, with no "busy".
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if rt, err := ssoOf(s).getOIDC(context.Background(), s.config.Load()); err != nil || rt != first {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	// A configuration change still serializes the rebuild.
	editLiveConfig(t, s, func(cfg *config.Config) { cfg.Admin.OIDC.ClientID = "gateway-2" })
	ssoOf(s).st().oidcMu.Lock()
	_, err = ssoOf(s).getOIDC(context.Background(), s.config.Load())
	ssoOf(s).st().oidcMu.Unlock()
	if err == nil {
		t.Fatal("a changed configuration reused the old runtime")
	}
	if rt, err := ssoOf(s).getOIDC(context.Background(), s.config.Load()); err != nil || rt == first || rt.oauth.ClientID != "gateway-2" {
		t.Fatal("rebuild after a configuration change", err)
	}
}

// The token endpoint's half (the discovery half is in internal/gateway,
// TestOIDCFailuresLogTheirCause): a refusal is logged with its status and
// OAuth code only.
func TestOIDCExchangeFailureCauseIsStatusAndCode(t *testing.T) {
	cause := oidcExchangeCause(&oauth2.RetrieveError{Response: &http.Response{StatusCode: 400}, Body: []byte(`{"error":"invalid_grant","echo":"code=secret"}`), ErrorCode: "invalid_grant"})
	if len(cause) != 4 || cause[1] != 400 || cause[3] != "invalid_grant" {
		t.Fatal(cause)
	}
	if other := oidcExchangeCause(errors.New("dial tcp: refused")); other[0] != "error" {
		t.Fatal(other)
	}
}
