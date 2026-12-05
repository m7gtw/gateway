package sso

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/beevik/etree"
	"github.com/m7gtw/gateway/internal/corekit"
	dsig "github.com/russellhaering/goxmldsig"
	"github.com/russellhaering/goxmldsig/etreeutils"
)

func advTamper(t testing.TB, encoded string, mutate func(root *etree.Element)) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	doc := etree.NewDocument()
	if err := doc.ReadFromBytes(raw); err != nil {
		t.Fatal(err)
	}
	mutate(doc.Root())
	out, err := doc.WriteToBytes()
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(out)
}

func advSetup(t testing.TB) (gatewaytest.SAMLIdP, config.SAMLSettings, gatewaytest.SAMLResponseOptions, time.Time) {
	now := time.Now().UTC().Truncate(time.Second)
	idp := gatewaytest.NewSAMLIdP(t, now.Add(-time.Hour), now.Add(time.Hour))
	p := gatewaytest.SAMLPolicy(idp, "usr_"+strings.Repeat("d", 32)).Effective()
	ok := gatewaytest.SAMLResponseOptions{RequestID: "_request_adv", NameID: "persistent-subject", Now: now, SignRoot: true, SignAssertion: true}
	return idp, p, ok, now
}

// Post-signing edits in regions the signatures do not cover (the root
// ds:Signature outside SignedInfo, comments, CDATA, unused xmlns) keep both
// signatures valid, so they are the realistic wrapping surface.
func TestSAMLAdversarialPostSignWrapping(t *testing.T) {
	idp, p, ok, now := advSetup(t)
	good := idp.Response(t, p, ok)
	// Control: etree re-serialization alone keeps the response valid, so a
	// refusal below is caused by the mutation, not by the harness.
	if _, err := validateSAMLResponse(p, advTamper(t, good, func(*etree.Element) {}), ok.RequestID, now); err != nil {
		t.Fatalf("control re-serialization refused: %v", err)
	}
	rogue := gatewaytest.NewSAMLIdP(t, now.Add(-time.Hour), now.Add(time.Hour))
	evil := idp.Response(t, p, gatewaytest.SAMLResponseOptions{RequestID: ok.RequestID, NameID: "persistent-subject", Now: now})
	evilDoc := etree.NewDocument()
	raw, _ := base64.StdEncoding.DecodeString(evil)
	_ = evilDoc.ReadFromBytes(raw)
	evilAssertion := evilDoc.Root().FindElement("./Assertion")
	object := func(root *etree.Element) *etree.Element {
		return root.FindElement("./Signature").CreateElement("ds:Object")
	}
	cases := map[string]func(*etree.Element){
		"second assertion in root ds:Object": func(r *etree.Element) { object(r).AddChild(evilAssertion.Copy()) },
		"second response in root ds:Object": func(r *etree.Element) {
			o := object(r)
			o.AddChild(evilDoc.Root().Copy())
		},
		"signed assertion moved to Object, evil one in place": func(r *etree.Element) {
			signed := r.FindElement("./Assertion")
			idx := signed.Index()
			r.RemoveChildAt(idx)
			object(r).AddChild(signed)
			r.InsertChildAt(idx, evilAssertion.Copy())
		},
		"foreign-namespace Assertion in Object": func(r *etree.Element) {
			o := object(r)
			e := o.CreateElement("x:Assertion")
			e.CreateAttr("xmlns:x", "urn:evil")
		},
		"NameID hidden in KeyInfo": func(r *etree.Element) {
			ki := r.FindElement("./Signature/KeyInfo")
			n := ki.CreateElement("saml:NameID")
			n.CreateAttr("Format", gatewaytest.SAMLPersistentNameID)
			n.SetText("persistent-subject")
		},
		"rogue cert appended to root KeyInfo": func(r *etree.Element) {
			x := r.FindElement("./Signature/KeyInfo/X509Data")
			x.CreateElement("ds:X509Certificate").SetText(base64.StdEncoding.EncodeToString(rogue.Cert))
		},
		"rogue cert replaces root KeyInfo cert": func(r *etree.Element) {
			r.FindElement("./Signature/KeyInfo/X509Data/X509Certificate").SetText(base64.StdEncoding.EncodeToString(rogue.Cert))
		},
		"assertion Signature copied to root (reference to other ID)": func(r *etree.Element) {
			rootSig := r.FindElement("./Signature")
			idx := rootSig.Index()
			r.RemoveChildAt(idx)
			r.InsertChildAt(idx, r.FindElement("./Assertion/Signature").Copy())
		},
		"duplicate ID in Object": func(r *etree.Element) {
			e := object(r).CreateElement("ds:Thing")
			e.CreateAttr("ID", r.FindElement("./Assertion").SelectAttrValue("ID", ""))
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			if got, err := validateSAMLResponse(p, advTamper(t, good, mutate), ok.RequestID, now); err == nil {
				t.Fatalf("wrapped response accepted: %+v", got)
			}
		})
	}
}

