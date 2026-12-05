package sso

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/go-jose/go-jose/v4"

	"github.com/m7gtw/gateway/internal/gatewaytest"
)

func TestOIDCGroupsVerifiedClaimsAnyAllAndNoProvisioning(t *testing.T) {
	s, f := groupOIDCFixture(t)
	c := s.config.Load()
	for _, tc := range []struct {
		name, mode                    string
		groups                        any
		missing, unknownSubject, want bool
	}{
		{name: "any", mode: "any", groups: []string{"engineering", "other"}, want: true},
		{name: "all", mode: "all", groups: []string{"engineering", "operators"}, want: true},
		{name: "all missing", mode: "all", groups: []string{"engineering"}},
		{name: "any absent", mode: "any", groups: []string{"admin"}},
		{name: "missing claim", mode: "any", missing: true},
		{name: "null", mode: "any", groups: nil},
		{name: "scalar", mode: "any", groups: "engineering"},
		{name: "mixed", mode: "any", groups: []any{"engineering", 7}},
		{name: "nested", mode: "any", groups: []any{map[string]string{"name": "engineering"}}},
		{name: "duplicate", mode: "any", groups: []string{"engineering", "engineering"}},
		{name: "control", mode: "any", groups: []string{"engineering", "bad\nname"}},
		{name: "case exact", mode: "any", groups: []string{"Engineering"}},
		{name: "no trimming", mode: "any", groups: []string{" engineering"}},
		{name: "unprovisioned", mode: "any", groups: []string{"engineering", "operators"}, unknownSubject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c.Admin.OIDC.GroupPolicy.Match = tc.mode
			runtime, err := ssoOf(s).getOIDC(context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
			claims := f.Claims("groups-nonce")
			if !tc.missing {
				claims["groups"] = tc.groups
			}
			if tc.unknownSubject {
				claims["sub"] = "unmapped-subject"
			}
			got, err := verifyOIDCSubject(context.Background(), runtime, c.Admin.OIDC, f.Sign(t, claims), "groups-nonce", nil, nil)
			if (err == nil) != tc.want || tc.want && got != gatewaytest.OIDCTestUser {
				t.Fatalf("allowed=%v user=%q", err == nil, got)
			}
		})
	}
	c.Features["oidc_group_policy"] = false
	runtime, err := ssoOf(s).getOIDC(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = verifyOIDCSubject(context.Background(), runtime, c.Admin.OIDC, f.Sign(t, f.Claims("legacy-nonce")), "legacy-nonce", nil, nil); err != nil {
		t.Fatal("flag off changed existing login", err)
	}
}
func TestOIDCGroupsRejectSignedDuplicateClaimsAndBoundClaimSize(t *testing.T) {
	s, f := groupOIDCFixture(t)
	c := s.config.Load()
	runtime, err := ssoOf(s).getOIDC(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: f.Key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "one"))
	if err != nil {
		t.Fatal(err)
	}
	claims := f.Claims("signed-nonce")
	claims["groups"] = []string{"denied"}
	raw, _ := json.Marshal(claims)
	duplicate := strings.TrimSuffix(string(raw), "}") + `,"\u0067roups":["engineering"]}`
	object, err := signer.Sign([]byte(duplicate))
	if err != nil {
		t.Fatal(err)
	}
	token, err := object.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = verifyOIDCSubject(context.Background(), runtime, c.Admin.OIDC, token, "signed-nonce", nil, nil); err == nil {
		t.Fatal("signed duplicate group claim accepted")
	}
	groups := make([]string, 129)
	for i := range groups {
		groups[i] = "engineering"
	}
	claims["groups"] = groups
	if _, err = verifyOIDCSubject(context.Background(), runtime, c.Admin.OIDC, f.Sign(t, claims), "signed-nonce", nil, nil); err == nil {
		t.Fatal("unbounded group claim accepted")
	}
	claims["groups"] = []string{"engineering"}
	claims["extra"] = strings.Repeat("x", 17<<10)
	if _, err = verifyOIDCSubject(context.Background(), runtime, c.Admin.OIDC, f.Sign(t, claims), "signed-nonce", nil, nil); err == nil {
		t.Fatal("oversized signed group assertion accepted")
	}
}
func TestOIDCGroupsFingerprintAndPrivateClone(t *testing.T) {
	s, _ := groupOIDCFixture(t)
	c := s.config.Load()
	active := oidcConfigFingerprint(c)
	if active == oidcFingerprint(c.Admin.OIDC) {
		t.Fatal("active policy did not fence legacy sessions")
	}
	copy, err := ssoOf(s).h.CloneConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	copy.Admin.OIDC.GroupPolicy.RequiredGroups[0] = "changed"
	if oidcConfigFingerprint(copy) == active || oidcConfigFingerprint(c) != active {
		t.Fatal("policy clone not independent or fingerprint misses required groups")
	}
	copy.Admin.OIDC.GroupPolicy.Match = "all"
	if oidcConfigFingerprint(copy) == active {
		t.Fatal("policy mode not fingerprinted")
	}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"required_groups", "engineering", "groups-reviewed-v1"} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("private group trust leaked")
		}
	}
	c.Features["oidc_group_policy"] = false
	if oidcConfigFingerprint(c) != oidcFingerprint(c.Admin.OIDC) {
		t.Fatal("disabled policy changed legacy fingerprint")
	}
}
