package sso

import (
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

func TestSessionRotationPreservesOIDCSAMLDomainAndAADBoundaries(t *testing.T) {
	old, _ := adminFixture(t)
	gatewaytest.Base(old).Admin.OIDC = &config.OIDC{RedirectURL: "https://console.example/oidc"}
	gatewaytest.Base(old).Admin.SAML = &config.SAMLSettings{ACSURL: "https://console.example/saml"}
	flow := oidcFlow{State: "state", Nonce: "nonce", Verifier: "pkce", Fingerprint: "trust", Expires: time.Now().Add(time.Minute).Unix()}
	oidcValue, err := sealOIDC(gatewaytest.Base(old), flow)
	if err != nil {
		t.Fatal(err)
	}
	samlValue, err := sealSAMLFlow(gatewaytest.Base(old), samlFlow{RequestID: "_request", RelayHash: "relay", Expires: flow.Expires})
	if err != nil {
		t.Fatal(err)
	}
	c := gatewaytest.RotatedSessionConfig(t, old, gatewaytest.Base(old), "2099-01-01T00:00:00Z")
	if got, err := openOIDC(c, oidcValue); err != nil || got != flow {
		t.Fatal("previous OIDC flow failed", err)
	}
	if _, err := openSAMLFlow(c, samlValue); err != nil {
		t.Fatal("previous SAML flow failed", err)
	}
	if _, err := openSAMLFlow(c, oidcValue); err == nil {
		t.Fatal("OIDC envelope entered SAML domain")
	}
	if _, err := openOIDC(c, samlValue); err == nil {
		t.Fatal("SAML envelope entered OIDC domain")
	}
	c.Admin.OIDC.RedirectURL = "https://other.example/oidc"
	if _, err := openOIDC(c, oidcValue); err == nil {
		t.Fatal("previous key bypassed redirect AAD")
	}
	c.Admin.SAML.ACSURL = "https://other.example/saml"
	if _, err := openSAMLFlow(c, samlValue); err == nil {
		t.Fatal("previous key bypassed ACS AAD")
	}
	retired := gatewaytest.RotatedSessionConfig(t, old, gatewaytest.Base(old), "2000-01-01T00:00:00Z")
	if _, err := openOIDC(retired, oidcValue); err == nil {
		t.Fatal("retired OIDC flow opened")
	}
	if _, err := openSAMLFlow(retired, samlValue); err == nil {
		t.Fatal("retired SAML flow opened")
	}
}