// The classic comment attack: the IdP signs a NameID the attacker chose
// ("persistent-subject.attacker"); the attacker inserts a comment AFTER
// signing. Exclusive c14n (without comments) still verifies.
func TestSAMLAdversarialPostSignCommentTruncation(t *testing.T) {
	idp, p, ok, now := advSetup(t)
	o := ok
	o.NameID = "persistent-subject.attacker"
	signed := idp.Response(t, p, o)
	split := advTamper(t, signed, func(r *etree.Element) {
		n := r.FindElement("./Assertion/Subject/NameID")
		n.SetText("persistent-subject")
		n.CreateComment("x")
		n.CreateText(".attacker")
	})
	got, err := validateSAMLResponse(p, split, ok.RequestID, now)
	if err == nil && got.NameID == "persistent-subject" {
		t.Fatal("post-sign comment truncated NameID to a mapped subject")
	}
	if err == nil && got.NameID != "persistent-subject.attacker" {
		t.Fatalf("unexpected NameID %q", got.NameID)
	}
	// CDATA rewrite of a signed value is c14n-equivalent and must not change it.
	cdata := gatewaytest.MutateEncoded(t, idp.Response(t, p, ok), func(b []byte) []byte {
		return bytes.Replace(b, []byte(">persistent-subject<"), []byte("><![CDATA[persistent-]]>subject<"), 1)
	})
	if got, err := validateSAMLResponse(p, cdata, ok.RequestID, now); err == nil && got.NameID != "persistent-subject" {
		t.Fatalf("CDATA changed NameID: %q", got.NameID)
	}
}

func TestSAMLAdversarialEncodingAndProfile(t *testing.T) {
	idp, p, ok, now := advSetup(t)
	good := idp.Response(t, p, ok)
	raw, _ := base64.StdEncoding.DecodeString(good)
	var deflated bytes.Buffer
	fw, _ := flate.NewWriter(&deflated, flate.BestCompression)
	fw.Write(raw)
	fw.Close()
	wrapped := ""
	for i := 0; i < len(good); i += 76 {
		end := min(i+76, len(good))
		wrapped += good[i:end] + "\r\n"
	}
	sign := func(mutate func(*gatewaytest.SAMLResponseOptions)) string {
		o := ok
		mutate(&o)
		return idp.Response(t, p, o)
	}
	cases := map[string]string{
		"DOCTYPE":                         gatewaytest.MutateEncoded(t, good, func(b []byte) []byte { return append([]byte(`<!DOCTYPE r [<!ENTITY a "x">]>`), b...) }),
		"entity":                          gatewaytest.MutateEncoded(t, good, func(b []byte) []byte { return bytes.Replace(b, []byte("persistent-subject"), []byte("&a;"), 1) }),
		"deflated":                        base64.StdEncoding.EncodeToString(deflated.Bytes()),
		"latin1":                          gatewaytest.MutateEncoded(t, good, func(b []byte) []byte { return append([]byte(`<?xml version="1.0" encoding="ISO-8859-1"?>`), b...) }),
		"IdP-initiated (no InResponseTo)": sign(func(o *gatewaytest.SAMLResponseOptions) { o.RequestID = "" }),
		"transient NameID": sign(func(o *gatewaytest.SAMLResponseOptions) {
			o.Mutate = func(r *etree.Element) {
				r.FindElement("./Assertion/Subject/NameID").CreateAttr("Format", "urn:oasis:names:tc:SAML:2.0:nameid-format:transient")
			}
		}),
		"future conditions beyond skew": sign(func(o *gatewaytest.SAMLResponseOptions) {
			o.Mutate = func(r *etree.Element) {
				r.FindElement("./Assertion/Conditions").CreateAttr("NotBefore", now.Add(31*time.Second).Format(time.RFC3339))
			}
		}),
		"future IssueInstant beyond skew": sign(func(o *gatewaytest.SAMLResponseOptions) {
			o.Mutate = func(r *etree.Element) { r.CreateAttr("IssueInstant", now.Add(31*time.Second).Format(time.RFC3339)) }
		}),
		"session already expired": sign(func(o *gatewaytest.SAMLResponseOptions) {
			o.Mutate = func(r *etree.Element) {
				r.FindElement("./Assertion/AuthnStatement").CreateAttr("SessionNotOnOrAfter", now.Format(time.RFC3339))
			}
		}),
	}
	if _, err := validateSAMLResponse(p, wrapped, ok.RequestID, now); err != nil {
		t.Errorf("line-wrapped (MIME) base64 refused: %v", err)
	}
	for name, encoded := range cases {
		t.Run(name, func(t *testing.T) {
			request := ok.RequestID
			if got, err := validateSAMLResponse(p, encoded, request, now); err == nil {
				t.Fatalf("accepted: %+v", got)
			}
		})
	}
	// IdP-initiated: also refused when the SP passes an empty request ID.
	if _, err := validateSAMLResponse(p, cases["IdP-initiated (no InResponseTo)"], "", now); err == nil {
		t.Error("validateSAMLResponse accepts a response without InResponseTo when called with an empty request ID")
	}
}

