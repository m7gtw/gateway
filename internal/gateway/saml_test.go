package gateway

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestSAMLSettingsBoundsAndExactJSON(t *testing.T) {
	now := time.Now()
	idp := gatewaytest.NewSAMLIdP(t, now.Add(-time.Hour), now.Add(time.Hour))
	user := "usr_" + strings.Repeat("a", 32)
	if err := gatewaytest.SAMLPolicy(idp, user).Validate(); err != nil {
		t.Fatal(err)
	}
	weak, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(7), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour)}
	weakDER, _ := x509.CreateCertificate(rand.Reader, template, template, &weak.PublicKey, weak)
	weakPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: weakDER}))
	for name, mutate := range map[string]func(*config.SAMLSettings){
		"http ACS":              func(p *config.SAMLSettings) { p.ACSURL = "http://gateway.test/api/v1/admin/saml/callback" },
		"other ACS path":        func(p *config.SAMLSettings) { p.ACSURL = "https://gateway.test/callback" },
		"ACS query":             func(p *config.SAMLSettings) { p.ACSURL += "?next=/" },
		"http IdP SSO":          func(p *config.SAMLSettings) { p.IDPSSOURL = "http://idp.test/sso" },
		"missing epoch":         func(p *config.SAMLSettings) { p.SessionEpoch = "" },
		"weak certificate":      func(p *config.SAMLSettings) { p.IDPSigningCertificatesPEM = []string{weakPEM} },
		"duplicate certificate": func(p *config.SAMLSettings) { p.IDPSigningCertificatesPEM = []string{idp.PEM, idp.PEM} },
		"trailing PEM data":     func(p *config.SAMLSettings) { p.IDPSigningCertificatesPEM = []string{idp.PEM + "junk"} },
		"non-canonical user":    func(p *config.SAMLSettings) { p.SubjectUsers = map[string]string{"s": "admin"} },
		"padded subject":        func(p *config.SAMLSettings) { p.SubjectUsers = map[string]string{" s": user} },
		"long TTL":              func(p *config.SAMLSettings) { p.RequestTTL = "11m" },
		"large skew":            func(p *config.SAMLSettings) { p.ClockSkew = "3m" },
		"tiny body cap":         func(p *config.SAMLSettings) { p.MaxResponseBytes = 1024 },
		"callback cap":          func(p *config.SAMLSettings) { p.MaxConcurrentCallbacks = 65 },
	} {
		t.Run(name, func(t *testing.T) {
			p := gatewaytest.SAMLPolicy(idp, user)
			mutate(&p)
			if p.Validate() == nil {
				t.Fatal("out-of-profile SAML settings accepted")
			}
		})
	}
	// An empty binding map is a deployment rule, not a field bound: it is
	// refused unless JIT provisioning creates the bindings.
	empty := gatewaytest.SAMLPolicy(idp, user)
	empty.SubjectUsers = map[string]string{}
	if err := empty.Validate(); err != nil {
		t.Fatal("empty map refused as a field", err)
	}
	c := &config.Config{Features: map[string]bool{}, Admin: config.Admin{SAML: &empty}}
	if err := c.ValidateSAML(); err == nil || !strings.Contains(err.Error(), "federated_jit") {
		t.Fatal("empty SAML map accepted without JIT", err)
	}
	c.Features["federated_jit"] = true
	if err := c.ValidateSAML(); err != nil {
		t.Fatal("empty SAML map refused with JIT", err)
	}
	raw, _ := json.Marshal(gatewaytest.SAMLPolicy(idp, user))
	var ok config.SAMLSettings
	if err := json.Unmarshal(raw, &ok); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		strings.Replace(string(raw), `"label"`, `"role_attribute":"admin","label"`, 1),
		strings.Replace(string(raw), `"label":"Corporate SAML"`, `"label":null`, 1),
	} {
		var out config.SAMLSettings
		if json.Unmarshal([]byte(body), &out) == nil {
			t.Fatal("unknown or null SAML field accepted")
		}
	}
}

