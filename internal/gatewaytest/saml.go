package gatewaytest

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/beevik/etree"
	"github.com/jackc/pgx/v5"
	dsig "github.com/russellhaering/goxmldsig"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

// What single sign-on puts on the wire, as the fixtures speak it to the
// linked routes: the cookie the console sets and the identifiers the OIDC,
// SAML and XML standards fix. They are written out here, not read from
// ee/sso, so a change of any of them there fails the tests that use them.
const (
	OIDCLogoutEventName  = "http://schemas.openid.net/event/backchannel-logout"
	SAMLFlowCookie       = "__Host-m7gtw_saml_flow"
	SAMLAssertionNS      = "urn:oasis:names:tc:SAML:2.0:assertion"
	SAMLProtocolNS       = "urn:oasis:names:tc:SAML:2.0:protocol"
	SAMLPersistentNameID = "urn:oasis:names:tc:SAML:2.0:nameid-format:persistent"
	SAMLRSA256           = "http://www.w3.org/2001/04/xmldsig-more#rsa-sha256"
)

// SAMLIdP is a fake identity provider: a signing key and its certificate.
type SAMLIdP struct {
	Key  *rsa.PrivateKey
	Cert []byte
	PEM  string
}

// NewSAMLIdP makes an identity provider whose certificate is valid in the
// given window.
func NewSAMLIdP(t testing.TB, notBefore, notAfter time.Time) SAMLIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), NotBefore: notBefore, NotAfter: notAfter, KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return SAMLIdP{Key: key, Cert: der, PEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))}
}

// Signer signs as the identity provider does.
func (idp SAMLIdP) Signer(t testing.TB) *dsig.SigningContext {
	t.Helper()
	sign := dsig.NewDefaultSigningContext(dsig.TLSCertKeyStore(tls.Certificate{Certificate: [][]byte{idp.Cert}, PrivateKey: idp.Key}))
	sign.Canonicalizer = dsig.MakeC14N10ExclusiveCanonicalizerWithPrefixList("")
	if err := sign.SetSignatureMethod(SAMLRSA256); err != nil {
		t.Fatal(err)
	}
	return sign
}

// SAMLPolicy is the SAML settings of a gateway that trusts idp and binds
// its persistent subject to userID.
func SAMLPolicy(idp SAMLIdP, userID string) config.SAMLSettings {
	p := config.SAMLDefaults()
	p.EntityID, p.ACSURL = "https://gateway.test/saml", "https://gateway.test/api/v1/admin/saml/callback"
	p.IDPEntityID, p.IDPSSOURL = "https://idp.test/realms/corp", "https://idp.test/realms/corp/protocol/saml"
	p.IDPSigningCertificatesPEM = []string{idp.PEM}
	p.SubjectUsers = map[string]string{"persistent-subject": userID}
	p.SessionEpoch = "saml-author-test-v1"
	return p
}

// SAMLResponseOptions describes the response the fake identity provider
// builds. The mutation runs before signing, so a refusal exercises policy,
// not tampering.
type SAMLResponseOptions struct {
	RequestID, NameID string
	Now               time.Time
	Mutate            func(root *etree.Element)
	SignRoot          bool
	SignAssertion     bool
	OmitKeyInfo       bool     // as IdPs that publish their certificate only in metadata
	AssertionSigner   *SAMLIdP // a different pinned key for the Assertion, as during rotation
}