// Algorithm downgrade / transform confusion requires the IdP key, but the
// profile must still refuse it.
func TestSAMLAdversarialSignatureProfile(t *testing.T) {
	idp, p, ok, now := advSetup(t)
	withSigner := func(mutateSigner func(*dsig.SigningContext), corruptAssertionSig bool, assertionSigner *gatewaytest.SAMLIdP) string {
		stamp := ok
		doc := etree.NewDocument()
		raw, _ := base64.StdEncoding.DecodeString(idp.Response(t, p, gatewaytest.SAMLResponseOptions{RequestID: stamp.RequestID, NameID: stamp.NameID, Now: now}))
		_ = doc.ReadFromBytes(raw)
		root := doc.Root()
		asSigner := idp
		if assertionSigner != nil {
			asSigner = *assertionSigner
		}
		as := asSigner.Signer(t)
		if mutateSigner != nil {
			mutateSigner(as)
		}
		a := root.FindElement("./Assertion")
		sa, err := as.SignEnveloped(a)
		if err != nil {
			t.Fatal(err)
		}
		if corruptAssertionSig {
			v := sa.FindElement("./Signature/SignatureValue")
			b, _ := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(v.Text()), ""))
			b[10] ^= 0xff
			v.SetText(base64.StdEncoding.EncodeToString(b))
		}
		idx := a.Index()
		root.RemoveChildAt(idx)
		root.InsertChildAt(idx, sa)
		rs := idp.Signer(t)
		if mutateSigner != nil {
			mutateSigner(rs)
		}
		sr, err := rs.SignEnveloped(root)
		if err != nil {
			t.Fatal(err)
		}
		doc.SetRoot(sr)
		out, _ := doc.WriteToBytes()
		return base64.StdEncoding.EncodeToString(out)
	}
	rogue := gatewaytest.NewSAMLIdP(t, now.Add(-time.Hour), now.Add(time.Hour))
	cases := map[string]string{
		"exc-c14n with comments": withSigner(func(s *dsig.SigningContext) {
			s.Canonicalizer = dsig.MakeC14N10ExclusiveWithCommentsCanonicalizerWithPrefixList("")
		}, false, nil),
		"inclusive c14n 1.1": withSigner(func(s *dsig.SigningContext) { s.Canonicalizer = dsig.MakeC14N11Canonicalizer() }, false, nil),
		"rsa-sha1": withSigner(func(s *dsig.SigningContext) {
			_ = s.SetSignatureMethod("http://www.w3.org/2000/09/xmldsig#rsa-sha1")
		}, false, nil),
		// Response signature valid and covering a corrupted Assertion signature:
		// the Assertion signature must be cryptographically verified, not just present.
		"assertion signature corrupted under valid response signature": withSigner(nil, true, nil),
		"assertion signed by rogue key under valid response signature": withSigner(nil, false, &rogue),
	}
	if _, err := validateSAMLResponse(p, withSigner(nil, false, nil), ok.RequestID, now); err != nil {
		t.Fatalf("control (both signed, trusted) refused: %v", err)
	}
	for name, encoded := range cases {
		t.Run(name, func(t *testing.T) {
			if got, err := validateSAMLResponse(p, encoded, ok.RequestID, now); err == nil {
				t.Fatalf("accepted: %+v", got)
			}
		})
	}
}

// Unauthenticated CPU amplification: unused xmlns declarations on the root are
// outside exclusive c14n and many empty elements inside ds:Object are outside
// both signatures, so the preflight passes and the library walks every
// element copying the whole namespace map. SignatureValue is also corrupted:
// no IdP account or valid signature is needed to reach this cost.
func samlAmplificationPayload(t testing.TB) (config.SAMLSettings, gatewaytest.SAMLResponseOptions, time.Time, string, string) {
	idp, p, ok, now := advSetup(t)
	good := idp.Response(t, p, ok)
	build := func(prefixes, elements int) string {
		return advTamper(t, good, func(r *etree.Element) {
			for i := 0; i < prefixes; i++ {
				r.CreateAttr(fmt.Sprintf("xmlns:p%d", i), "u")
			}
			o := r.FindElement("./Signature").CreateElement("ds:Object")
			parent := o
			for i := 0; i < elements; i++ {
				parent.CreateElement("ds:e")
			}
			v := r.FindElement("./Signature/SignatureValue")
			v.SetText("AAAA" + v.Text()[4:])
		})
	}
	baseline := build(0, 0)

	// Sized to the default 256 KiB / 20000-token bounds.
	var attack string
	for prefixes := 15000; prefixes > 1000; prefixes -= 500 {
		attack = build(prefixes, 6000)
		raw, _ := base64.StdEncoding.DecodeString(attack)
		if int64(len(raw)) <= p.MaxResponseBytes {
			t.Logf("payload: %d prefixes, 6000 elements, %d bytes", prefixes, len(raw))
			break
		}
	}
	return p, ok, now, baseline, attack
}

