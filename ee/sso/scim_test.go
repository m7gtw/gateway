package sso

import (
	"context"
	"testing"

	"github.com/m7gtw/gateway/internal/gatewaytest"
)

func TestSCIMLinkOverridesStaticOIDCMapping(t *testing.T) {
	f := gatewaytest.NewFakeOIDC(t)
	s := oidcGateway(t, f)
	runtime, err := ssoOf(s).getOIDC(context.Background(), s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	o := s.config.Load().Admin.OIDC
	linked := func(sub string) string {
		if sub == "subject-one" {
			return "usr_ffffffffffffffffffffffffffffffff"
		}
		return ""
	}
	if id, err := verifyOIDCSubject(context.Background(), runtime, o, f.Sign(t, f.Claims("n1")), "n1", linked, nil); err != nil || id != "usr_ffffffffffffffffffffffffffffffff" {
		t.Fatalf("SCIM link must win over subject_users: %q %v", id, err)
	}
	none := func(string) string { return "" }
	if id, err := verifyOIDCSubject(context.Background(), runtime, o, f.Sign(t, f.Claims("n2")), "n2", none, nil); err != nil || id != gatewaytest.OIDCTestUser {
		t.Fatalf("static mapping must remain the fallback: %q %v", id, err)
	}
}
