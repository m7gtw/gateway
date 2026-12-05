package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
)

const vendorTenant = "12345678-1234-1234-1234-123456789abc"

func TestNamedVendorOIDCTrustAndStaging(t *testing.T) {
	for _, tc := range []struct {
		issuer  string
		origins []string
		valid   bool
	}{
		{GoogleOIDCIssuer, []string{"https://oauth2.googleapis.com", "https://www.googleapis.com"}, true},
		{GoogleOIDCIssuer, nil, false},
		{GoogleOIDCIssuer, []string{"https://oauth2.googleapis.com"}, false},
		{GoogleOIDCIssuer + "/", nil, false},
		{"https://accounts.google.com.", nil, false},
		{"https://login.microsoftonline.com./" + vendorTenant + "/v2.0", nil, false}, {"https://accounts.google.com:443", nil, false}, {"https://ACCOUNTS.GOOGLE.COM", nil, false},
		{GoogleOIDCIssuer, []string{"https://evil.example"}, false},
		{"https://login.microsoftonline.com/" + vendorTenant + "/v2.0", nil, true},
		{"https://login.microsoftonline.com/common/v2.0", nil, false}, {"https://login.microsoftonline.com/organizations/v2.0", nil, false},
		{"https://login.microsoftonline.com/9188040d-6c67-4c5b-b112-36a304b66dad/v2.0", nil, false},
		{"https://login.microsoftonline.com/" + vendorTenant + "/v2.0/", nil, false},
		{"https://login.microsoftonline.com/" + vendorTenant + "/v2.0", []string{"https://graph.microsoft.com"}, false},
		{"https://issuer.example/realm", []string{"https://generic-keys.example"}, true},
	} {
		c := namedOIDCConfig(t)
		p := &c.Admin.OIDCProviders[0]
		p.IssuerURL = tc.issuer
		p.AllowedEndpointOrigins = tc.origins
		if got := c.ValidateNamedOIDCProviders() == nil; got != tc.valid {
			t.Fatalf("issuer %s validity got %v", tc.issuer, got)
		}
		if !tc.valid {
			p.Disabled = true
			if e := c.ValidateNamedOIDCProviders(); e != nil {
				t.Fatalf("disabled staging rejected: %v", e)
			}
		}
	}
}
func oldNamedAuthHash(p NamedOIDCProvider, features map[string]bool) string {
	raw, _ := json.Marshal([]any{NamedOIDCSecurityFingerprint(p), features["oidc_providers"], features["oidc_login"], features["ui"], features["console_users"], features["oidc_group_policy"], features["oidc_backchannel_logout"]})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func TestNamedVendorOIDCDefaultsAndFingerprintCompatibility(t *testing.T) {
	for _, vendor := range []string{"google", "microsoft"} {
		flag := vendor + "_oidc_login"
		if !KnownFeature(flag) || !RuntimeMutableFeature(flag) || TenantPlanFeature(flag) || !(&Config{}).FeatureOn(flag) {
			t.Fatal("standby operator flag contract")
		}
		for _, raw := range []string{"version: 1", "features: {}", "features: {" + flag + ": false}"} {
			c, e := decodeConfig([]byte(raw), true)
			if e != nil {
				t.Fatal(e)
			}
			want := raw != "features: {"+flag+": false}"
			if c.FeatureOn(flag) != want || c.Features[flag] != want {
				t.Fatal("decoded default/explicit false lost")
			}
		}
	}
	for _, issuer := range []string{GoogleOIDCIssuer, "https://login.microsoftonline.com/" + vendorTenant + "/v2.0", "https://issuer.example/realm"} {
		p := NamedOIDCProvider{ID: "profile", OIDC: OIDC{IssuerURL: issuer}}
		if issuer == GoogleOIDCIssuer {
			p.AllowedEndpointOrigins = []string{"https://oauth2.googleapis.com", "https://www.googleapis.com"}
		}
		features := map[string]bool{"oidc_providers": true, "oidc_login": true, "ui": true, "console_users": true}
		original := oldNamedAuthHash(p, features)
		if NamedOIDCAuthenticationFingerprint(p, features) != original || !NamedOIDCProviderEnabled(p, features) {
			t.Fatal("old raw profile/hash changed with omitted vendor flags")
		}
		for _, flag := range []string{"google_oidc_login", "microsoft_oidc_login"} {
			features[flag] = false
			vendor, _ := NamedOIDCVendor(issuer)
			matches := vendor != "" && flag == vendor+"_oidc_login"
			if (NamedOIDCAuthenticationFingerprint(p, features) != original) != matches || NamedOIDCProviderEnabled(p, features) == matches {
				t.Fatal("vendor flag crossed authority domains")
			}
			features[flag] = true
			if NamedOIDCAuthenticationFingerprint(p, features) != original {
				t.Fatal("enabled marker changed legacy hash bytes")
			}
		}
	}
	old := compiledEdition
	defer func() { compiledEdition = old }()
	compiledEdition = EditionManifest{Version: 1, Defaults: map[string]bool{"google_oidc_login": false}}
	p := NamedOIDCProvider{OIDC: OIDC{IssuerURL: GoogleOIDCIssuer, AllowedEndpointOrigins: []string{"https://oauth2.googleapis.com", "https://www.googleapis.com"}}}
	if NamedOIDCProviderEnabled(p, nil) {
		t.Fatal("edition default bypassed")
	}
	if !NamedOIDCProviderEnabled(p, map[string]bool{"google_oidc_login": true}) {
		t.Fatal("explicit operator override lost")
	}
	if _, e := ParseEditionManifest([]byte(`{"version":1,"defaults":{"google_oidc_login":true,"microsoft_oidc_login":true}}`)); e != nil {
		t.Fatal("standby flags unexpectedly require parents", e)
	}
}