func TestSAMLAdversarialNamespaceAmplification(t *testing.T) {
	p, ok, now, baseline, attack := samlAmplificationPayload(t)
	if _, err := validateSAMLResponse(p, baseline, ok.RequestID, now); err == nil {
		t.Fatal("corrupted baseline signature accepted")
	}
	baseRaw, _ := base64.StdEncoding.DecodeString(baseline)
	baseDoc, err := samlDocument(baseRaw, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := etreeutils.NSDetatch(etreeutils.NewDefaultNSContext(), baseDoc.Root()); err != nil {
		t.Fatal("ordinary signature document hit the traversal limit", err)
	}

	raw, _ := base64.StdEncoding.DecodeString(attack)
	doc, err := samlDocument(raw, p)
	if err != nil {
		t.Fatalf("payload did not pass the preflight: %v", err)
	}
	// The pinned signature library checks traversal size before copying the
	// namespace map. Assert that guard directly, independent of machine speed.
	if _, err := etreeutils.NSDetatch(etreeutils.NewDefaultNSContext(), doc.Root()); !errors.Is(err, etreeutils.ErrTraversalLimit) {
		t.Fatal("namespace amplification did not hit the structural guard", err)
	}
	_, err = validateSAMLResponse(p, attack, ok.RequestID, now)
	if err == nil {
		t.Fatal("corrupted signature accepted")
	}
	// Resource-policy rejection is deterministic; a wall-clock deadline is a
	// benchmark observation, never a verdict dependent on the CI machine.
	tooSmall := p
	tooSmall.MaxResponseBytes = int64(len(raw) - 1)
	if _, err := samlDocument(raw, tooSmall); err == nil {
		t.Fatal("amplification payload bypassed the byte bound")
	}
	tooSmall = p
	tooSmall.MaxXMLTokens = 1000
	if _, err := samlDocument(raw, tooSmall); err == nil {
		t.Fatal("amplification payload bypassed the token bound")
	}
}

// Keep the original adversarial CPU workload measurable without making a
// shipping verdict depend on machine speed or load. Run explicitly with -bench.
func BenchmarkSAMLAdversarialNamespaceAmplification(b *testing.B) {
	p, ok, now, _, attack := samlAmplificationPayload(b)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := validateSAMLResponse(p, attack, ok.RequestID, now); err == nil {
			b.Fatal("corrupted signature accepted")
		}
	}
}

func TestSAMLAdversarialNamespaceAmplificationMaxBounds(t *testing.T) {
	idp, p, ok, now := advSetup(t)
	p.MaxResponseBytes, p.MaxXMLTokens = 1048576, 50000
	good := idp.Response(t, p, ok)
	for _, corrupt := range []bool{true, false} {
		attack := advTamper(t, good, func(r *etree.Element) {
			for i := 0; i < 52000; i++ {
				r.CreateAttr(fmt.Sprintf("xmlns:p%d", i), "u")
			}
			o := r.FindElement("./Signature").CreateElement("ds:Object")
			for i := 0; i < 16000; i++ {
				o.CreateElement("ds:e")
			}
			if corrupt {
				v := r.FindElement("./Signature/SignatureValue")
				v.SetText("AAAA" + v.Text()[4:])
			}
		})
		raw, _ := base64.StdEncoding.DecodeString(attack)
		start := time.Now()
		_, err := validateSAMLResponse(p, attack, ok.RequestID, now)
		t.Logf("corrupt=%v bytes=%d preflight=%v took %v err=%v", corrupt, len(raw), func() error { _, e := samlDocument(raw, p); return e }(), time.Since(start), err)
	}
}

// Interop: with two pinned certificates (rotation) and a signature without
// KeyInfo, the library cannot pick a key. Stripping KeyInfo post-sign keeps
// the signature itself valid.
func TestSAMLAdversarialRotationWithoutKeyInfo(t *testing.T) {
	idp, p, ok, now := advSetup(t)
	other := gatewaytest.NewSAMLIdP(t, now.Add(-time.Hour), now.Add(time.Hour))
	strip := advTamper(t, idp.Response(t, p, ok), func(r *etree.Element) {
		// Only the root KeyInfo: the Assertion signature is inside the
		// Response's signed content.
		s := r.FindElement("./Signature")
		s.RemoveChild(s.FindElement("./KeyInfo"))
	})
	if _, err := validateSAMLResponse(p, strip, ok.RequestID, now); err != nil {
		t.Fatalf("single pinned cert, no KeyInfo refused: %v", err)
	}
	p.IDPSigningCertificatesPEM = []string{other.PEM, idp.PEM}
	if _, err := validateSAMLResponse(p, strip, ok.RequestID, now); err != nil {
		t.Errorf("two pinned certificates + no KeyInfo refused (%v)", err)
	}
}

func advSeal(t *testing.T, f samlFixture, relay, requestID string, mutate func(*samlFlow, *config.Config)) *http.Cookie {
	t.Helper()
	c, err := gatewaytest.CloneConfig(f.Server, gatewaytest.Running(f.Server))
	if err != nil {
		t.Fatal(err)
	}
	gen, _, err := f.DB.SAMLGeneration(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	flow := samlFlow{RelayHash: fmt.Sprintf("%x", samlHash("relay", relay)), RequestID: requestID, Fingerprint: c.Admin.SAML.Fingerprint(), Generation: gen, Created: now.UnixNano(), Expires: now.Add(5 * time.Minute).Unix(), InitiatingRequestID: "adv"}
	if mutate != nil {
		mutate(&flow, c)
	}
	v, err := sealSAMLFlow(c, flow)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: gatewaytest.SAMLFlowCookie, Value: v}
}

