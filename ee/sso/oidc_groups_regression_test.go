package sso

import (
	"context"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

func TestOIDCGroupsReviewClaimNameIsLiteralAndNotNestedLookup(t *testing.T) {
	s, f := groupOIDCFixture(t)
	c := s.config.Load()
	c.Admin.OIDC.GroupPolicy = &config.OIDCGroupPolicy{Claim: "realm.groups", Match: "any", RequiredGroups: []string{"engineering"}}
	runtime, err := ssoOf(s).getOIDC(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	nested := f.Claims("literal-nonce")
	nested["realm"] = map[string]any{"groups": []string{"engineering"}}
	if _, err := verifyOIDCSubject(context.Background(), runtime, c.Admin.OIDC, f.Sign(t, nested), "literal-nonce", nil, nil); err == nil {
		t.Fatal("claim name unexpectedly interpreted as a path")
	}
	nested["realm.groups"] = []string{"engineering"}
	if got, err := verifyOIDCSubject(context.Background(), runtime, c.Admin.OIDC, f.Sign(t, nested), "literal-nonce", nil, nil); err != nil || got != gatewaytest.OIDCTestUser {
		t.Fatalf("literal claim rejected %s %v", got, err)
	}
}
