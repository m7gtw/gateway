package sso

import (
	"context"
	"reflect"
	"testing"

	"github.com/m7gtw/gateway/internal/gatewaytest"
)

func TestOIDCBootTrustSurvivesPersistedSnapshotRefresh(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	f := gatewaytest.NewFakeOIDC(t)
	oidcServer := gatewayOIDC(t, f)
	s, _ := adminFixture(t)
	c := gatewaytest.Running(s)
	c.Admin.OIDC = gatewaytest.Running(oidcServer).Admin.OIDC
	c.Admin.OIDC.SessionEpoch = "snapshot-test"
	c.Features["oidc_login"] = true
	c.Features["oidc_backchannel_logout"] = true
	c.Features["console_users"] = true
	c.Storage.DatabaseURLEnv = "TEST_CLONE_OIDC_DB"
	t.Setenv("TEST_CLONE_OIDC_DB", databaseURL)
	s.SetStore(db, 0)
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gatewaytest.Running(s).Admin.OIDC, c.Admin.OIDC) {
		t.Fatal("refreshed OIDC trust changed")
	}
	runtime, err := moduleOf(s).getOIDC(context.Background(), gatewaytest.Running(s))
	if err != nil {
		t.Fatal(err)
	}
	id, err := verifyOIDCSubject(context.Background(), runtime, gatewaytest.Running(s).Admin.OIDC, f.Sign(t, f.Claims("clone-nonce")), "clone-nonce", nil, nil)
	if err != nil || id != gatewaytest.OIDCTestUser {
		t.Fatalf("refreshed trust cannot verify issuer: %v", err)
	}
}