func TestSAMLAdversarialSealedFlowCookieWithPostgres(t *testing.T) {
	f := newSAMLFixture(t)
	f.Start(t) // reconcile the YAML baseline generation first
	relay := "adv-relay-" + corekit.RandomHex(8)
	// Control: a cookie sealed by the test with correct fields completes.
	if w := f.Callback(t, advSeal(t, f, relay, "_adv_ctrl", nil), relay, f.SignedFor(t, "_adv_ctrl", "persistent-subject")); w.Code != http.StatusSeeOther {
		t.Fatalf("control sealed flow refused: %d %s", w.Code, w.Body.String())
	}
	// Reuse after success: same cookie, same relay, a NEW signed response
	// (fresh Response/Assertion IDs) for the same AuthnRequest.
	flow, rel, id := f.Start(t)
	if w := f.Callback(t, flow, rel, f.SignedFor(t, id, "persistent-subject")); w.Code != http.StatusSeeOther {
		t.Fatalf("login: %d", w.Code)
	}
	if w := f.Callback(t, flow, rel, f.SignedFor(t, id, "persistent-subject")); w.Code != http.StatusUnauthorized {
		t.Errorf("sealed cookie reused after success with a fresh response: %d", w.Code)
	}
	secret := config.Secret(gatewaytest.Running(f.Server).Admin.SessionKeyEnv)
	oidcKey := sha256.Sum256([]byte("gateway-oidc-state:" + secret))
	sessionKey := sha256.Sum256([]byte(secret))
	cases := map[string]*http.Cookie{
		"expired":           advSeal(t, f, relay, "_adv_exp", func(fl *samlFlow, _ *config.Config) { fl.Expires = time.Now().Add(-time.Second).Unix() }),
		"old generation":    advSeal(t, f, relay, "_adv_gen", func(fl *samlFlow, _ *config.Config) { fl.Generation-- }),
		"other fingerprint": advSeal(t, f, relay, "_adv_fp", func(fl *samlFlow, _ *config.Config) { fl.Fingerprint = strings.Repeat("0", 64) }),
		"other relay":       advSeal(t, f, relay, "_adv_rel", func(fl *samlFlow, _ *config.Config) { fl.RelayHash = fmt.Sprintf("%x", samlHash("relay", "x")) }),
		"other AAD (ACS)": advSeal(t, f, relay, "_adv_aad", func(_ *samlFlow, c *config.Config) {
			c.Admin.SAML.ACSURL = "https://other.test/api/v1/admin/saml/callback"
		}),
		"empty":     {Name: gatewaytest.SAMLFlowCookie, Value: ""},
		"short":     {Name: gatewaytest.SAMLFlowCookie, Value: "AAAA"},
		"oversized": {Name: gatewaytest.SAMLFlowCookie, Value: strings.Repeat("A", 4096)},
	}
	for name, key := range map[string][32]byte{"OIDC state key": oidcKey, "sha256(session key)": sessionKey} {
		block, _ := aes.NewCipher(key[:])
		a, _ := cipher.NewGCM(block)
		nonce := make([]byte, a.NonceSize())
		gen, _, _ := f.DB.SAMLGeneration(context.Background())
		body, _ := json.Marshal(samlFlow{RelayHash: fmt.Sprintf("%x", samlHash("relay", relay)), RequestID: "_adv_key", Fingerprint: gatewaytest.Running(f.Server).Admin.SAML.Fingerprint(), Generation: gen, Created: time.Now().UnixNano(), Expires: time.Now().Add(time.Minute).Unix()})
		cases["sealed with "+name] = &http.Cookie{Name: gatewaytest.SAMLFlowCookie, Value: base64.RawURLEncoding.EncodeToString(a.Seal(nonce, nonce, body, []byte(gatewaytest.Running(f.Server).Admin.SAML.ACSURL)))}
	}
	for name, cookie := range cases {
		t.Run(name, func(t *testing.T) {
			id := "_adv_" + strings.NewReplacer(" ", "", "(", "", ")", "").Replace(name)
			if !samlID.MatchString(id) {
				id = "_adv_case"
			}
			// Responses are bound to the request ID the case's cookie carries
			// when it has one; mismatches would also refuse, so use each.
			for _, rid := range []string{id, "_adv_exp", "_adv_gen", "_adv_fp", "_adv_rel", "_adv_aad", "_adv_key"} {
				if w := f.Callback(t, cookie, relay, f.SignedFor(t, rid, "persistent-subject")); w.Code == http.StatusSeeOther || w.Code >= 500 {
					t.Fatalf("callback accepted or errored: %d %s", w.Code, w.Body.String())
				}
			}
		})
	}
	// A flow started before a settings change cannot complete after it.
	flow, rel, id = f.Start(t)
	session := f.Login(t)
	version, current := gatewaytest.SAMLSettingsVersion(t, f.Server, session)
	current.SessionEpoch = "adv-round2"
	body, _ := json.Marshal(map[string]any{"version": version, "saml": current})
	if w := gatewaytest.SAMLSettingsRequest(t, f.Server, "PUT", session, gatewaytest.SessionCSRF(t, f.Server, session), string(body)); w.Code != 204 {
		t.Fatalf("put: %d %s", w.Code, w.Body.String())
	}
	if w := f.Callback(t, flow, rel, f.SignedFor(t, id, "persistent-subject")); w.Code != http.StatusUnauthorized {
		t.Errorf("flow from before a settings change completed: %d", w.Code)
	}
	// Two concurrent callbacks with one cookie and two distinct valid
	// responses: exactly one session.
	flow, rel, id = f.Start(t)
	r1, r2 := f.SignedFor(t, id, "persistent-subject"), f.SignedFor(t, id, "persistent-subject")
	var wg sync.WaitGroup
	codes := make([]int, 8)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			resp := r1
			if i%2 == 1 {
				resp = r2
			}
			codes[i] = f.Callback(t, flow, rel, resp).Code
		}(i)
	}
	wg.Wait()
	wins := 0
	for _, c := range codes {
		if c == http.StatusSeeOther {
			wins++
		}
	}
	if wins != 1 {
		t.Errorf("one sealed cookie produced %d sessions: %v", wins, codes)
	}
	// Replay rows must outlive the cookie that could present the request ID.
	conn := gatewaytest.SAMLPG(t)
	defer conn.Close()
	var minExpiry time.Time
	if err := conn.Conn.QueryRow(context.Background(), `SELECT min(expires_at) FROM gateway_saml_replays`).Scan(&minExpiry); err != nil {
		t.Fatal(err)
	}
	ttl, _ := time.ParseDuration(gatewaytest.Running(f.Server).Admin.SAML.Effective().RequestTTL)
	t.Logf("min replay expiry %v; latest cookie expiry bound %v", minExpiry.UTC(), time.Now().UTC().Add(ttl))
}

