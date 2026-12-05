package gateway

import (
	"bytes"
	"compress/flate"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/beevik/etree"
	"github.com/m7gtw/gateway/internal/corekit"
)

// loginWithIndex signs in with an IdP session index and returns every cookie
// the callback set.
func (f *samlLogoutFixture) loginWithIndex(t *testing.T) []*http.Cookie {
	t.Helper()
	flow, relay, id := f.Start(t)
	p := f.Server.config.Load().Admin.SAML.Effective()
	response := f.IDP.Response(t, p, gatewaytest.SAMLResponseOptions{RequestID: id, NameID: "persistent-subject", Now: time.Now().UTC(), SignRoot: true, SignAssertion: true, Mutate: func(root *etree.Element) {
		root.FindElement(".//AuthnStatement").CreateAttr("SessionIndex", "idp-session-7")
	}})
	w := f.Callback(t, flow, relay, response)
	gatewaytest.SAMLSessionCookie(t, w)
	out := []*http.Cookie{}
	for _, c := range w.Result().Cookies() {
		if c.Value != "" {
			out = append(out, c)
		}
	}
	return out
}

func samlTestCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name && c.Value != "" {
			return c
		}
	}
	return nil
}

func (f *samlLogoutFixture) logout(t *testing.T, cookies []*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	session := samlTestCookie(cookies, adminCookie)
	csrf := gatewaytest.SessionCSRF(t, f.Server, session)
	r := httptest.NewRequest("POST", "https://gateway.test/api/v1/admin/logout", nil)
	r.Header.Set("X-CSRF-Token", csrf)
	r.Header.Set("Origin", "https://gateway.test")
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	f.Server.Handler().ServeHTTP(w, r)
	return w
}

// logoutRequest checks the redirect the console follows: a deflated
// LogoutRequest whose query signature verifies with the published SP key.
func (f *samlLogoutFixture) logoutRequest(t *testing.T, target string) (*etree.Element, string) {
	t.Helper()
	u, err := url.Parse(target)
	if err != nil || u.Scheme+"://"+u.Host+u.Path != gatewaytest.SAMLIDPSLOURL {
		t.Fatalf("logout target %q", target)
	}
	parts := strings.Split(u.RawQuery, "&")
	if len(parts) != 4 || !strings.HasPrefix(parts[0], "SAMLRequest=") || !strings.HasPrefix(parts[1], "RelayState=") || !strings.HasPrefix(parts[2], "SigAlg=") || !strings.HasPrefix(parts[3], "Signature=") {
		t.Fatalf("query shape %q", u.RawQuery)
	}
	signature, _ := base64.StdEncoding.DecodeString(u.Query().Get("Signature"))
	digest := sha256.Sum256([]byte(strings.Join(parts[:3], "&")))
	if u.Query().Get("SigAlg") != gatewaytest.SAMLRSA256 || rsa.VerifyPKCS1v15(&f.SP.Pair.Key.PublicKey, crypto.SHA256, digest[:], signature) != nil {
		t.Fatal("LogoutRequest signature does not verify with the current SP key")
	}
	deflated, _ := base64.StdEncoding.DecodeString(u.Query().Get("SAMLRequest"))
	raw, err := io.ReadAll(flate.NewReader(bytes.NewReader(deflated)))
	if err != nil {
		t.Fatal(err)
	}
	doc := etree.NewDocument()
	if err := doc.ReadFromBytes(raw); err != nil {
		t.Fatal(err)
	}
	return doc.Root(), u.Query().Get("RelayState")
}

type samlLogoutResponseOptions struct {
	inResponseTo, destination, status, issuer string
	post, unsigned                            bool
	signer                                    *gatewaytest.SAMLIdP
}

