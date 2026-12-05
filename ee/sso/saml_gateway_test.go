package sso

import (
	"bytes"
	"encoding/base64"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"strings"
	"testing"
	"time"

	"github.com/beevik/etree"
)

func TestSAMLResponseValidationRejectsUntrustedProfiles(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	idp := gatewaytest.NewSAMLIdP(t, now.Add(-time.Hour), now.Add(time.Hour))
	p := gatewaytest.SAMLPolicy(idp, "usr_"+strings.Repeat("b", 32))
	ok := gatewaytest.SAMLResponseOptions{RequestID: "_request_one", NameID: "persistent-subject", Now: now, SignRoot: true, SignAssertion: true}
	identity, err := validateSAMLResponse(p, idp.Response(t, p, ok), "_request_one", now)
	if err != nil || identity.NameID != "persistent-subject" || identity.ResponseID == "" || identity.AssertionID == "" {
		t.Fatalf("valid signed response refused: %+v %v", identity, err)
	}
	rogue := gatewaytest.NewSAMLIdP(t, now.Add(-time.Hour), now.Add(time.Hour))
	expired := gatewaytest.NewSAMLIdP(t, now.Add(-2*time.Hour), now.Add(-time.Hour))
	expiredPolicy := gatewaytest.SAMLPolicy(expired, "usr_"+strings.Repeat("b", 32))
	attr := func(path, name, value string) func(*etree.Element) {
		return func(root *etree.Element) { root.FindElement(path).CreateAttr(name, value) }
	}
	for name, test := range map[string]struct {
		idp    gatewaytest.SAMLIdP
		policy config.SAMLSettings
		opts   gatewaytest.SAMLResponseOptions
		want   string
	}{
		"other request":         {idp, p, ok, "_request_two"},
		"untrusted signer":      {rogue, p, ok, ""},
		"expired trusted cert":  {expired, expiredPolicy, ok, ""},
		"assertion signed only": {idp, p, gatewaytest.SAMLResponseOptions{RequestID: ok.RequestID, NameID: ok.NameID, Now: now, SignAssertion: true}, ""},
		"response signed only":  {idp, p, gatewaytest.SAMLResponseOptions{RequestID: ok.RequestID, NameID: ok.NameID, Now: now, SignRoot: true}, ""},
		"wrong audience": {idp, p, withSAMLMutation(ok, func(r *etree.Element) {
			r.FindElement("./Assertion/Conditions/AudienceRestriction/Audience").SetText("https://other.test")
		}), ""},
		"wrong destination":      {idp, p, withSAMLMutation(ok, attr(".", "Destination", "https://other.test/api/v1/admin/saml/callback")), ""},
		"wrong recipient":        {idp, p, withSAMLMutation(ok, attr("./Assertion/Subject/SubjectConfirmation/SubjectConfirmationData", "Recipient", "https://other.test/acs")), ""},
		"wrong issuer":           {idp, p, withSAMLMutation(ok, func(r *etree.Element) { r.FindElement("./Assertion/Issuer").SetText("https://evil.test") }), ""},
		"stale issue instant":    {idp, p, withSAMLMutation(ok, attr("./Assertion", "IssueInstant", now.Add(-time.Hour).Format(time.RFC3339))), ""},
		"expired conditions":     {idp, p, withSAMLMutation(ok, attr("./Assertion/Conditions", "NotOnOrAfter", now.Add(-time.Minute).Format(time.RFC3339))), ""},
		"long conditions window": {idp, p, withSAMLMutation(ok, attr("./Assertion/Conditions", "NotOnOrAfter", now.Add(time.Hour).Format(time.RFC3339))), ""},
		"non-bearer":             {idp, p, withSAMLMutation(ok, attr("./Assertion/Subject/SubjectConfirmation", "Method", "urn:oasis:names:tc:SAML:2.0:cm:holder-of-key")), ""},
		"failed status":          {idp, p, withSAMLMutation(ok, attr("./Status/StatusCode", "Value", "urn:oasis:names:tc:SAML:2.0:status:Requester")), ""},
		"second assertion": {idp, p, withSAMLMutation(ok, func(r *etree.Element) {
			r.AddChild(r.FindElement("./Assertion").Copy())
		}), ""},
		"encrypted assertion": {idp, p, withSAMLMutation(ok, func(r *etree.Element) { r.CreateElement("saml:EncryptedAssertion") }), ""},
	} {
		t.Run(name, func(t *testing.T) {
			request := test.want
			if request == "" {
				request = ok.RequestID
			}
			if _, err := validateSAMLResponse(test.policy, test.idp.Response(t, test.policy, test.opts), request, now); err == nil {
				t.Fatal("untrusted SAML response accepted")
			}
		})
	}
	// A comment inside the signed NameID must not truncate it to another
	// user's subject (the classic comment-canonicalization confusion).
	split := withSAMLMutation(ok, func(r *etree.Element) {
		n := r.FindElement("./Assertion/Subject/NameID")
		n.CreateComment("x")
		n.CreateText(".attacker")
	})
	if got, err := validateSAMLResponse(p, idp.Response(t, p, split), ok.RequestID, now); err == nil && got.NameID == "persistent-subject" {
		t.Fatal("comment truncated the signed NameID to a mapped subject")
	}
	// Signing over different bytes than presented must fail even when every
	// policy field would match.
	raw, _ := base64.StdEncoding.DecodeString(idp.Response(t, p, ok))
	tampered := bytes.Replace(raw, []byte("persistent-subject"), []byte("persistent-subjecT"), 1)
	if _, err := validateSAMLResponse(p, base64.StdEncoding.EncodeToString(tampered), ok.RequestID, now); err == nil {
		t.Fatal("tampered signed response accepted")
	}
}

