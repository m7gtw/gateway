package sso

import (
	"bytes"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/beevik/etree"
	saml2 "github.com/russellhaering/gosaml2"
	"github.com/russellhaering/gosaml2/types"
	dsig "github.com/russellhaering/goxmldsig"
	"github.com/russellhaering/goxmldsig/etreeutils"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

const samlAssertionNS = "urn:oasis:names:tc:SAML:2.0:assertion"
const samlProtocolNS = "urn:oasis:names:tc:SAML:2.0:protocol"
const samlSignatureNS = "http://www.w3.org/2000/09/xmldsig#"
const samlRSA256 = "http://www.w3.org/2001/04/xmldsig-more#rsa-sha256"
const samlDigest256 = "http://www.w3.org/2001/04/xmlenc#sha256"
const samlExclusive = "http://www.w3.org/2001/10/xml-exc-c14n#"

var samlID = lazyregexp.New(`^[A-Za-z_][A-Za-z0-9_.-]{0,255}$`)
var errSAMLAssertion = errors.New("SAML response is outside the trusted signed login profile")

type samlIdentity struct {
	NameID, ResponseID, AssertionID string
	SessionExpiresAt                *time.Time
	// SessionIndex is the IdP session of the AuthnStatement, sent back in a
	// LogoutRequest; empty when absent or unusable.
	SessionIndex string
	// Attributes is the statement of the signature-validated assertion. Only
	// JIT provisioning reads it, and only its configured names;
	// it never grants a role and never refuses a login.
	Attributes *types.AttributeStatement
}

func samlOne(parent *etree.Element, ns, local string) (*etree.Element, error) {
	var found *etree.Element
	for _, child := range parent.ChildElements() {
		if child.Tag == local && child.NamespaceURI() == ns {
			if found != nil {
				return nil, errSAMLAssertion
			}
			found = child
		}
	}
	if found == nil {
		return nil, errSAMLAssertion
	}
	return found, nil
}
func samlOptional(parent *etree.Element, ns, local string) *etree.Element {
	for _, child := range parent.ChildElements() {
		if child.Tag == local && child.NamespaceURI() == ns {
			return child
		}
	}
	return nil
}
func samlTime(raw string) (time.Time, error) {
	v, e := time.Parse(time.RFC3339Nano, raw)
	if e != nil || raw == "" {
		return time.Time{}, errSAMLAssertion
	}
	return v, nil
}
func samlCertificates(p config.SAMLSettings, now time.Time) ([]*x509.Certificate, error) {
	out := []*x509.Certificate{}
	for _, raw := range p.IDPSigningCertificatesPEM {
		block, rest := pem.Decode([]byte(raw))
		if block == nil || len(bytes.TrimSpace(rest)) != 0 {
			return nil, errSAMLAssertion
		}
		cert, e := x509.ParseCertificate(block.Bytes)
		if e != nil {
			return nil, errSAMLAssertion
		}
		if !now.Before(cert.NotBefore) && now.Before(cert.NotAfter) {
			out = append(out, cert)
		}
	}
	if len(out) == 0 {
		return nil, errSAMLAssertion
	}
	return out, nil
}

// samlProfile selects the finite document shape samlScan accepts.
type samlProfile int

const (
	// samlPlainResponse is a Response with one signed plain Assertion.
	samlPlainResponse samlProfile = iota
	// samlEncryptedResponse is a signed Response with one EncryptedAssertion;
	// nothing of the assertion is visible before decryption.
	samlEncryptedResponse
	// samlDecryptedAssertion is the plaintext of that EncryptedAssertion: one
	// signed Assertion as the document root.
	samlDecryptedAssertion
	// samlLogoutResponsePost is a LogoutResponse with an enveloped signature
	// and samlLogoutResponseRedirect one whose signature is in the query
	// (saml_single_logout).
	samlLogoutResponsePost
	samlLogoutResponseRedirect
)

const samlXMLEncNS = "http://www.w3.org/2001/04/xmlenc#"

// This preflight is a finite schema/namespace/resource policy, not XML signature
// cryptography. Both cryptographic signatures are verified by the pinned library.
func samlDocument(raw []byte, p config.SAMLSettings) (*etree.Document, error) {
	return samlScan(raw, p, samlPlainResponse)
}

func samlScan(raw []byte, p config.SAMLSettings, profile samlProfile) (*etree.Document, error) {
	if int64(len(raw)) > p.MaxResponseBytes || len(raw) == 0 {
		return nil, errSAMLAssertion
	}
	decoder := xml.NewDecoder(bytes.NewReader(raw))
	decoder.Strict = true
	tokens, depth := int64(0), 0
	ids := map[string]bool{}
	counts := map[string]int{}
	assertionNames := map[string]bool{"Assertion": true, "Issuer": true, "Subject": true, "NameID": true, "SubjectConfirmation": true, "SubjectConfirmationData": true, "Conditions": true, "AudienceRestriction": true, "Audience": true, "AuthnStatement": true, "EncryptedAssertion": true}
	encryptionNames := map[string]bool{"EncryptedData": true, "EncryptedKey": true, "CipherData": true, "CipherValue": true, "CipherReference": true}
	for {
		token, e := decoder.Token()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, errSAMLAssertion
		}
		tokens++
		if tokens > p.MaxXMLTokens {
			return nil, errSAMLAssertion
		}
		switch v := token.(type) {
		case xml.Directive:
			return nil, errSAMLAssertion
		case xml.StartElement:
			depth++
			if depth > 32 {
				return nil, errSAMLAssertion
			}
			if assertionNames[v.Name.Local] && v.Name.Space != samlAssertionNS {
				return nil, errSAMLAssertion
			}
			if (v.Name.Local == "Response" || v.Name.Local == "LogoutResponse" || v.Name.Local == "LogoutRequest" || v.Name.Local == "Status" || v.Name.Local == "StatusCode") && v.Name.Space != samlProtocolNS {
				return nil, errSAMLAssertion
			}
			if v.Name.Local == "Signature" && v.Name.Space != samlSignatureNS {
				return nil, errSAMLAssertion
			}
			if encryptionNames[v.Name.Local] && v.Name.Space != samlXMLEncNS {
				return nil, errSAMLAssertion
			}
			// Encryption appears only in the encrypted profile, and only as one
			// whole assertion: no EncryptedID, EncryptedAttribute or nested
			// encryption, and no CipherReference that would fetch a URI.
			if strings.HasPrefix(v.Name.Local, "Encrypted") || encryptionNames[v.Name.Local] {
				if profile != samlEncryptedResponse || v.Name.Local == "CipherReference" || !(v.Name.Local == "EncryptedAssertion" || encryptionNames[v.Name.Local]) {
					return nil, errSAMLAssertion
				}
			}
			counts[v.Name.Space+"|"+v.Name.Local]++
			for _, a := range v.Attr {
				if a.Name.Local == "ID" || a.Name.Local == "id" || a.Name.Local == "Id" {
					// XML Encryption names its identifier Id (OpenSAML and
					// Shibboleth set it on EncryptedData and EncryptedKey).
					xencID := profile == samlEncryptedResponse && a.Name.Local == "Id" && v.Name.Space == samlXMLEncNS && (v.Name.Local == "EncryptedData" || v.Name.Local == "EncryptedKey")
					if a.Name.Space != "" || a.Name.Local != "ID" && !xencID || !samlID.MatchString(a.Value) || ids[a.Value] {
						return nil, errSAMLAssertion
					}
					ids[a.Value] = true
				}
			}
		case xml.EndElement:
			depth--
		}
	}
	if depth != 0 {
		return nil, errSAMLAssertion
	}
	inner := counts[samlAssertionNS+"|AuthnStatement"] == 1 && counts[samlAssertionNS+"|NameID"] == 1 && counts[samlAssertionNS+"|Subject"] == 1 && counts[samlAssertionNS+"|SubjectConfirmation"] == 1 && counts[samlAssertionNS+"|SubjectConfirmationData"] == 1 && counts[samlAssertionNS+"|Conditions"] == 1 && counts[samlAssertionNS+"|AudienceRestriction"] == 1 && counts[samlAssertionNS+"|Audience"] == 1
	rootTag, rootNS := "Response", samlProtocolNS
	switch profile {
	case samlPlainResponse:
		if counts[samlProtocolNS+"|Response"] != 1 || counts[samlAssertionNS+"|Assertion"] != 1 || counts[samlSignatureNS+"|Signature"] != 2 || !inner {
			return nil, errSAMLAssertion
		}
	case samlEncryptedResponse:
		// Only the Response signature is visible; the Assertion signature is
		// checked after decryption.
		if counts[samlProtocolNS+"|Response"] != 1 || counts[samlAssertionNS+"|Assertion"] != 0 || counts[samlSignatureNS+"|Signature"] != 1 || counts[samlAssertionNS+"|EncryptedAssertion"] != 1 || counts[samlXMLEncNS+"|EncryptedData"] != 1 || counts[samlXMLEncNS+"|EncryptedKey"] != 1 || counts[samlXMLEncNS+"|CipherValue"] != 2 || counts[samlAssertionNS+"|Subject"] != 0 || counts[samlAssertionNS+"|AuthnStatement"] != 0 {
			return nil, errSAMLAssertion
		}
	case samlDecryptedAssertion:
		rootTag, rootNS = "Assertion", samlAssertionNS
		if counts[samlProtocolNS+"|Response"] != 0 || counts[samlAssertionNS+"|Assertion"] != 1 || counts[samlSignatureNS+"|Signature"] != 1 || !inner {
			return nil, errSAMLAssertion
		}
	case samlLogoutResponsePost, samlLogoutResponseRedirect:
		rootTag = "LogoutResponse"
		signatures := 1
		if profile == samlLogoutResponseRedirect {
			signatures = 0
		}
		if counts[samlProtocolNS+"|LogoutResponse"] != 1 || counts[samlProtocolNS+"|Response"] != 0 || counts[samlAssertionNS+"|Assertion"] != 0 || counts[samlSignatureNS+"|Signature"] != signatures || counts[samlProtocolNS+"|Status"] != 1 || counts[samlAssertionNS+"|Issuer"] != 1 {
			return nil, errSAMLAssertion
		}
	default:
		return nil, errSAMLAssertion
	}
	doc := etree.NewDocument()
	if doc.ReadFromBytes(raw) != nil || doc.Root() == nil || doc.Root().Tag != rootTag || doc.Root().NamespaceURI() != rootNS {
		return nil, errSAMLAssertion
	}
	return doc, nil
}
func samlCheckSignature(el *etree.Element, trusted []*x509.Certificate) error {
	signature, e := samlOne(el, samlSignatureNS, "Signature")
	if e != nil {
		return e
	}
	signed, e := samlOne(signature, samlSignatureNS, "SignedInfo")
	if e != nil {
		return e
	}
	method, e := samlOne(signed, samlSignatureNS, "SignatureMethod")
	if e != nil || method.SelectAttrValue("Algorithm", "") != samlRSA256 {
		return errSAMLAssertion
	}
	canon, e := samlOne(signed, samlSignatureNS, "CanonicalizationMethod")
	if e != nil || canon.SelectAttrValue("Algorithm", "") != samlExclusive {
		return errSAMLAssertion
	}
	reference, e := samlOne(signed, samlSignatureNS, "Reference")
	if e != nil || reference.SelectAttrValue("URI", "") != "#"+el.SelectAttrValue("ID", "") {
		return errSAMLAssertion
	}
	digest, e := samlOne(reference, samlSignatureNS, "DigestMethod")
	if e != nil || digest.SelectAttrValue("Algorithm", "") != samlDigest256 {
		return errSAMLAssertion
	}
	transforms, e := samlOne(reference, samlSignatureNS, "Transforms")
	if e != nil {
		return e
	}
	list := transforms.ChildElements()
	if len(list) != 2 || list[0].NamespaceURI() != samlSignatureNS || list[1].NamespaceURI() != samlSignatureNS || list[0].Tag != "Transform" || list[1].Tag != "Transform" || list[0].SelectAttrValue("Algorithm", "") != samlSignatureNS+"enveloped-signature" || list[1].SelectAttrValue("Algorithm", "") != samlExclusive {
		return errSAMLAssertion
	}
	// KeyInfo is never authority: any embedded certificate must be an exact
	// configured signing certificate, not a new chain/root supplied by the caller.
	for _, certElement := range signature.FindElements(".//X509Certificate") {
		der, e := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(certElement.Text()), ""))
		if e != nil {
			return errSAMLAssertion
		}
		known := false
		for _, cert := range trusted {
			known = known || bytes.Equal(der, cert.Raw)
		}
		if !known {
			return errSAMLAssertion
		}
	}
	return nil
}

