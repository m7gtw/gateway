package sso

import (
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"hash"
	"strings"
	"testing"
	"time"

	"github.com/beevik/etree"
)

// samlEncryptOptions selects the fake IdP's XML Encryption algorithms.
type samlEncryptOptions struct {
	data, key, digest, mgf string
	detachedKey            bool
	keyInfoInEncryptedKey  bool
	// mutateEncrypted runs on the EncryptedAssertion before the Response
	// is signed.
	mutateEncrypted func(*etree.Element)
}

func samlTestOAEPHash(uri string) (crypto.Hash, func() hash.Hash) {
	if uri == samlDigestSHA256 || uri == samlMGF1SHA256 {
		return crypto.SHA256, sha256.New
	}
	return crypto.SHA1, sha1.New
}

// encryptedResponse signs the Assertion, encrypts it to sp, and signs the
// Response that carries the EncryptedAssertion, as an IdP with "sign
// assertions", "encrypt assertions" and "sign documents" does.
func samlTestEncryptedResponse(idp gatewaytest.SAMLIdP, t testing.TB, p config.SAMLSettings, o gatewaytest.SAMLResponseOptions, sp *rsa.PublicKey, e samlEncryptOptions) string {
	t.Helper()
	plain := samlTestDocument(t, idp.Response(t, p, gatewaytest.SAMLResponseOptions{RequestID: o.RequestID, NameID: o.NameID, Now: o.Now, Mutate: o.Mutate, SignAssertion: o.SignAssertion}))
	root := plain.Root()
	assertion := root.FindElement("./Assertion")
	assertionDoc := etree.NewDocument()
	assertionDoc.SetRoot(assertion.Copy())
	serialized, err := assertionDoc.WriteToBytes()
	if err != nil {
		t.Fatal(err)
	}
	if e.data == "" {
		e.data = samlDataAES256GCM
	}
	if e.key == "" {
		e.key = samlKeyRSAOAEP
	}
	size, gcm, ok := samlDataKeySize(e.data)
	if !ok {
		size, gcm = 24, false // unknown and Triple DES: shape only
		if strings.HasSuffix(e.data, "aes192-gcm") {
			size, gcm = 24, true
		}
	}
	secret := make([]byte, size)
	_, _ = rand.Read(secret)
	var body []byte
	if block, err := aes.NewCipher(secret); err == nil && gcm {
		aead, _ := cipher.NewGCM(block)
		nonce := make([]byte, aead.NonceSize())
		_, _ = rand.Read(nonce)
		body = append(nonce, aead.Seal(nil, nonce, serialized, nil)...)
	} else if err == nil {
		pad := aes.BlockSize - len(serialized)%aes.BlockSize
		padded := append(append([]byte{}, serialized...), make([]byte, pad)...)
		padded[len(padded)-1] = byte(pad)
		iv := make([]byte, aes.BlockSize)
		_, _ = rand.Read(iv)
		out := make([]byte, len(padded))
		cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, padded)
		body = append(iv, out...)
	} else {
		body = make([]byte, 64)
	}
	var wrapped []byte
	if e.key == "http://www.w3.org/2001/04/xmlenc#rsa-1_5" {
		wrapped, err = rsa.EncryptPKCS1v15(rand.Reader, sp, secret)
	} else {
		digest, _ := samlTestOAEPHash(e.digest)
		mgf := digest
		if e.key == samlKeyRSAOAEP11 && e.mgf != "" {
			mgf, _ = samlTestOAEPHash(e.mgf)
		}
		if e.key == samlKeyRSAOAEP {
			mgf = crypto.SHA1
		}
		wrapped, err = rsa.EncryptOAEPWithOptions(rand.Reader, sp, secret, &rsa.OAEPOptions{Hash: digest, MGFHash: mgf})
	}
	if err != nil {
		t.Fatal(err)
	}
	keyMethod := `<xenc:EncryptionMethod Algorithm="` + e.key + `">`
	if e.digest != "" {
		keyMethod += `<ds:DigestMethod Algorithm="` + e.digest + `"/>`
	}
	if e.mgf != "" {
		keyMethod += `<xenc11:MGF xmlns:xenc11="http://www.w3.org/2009/xmlenc11#" Algorithm="` + e.mgf + `"/>`
	}
	keyMethod += `</xenc:EncryptionMethod>`
	encryptedKey := `<xenc:EncryptedKey xmlns:xenc="` + samlXMLEncNS + `">` + keyMethod + `<xenc:CipherData><xenc:CipherValue>` + base64.StdEncoding.EncodeToString(wrapped) + `</xenc:CipherValue></xenc:CipherData></xenc:EncryptedKey>`
	data := `<xenc:EncryptedData xmlns:xenc="` + samlXMLEncNS + `" Type="` + samlElementContent + `"><xenc:EncryptionMethod Algorithm="` + e.data + `"/>`
	if !e.detachedKey {
		data += `<ds:KeyInfo xmlns:ds="` + samlSignatureNS + `">` + encryptedKey + `</ds:KeyInfo>`
	}
	data += `<xenc:CipherData><xenc:CipherValue>` + base64.StdEncoding.EncodeToString(body) + `</xenc:CipherValue></xenc:CipherData></xenc:EncryptedData>`
	if e.detachedKey {
		data += encryptedKey
	}
	fragment := etree.NewDocument()
	if err := fragment.ReadFromString(`<saml:EncryptedAssertion xmlns:saml="` + gatewaytest.SAMLAssertionNS + `" xmlns:ds="` + samlSignatureNS + `">` + data + `</saml:EncryptedAssertion>`); err != nil {
		t.Fatal(err)
	}
	encrypted := fragment.Root()
	if e.mutateEncrypted != nil {
		e.mutateEncrypted(encrypted)
	}
	index := assertion.Index()
	root.RemoveChildAt(index)
	root.InsertChildAt(index, encrypted)
	if o.SignRoot {
		signed, err := idp.Signer(t).SignEnveloped(root)
		if err != nil {
			t.Fatal(err)
		}
		plain.SetRoot(signed)
	}
	raw, err := plain.WriteToBytes()
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func samlTestDocument(t testing.TB, encoded string) *etree.Document {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	doc := etree.NewDocument()
	if err := doc.ReadFromBytes(raw); err != nil {
		t.Fatal(err)
	}
	return doc
}