func withSAMLMutation(o gatewaytest.SAMLResponseOptions, mutate func(*etree.Element)) gatewaytest.SAMLResponseOptions {
	o.Mutate = mutate
	return o
}

func TestSAMLRotationWithoutKeyInfoAndMIMEBase64(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	current := gatewaytest.NewSAMLIdP(t, now.Add(-time.Hour), now.Add(time.Hour))
	next := gatewaytest.NewSAMLIdP(t, now.Add(-time.Hour), now.Add(time.Hour))
	p := gatewaytest.SAMLPolicy(current, "usr_"+strings.Repeat("d", 32))
	p.IDPSigningCertificatesPEM = []string{current.PEM, next.PEM}
	for _, idp := range []gatewaytest.SAMLIdP{current, next} {
		encoded := idp.Response(t, p, gatewaytest.SAMLResponseOptions{RequestID: "_rotation", NameID: "persistent-subject", Now: now, SignRoot: true, SignAssertion: true, OmitKeyInfo: true})
		if raw, _ := base64.StdEncoding.DecodeString(encoded); bytes.Contains(raw, []byte("KeyInfo")) {
			t.Fatal("fixture still carries KeyInfo")
		}
		if _, err := validateSAMLResponse(p, encoded, "_rotation", now); err != nil {
			t.Fatalf("pinned certificate without KeyInfo refused: %v", err)
		}
		wrapped := ""
		for i := 0; i < len(encoded); i += 76 {
			wrapped += encoded[i:min(i+76, len(encoded))] + "\r\n"
		}
		if _, err := validateSAMLResponse(p, wrapped, "_rotation", now); err != nil {
			t.Fatalf("MIME line-wrapped response refused: %v", err)
		}
	}
	// Response and Assertion signed by two different pinned keys (with KeyInfo).
	mixed := current.Response(t, p, gatewaytest.SAMLResponseOptions{RequestID: "_rotation", NameID: "persistent-subject", Now: now, SignRoot: true, SignAssertion: true, AssertionSigner: &next})
	if _, err := validateSAMLResponse(p, mixed, "_rotation", now); err != nil {
		t.Fatalf("response and assertion signed by different pinned keys refused: %v", err)
	}
	if _, err := validateSAMLResponse(p, current.Response(t, p, gatewaytest.SAMLResponseOptions{NameID: "persistent-subject", Now: now, SignRoot: true, SignAssertion: true}), "", now); err == nil {
		t.Fatal("empty request ID accepted an unsolicited response")
	}
}

func validateSAMLResponse(p config.SAMLSettings, encoded, requestID string, now time.Time, mfa ...*config.SAMLMFAProof) (samlIdentity, error) {
	return validateSAMLResponseWith(p, encoded, requestID, now, samlDecryption{}, mfa...)
}