// Response builds the encoded SAML response o describes.
func (idp SAMLIdP) Response(t testing.TB, p config.SAMLSettings, o SAMLResponseOptions) string {
	t.Helper()
	stamp := func(v time.Time) string { return v.UTC().Format(time.RFC3339) }
	now := o.Now
	x := `<samlp:Response xmlns:samlp="` + SAMLProtocolNS + `" xmlns:saml="` + SAMLAssertionNS + `" ID="_resp_` + corekit.RandomHex(8) + `" Version="2.0" IssueInstant="` + stamp(now) + `" Destination="` + p.ACSURL + `" InResponseTo="` + o.RequestID + `"><saml:Issuer>` + p.IDPEntityID + `</saml:Issuer><samlp:Status><samlp:StatusCode Value="urn:oasis:names:tc:SAML:2.0:status:Success"/></samlp:Status>` +
		`<saml:Assertion xmlns:saml="` + SAMLAssertionNS + `" ID="_assert_` + corekit.RandomHex(8) + `" Version="2.0" IssueInstant="` + stamp(now) + `"><saml:Issuer>` + p.IDPEntityID + `</saml:Issuer><saml:Subject><saml:NameID Format="` + SAMLPersistentNameID + `">` + o.NameID + `</saml:NameID><saml:SubjectConfirmation Method="urn:oasis:names:tc:SAML:2.0:cm:bearer"><saml:SubjectConfirmationData Recipient="` + p.ACSURL + `" InResponseTo="` + o.RequestID + `" NotOnOrAfter="` + stamp(now.Add(3*time.Minute)) + `"/></saml:SubjectConfirmation></saml:Subject>` +
		`<saml:Conditions NotBefore="` + stamp(now.Add(-time.Minute)) + `" NotOnOrAfter="` + stamp(now.Add(3*time.Minute)) + `"><saml:AudienceRestriction><saml:Audience>` + p.EntityID + `</saml:Audience></saml:AudienceRestriction></saml:Conditions>` +
		`<saml:AuthnStatement AuthnInstant="` + stamp(now.Add(-time.Minute)) + `"><saml:AuthnContext><saml:AuthnContextClassRef>urn:oasis:names:tc:SAML:2.0:ac:classes:Password</saml:AuthnContextClassRef></saml:AuthnContext></saml:AuthnStatement></saml:Assertion></samlp:Response>`
	doc := etree.NewDocument()
	if err := doc.ReadFromString(x); err != nil {
		t.Fatal(err)
	}
	root := doc.Root()
	if o.Mutate != nil {
		o.Mutate(root)
	}
	sign := idp.Signer(t)
	if o.SignAssertion {
		assertion := root.FindElement("./Assertion")
		assertionSign := sign
		if o.AssertionSigner != nil {
			assertionSign = o.AssertionSigner.Signer(t)
		}
		signed, err := assertionSign.SignEnveloped(assertion)
		if err != nil {
			t.Fatal(err)
		}
		if o.OmitKeyInfo {
			DropSAMLKeyInfo(signed)
		}
		index := assertion.Index()
		root.RemoveChildAt(index)
		root.InsertChildAt(index, signed)
	}
	if o.SignRoot {
		signed, err := sign.SignEnveloped(root)
		if err != nil {
			t.Fatal(err)
		}
		if o.OmitKeyInfo {
			DropSAMLKeyInfo(signed)
		}
		doc.SetRoot(signed)
	}
	raw, err := doc.WriteToBytes()
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

// DropSAMLKeyInfo removes KeyInfo from the element's own signature, as
// identity providers that publish their certificate only in metadata send
// it. KeyInfo is outside SignedInfo, so the signature stays valid.
func DropSAMLKeyInfo(el *etree.Element) {
	for _, sig := range el.ChildElements() {
		if sig.Tag == "Signature" {
			for _, k := range sig.ChildElements() {
				if k.Tag == "KeyInfo" {
					sig.RemoveChild(k)
				}
			}
		}
	}
}

// SAMLFixture is a gateway that signs console users in through a fake SAML
// identity provider.
type SAMLFixture[S Server] struct {
	Server S
	DB     *store.Store
	IDP    SAMLIdP
	UserID string
}

// NewSAMLFixture is a gateway on PostgreSQL with SAML sign-in on, one
// console user bound to the identity provider's subject and any change the
// caller makes to the configuration before the gateway starts.
func NewSAMLFixture[S Server](t *testing.T, build func(*config.Config, *slog.Logger) S, mutate ...func(*config.Config)) SAMLFixture[S] {
	t.Helper()
	db, databaseURL := IsolatedPostgresStore(t)
	t.Setenv("SAML_TEST_DATABASE_URL", databaseURL)
	t.Setenv("SAML_TEST_SESSION_KEY", "32-byte-session-key-for-saml-test-secret")
	recovery := sha256.Sum256([]byte("saml-recovery-admin-token"))
	t.Setenv("SAML_TEST_ADMIN_HASH", fmt.Sprintf("%x", recovery))
	digest := sha256.Sum256([]byte("saml-local-user-secret"))
	user, err := db.CreateConsoleUser(context.Background(), "SAML user", "admin", nil, digest[:], "test", "create-saml-user")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	idp := NewSAMLIdP(t, now.Add(-time.Hour), now.Add(time.Hour))
	policy := SAMLPolicy(idp, user.ID)
	_, c := fixture(t, build, "http://127.0.0.1:9/v1")
	for _, flag := range []string{"ui", "console_users", "saml_login", "saml_management"} {
		c.Features[flag] = true
	}
	c.Storage.DatabaseURLEnv = "SAML_TEST_DATABASE_URL"
	c.Admin = config.Admin{TokenSHA256Env: "SAML_TEST_ADMIN_HASH", SessionKeyEnv: "SAML_TEST_SESSION_KEY", SAML: &policy}
	for _, m := range mutate {
		m(c)
	}
	if err := c.ValidateSAML(); err != nil {
		t.Fatal(err)
	}
	s := Build(t, build, c, slog.New(slog.NewTextHandler(SAMLLog{t}, nil)))
	s.SetStore(db, 0)
	return SAMLFixture[S]{Server: s, DB: db, IDP: idp, UserID: user.ID}
}

// Do sends one request to the gateway as a browser on its public origin.
func (f SAMLFixture[S]) Do(t *testing.T, method, target string, body io.Reader, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "https://gateway.test"+target, body)
	if body != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	f.Server.Handler().ServeHTTP(LogoutRecorder{ResponseRecorder: w}, r)
	return w
}