// samlSigningCertificate returns the pinned certificate whose key verifies the
// element's enveloped signature. A KeyInfo certificate, already proven pinned,
// is tried first; without KeyInfo (rotation) each pinned key is tried with the
// signature layer only.
func samlSigningCertificate(el *etree.Element, certs []*x509.Certificate, at time.Time) (*x509.Certificate, *etree.Element, error) {
	nsctx, e := etreeutils.NSBuildParentContext(el)
	if e != nil {
		return nil, nil, errSAMLAssertion
	}
	detached, e := etreeutils.NSDetatch(nsctx, el)
	if e != nil {
		return nil, nil, errSAMLAssertion
	}
	ordered := slices.Clone(certs)
	if signature := samlOptional(el, samlSignatureNS, "Signature"); signature != nil {
		for _, ke := range signature.FindElements(".//X509Certificate") {
			der, e := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(ke.Text()), ""))
			if e != nil {
				return nil, nil, errSAMLAssertion
			}
			for _, cert := range certs {
				if bytes.Equal(der, cert.Raw) {
					ordered = []*x509.Certificate{cert}
				}
			}
		}
	}
	for _, cert := range ordered {
		v := dsig.NewDefaultValidationContext(&dsig.MemoryX509CertificateStore{Roots: []*x509.Certificate{cert}})
		v.Clock = dsig.NewFakeClockAt(at)
		if validated, e := v.Validate(detached); e == nil {
			return cert, validated, nil
		}
	}
	return nil, nil, errSAMLAssertion
}

