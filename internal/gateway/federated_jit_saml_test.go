package gateway

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// The longest admitted SAML issuer must survive JIT persistence. HTTP audit
// and telemetry IDs must remain the callback's IDs, not the AuthnRequest ID.
func TestSAMLJITLongIssuerAndRequestCorrelation(t *testing.T) {
	f := newSAMLFixture(t)
	c := f.Server.config.Load()
	for _, flag := range []string{"federated_jit", "granular_rbac", "team_scoped_console", "team_management", "identity_management", "usage_analytics", "request_logs"} {
		c.Features[flag] = true
	}
	c.Admin.JIT = &config.JITProvisioning{AllowedGroups: []string{"gateway-users"}}
	c.Admin.SAML.IDPEntityID = "urn:idp:" + strings.Repeat("x", 2048-len("urn:idp:"))
	if err := c.ValidateSAML(); err != nil {
		t.Fatal("admitted issuer rejected", err)
	}
	if err := f.Server.RefreshControl(context.Background()); err != nil {
		t.Fatal("test configuration could not be loaded", err)
	}
	var logs bytes.Buffer
	f.Server.log = telemetry.WithContextLogger(slog.New(slog.NewJSONHandler(&logs, nil)))
	flow, relay, authnID := f.Start(t)
	response := f.WithAttributes(t, authnID, "correlated-jit-user", map[string][]string{"groups": {"gateway-users"}})
	form := url.Values{"SAMLResponse": {response}, "RelayState": {relay}}
	r := httptest.NewRequest("POST", "https://gateway.test/api/v1/admin/saml/callback", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("X-Request-Id", "jit-http-callback")
	const traceID = "12345678901234567890123456789012"
	r.Header.Set("traceparent", "00-"+traceID+"-1234567890123456-01")
	r.AddCookie(flow)
	w := httptest.NewRecorder()
	f.Server.Handler().ServeHTTP(gatewaytest.LogoutRecorder{ResponseRecorder: w}, r)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "jit_pending") {
		t.Fatal("first login did not persist the admitted issuer", w.Code, w.Body.String())
	}
	page, err := f.DB.ListAudit(context.Background(), store.AuditFilter{
		From: time.Unix(0, 0), To: time.Now().Add(time.Hour),
		RequestID: "jit-http-callback", Action: "console_user.jit_create", Limit: 10,
	})
	if err != nil || len(page.Items) != 1 {
		t.Fatal("JIT audit lost HTTP request correlation", len(page.Items), err)
	}
	foundCreated, foundPending := false, false
	for _, line := range bytes.Split(logs.Bytes(), []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}
		if event["msg"] != "jit_user_created" && event["msg"] != "saml_login_pending" {
			continue
		}
		span, _ := event["span_id"].(string)
		_, spanErr := hex.DecodeString(span)
		if event["request_id"] != "jit-http-callback" || event["trace_id"] != traceID || len(span) != 16 || spanErr != nil || span == "0000000000000000" {
			t.Fatal("JIT event lost the HTTP journey IDs", event["msg"])
		}
		if event["msg"] == "jit_user_created" {
			foundCreated = true
		} else {
			foundPending = true
			if event["saml_request_id"] != authnID {
				t.Fatal("SAML correlation ID was not retained separately")
			}
		}
	}
	if !foundCreated || !foundPending {
		t.Fatal("missing JIT lifecycle events", foundCreated, foundPending)
	}
}