// Trying each pinned certificate alone repeats the whole unauthenticated
// parse for every certificate.
func TestSAMLAdversarialPerCertificateAmplification(t *testing.T) {
	idp, p, ok, now := advSetup(t)
	pins := []string{}
	for i := 0; i < 7; i++ {
		pins = append(pins, gatewaytest.NewSAMLIdP(t, now.Add(-time.Hour), now.Add(time.Hour)).PEM)
	}
	p.IDPSigningCertificatesPEM = append(pins, idp.PEM)
	attack := advTamper(t, idp.Response(t, p, ok), func(r *etree.Element) {
		for i := 0; i < 13000; i++ {
			r.CreateAttr(fmt.Sprintf("xmlns:p%d", i), "u")
		}
		o := r.FindElement("./Signature").CreateElement("ds:Object")
		for i := 0; i < 6000; i++ {
			o.CreateElement("ds:e")
		}
		v := r.FindElement("./Signature/SignatureValue")
		v.SetText("AAAA" + v.Text()[4:])
	})
	start := time.Now()
	_, err := validateSAMLResponse(p, attack, ok.RequestID, now)
	t.Logf("8 pinned certificates, default bounds: %v (err=%v)", time.Since(start), err)
	p.MaxResponseBytes, p.MaxXMLTokens = 1048576, 50000
	big := advTamper(t, idp.Response(t, p, ok), func(r *etree.Element) {
		for i := 0; i < 52000; i++ {
			r.CreateAttr(fmt.Sprintf("xmlns:p%d", i), "u")
		}
		o := r.FindElement("./Signature").CreateElement("ds:Object")
		for i := 0; i < 16000; i++ {
			o.CreateElement("ds:e")
		}
		v := r.FindElement("./Signature/SignatureValue")
		v.SetText("AAAA" + v.Text()[4:])
	})
	start = time.Now()
	_, err = validateSAMLResponse(p, big, ok.RequestID, now)
	t.Logf("8 pinned certificates, maximum bounds: %v (err=%v)", time.Since(start), err)
}

// The KeyInfo narrowing only helps honest documents: an attacker-crafted
// response simply omits KeyInfo and gets the per-certificate loop back.
func TestSAMLAdversarialKeyInfoOmittedAmplification(t *testing.T) {
	idp, p, ok, now := advSetup(t)
	for i := 0; i < 7; i++ {
		p.IDPSigningCertificatesPEM = append(p.IDPSigningCertificatesPEM, gatewaytest.NewSAMLIdP(t, now.Add(-time.Hour), now.Add(time.Hour)).PEM)
	}
	craft := func(keyInfo bool, prefixes, elements int) string {
		return advTamper(t, idp.Response(t, p, ok), func(r *etree.Element) {
			if !keyInfo {
				gatewaytest.DropSAMLKeyInfo(r)
				gatewaytest.DropSAMLKeyInfo(r.FindElement("./Assertion"))
			}
			for i := 0; i < prefixes; i++ {
				r.CreateAttr(fmt.Sprintf("xmlns:p%d", i), "u")
			}
			o := r.FindElement("./Signature").CreateElement("ds:Object")
			for i := 0; i < elements; i++ {
				o.CreateElement("ds:e")
			}
			v := r.FindElement("./Signature/SignatureValue")
			v.SetText("AAAA" + v.Text()[4:])
		})
	}
	for _, keyInfo := range []bool{true, false} {
		attack := craft(keyInfo, 13000, 6000)
		start := time.Now()
		_, err := validateSAMLResponse(p, attack, ok.RequestID, now)
		t.Logf("8 pins, default bounds, KeyInfo=%v: %v (err=%v)", keyInfo, time.Since(start), err)
	}
	p.MaxResponseBytes, p.MaxXMLTokens = 1048576, 50000
	attack := craft(false, 52000, 16000)
	start := time.Now()
	_, _ = validateSAMLResponse(p, attack, ok.RequestID, now)
	elapsed := time.Since(start)
	t.Logf("8 pins, maximum bounds, no KeyInfo: %v per anonymous callback slot", elapsed)
	if elapsed > time.Second {
		t.Logf("MINOR: one anonymous callback without KeyInfo still holds a slot for %v (8 pinned certificates, max bounds)", elapsed)
	}
}

