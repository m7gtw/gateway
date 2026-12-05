package sso

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/beevik/etree"

	"github.com/m7gtw/gateway/internal/gatewaytest"
)

func TestSAMLMetadataPublishesServiceProviderKeysWithPostgres(t *testing.T) {
	f := newSAMLLogoutFixture(t, "saml_single_logout", "saml_encrypted_assertions")
	w := f.Do(t, "GET", "/api/v1/admin/saml/metadata", nil)
	if w.Code != 200 {
		t.Fatalf("metadata: %d %s", w.Code, w.Body.String())
	}
	doc := etree.NewDocument()
	if err := doc.ReadFromBytes(w.Body.Bytes()); err != nil {
		t.Fatal(err)
	}
	sp := doc.Root().FindElement("./SPSSODescriptor")
	uses := map[string]int{}
	for _, key := range sp.FindElements("./KeyDescriptor") {
		uses[key.SelectAttrValue("use", "")]++
		cert := key.FindElement(".//X509Certificate").Text()
		if key.SelectAttrValue("use", "") == "signing" && cert != base64.StdEncoding.EncodeToString(f.SP.Pair.Certificate.Raw) {
			t.Fatal("signing certificate is not the current SP certificate")
		}
	}
	if uses["signing"] != 1 || uses["encryption"] != 2 || len(sp.FindElements("./SingleLogoutService")) != 2 || sp.FindElement("./SingleLogoutService").SelectAttrValue("Location", "") != gatewaytest.SAMLSLOURL {
		t.Fatalf("metadata keys %v: %s", uses, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "PRIVATE") {
		t.Fatal("private key material in metadata")
	}
	// The callback decrypts with the boot key pair end to end.
	flow, relay, id := f.Start(t)
	p := gatewaytest.Running(f.Server).Admin.SAML.Effective()
	response := samlTestEncryptedResponse(f.IDP, t, p, gatewaytest.SAMLResponseOptions{RequestID: id, NameID: "persistent-subject", Now: time.Now().UTC(), SignRoot: true, SignAssertion: true}, &f.Previous.Pair.Key.PublicKey, samlEncryptOptions{data: samlDataAES128GCM, key: samlKeyRSAOAEP11, digest: samlDigestSHA256, mgf: samlMGF1SHA256})
	gatewaytest.SAMLSessionCookie(t, f.Callback(t, flow, relay, response))
}
