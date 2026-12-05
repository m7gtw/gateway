package config

import (
	"strings"
	"testing"
)

func TestFederatedMFADisplayLabelsDoNotMutateStagedTrust(t *testing.T) {
	for _, label := range []string{"", "   ", strings.Repeat("x", 81), "bad\nlabel", string([]byte{0xff})} {
		c := &Config{Admin: Admin{OIDC: &OIDC{Label: label}, SAML: &SAMLSettings{Label: label}, OIDCProviders: NamedOIDCProviders{{ID: "named", OIDC: OIDC{Label: label}}}}}
		rows := FederatedMFAProviders(c)
		for i, want := range []string{"Legacy OIDC", "Corporate SAML", "named"} {
			if rows[i].Label != want {
				t.Fatal("staged label fallback missing")
			}
		}
		if c.Admin.OIDC.Label != label || c.Admin.SAML.Label != label || c.Admin.OIDCProviders[0].Label != label {
			t.Fatal("display rewrote immutable trust")
		}
	}
	c := &Config{Admin: Admin{OIDC: &OIDC{Label: "Exact Label"}}}
	if FederatedMFAProviders(c)[0].Label != "Exact Label" {
		t.Fatal("valid label changed")
	}
}