// samlDecryption carries what an encrypted response may use. The zero
// value refuses every EncryptedAssertion, as before the flag existed.
type samlDecryption struct {
	Enabled, Required bool
	Keys              []config.SAMLKeyPair
}

func validateSAMLResponseWith(p config.SAMLSettings, encoded, requestID string, now time.Time, decryption samlDecryption, mfa ...*config.SAMLMFAProof) (samlIdentity, error) {
	p = p.Effective()
	bad := func() (samlIdentity, error) { return samlIdentity{}, errSAMLAssertion }
	if len(encoded) > int(p.MaxResponseBytes)*2 || !samlID.MatchString(requestID) {
		return bad()
	}
	// The POST binding allows MIME line breaks; anything else must be canonical.
	encoded = strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, encoded)
	raw, e := base64.StdEncoding.DecodeString(encoded)
	if e != nil || base64.StdEncoding.EncodeToString(raw) != encoded {
		return bad()
	}
	certs, e := samlCertificates(p, now)
	if e != nil {
		return bad()
	}
	skew, _ := time.ParseDuration(p.ClockSkew)
	maxAge, _ := time.ParseDuration(p.AssertionMaxAge)
	var root, assertion *etree.Element
	// library is what the second, library validation reads: the response as
	// received, or for an encrypted one the signature-verified Response with
	// the decrypted Assertion in place of the ciphertext.
	library, encryptedPath := encoded, false
	roots := []*x509.Certificate{}
	addRoot := func(cert *x509.Certificate) {
		if !slices.Contains(roots, cert) {
			roots = append(roots, cert)
		}
	}
	if doc, e := samlDocument(raw, p); e == nil {
		if decryption.Required {
			return bad()
		}
		root = doc.Root()
		if assertion, e = samlOne(root, samlAssertionNS, "Assertion"); e != nil {
			return bad()
		}
		if samlCheckSignature(root, certs) != nil || samlCheckSignature(assertion, certs) != nil {
			return bad()
		}
		// Find which pinned certificate signed each element with the signature
		// layer alone, then run the full library validation once. Retrying the whole
		// library per certificate would let an unsigned response cost one complete
		// parse per pinned certificate.
		for _, el := range []*etree.Element{root, assertion} {
			cert, _, e := samlSigningCertificate(el, certs, now.Add(-skew))
			if e != nil {
				return bad()
			}
			addRoot(cert)
		}
	} else {
		if !decryption.Enabled || len(decryption.Keys) == 0 {
			return bad()
		}
		doc, e := samlScan(raw, p, samlEncryptedResponse)
		if e != nil {
			return bad()
		}
		root = doc.Root()
		// The Response signature covers the ciphertext and is verified before
		// any decryption, so a tampered ciphertext never reaches the key: no
		// padding or key-transport oracle is reachable without the IdP key.
		if samlCheckSignature(root, certs) != nil {
			return bad()
		}
		cert, signed, e := samlSigningCertificate(root, certs, now.Add(-skew))
		if e != nil {
			return bad()
		}
		addRoot(cert)
		// Decrypt the EncryptedAssertion of the signature-verified copy, never
		// a sibling the signature did not cover.
		encrypted, e := samlOne(signed, samlAssertionNS, "EncryptedAssertion")
		if e != nil {
			return bad()
		}
		plain, _, e := samlDecryptAssertion(encrypted, decryption.Keys, p.MaxResponseBytes)
		if e != nil {
			return bad()
		}
		decrypted, e := samlScan(plain, p, samlDecryptedAssertion)
		if e != nil {
			return bad()
		}
		assertion = decrypted.Root()
		if samlCheckSignature(assertion, certs) != nil {
			return bad()
		}
		cert, _, e = samlSigningCertificate(assertion, certs, now.Add(-skew))
		if e != nil {
			return bad()
		}
		addRoot(cert)
		rebuilt := etree.NewDocument()
		envelope := signed.Copy()
		for _, child := range envelope.ChildElements() {
			if child.Tag == "Signature" && child.NamespaceURI() == samlSignatureNS || child.Tag == "EncryptedAssertion" && child.NamespaceURI() == samlAssertionNS {
				envelope.RemoveChild(child)
			}
		}
		envelope.AddChild(assertion.Copy())
		rebuilt.SetRoot(envelope)
		out, e := rebuilt.WriteToBytes()
		if e != nil {
			return bad()
		}
		library, encryptedPath = base64.StdEncoding.EncodeToString(out), true
	}
	limitBytes, limitTokens := p.MaxResponseBytes, p.MaxXMLTokens
	if encryptedPath {
		limitBytes, limitTokens = 2*limitBytes, 2*limitTokens
	}
	sp := saml2.SAMLServiceProvider{IdentityProviderIssuer: p.IDPEntityID, AssertionConsumerServiceURL: p.ACSURL, ServiceProviderIssuer: p.EntityID, AudienceURI: p.EntityID, IDPCertificateStore: &dsig.MemoryX509CertificateStore{Roots: roots}, AllowMissingAttributes: true, Clock: dsig.NewFakeClockAt(now.Add(-skew)), MaximumDecompressedBodySize: limitBytes, MaximumXMLTokens: limitTokens}
	verified, e := sp.ValidateEncodedResponse(library)
	// A plain response is validated whole by the library. For an encrypted one
	// the Response signature (over the ciphertext) was verified above by the
	// same library; here it checks the decrypted Assertion's own signature and
	// the response semantics (status, issuer, conditions).
	if e != nil || len(verified.Assertions) != 1 || !encryptedPath && !verified.SignatureValidated || encryptedPath && (verified.SignatureValidated || !verified.Assertions[0].SignatureValidated) {
		verified = nil
	}
	if verified == nil {
		return bad()
	}
	if root.SelectAttrValue("Version", "") != "2.0" || assertion.SelectAttrValue("Version", "") != "2.0" || root.SelectAttrValue("Destination", "") != p.ACSURL || root.SelectAttrValue("InResponseTo", "") != requestID || !samlID.MatchString(root.SelectAttrValue("ID", "")) || !samlID.MatchString(assertion.SelectAttrValue("ID", "")) {
		return bad()
	}
	for _, parent := range []*etree.Element{root, assertion} {
		issuer, e := samlOne(parent, samlAssertionNS, "Issuer")
		if e != nil || issuer.Text() != p.IDPEntityID {
			return bad()
		}
		issued, e := samlTime(parent.SelectAttrValue("IssueInstant", ""))
		if e != nil || issued.After(now.Add(skew)) || issued.Before(now.Add(-maxAge-skew)) {
			return bad()
		}
	}
	subject, e := samlOne(assertion, samlAssertionNS, "Subject")
	if e != nil {
		return bad()
	}
	name, e := samlOne(subject, samlAssertionNS, "NameID")
	if e != nil || name.SelectAttrValue("Format", "") != samlPersistentNameID || name.Text() == "" || len(name.Text()) > 255 || strings.TrimSpace(name.Text()) != name.Text() {
		return bad()
	}
	confirmation, e := samlOne(subject, samlAssertionNS, "SubjectConfirmation")
	if e != nil || confirmation.SelectAttrValue("Method", "") != saml2.SubjMethodBearer {
		return bad()
	}
	data, e := samlOne(confirmation, samlAssertionNS, "SubjectConfirmationData")
	if e != nil || data.SelectAttrValue("Recipient", "") != p.ACSURL || data.SelectAttrValue("InResponseTo", "") != requestID {
		return bad()
	}
	if data.SelectAttr("NotBefore") != nil {
		return bad()
	}
	until, e := samlTime(data.SelectAttrValue("NotOnOrAfter", ""))
	if e != nil || !now.Add(-skew).Before(until) || until.After(now.Add(maxAge+skew)) {
		return bad()
	}
	conditions, e := samlOne(assertion, samlAssertionNS, "Conditions")
	if e != nil {
		return bad()
	}
	from, e := samlTime(conditions.SelectAttrValue("NotBefore", ""))
	if e != nil {
		return bad()
	}
	to, e := samlTime(conditions.SelectAttrValue("NotOnOrAfter", ""))
	if e != nil || !from.Before(to) || from.After(now.Add(skew)) || !now.Add(-skew).Before(to) || to.Sub(from) > maxAge+2*skew {
		return bad()
	}
	for _, child := range conditions.ChildElements() {
		if child.NamespaceURI() != samlAssertionNS || child.Tag != "AudienceRestriction" {
			return bad()
		}
	}
	restriction, e := samlOne(conditions, samlAssertionNS, "AudienceRestriction")
	if e != nil {
		return bad()
	}
	audience, e := samlOne(restriction, samlAssertionNS, "Audience")
	if e != nil || audience.Text() != p.EntityID {
		return bad()
	}
	authn, e := samlOne(assertion, samlAssertionNS, "AuthnStatement")
	if e != nil {
		return bad()
	}
	instant, e := samlTime(authn.SelectAttrValue("AuthnInstant", ""))
	if e != nil || instant.After(now.Add(skew)) {
		return bad()
	}
	if len(mfa) > 0 && mfa[0] != nil {
		policy := mfa[0]
		context, e := samlOne(authn, samlAssertionNS, "AuthnContext")
		if e != nil || len(authn.ChildElements()) != 1 || len(context.ChildElements()) != 1 {
			return bad()
		}
		class, e := samlOne(context, samlAssertionNS, "AuthnContextClassRef")
		if e != nil || len(class.ChildElements()) != 0 {
			return bad()
		}
		match := false
		for _, v := range policy.AllowedAuthnContexts {
			match = match || v == class.Text()
		}
		if !match {
			return bad()
		}
		if verifyFederatedMFAAge(json.Number(strconv.FormatInt(instant.Unix(), 10)), policy.MaxAuthAgeSeconds, now) != nil {
			return bad()
		}
	}
	var sessionUntil *time.Time
	if raw := authn.SelectAttrValue("SessionNotOnOrAfter", ""); raw != "" {
		value, e := samlTime(raw)
		if e != nil || !now.Before(value) {
			return bad()
		}
		sessionUntil = &value
	}
	v := verified.Assertions[0]
	if v.Subject == nil || v.Subject.NameID == nil || v.Subject.NameID.Value != name.Text() || v.ID != assertion.SelectAttrValue("ID", "") {
		return bad()
	}
	index := authn.SelectAttrValue("SessionIndex", "")
	if len(index) > 256 || !utf8.ValidString(index) || strings.ContainsFunc(index, func(r rune) bool { return r < 0x21 || r == 0x7f }) {
		index = ""
	}
	return samlIdentity{NameID: name.Text(), ResponseID: root.SelectAttrValue("ID", ""), AssertionID: assertion.SelectAttrValue("ID", ""), SessionExpiresAt: sessionUntil, SessionIndex: index, Attributes: v.AttributeStatement}, nil
}