// Start returns the flow cookie, relay state and the AuthnRequest ID the
// gateway sent to the IdP.
func (f SAMLFixture[S]) Start(t *testing.T) (*http.Cookie, string, string) {
	t.Helper()
	w := f.Do(t, "GET", "/api/v1/admin/saml/start", nil)
	if w.Code != http.StatusFound {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	target, err := url.Parse(w.Header().Get("Location"))
	if err != nil || target.Host != "idp.test" {
		t.Fatalf("redirect target: %v %v", target, err)
	}
	deflated, err := base64.StdEncoding.DecodeString(target.Query().Get("SAMLRequest"))
	if err != nil {
		t.Fatal(err)
	}
	xml, err := io.ReadAll(flate.NewReader(bytes.NewReader(deflated)))
	if err != nil {
		t.Fatal(err)
	}
	doc := etree.NewDocument()
	if err := doc.ReadFromBytes(xml); err != nil {
		t.Fatal(err)
	}
	var flow *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == SAMLFlowCookie {
			flow = c
		}
	}
	if flow == nil || !flow.Secure || !flow.HttpOnly || flow.SameSite != http.SameSiteNoneMode {
		t.Fatalf("flow cookie %+v", flow)
	}
	return flow, target.Query().Get("RelayState"), doc.Root().SelectAttrValue("ID", "")
}

// Callback posts the identity provider's response to the gateway.
func (f SAMLFixture[S]) Callback(t *testing.T, flow *http.Cookie, relay, response string) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"SAMLResponse": {response}, "RelayState": {relay}}
	return f.Do(t, "POST", "/api/v1/admin/saml/callback", strings.NewReader(form.Encode()), flow)
}

// SignedFor is a valid signed response to requestID for nameID.
func (f SAMLFixture[S]) SignedFor(t *testing.T, requestID, nameID string) string {
	return f.IDP.Response(t, Running(f.Server).Admin.SAML.Effective(), SAMLResponseOptions{RequestID: requestID, NameID: nameID, Now: time.Now().UTC(), SignRoot: true, SignAssertion: true})
}

// SAMLSessionCookie is the console session a callback set; it fails the
// test when there is none or its attributes are unsafe.
func SAMLSessionCookie(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == eehooks.AdminCookie && c.Value != "" {
			if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode {
				t.Fatalf("session cookie attributes %+v", c)
			}
			return c
		}
	}
	t.Fatalf("no session cookie: %d %s", w.Code, w.Body.String())
	return nil
}

// SAMLLog surfaces gateway diagnostics in the failing test's own output.
type SAMLLog struct{ T *testing.T }

func (l SAMLLog) Write(p []byte) (int, error) {
	l.T.Helper()
	l.T.Log(strings.TrimSpace(string(p)))
	return len(p), nil
}

// WithAttributes signs a response whose assertion carries attributes.
func (f SAMLFixture[S]) WithAttributes(t *testing.T, requestID, nameID string, attributes map[string][]string) string {
	t.Helper()
	return f.IDP.Response(t, Running(f.Server).Admin.SAML.Effective(), SAMLResponseOptions{RequestID: requestID, NameID: nameID, Now: time.Now().UTC(), SignRoot: true, SignAssertion: true, Mutate: func(root *etree.Element) {
		statement := root.FindElement("./Assertion").CreateElement("saml:AttributeStatement")
		for name, values := range attributes {
			attribute := statement.CreateElement("saml:Attribute")
			attribute.CreateAttr("Name", name)
			for _, value := range values {
				attribute.CreateElement("saml:AttributeValue").SetText(value)
			}
		}
	}})
}

// MutateEncoded changes the raw bytes of an encoded response, after it was
// signed.
func MutateEncoded(t *testing.T, encoded string, mutate func([]byte) []byte) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(mutate(raw))
}

