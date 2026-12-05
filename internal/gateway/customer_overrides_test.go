package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

// With require_override_approval team administrators and
// credentials request overrides instead of setting them; another person of
// the team decides; approval applies the override at the member's current
// version, audited, with a notification event; self-approval, cross-team
// decisions, credential decisions, repeated decisions and lapsed requests
// are refused.
func TestCustomerOverrideApprovalFlowPostgres(t *testing.T) {
	f := newCustomerFixture(t)
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.CustomerPortal.RequireOverrideApproval = true })
	other := f.newTeam(t, "Other team")
	for _, path := range []string{"/organizations/" + f.team + "/acme", "/organizations/" + f.team + "/acme/members/alice", "/organizations/" + f.team + "/acme/members/bob", "/organizations/" + f.team + "/acme/members/carol"} {
		if w := f.admin("PUT", path, `{}`); w.Code != 200 {
			t.Fatal(path, w.Code, w.Body.String())
		}
	}
	session := func(role string, teams ...string) func(method, path, body string) *httptest.ResponseRecorder {
		_, cookie := namedConsoleUser(t, f.s, f.cookie, f.csrf, role, teams...)
		csrf := strings.Split(strings.SplitN(cookie, "=", 2)[1], ".")[2]
		return func(method, path, body string) *httptest.ResponseRecorder {
			return adminProviderRequest(f.s, method, "/api/v1/admin/customer-portal"+path, cookie, csrf, body)
		}
	}
	ta1, ta2, outsider := session("team_admin", f.team), session("team_admin", f.team), session("team_admin", other)
	_, cred := f.credential(t, f.cookie, f.csrf, f.team, "manage")
	expires := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	override := `{"version":1,"budget_usd":"5","expires_at":"` + expires + `"}`
	if w := ta1("PUT", "/organizations/"+f.team+"/acme/members/alice/override", override); w.Code != 403 || !strings.Contains(w.Body.String(), "approval_required") {
		t.Fatal("team admin set an override directly", w.Code, w.Body.String())
	}
	if w := credentialCall(f.s, "PUT", "/api/v1/admin/customer-portal/organizations/"+f.team+"/acme/members/alice/override", cred, override); w.Code != 403 {
		t.Fatal("credential set an override directly", w.Code)
	}
	request := `{"budget_usd":"5","expires_at":"` + expires + `","reason":"launch"}`
	w := credentialCall(f.s, "POST", "/api/v1/admin/customer-portal/organizations/"+f.team+"/acme/members/alice/override-requests", cred, request)
	var alice store.CustomerOverrideRequest
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &alice) != nil || alice.State != "pending" || !strings.HasPrefix(alice.RequestedBy, "cpc_") {
		t.Fatal("credential request", w.Code, w.Body.String())
	}
	if w := credentialCall(f.s, "POST", "/api/v1/admin/customer-portal/organizations/"+f.team+"/acme/members/alice/override-requests", cred, request); w.Code != 409 || !strings.Contains(w.Body.String(), "request_pending") {
		t.Fatal("second pending request", w.Code, w.Body.String())
	}
	if w := credentialCall(f.s, "POST", "/api/v1/admin/customer-portal/override-requests/"+alice.ID+"/approve", cred, `{}`); w.Code != 401 {
		t.Fatal("credential decided a request", w.Code)
	}
	if w := outsider("POST", "/override-requests/"+alice.ID+"/approve", `{}`); w.Code != 403 {
		t.Fatal("another team's administrator decided", w.Code, w.Body.String())
	}
	if w := outsider("GET", "/override-requests", ``); w.Code != 200 || strings.Contains(w.Body.String(), alice.ID) {
		t.Fatal("another team's administrator sees the request", w.Code, w.Body.String())
	}
	w = ta2("POST", "/override-requests/"+alice.ID+"/approve", `{"note":"ok"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"approved"`) || !strings.Contains(w.Body.String(), `"applied_version":2`) {
		t.Fatal("approve", w.Code, w.Body.String())
	}
	if w := ta2("POST", "/override-requests/"+alice.ID+"/deny", `{}`); w.Code != 409 || !strings.Contains(w.Body.String(), "request_closed") {
		t.Fatal("second decision", w.Code, w.Body.String())
	}
	detail := f.admin("GET", "/organizations/"+f.team+"/acme", ``)
	if !strings.Contains(detail.Body.String(), `"override":{"budget_usd":"5"`) || !strings.Contains(detail.Body.String(), `"source":"override"`) {
		t.Fatal("approved override not applied", detail.Body.String())
	}
	// The requester cannot decide its own request; another person denies.
	w = ta1("POST", "/organizations/"+f.team+"/acme/members/bob/override-requests", request)
	var bob store.CustomerOverrideRequest
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &bob) != nil {
		t.Fatal("team admin request", w.Code, w.Body.String())
	}
	if w := ta1("POST", "/override-requests/"+bob.ID+"/approve", `{}`); w.Code != 403 || !strings.Contains(w.Body.String(), "self_approval") {
		t.Fatal("self approval", w.Code, w.Body.String())
	}
	// The person who issued a credential cannot decide what it filed:
	// four eyes hold across the credential.
	_, own := f.credential(t, f.cookie, f.csrf, f.team, "manage")
	w = credentialCall(f.s, "POST", "/api/v1/admin/customer-portal/organizations/"+f.team+"/acme/members/carol/override-requests", own, request)
	var viaAdmin store.CustomerOverrideRequest
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &viaAdmin) != nil {
		t.Fatal("credential request", w.Code, w.Body.String())
	}
	if w := f.admin("POST", "/override-requests/"+viaAdmin.ID+"/approve", `{}`); w.Code != 403 || !strings.Contains(w.Body.String(), "self_approval") {
		t.Fatal("the credential's issuer approved its own request", w.Code, w.Body.String())
	}
	if w := ta2("POST", "/override-requests/"+viaAdmin.ID+"/deny", `{}`); w.Code != 200 {
		t.Fatal("another person decides", w.Code, w.Body.String())
	}
	if w := f.admin("POST", "/override-requests/"+bob.ID+"/deny", `{"note":"not now"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"denied"`) {
		t.Fatal("deny", w.Code, w.Body.String())
	}
	// A lapsed request can no longer be decided and is listed as expired.
	w = ta1("POST", "/organizations/"+f.team+"/acme/members/carol/override-requests", request)
	var carol store.CustomerOverrideRequest
	_ = json.Unmarshal(w.Body.Bytes(), &carol)
	if _, err := f.conn.Exec(context.Background(), `UPDATE gateway_customer_override_requests SET decide_by=clock_timestamp()-interval '1 second' WHERE id=$1`, carol.ID); err != nil {
		t.Fatal(err)
	}
	if w := ta2("POST", "/override-requests/"+carol.ID+"/approve", `{}`); w.Code != 409 {
		t.Fatal("lapsed request approved", w.Code, w.Body.String())
	}
	if w := ta2("GET", "/override-requests?state=expired", ``); w.Code != 200 || !strings.Contains(w.Body.String(), carol.ID) {
		t.Fatal("expired listing", w.Code, w.Body.String())
	}
	var requested, decided int
	if err := f.conn.QueryRow(context.Background(), `SELECT count(*) FILTER (WHERE event='customer_override_requested'),count(*) FILTER (WHERE event='customer_override_decided') FROM gateway_alert_events`).Scan(&requested, &decided); err != nil || requested != 4 || decided != 3 {
		t.Fatal("notification events", requested, decided, err)
	}
	var audits int
	if err := f.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_control_audit WHERE action LIKE 'customer.override_request.%'`).Scan(&audits); err != nil || audits != 7 {
		t.Fatal("audit", audits, err)
	}
	// A global administrator keeps the direct write.
	if w := f.admin("PUT", "/organizations/"+f.team+"/acme/members/carol/override", override); w.Code != 200 {
		t.Fatal("admin direct override", w.Code, w.Body.String())
	}
}