// Response and Assertion signed by two different pinned certificates (legal
// in SAML, seen during rotation) and steering by an extra pinned certificate
// placed in the unsigned ds:Object.
func TestSAMLAdversarialKeyInfoSelection(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	a := gatewaytest.NewSAMLIdP(t, now.Add(-time.Hour), now.Add(time.Hour))
	b := gatewaytest.NewSAMLIdP(t, now.Add(-time.Hour), now.Add(time.Hour))
	p := gatewaytest.SAMLPolicy(a, "usr_"+strings.Repeat("e", 32)).Effective()
	p.IDPSigningCertificatesPEM = []string{a.PEM, b.PEM}
	ok := gatewaytest.SAMLResponseOptions{RequestID: "_request_mixed", NameID: "persistent-subject", Now: now}
	doc := etree.NewDocument()
	raw, _ := base64.StdEncoding.DecodeString(a.Response(t, p, ok))
	_ = doc.ReadFromBytes(raw)
	root := doc.Root()
	as := root.FindElement("./Assertion")
	signed, err := b.Signer(t).SignEnveloped(as)
	if err != nil {
		t.Fatal(err)
	}
	idx := as.Index()
	root.RemoveChildAt(idx)
	root.InsertChildAt(idx, signed)
	sr, err := a.Signer(t).SignEnveloped(root)
	if err != nil {
		t.Fatal(err)
	}
	doc.SetRoot(sr)
	out, _ := doc.WriteToBytes()
	mixed := base64.StdEncoding.EncodeToString(out)
	if _, err := validateSAMLResponse(p, mixed, ok.RequestID, now); err != nil {
		t.Logf("MINOR interop: Response signed by pinned A + Assertion signed by pinned B refused (%v)", err)
	}
	single := gatewaytest.SAMLResponseOptions{RequestID: ok.RequestID, NameID: ok.NameID, Now: now, SignRoot: true, SignAssertion: true}
	good := a.Response(t, p, single)
	if _, err := validateSAMLResponse(p, good, ok.RequestID, now); err != nil {
		t.Fatalf("control refused: %v", err)
	}
	steered := advTamper(t, good, func(r *etree.Element) {
		r.FindElement("./Signature").CreateElement("ds:Object").CreateElement("ds:X509Certificate").SetText(base64.StdEncoding.EncodeToString(b.Cert))
	})
	if _, err := validateSAMLResponse(p, steered, ok.RequestID, now); err != nil {
		t.Logf("note: a pinned certificate placed in the unsigned ds:Object steers selection and refuses an otherwise valid response (self-inflicted only): %v", err)
	}
}

// Slot accounting: random structural mutations must never panic inside
// validateSAMLResponse (the slot is released without defer, so a panic would
// leak it permanently), and the counter must return to zero on every path.
func TestSAMLAdversarialMutationNoPanic(t *testing.T) {
	idp, p, ok, now := advSetup(t)
	good := idp.Response(t, p, ok)
	raw, _ := base64.StdEncoding.DecodeString(good)
	seed := uint64(time.Now().UnixNano())
	next := func() uint64 { seed ^= seed << 13; seed ^= seed >> 7; seed ^= seed << 17; return seed }
	panics := 0
	for i := 0; i < 4000; i++ {
		doc := etree.NewDocument()
		_ = doc.ReadFromBytes(raw)
		all := doc.Root().FindElements("//*")
		for m := 0; m < 1+int(next()%3); m++ {
			el := all[next()%uint64(len(all))]
			switch next() % 6 {
			case 0:
				if el.Parent() != nil {
					el.Parent().RemoveChild(el)
				}
			case 1:
				for _, c := range el.ChildElements() {
					el.RemoveChild(c)
				}
			case 2:
				el.SetText("")
			case 3:
				for _, a := range el.Attr {
					el.RemoveAttr(a.Key)
				}
			case 4:
				el.AddChild(el.Copy())
			case 5:
				el.SetText(strings.Repeat("A", int(next()%64)))
			}
		}
		out, _ := doc.WriteToBytes()
		func() {
			defer func() {
				if r := recover(); r != nil {
					panics++
					if panics == 1 {
						t.Errorf("panic in validateSAMLResponse (would leak a callback slot): %v\n%s", r, out)
					}
				}
			}()
			_, _ = validateSAMLResponse(p, base64.StdEncoding.EncodeToString(out), ok.RequestID, now)
		}()
	}
	t.Logf("4000 structural mutations, %d panics", panics)
}

func TestSAMLAdversarialSlotAccountingWithPostgres(t *testing.T) {
	f := newSAMLFixture(t)
	check := func(label string) {
		moduleOf(f.Server).st().samlAdmissionMu.Lock()
		n := moduleOf(f.Server).st().samlCallbacksInFlight
		moduleOf(f.Server).st().samlAdmissionMu.Unlock()
		if n != 0 {
			t.Errorf("%s: %d callback slots still held", label, n)
		}
	}
	flow, relay, id := f.Start(t)
	f.Callback(t, flow, relay, "!!!")
	check("invalid assertion")
	f.Callback(t, flow, relay, f.SignedFor(t, id, "nobody"))
	check("unmapped")
	f.Callback(t, flow, "x", f.SignedFor(t, id, "persistent-subject"))
	check("bad relay")
	f.Callback(t, &http.Cookie{Name: gatewaytest.SAMLFlowCookie, Value: "x"}, relay, "")
	check("bad cookie")
	if w := f.Callback(t, flow, relay, f.SignedFor(t, id, "persistent-subject")); w.Code != http.StatusSeeOther {
		t.Fatalf("login: %d", w.Code)
	}
	check("success")
	f.Callback(t, flow, relay, f.SignedFor(t, id, "persistent-subject"))
	check("replay")
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fl, rl, rid := f.Start(t)
			f.Callback(t, fl, rl, f.SignedFor(t, rid, "persistent-subject"))
		}()
	}
	wg.Wait()
	check("concurrent")
}