// SessionCSRF reads the CSRF token of the session behind cookie.
func SessionCSRF(t *testing.T, s Server, cookie *http.Cookie) string {
	r := httptest.NewRequest("GET", "https://gateway.test/api/v1/admin/session", nil)
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	var info struct {
		CSRF string `json:"csrf_token"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &info)
	return info.CSRF
}

// SAMLSettingsRequest sends one request to the SAML settings route.
func SAMLSettingsRequest(t *testing.T, s Server, method string, cookie *http.Cookie, csrf, body string) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, "https://gateway.test/api/v1/admin/saml/settings", rd)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if csrf != "" {
		r.Header.Set("X-CSRF-Token", csrf)
	}
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// SAMLSettingsVersion reads the stored SAML settings and their version.
func SAMLSettingsVersion(t *testing.T, s Server, cookie *http.Cookie) (int64, config.SAMLSettings) {
	w := SAMLSettingsRequest(t, s, "GET", cookie, "", "")
	var v struct {
		Version int64                `json:"version"`
		SAML    *config.SAMLSettings `json:"saml"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil || v.SAML == nil {
		t.Fatalf("settings get: %d %s", w.Code, w.Body.String())
	}
	return v.Version, *v.SAML
}

// Login signs the bound user in and returns the session cookie.
func (f SAMLFixture[S]) Login(t *testing.T) *http.Cookie {
	t.Helper()
	flow, relay, id := f.Start(t)
	return SAMLSessionCookie(t, f.Callback(t, flow, relay, f.SignedFor(t, id, "persistent-subject")))
}

// SAMLPG is SAMLDatabase under the name the adversarial tests use.
func SAMLPG(t *testing.T) *ConnCloser {
	t.Helper()
	return SAMLDatabase(t)
}

// ConnCloser is a database connection a test closes itself.
type ConnCloser struct{ Conn *pgx.Conn }

func (p *ConnCloser) Close() { p.Conn.Close(context.Background()) }

// SAMLDatabase connects to the database of the SAML fixture.
func SAMLDatabase(t *testing.T) *ConnCloser {
	t.Helper()
	// The fixture points SAML_TEST_DATABASE_URL at its isolated schema.
	c, err := pgx.Connect(context.Background(), os.Getenv("SAML_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	return &ConnCloser{c}
}

// SAMLSPKey is a service provider key pair the fake IdP encrypts to.
type SAMLSPKey struct {
	Pair            config.SAMLKeyPair
	KeyPEM, CertPEM string
}

// NewSAMLSPKey makes a service provider key pair.
func NewSAMLSPKey(t testing.TB) SAMLSPKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{SerialNumber: big.NewInt(now.UnixNano()), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour), KeyUsage: x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return SAMLSPKey{Pair: config.SAMLKeyPair{Key: key, Certificate: cert}, KeyPEM: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})), CertPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))}
}

// The Single Logout endpoints of SAMLLogoutFixture.
const SAMLSLOURL = "https://gateway.test/api/v1/admin/saml/slo"

const SAMLIDPSLOURL = "https://idp.test/realms/corp/protocol/saml/logout"

// SAMLLogoutFixture is SAMLFixture with Single Logout configured and the
// service provider's current and previous key pairs.
type SAMLLogoutFixture[S Server] struct {
	SAMLFixture[S]
	SP, Previous SAMLSPKey
	Flow         *http.Cookie
}

// NewSAMLLogoutFixture is NewSAMLFixture with Single Logout and the given
// flags on.
func NewSAMLLogoutFixture[S Server](t *testing.T, build func(*config.Config, *slog.Logger) S, flags ...string) *SAMLLogoutFixture[S] {
	t.Helper()
	sp, previous := NewSAMLSPKey(t), NewSAMLSPKey(t)
	t.Setenv("SAML_TEST_SP_KEY", sp.KeyPEM)
	t.Setenv("SAML_TEST_SP_CERT", sp.CertPEM)
	t.Setenv("SAML_TEST_SP_PREVIOUS_KEY", previous.KeyPEM)
	t.Setenv("SAML_TEST_SP_PREVIOUS_CERT", previous.CertPEM)
	f := NewSAMLFixture(t, build, func(c *config.Config) {
		for _, flag := range flags {
			c.Features[flag] = true
		}
		c.Admin.SAML.IDPSLOURL, c.Admin.SAML.SLOURL = SAMLIDPSLOURL, SAMLSLOURL
		c.Admin.SAMLServiceProvider = &config.SAMLServiceProviderKeys{KeyEnv: "SAML_TEST_SP_KEY", CertificateEnv: "SAML_TEST_SP_CERT", PreviousKeyEnv: "SAML_TEST_SP_PREVIOUS_KEY", PreviousCertificateEnv: "SAML_TEST_SP_PREVIOUS_CERT"}
		if err := c.ValidateSAML(); err != nil {
			t.Fatal(err)
		}
	})
	return &SAMLLogoutFixture[S]{SAMLFixture: f, SP: sp, Previous: previous}
}