// samlJITClaims reads the e-mail and the groups a JIT allowlist may match
// from the signed assertion. Values of one Name are merged (Keycloak sends one
// Attribute per role). Anything unusable counts as absent, so it can only
// narrow admission: an e-mail needs exactly one value of up to 320 bytes and,
// when verifiedName is set, that attribute's single value "true"; groups need
// at most 128 valid names.
func samlJITClaims(statement *types.AttributeStatement, emailName, groupsName, verifiedName string) (string, []string) {
	if statement == nil {
		return "", nil
	}
	values := map[string][]string{}
	for _, a := range statement.Attributes {
		if a.Name != emailName && a.Name != groupsName && (verifiedName == "" || a.Name != verifiedName) {
			continue
		}
		for _, value := range a.Values {
			if len(values[a.Name]) > 128 {
				break
			}
			values[a.Name] = append(values[a.Name], strings.TrimSpace(value.Value))
		}
	}
	email := ""
	if v := values[emailName]; len(v) == 1 && len(v[0]) <= 320 && utf8.ValidString(v[0]) {
		email = v[0]
	}
	if verifiedName != "" {
		if v := values[verifiedName]; len(v) != 1 || v[0] != "true" {
			email = ""
		}
	}
	groups := values[groupsName]
	if len(groups) > 128 {
		return email, nil
	}
	for _, group := range groups {
		if !config.ValidOIDCGroupName(group) {
			return email, nil
		}
	}
	return email, groups
}

func samlGroups(statement *types.AttributeStatement, attribute string) []string {
	_, groups := samlJITClaims(statement, "\x00", attribute, "")
	return groups
}