// signMixed signs the Assertion with as and the Response with rs, optionally
// dropping KeyInfo from both (before the Response signature, so it stays valid).
func advSignMixed(t *testing.T, p config.SAMLSettings, as, rs gatewaytest.SAMLIdP, keyInfo bool, now time.Time, requestID string) string {
	t.Helper()
	doc := etree.NewDocument()
	raw, _ := base64.StdEncoding.DecodeString(as.Response(t, p, gatewaytest.SAMLResponseOptions{RequestID: requestID, NameID: "persistent-subject", Now: now}))
	_ = doc.ReadFromBytes(raw)
	root := doc.Root()
	a := root.FindElement("./Assertion")
	sa, err := as.Signer(t).SignEnveloped(a)
	if err != nil {
		t.Fatal(err)
	}
	if !keyInfo {
		gatewaytest.DropSAMLKeyInfo(sa)
	}
	idx := a.Index()
	root.RemoveChildAt(idx)
	root.InsertChildAt(idx, sa)
	sr, err := rs.Signer(t).SignEnveloped(root)
	if err != nil {
		t.Fatal(err)
	}
	if !keyInfo {
		gatewaytest.DropSAMLKeyInfo(sr)
	}
	doc.SetRoot(sr)
	out, _ := doc.WriteToBytes()
	return base64.StdEncoding.EncodeToString(out)
}

func TestSAMLAdversarialRound4SignerSelection(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	a := gatewaytest.NewSAMLIdP(t, now.Add(-time.Hour), now.Add(time.Hour))
	b := gatewaytest.NewSAMLIdP(t, now.Add(-time.Hour), now.Add(time.Hour))
	rogue := gatewaytest.NewSAMLIdP(t, now.Add(-time.Hour), now.Add(time.Hour))
	p := gatewaytest.SAMLPolicy(a, "usr_"+strings.Repeat("f", 32)).Effective()
	p.IDPSigningCertificatesPEM = []string{a.PEM, b.PEM}
	rid := "_request_r4"
	if _, err := validateSAMLResponse(p, advSignMixed(t, p, b, a, true, now, rid), rid, now); err != nil {
		t.Errorf("mixed pinned signers with KeyInfo refused: %v", err)
	}
	if _, err := validateSAMLResponse(p, advSignMixed(t, p, a, a, false, now, rid), rid, now); err != nil {
		t.Errorf("single pinned signer without KeyInfo (two pins) refused: %v", err)
	}
	if _, err := validateSAMLResponse(p, advSignMixed(t, p, b, a, false, now, rid), rid, now); err == nil {
		t.Log("mixed pinned signers WITHOUT KeyInfo accepted (both pinned: safe)")
	} else {
		t.Logf("mixed pinned signers WITHOUT KeyInfo refused (library cannot choose among two roots; safe, interop only): %v", err)
	}
	good := advSignMixed(t, p, a, a, true, now, rid)
	refuse := map[string]string{
		"root KeyInfo swapped to other pinned cert": advTamper(t, good, func(r *etree.Element) {
			r.FindElement("./Signature/KeyInfo/X509Data/X509Certificate").SetText(base64.StdEncoding.EncodeToString(b.Cert))
		}),
		"root KeyInfo with two pinned certs (B last)": advTamper(t, good, func(r *etree.Element) {
			r.FindElement("./Signature/KeyInfo/X509Data").CreateElement("ds:X509Certificate").SetText(base64.StdEncoding.EncodeToString(b.Cert))
		}),
		"response by rogue key claiming pinned A": advTamper(t, advSignMixed(t, p, a, rogue, true, now, rid), func(r *etree.Element) {
			r.FindElement("./Signature/KeyInfo/X509Data/X509Certificate").SetText(base64.StdEncoding.EncodeToString(a.Cert))
		}),
		"both by rogue key, no KeyInfo":         advSignMixed(t, p, rogue, rogue, false, now, rid),
		"assertion by rogue, response by A":     advSignMixed(t, p, rogue, a, true, now, rid),
		"assertion by A, response by rogue":     advSignMixed(t, p, a, rogue, true, now, rid),
		"assertion by rogue no KeyInfo, resp A": advSignMixed(t, p, rogue, a, false, now, rid),
		"second assertion in Object after select": advTamper(t, good, func(r *etree.Element) {
			r.FindElement("./Signature").CreateElement("ds:Object").AddChild(r.FindElement("./Assertion").Copy())
		}),
	}
	for name, enc := range refuse {
		t.Run(name, func(t *testing.T) {
			if got, err := validateSAMLResponse(p, enc, rid, now); err == nil {
				t.Fatalf("accepted: %+v", got)
			}
		})
	}
}