// Over SAML with PostgreSQL: the signed assertion's attributes admit
// a first login, which spends the assertion before creating the pending user,
// so a replay creates nothing; approval plus a team opens a session.
func TestSAMLJITProvisioningWithPostgres(t *testing.T) {
	f := newSAMLFixture(t)
	c := f.Server.config.Load()
	for _, flag := range []string{"federated_jit", "granular_rbac", "team_scoped_console", "team_management", "identity_management", "usage_analytics", "request_logs"} {
		c.Features[flag] = true
	}
	c.Admin.JIT = &config.JITProvisioning{AllowedEmailDomains: []string{"example.com"}, AllowedGroups: []string{"gateway-users"}}
	ctx := context.Background()
	users := func() int {
		list, err := f.DB.ListConsoleUsers(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	base := users()
	login := func(nameID string, attributes map[string][]string) (string, int, string) {
		flow, relay, requestID := f.Start(t)
		response := f.WithAttributes(t, requestID, nameID, attributes)
		w := f.Callback(t, flow, relay, response)
		return response, w.Code, w.Body.String()
	}
	for name, attributes := range map[string]map[string][]string{
		"other domain":   {"email": {"eve@other.org"}},
		"two e-mails":    {"email": {"eve@example.com", "x@example.com"}},
		"other group":    {"groups": {"others"}},
		"no attributes":  {},
		"renamed e-mail": {"mail": {"eve@example.com"}},
	} {
		if _, code, body := login("outsider-"+strings.ReplaceAll(name, " ", "-"), attributes); code != 403 || !strings.Contains(body, "saml_login_failed") {
			t.Fatal(name, code, body)
		}
	}
	if users() != base {
		t.Fatal("a refused identity created a user")
	}

	flow, relay, requestID := f.Start(t)
	response := f.WithAttributes(t, requestID, "jit-ana", map[string][]string{"email": {"ana@example.com"}, "role": {"admin"}})
	if w := f.Callback(t, flow, relay, response); w.Code != 403 || !strings.Contains(w.Body.String(), "jit_pending") {
		t.Fatal("first login", w.Code, w.Body.String())
	}
	if users() != base+1 {
		t.Fatal("pending user not created")
	}
	// The same signed answer again is a replay: refused, nothing created.
	if w := f.Callback(t, flow, relay, response); w.Code != 401 || users() != base+1 {
		t.Fatal("replayed assertion", w.Code, users())
	}
	var ana string
	list, _ := f.DB.ListConsoleUsers(ctx)
	for _, u := range list {
		if u.Provisioning == "jit" {
			ana = u.ID
			if u.Role != "user" || u.Approval != "pending" || u.Name != "ana@example.com" || len(u.TeamIDs) != 0 {
				t.Fatal("pending user", u)
			}
		}
	}
	if err := f.DB.DecideFederatedUser(ctx, ana, true, "admin", "approve-saml"); err != nil {
		t.Fatal(err)
	}
	team, err := f.DB.CreateTeam(ctx, "SAML JIT team", "saml-jit-team")
	if err != nil {
		t.Fatal(err)
	}
	current, err := f.DB.GetActiveConsoleUser(ctx, ana)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.DB.UpdateConsoleUser(ctx, ana, current.Name, "user", []string{team.ID}, current.Version, "admin", "saml-jit-member"); err != nil {
		t.Fatal(err)
	}
	flow, relay, requestID = f.Start(t)
	w := f.Callback(t, flow, relay, f.WithAttributes(t, requestID, "jit-ana", map[string][]string{"email": {"ana@example.com"}}))
	if w.Code != http.StatusSeeOther {
		t.Fatal("approved login", w.Code, w.Body.String())
	}
	session := gatewaytest.SAMLSessionCookie(t, w)
	if check := f.Do(t, "GET", "/api/v1/admin/session", nil, session); check.Code != 200 || !strings.Contains(check.Body.String(), `"role":"user"`) {
		t.Fatal("SAML JIT session", check.Code, check.Body.String())
	}
	// A group admits as well.
	if _, code, body := login("jit-bob", map[string][]string{"groups": {"gateway-users"}}); code != 403 || !strings.Contains(body, "jit_pending") {
		t.Fatal("group admission", code, body)
	}
}

// A statically mapped SAML login never depends on the attributes: many, long
// or repeated ones do not refuse it (JIT off).
func TestSAMLStaticLoginIgnoresLargeAttributeStatements(t *testing.T) {
	f := newSAMLFixture(t)
	flow, relay, requestID := f.Start(t)
	attributes := map[string][]string{"memberOf": make([]string, 200), "certificate": {strings.Repeat("c", 4096)}}
	for i := range attributes["memberOf"] {
		attributes["memberOf"][i] = "group-" + strings.Repeat("x", i%7)
	}
	for i := 0; i < 70; i++ {
		attributes["extra-"+strings.Repeat("e", i%5)+string(rune('a'+i%26))] = []string{"v"}
	}
	if w := f.Callback(t, flow, relay, f.WithAttributes(t, requestID, "persistent-subject", attributes)); w.Code != http.StatusSeeOther {
		t.Fatal("static login with a large attribute statement", w.Code, w.Body.String())
	}
}