func TestSAMLLoginBindsExistingUserAndRevokesWithPostgres(t *testing.T) {
	f := newSAMLFixture(t)
	flow, relay, requestID := f.Start(t)
	response := f.SignedFor(t, requestID, "persistent-subject")
	w := f.Callback(t, flow, relay, response)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/ui" {
		t.Fatalf("callback: %d %s", w.Code, w.Body.String())
	}
	session := gatewaytest.SAMLSessionCookie(t, w)
	got := f.Do(t, "GET", "/api/v1/admin/session", nil, session)
	var body struct {
		UserID string `json:"user_id"`
		Role   string `json:"role"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &body) != nil || body.UserID != f.UserID || body.Role != "admin" {
		t.Fatalf("session: %d %s", got.Code, got.Body.String())
	}
	// The same response and the same flow are one-shot.
	if again := f.Callback(t, flow, relay, response); again.Code != http.StatusUnauthorized {
		t.Fatalf("replay: %d %s", again.Code, again.Body.String())
	}
	// A response can never complete a different browser flow.
	flow2, relay2, _ := f.Start(t)
	if other := f.Callback(t, flow2, relay2, response); other.Code != http.StatusUnauthorized {
		t.Fatalf("cross-flow response: %d", other.Code)
	}
	if missing := f.Callback(t, &http.Cookie{Name: "other", Value: "x"}, relay2, response); missing.Code != http.StatusUnauthorized {
		t.Fatalf("no flow cookie: %d", missing.Code)
	}
	// Unmapped subjects never reach a local user.
	flow3, relay3, request3 := f.Start(t)
	if unmapped := f.Callback(t, flow3, relay3, f.SignedFor(t, request3, "someone-else")); unmapped.Code != http.StatusForbidden {
		t.Fatalf("unmapped: %d", unmapped.Code)
	}
	// Disabling the local user ends the federated session.
	if err := f.DB.DisableConsoleUser(context.Background(), f.UserID, "test", "disable-saml-user"); err != nil {
		t.Fatal(err)
	}
	if after := f.Do(t, "GET", "/api/v1/admin/session", nil, session); after.Code != http.StatusUnauthorized {
		t.Fatalf("disabled user kept session: %d", after.Code)
	}
}

func TestSAMLSettingsAndFlagChangesRevokeSessionsWithPostgres(t *testing.T) {
	f := newSAMLFixture(t)
	login := func() *http.Cookie {
		flow, relay, requestID := f.Start(t)
		return gatewaytest.SAMLSessionCookie(t, f.Callback(t, flow, relay, f.SignedFor(t, requestID, "persistent-subject")))
	}
	session := login()
	view := f.Do(t, "GET", "/api/v1/admin/saml/settings", nil, session)
	var settings struct {
		Version int64                `json:"version"`
		Source  string               `json:"source"`
		SAML    *config.SAMLSettings `json:"saml"`
	}
	if view.Code != 200 || json.Unmarshal(view.Body.Bytes(), &settings) != nil || settings.Source != "yaml" || settings.SAML == nil {
		t.Fatalf("settings view: %d %s", view.Code, view.Body.String())
	}
	if strings.Contains(view.Body.String(), "PRIVATE") {
		t.Fatal("settings leaked key material")
	}
	sessionInfo := f.Do(t, "GET", "/api/v1/admin/session", nil, session)
	var info struct {
		CSRF string `json:"csrf_token"`
	}
	json.Unmarshal(sessionInfo.Body.Bytes(), &info)
	put := func(body string, cookie *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest("PUT", "https://gateway.test/api/v1/admin/saml/settings", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", info.CSRF)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		f.Server.Handler().ServeHTTP(w, r)
		return w
	}
	next := settings.SAML.Effective()
	next.SessionEpoch = "saml-author-test-v2"
	payload := func(version int64, p config.SAMLSettings, extra string) string {
		raw, _ := json.Marshal(p)
		return fmt.Sprintf(`{"version":%d,"saml":%s%s}`, version, raw, extra)
	}
	if w := put(payload(settings.Version+5, next, ""), session); w.Code != http.StatusConflict {
		t.Fatalf("stale version: %d %s", w.Code, w.Body.String())
	}
	if w := put(payload(settings.Version, next, `,"enabled":true`), session); w.Code != http.StatusBadRequest {
		t.Fatalf("extra field: %d", w.Code)
	}
	unknown := next
	unknown.SubjectUsers = map[string]string{"persistent-subject": "usr_" + strings.Repeat("c", 32)}
	if w := put(payload(settings.Version, unknown, ""), session); w.Code != http.StatusBadRequest {
		t.Fatalf("binding to missing user: %d %s", w.Code, w.Body.String())
	}
	if w := put(payload(settings.Version, next, ""), session); w.Code != http.StatusNoContent {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	if w := f.Do(t, "GET", "/api/v1/admin/session", nil, session); w.Code != http.StatusUnauthorized {
		t.Fatalf("settings change kept old SAML session: %d", w.Code)
	}
	// A second replica sharing the database also rejects the old session and
	// accepts a new one, without a manual refresh.
	replica := New(f.Server.base, slog.New(slog.NewTextHandler(io.Discard, nil)))
	replica.SetStore(f.DB, 0)
	session = login()
	r := httptest.NewRequest("GET", "https://gateway.test/api/v1/admin/session", nil)
	r.AddCookie(session)
	w := httptest.NewRecorder()
	replica.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("replica refused current SAML session: %d %s", w.Code, w.Body.String())
	}
	off := false
	snapshot, err := f.DB.ControlSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.DB.SetFeatureOverride(context.Background(), "saml_login", &off, snapshot.Version, "disable-saml"); err != nil {
		t.Fatal(err)
	}
	for _, server := range []*Server{f.Server, replica} {
		r := httptest.NewRequest("GET", "https://gateway.test/api/v1/admin/session", nil)
		r.AddCookie(session)
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("disabled flag kept SAML session: %d", w.Code)
		}
	}
	if w := f.Do(t, "GET", "/api/v1/admin/saml/start", nil); w.Code != http.StatusNotFound {
		t.Fatalf("start with flag off: %d", w.Code)
	}
}

func TestSAMLAnonymousStartsWriteNoSharedStateWithPostgres(t *testing.T) {
	f := newSAMLFixture(t)
	for i := 0; i < 300; i++ {
		if w := f.Do(t, "GET", "/api/v1/admin/saml/start", nil); w.Code != http.StatusFound {
			t.Fatalf("start %d: %d %s", i, w.Code, w.Body.String())
		}
	}
	// Abandoned starts leave nothing in PostgreSQL, so they cannot crowd out
	// a real user's login.
	var rows int
	conn, err := pgx.Connect(context.Background(), os.Getenv("SAML_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_saml_replays`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("anonymous starts persisted state: %d %v", rows, err)
	}
	flow, relay, requestID := f.Start(t)
	if w := f.Callback(t, flow, relay, f.SignedFor(t, requestID, "persistent-subject")); w.Code != http.StatusSeeOther {
		t.Fatalf("login after many starts: %d", w.Code)
	}
	// A sealed cookie cannot be altered or reused for another RelayState.
	tampered := *flow
	tampered.Value = flow.Value[:len(flow.Value)-2] + "AA"
	flow2, relay2, request2 := f.Start(t)
	if w := f.Callback(t, &tampered, relay2, f.SignedFor(t, request2, "persistent-subject")); w.Code != http.StatusUnauthorized {
		t.Fatalf("tampered flow cookie: %d", w.Code)
	}
	if w := f.Callback(t, flow2, relay, f.SignedFor(t, request2, "persistent-subject")); w.Code != http.StatusUnauthorized {
		t.Fatalf("flow with another RelayState: %d", w.Code)
	}
}
