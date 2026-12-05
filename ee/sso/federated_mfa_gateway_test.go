package sso

import (
	"testing"
	"time"

	"github.com/beevik/etree"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

func TestFederatedMFASAMLSelectedSignedContext(t *testing.T) {
	now := time.Unix(1700000000, 0)
	idp := gatewaytest.NewSAMLIdP(t, now.Add(-time.Hour), now.Add(time.Hour))
	p := gatewaytest.SAMLPolicy(idp, gatewaytest.OIDCTestUser)
	required := &config.SAMLMFAProof{AllowedAuthnContexts: []string{"urn:test:strong"}}
	for _, kind := range []string{"strong", "password", "two_contexts", "foreign_namespace", "two_classes", "stale_authentication"} {
		age := int64(10)
		policy := *required
		o := gatewaytest.SAMLResponseOptions{Now: now, RequestID: "_request", NameID: "subject", SignRoot: true, SignAssertion: true, Mutate: func(root *etree.Element) {
			authn := root.FindElement("./Assertion/AuthnStatement")
			class := authn.FindElement("./AuthnContext/AuthnContextClassRef")
			class.SetText("urn:test:strong")
			switch kind {
			case "password":
				class.SetText("urn:test:password")
			case "two_contexts":
				authn.AddChild(authn.FindElement("./AuthnContext").Copy())
			case "foreign_namespace":
				class.CreateAttr("xmlns:saml", "urn:foreign")
			case "two_classes":
				class.Parent().AddChild(class.Copy())
			case "stale_authentication":
				policy.MaxAuthAgeSeconds = &age
			}
		}}
		raw := idp.Response(t, p, o)
		_, e := validateSAMLResponse(p, raw, "_request", now, &policy)
		if (e == nil) != (kind == "strong") {
			t.Fatal("signed MFA context ambiguity accepted", kind, e)
		}
	}
}