// logoutResponse is the fake IdP's answer, on the Redirect or POST binding.
func (f *samlLogoutFixture) logoutResponse(t *testing.T, relay string, o samlLogoutResponseOptions) *httptest.ResponseRecorder {
	t.Helper()
	p := f.Server.config.Load().Admin.SAML.Effective()
	if o.destination == "" {
		o.destination = p.SLOURL
	}
	if o.status == "" {
		o.status = samlStatusSuccess
	}
	if o.issuer == "" {
		o.issuer = p.IDPEntityID
	}
	signer := f.IDP
	if o.signer != nil {
		signer = *o.signer
	}
	x := `<samlp:LogoutResponse xmlns:samlp="` + gatewaytest.SAMLProtocolNS + `" xmlns:saml="` + gatewaytest.SAMLAssertionNS + `" ID="_lr_` + corekit.RandomHex(8) + `" Version="2.0" IssueInstant="` + time.Now().UTC().Format(time.RFC3339) + `" Destination="` + o.destination + `" InResponseTo="` + o.inResponseTo + `"><saml:Issuer>` + o.issuer + `</saml:Issuer><samlp:Status><samlp:StatusCode Value="` + o.status + `"/></samlp:Status></samlp:LogoutResponse>`
	r := (*http.Request)(nil)
	if o.post {
		doc := etree.NewDocument()
		if err := doc.ReadFromString(x); err != nil {
			t.Fatal(err)
		}
		if !o.unsigned {
			signed, err := signer.Signer(t).SignEnveloped(doc.Root())
			if err != nil {
				t.Fatal(err)
			}
			doc.SetRoot(signed)
		}
		raw, _ := doc.WriteToBytes()
		form := url.Values{"SAMLResponse": {base64.StdEncoding.EncodeToString(raw)}, "RelayState": {relay}}
		r = httptest.NewRequest("POST", gatewaytest.SAMLSLOURL, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		var deflated bytes.Buffer
		writer, _ := flate.NewWriter(&deflated, flate.DefaultCompression)
		_, _ = writer.Write([]byte(x))
		_ = writer.Close()
		signed := "SAMLResponse=" + url.QueryEscape(base64.StdEncoding.EncodeToString(deflated.Bytes())) + "&RelayState=" + url.QueryEscape(relay) + "&SigAlg=" + url.QueryEscape(gatewaytest.SAMLRSA256)
		digest := sha256.Sum256([]byte(signed))
		signature, _ := rsa.SignPKCS1v15(rand.Reader, signer.Key, crypto.SHA256, digest[:])
		if o.unsigned {
			signature[3] ^= 0xff
		}
		r = httptest.NewRequest("GET", gatewaytest.SAMLSLOURL+"?"+signed+"&Signature="+url.QueryEscape(base64.StdEncoding.EncodeToString(signature)), nil)
	}
	return f.serveWithFlow(t, r)
}

func (f *samlLogoutFixture) serveWithFlow(t *testing.T, r *http.Request) *httptest.ResponseRecorder {
	if f.Flow != nil {
		r.AddCookie(f.Flow)
	}
	w := httptest.NewRecorder()
	f.Server.Handler().ServeHTTP(w, r)
	return w
}

func (f *samlLogoutFixture) startLogout(t *testing.T) (string, string) {
	t.Helper()
	cookies := f.loginWithIndex(t)
	if samlTestCookie(cookies, samlLogoutInfoCookie) == nil {
		t.Fatal("no Single Logout info cookie at sign-in")
	}
	w := f.logout(t, cookies)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "end_session_url") {
		t.Fatalf("logout: %d %s", w.Code, w.Body.String())
	}
	cleared := false
	for _, c := range w.Result().Cookies() {
		if c.Name == adminCookie && c.MaxAge < 0 {
			cleared = true
		}
		if c.Name == samlLogoutFlowCookie && c.Value != "" {
			if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteNoneMode {
				t.Fatalf("flow cookie %+v", c)
			}
			f.Flow = c
		}
	}
	if !cleared || f.Flow == nil {
		t.Fatal("local session not cleared before the IdP redirect, or no flow cookie")
	}
	var body struct {
		URL string `json:"end_session_url"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	request, relay := f.logoutRequest(t, body.URL)
	if request.Tag != "LogoutRequest" || request.SelectAttrValue("Destination", "") != gatewaytest.SAMLIDPSLOURL || request.FindElement("./Issuer").Text() != f.Server.config.Load().Admin.SAML.EntityID || request.FindElement("./NameID").Text() != "persistent-subject" || request.FindElement("./SessionIndex").Text() != "idp-session-7" {
		t.Fatalf("LogoutRequest content")
	}
	return request.SelectAttrValue("ID", ""), relay
}

func TestSAMLSingleLogoutRedirectAndPostWithPostgres(t *testing.T) {
	f := newSAMLLogoutFixture(t, "saml_single_logout")
	id, relay := f.startLogout(t)
	if w := f.logoutResponse(t, relay, samlLogoutResponseOptions{inResponseTo: id}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/ui" {
		t.Fatalf("redirect binding: %d %s", w.Code, w.Body.String())
	}
	// The same response, or any other, cannot complete the spent request.
	if w := f.logoutResponse(t, relay, samlLogoutResponseOptions{inResponseTo: id}); w.Code != http.StatusUnauthorized {
		t.Fatalf("replay: %d", w.Code)
	}
	id, relay = f.startLogout(t)
	if w := f.logoutResponse(t, relay, samlLogoutResponseOptions{inResponseTo: id, post: true}); w.Code != http.StatusSeeOther {
		t.Fatalf("post binding: %d %s", w.Code, w.Body.String())
	}
	// An IdP that refuses still lands on the console: the local session is
	// already gone.
	id, relay = f.startLogout(t)
	if w := f.logoutResponse(t, relay, samlLogoutResponseOptions{inResponseTo: id, status: "urn:oasis:names:tc:SAML:2.0:status:Responder"}); w.Code != http.StatusSeeOther {
		t.Fatalf("IdP failure status: %d", w.Code)
	}
}

func TestSAMLSingleLogoutRefusesForgedResponsesWithPostgres(t *testing.T) {
	f := newSAMLLogoutFixture(t, "saml_single_logout")
	id, relay := f.startLogout(t)
	stranger := gatewaytest.NewSAMLIdP(t, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	cases := map[string]samlLogoutResponseOptions{
		"other request":          {inResponseTo: "_other_request"},
		"other destination":      {inResponseTo: id, destination: "https://elsewhere.test/api/v1/admin/saml/slo"},
		"other issuer":           {inResponseTo: id, issuer: "https://idp.test/realms/other"},
		"bad query signature":    {inResponseTo: id, unsigned: true},
		"unpinned query signer":  {inResponseTo: id, signer: &stranger},
		"unsigned post":          {inResponseTo: id, post: true, unsigned: true},
		"unpinned post signer":   {inResponseTo: id, post: true, signer: &stranger},
		"post other destination": {inResponseTo: id, post: true, destination: "https://elsewhere.test/api/v1/admin/saml/slo"},
	}
	for name, o := range cases {
		if w := f.logoutResponse(t, relay, o); w.Code != http.StatusUnauthorized {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if w := f.logoutResponse(t, "other-relay", samlLogoutResponseOptions{inResponseTo: id}); w.Code != http.StatusUnauthorized {
		t.Fatalf("other relay: %d", w.Code)
	}
	// Without the browser's flow cookie a valid response is refused: a
	// response cannot be completed in another browser.
	f.Flow = nil
	if w := f.logoutResponse(t, relay, samlLogoutResponseOptions{inResponseTo: id}); w.Code != http.StatusUnauthorized {
		t.Fatalf("no flow cookie: %d", w.Code)
	}
	// IdP-initiated logout is not adopted.
	r := httptest.NewRequest("GET", gatewaytest.SAMLSLOURL+"?SAMLRequest=abc&SigAlg=x&Signature=y", nil)
	if w := f.serveWithFlow(t, r); w.Code != http.StatusBadRequest {
		t.Fatalf("IdP-initiated: %d", w.Code)
	}
}

func TestSAMLSingleLogoutStaysLocalWhenOffWithPostgres(t *testing.T) {
	f := newSAMLLogoutFixture(t)
	cookies := f.loginWithIndex(t)
	if samlTestCookie(cookies, samlLogoutInfoCookie) != nil {
		t.Fatal("info cookie set with Single Logout off")
	}
	if w := f.logout(t, cookies); w.Code != http.StatusNoContent {
		t.Fatalf("local logout: %d %s", w.Code, w.Body.String())
	}
	r := httptest.NewRequest("GET", gatewaytest.SAMLSLOURL+"?SAMLResponse=a&RelayState=b&SigAlg=c&Signature=d", nil)
	if w := f.serveWithFlow(t, r); w.Code != http.StatusNotFound {
		t.Fatalf("endpoint with flag off: %d", w.Code)
	}
	// With the flag on, a session without its info cookie signs out locally.
	g := newSAMLLogoutFixture(t, "saml_single_logout")
	cookies = g.loginWithIndex(t)
	session := []*http.Cookie{samlTestCookie(cookies, adminCookie)}
	if w := g.logout(t, session); w.Code != http.StatusNoContent {
		t.Fatalf("no info cookie: %d", w.Code)
	}
	// An info cookie from another session never selects a logout target.
	other := g.loginWithIndex(t)
	mixed := []*http.Cookie{samlTestCookie(cookies, adminCookie), samlTestCookie(other, samlLogoutInfoCookie)}
	if w := g.logout(t, mixed); w.Code != http.StatusNoContent {
		t.Fatalf("foreign info cookie: %d %s", w.Code, w.Body.String())
	}
}

func TestSAMLServiceProviderKeyValidation(t *testing.T) {
	sp, other := gatewaytest.NewSAMLSPKey(t), gatewaytest.NewSAMLSPKey(t)
	t.Setenv("SAML_KV_KEY", sp.KeyPEM)
	t.Setenv("SAML_KV_CERT", sp.CertPEM)
	t.Setenv("SAML_KV_OTHER_CERT", other.CertPEM)
	t.Setenv("SAML_KV_OTHER_KEY", other.KeyPEM)
	now := time.Now()
	if pairs, err := (config.SAMLServiceProviderKeys{KeyEnv: "SAML_KV_KEY", CertificateEnv: "SAML_KV_CERT", PreviousKeyEnv: "SAML_KV_OTHER_KEY", PreviousCertificateEnv: "SAML_KV_OTHER_CERT"}).Pairs(now); err != nil || len(pairs) != 2 {
		t.Fatalf("valid pairs: %v", err)
	}
	for name, k := range map[string]config.SAMLServiceProviderKeys{
		"mismatched certificate": {KeyEnv: "SAML_KV_KEY", CertificateEnv: "SAML_KV_OTHER_CERT"},
		"missing key":            {KeyEnv: "SAML_KV_MISSING", CertificateEnv: "SAML_KV_CERT"},
		"half previous":          {KeyEnv: "SAML_KV_KEY", CertificateEnv: "SAML_KV_CERT", PreviousKeyEnv: "SAML_KV_OTHER_KEY"},
		"same previous":          {KeyEnv: "SAML_KV_KEY", CertificateEnv: "SAML_KV_CERT", PreviousKeyEnv: "SAML_KV_KEY", PreviousCertificateEnv: "SAML_KV_CERT"},
		"invalid name":           {KeyEnv: "not a name", CertificateEnv: "SAML_KV_CERT"},
	} {
		if _, err := k.Pairs(now); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	// An expired previous pair is dropped; the current one keeps working.
	expired := gatewaytest.NewSAMLIdP(t, now.Add(-48*time.Hour), now.Add(-time.Hour))
	t.Setenv("SAML_KV_EXPIRED_KEY", string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(expired.Key)})))
	t.Setenv("SAML_KV_EXPIRED_CERT", expired.PEM)
	if pairs, err := (config.SAMLServiceProviderKeys{KeyEnv: "SAML_KV_KEY", CertificateEnv: "SAML_KV_CERT", PreviousKeyEnv: "SAML_KV_EXPIRED_KEY", PreviousCertificateEnv: "SAML_KV_EXPIRED_CERT"}).Pairs(now); err != nil || len(pairs) != 1 {
		t.Fatalf("expired previous pair: %v %d", err, len(pairs))
	}
	if _, err := (config.SAMLServiceProviderKeys{KeyEnv: "SAML_KV_EXPIRED_KEY", CertificateEnv: "SAML_KV_EXPIRED_CERT"}).Pairs(now); err == nil {
		t.Fatal("expired current pair accepted")
	}
	p := gatewaytest.SAMLPolicy(gatewaytest.NewSAMLIdP(t, now.Add(-time.Hour), now.Add(time.Hour)), "usr_0123456789abcdef0123456789abcdef")
	p.IDPSLOURL = gatewaytest.SAMLIDPSLOURL
	if p.Validate() == nil {
		t.Fatal("idp_slo_url without slo_url accepted")
	}
	p.SLOURL = "https://other.test/api/v1/admin/saml/slo"
	if p.Validate() == nil {
		t.Fatal("slo_url on another origin accepted")
	}
	p.SLOURL = "https://gateway.test/api/v1/admin/saml/logout"
	if p.Validate() == nil {
		t.Fatal("slo_url on another path accepted")
	}
	p.SLOURL = gatewaytest.SAMLSLOURL
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	c := fixture(t, "http://127.0.0.1:9/v1").config.Load()
	for _, flag := range []string{"ui", "console_users", "saml_login", "saml_single_logout"} {
		c.Features[flag] = true
	}
	c.Admin.SessionKeyEnv = "SAML_KV_KEY"
	c.Admin.SAML = &p
	if c.ValidateSAML() == nil {
		t.Fatal("saml_single_logout without service provider keys accepted")
	}
}