func samlEncSetup(t *testing.T) (gatewaytest.SAMLIdP, config.SAMLSettings, gatewaytest.SAMLResponseOptions, gatewaytest.SAMLSPKey, samlDecryption) {
	now := time.Now().UTC()
	idp := gatewaytest.NewSAMLIdP(t, now.Add(-time.Hour), now.Add(time.Hour))
	p := gatewaytest.SAMLPolicy(idp, "usr_0123456789abcdef0123456789abcdef")
	sp := gatewaytest.NewSAMLSPKey(t)
	o := gatewaytest.SAMLResponseOptions{RequestID: "_req_enc", NameID: "persistent-subject", Now: now, SignRoot: true, SignAssertion: true}
	return idp, p, o, sp, samlDecryption{Enabled: true, Keys: []config.SAMLKeyPair{sp.Pair}}
}

func TestSAMLEncryptedAssertionAlgorithms(t *testing.T) {
	idp, p, o, sp, d := samlEncSetup(t)
	public := &sp.Pair.Key.PublicKey
	accepted := map[string]samlEncryptOptions{
		"aes256-gcm oaep-mgf1p":          {data: samlDataAES256GCM, key: samlKeyRSAOAEP},
		"aes128-gcm oaep-mgf1p sha256":   {data: samlDataAES128GCM, key: samlKeyRSAOAEP, digest: samlDigestSHA256},
		"aes256-cbc oaep-mgf1p":          {data: samlDataAES256CBC, key: samlKeyRSAOAEP},
		"aes128-cbc oaep11 sha256 mgf":   {data: samlDataAES128CBC, key: samlKeyRSAOAEP11, digest: samlDigestSHA256, mgf: samlMGF1SHA256},
		"aes256-gcm oaep11 detached key": {data: samlDataAES256GCM, key: samlKeyRSAOAEP11, detachedKey: true},
		// OpenSAML and Shibboleth name XML Encryption elements with Id.
		"xenc Id attributes": {mutateEncrypted: func(el *etree.Element) {
			el.FindElement("./EncryptedData").CreateAttr("Id", "_ed_1")
			el.FindElement(".//EncryptedKey").CreateAttr("Id", "_ek_1")
			el.FindElement(".//EncryptedKey").CreateAttr("Recipient", "https://gateway.test/saml")
		}},
	}
	for name, e := range accepted {
		got, err := validateSAMLResponseWith(p, samlTestEncryptedResponse(idp, t, p, o, public, e), o.RequestID, o.Now, d)
		if err != nil || got.NameID != "persistent-subject" {
			t.Fatalf("%s refused: %v", name, err)
		}
	}
	refused := map[string]samlEncryptOptions{
		"rsa 1.5 key transport": {key: "http://www.w3.org/2001/04/xmlenc#rsa-1_5"},
		"triple des":            {data: "http://www.w3.org/2001/04/xmlenc#tripledes-cbc"},
		"aes192-gcm":            {data: "http://www.w3.org/2009/xmlenc11#aes192-gcm"},
		"unknown data":          {data: "urn:example:cipher"},
		"md5 digest":            {digest: "http://www.w3.org/2001/04/xmldsig-more#md5"},
		"unknown mgf":           {key: samlKeyRSAOAEP11, mgf: "urn:example:mgf"},
		"oaep label": {mutateEncrypted: func(el *etree.Element) {
			el.FindElement(".//EncryptedKey/EncryptionMethod").CreateElement("xenc:OAEPparams").SetText("AAAA")
		}},
		"cipher reference": {mutateEncrypted: func(el *etree.Element) {
			el.FindElement("./EncryptedData/CipherData").CreateElement("xenc:CipherReference").CreateAttr("URI", "https://attacker.test/x")
		}},
		"Id on the assertion wrapper": {mutateEncrypted: func(el *etree.Element) { el.CreateAttr("Id", "_wrap") }},
		"duplicate xenc Id": {mutateEncrypted: func(el *etree.Element) {
			el.FindElement("./EncryptedData").CreateAttr("Id", "_same")
			el.FindElement(".//EncryptedKey").CreateAttr("Id", "_same")
		}},
		"content type": {mutateEncrypted: func(el *etree.Element) {
			el.FindElement("./EncryptedData").CreateAttr("Type", "http://www.w3.org/2001/04/xmlenc#Content")
		}},
	}
	for name, e := range refused {
		if _, err := validateSAMLResponseWith(p, samlTestEncryptedResponse(idp, t, p, o, public, e), o.RequestID, o.Now, d); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

func TestSAMLEncryptedAssertionKeysAndFlag(t *testing.T) {
	idp, p, o, sp, d := samlEncSetup(t)
	encoded := samlTestEncryptedResponse(idp, t, p, o, &sp.Pair.Key.PublicKey, samlEncryptOptions{})
	if _, err := validateSAMLResponse(p, encoded, o.RequestID, o.Now); err == nil {
		t.Fatal("flag off accepted an EncryptedAssertion")
	}
	if _, err := validateSAMLResponseWith(p, encoded, o.RequestID, o.Now, samlDecryption{Enabled: true}); err == nil {
		t.Fatal("no key accepted an EncryptedAssertion")
	}
	// Rotation: the IdP still encrypts to the previous certificate.
	current := gatewaytest.NewSAMLSPKey(t)
	if _, err := validateSAMLResponseWith(p, encoded, o.RequestID, o.Now, samlDecryption{Enabled: true, Keys: []config.SAMLKeyPair{current.Pair, sp.Pair}}); err != nil {
		t.Fatalf("previous key refused: %v", err)
	}
	if _, err := validateSAMLResponseWith(p, encoded, o.RequestID, o.Now, samlDecryption{Enabled: true, Keys: []config.SAMLKeyPair{current.Pair}}); err == nil {
		t.Fatal("an unrelated key decrypted")
	}
	plain := idp.Response(t, p, o)
	if _, err := validateSAMLResponseWith(p, plain, o.RequestID, o.Now, d); err != nil {
		t.Fatalf("plain refused when encryption is optional: %v", err)
	}
	d.Required = true
	if _, err := validateSAMLResponseWith(p, plain, o.RequestID, o.Now, d); err == nil {
		t.Fatal("plain accepted with require_encrypted_assertions")
	}
	if _, err := validateSAMLResponseWith(p, encoded, o.RequestID, o.Now, d); err != nil {
		t.Fatalf("encrypted refused when required: %v", err)
	}
}

// The signatures stay exactly as strict as for plain assertions: the Response
// and the decrypted Assertion are both signed by a pinned key, and the
// decrypted content passes every assertion check.
func TestSAMLEncryptedAssertionSignaturesAndContent(t *testing.T) {
	idp, p, o, sp, d := samlEncSetup(t)
	public := &sp.Pair.Key.PublicKey
	unsignedRoot := o
	unsignedRoot.SignRoot = false
	unsignedAssertion := o
	unsignedAssertion.SignAssertion = false
	stranger := gatewaytest.NewSAMLIdP(t, o.Now.Add(-time.Hour), o.Now.Add(time.Hour))
	otherAudience := o
	otherAudience.Mutate = func(root *etree.Element) {
		root.FindElement(".//Audience").SetText("https://other.test/saml")
	}
	otherRequest := o
	otherRequest.Mutate = func(root *etree.Element) {
		root.FindElement(".//SubjectConfirmationData").CreateAttr("InResponseTo", "_other")
	}
	cases := map[string]string{
		"response unsigned":         samlTestEncryptedResponse(idp, t, p, unsignedRoot, public, samlEncryptOptions{}),
		"assertion unsigned":        samlTestEncryptedResponse(idp, t, p, unsignedAssertion, public, samlEncryptOptions{}),
		"unpinned signer":           samlTestEncryptedResponse(stranger, t, p, o, public, samlEncryptOptions{}),
		"decrypted audience":        samlTestEncryptedResponse(idp, t, p, otherAudience, public, samlEncryptOptions{}),
		"decrypted InResponseTo":    samlTestEncryptedResponse(idp, t, p, otherRequest, public, samlEncryptOptions{}),
		"encrypted name identifier": samlTestEncryptedResponse(idp, t, p, gatewaytest.SAMLResponseOptions{RequestID: o.RequestID, NameID: o.NameID, Now: o.Now, SignRoot: true, SignAssertion: true, Mutate: func(root *etree.Element) { root.FindElement(".//Subject").CreateElement("saml:EncryptedID") }}, public, samlEncryptOptions{}),
	}
	for name, encoded := range cases {
		if _, err := validateSAMLResponseWith(p, encoded, o.RequestID, o.Now, d); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

// Wrapping and oracle attempts: the ciphertext is covered by the Response
// signature, so any change to it, its key or its place fails before the SP
// key is used, with the same refusal every time.
func TestSAMLEncryptedAssertionWrappingAndOracle(t *testing.T) {
	idp, p, o, sp, d := samlEncSetup(t)
	public := &sp.Pair.Key.PublicKey
	good := samlTestEncryptedResponse(idp, t, p, o, public, samlEncryptOptions{data: samlDataAES256CBC})
	if _, err := validateSAMLResponseWith(p, good, o.RequestID, o.Now, d); err != nil {
		t.Fatal(err)
	}
	flip := func(path string, at int) func(*etree.Element) {
		return func(root *etree.Element) {
			value := root.FindElement(path)
			raw, _ := base64.StdEncoding.DecodeString(value.Text())
			i := at
			if i < 0 {
				i += len(raw)
			}
			raw[i] ^= 0x01
			value.SetText(base64.StdEncoding.EncodeToString(raw))
		}
	}
	attacker := gatewaytest.NewSAMLSPKey(t)
	forged := samlTestEncryptedResponse(idp, t, p, o, &attacker.Pair.Key.PublicKey, samlEncryptOptions{})
	mutations := map[string]func(*etree.Element){
		"padding byte":     flip("./EncryptedAssertion/EncryptedData/CipherData/CipherValue", -1),
		"iv byte":          flip("./EncryptedAssertion/EncryptedData/CipherData/CipherValue", 0),
		"wrapped key byte": flip("./EncryptedAssertion/EncryptedData/KeyInfo/EncryptedKey/CipherData/CipherValue", 5),
		"downgrade to 1.5": func(root *etree.Element) {
			root.FindElement(".//EncryptedKey/EncryptionMethod").CreateAttr("Algorithm", "http://www.w3.org/2001/04/xmlenc#rsa-1_5")
		},
		"downgrade to cbc": func(root *etree.Element) {
			root.FindElement("./EncryptedAssertion/EncryptedData/EncryptionMethod").CreateAttr("Algorithm", samlDataAES128CBC)
		},
		"second encrypted": func(root *etree.Element) { root.AddChild(root.FindElement("./EncryptedAssertion").Copy()) },
		"plain beside": func(root *etree.Element) {
			root.AddChild(samlTestDocument(t, idp.Response(t, p, o)).Root().FindElement("./Assertion").Copy())
		},
		"swapped ciphertext": func(root *etree.Element) {
			root.RemoveChild(root.FindElement("./EncryptedAssertion"))
			root.AddChild(samlTestDocument(t, forged).Root().FindElement("./EncryptedAssertion").Copy())
		},
		"moved into extensions": func(root *etree.Element) {
			ext := root.CreateElement("samlp:Extensions")
			ext.AddChild(root.FindElement("./EncryptedAssertion").Copy())
		},
	}
	for name, mutate := range mutations {
		if _, err := validateSAMLResponseWith(p, advTamper(t, good, mutate), o.RequestID, o.Now, d); err != errSAMLAssertion {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
