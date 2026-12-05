package gateway

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func customerCall(s *Server, token, body string, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// End to end: customer identity headers are refused from an untrusted
// key and with the flag off, before any provider call; a trusted key's
// request is charged to the registered customer levels, recorded on the
// usage event and reported; trust is revocable and require_identity holds.
func TestCustomerPortalEndToEndWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"upstream-model","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s, cookie := adminFixture(t)
	csrf := strings.Split(cookie, ".")[1]
	s.base.Providers[0].ID = "provider"
	s.base.Providers[0].BaseURL = upstream.URL + "/v1"
	s.base.Models[0].Targets[0].Provider = "provider"
	for _, flag := range []string{"budget_limits", "tpm_limits", "quota_management", "durable_usage", "usage_analytics", "customer_portal"} {
		s.base.Features[flag] = true
	}
	s.base.Storage.DatabaseURLEnv = "TEST_CUSTOMER_DB"
	t.Setenv("TEST_CUSTOMER_DB", url)
	s.base.Quotas = config.QuotaConfig{Rates: []config.QuotaRate{{ProviderID: "provider", Model: "upstream-model", Connection: config.QuotaConnection(s.base.Providers[0]), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "customer_v1"}}}
	if err := s.base.Validate(); err != nil {
		t.Fatal(err)
	}
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	team := s.base.Keys[0].Team
	request := `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":8}`
	org := map[string]string{config.CustomerOrgHeader: "acme-co", config.CustomerMemberHeader: "alice"}
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, "/api/v1/admin/customer-portal"+path, cookie, csrf, body)
	}
	if w := write("PUT", "/organizations/"+team+"/acme-co", `{"name":"Acme","budget_usd":"1","budget_period":"day"}`); w.Code != 200 {
		t.Fatal("create org", w.Code, w.Body.String())
	}
	if w := write("PUT", "/organizations/"+team+"/acme-co", `{"name":"Acme"}`); w.Code != 409 {
		t.Fatal("create without version must not replace", w.Code)
	}
	if w := write("PUT", "/organizations/"+team+"/acme-co/members/alice", `{"budget_usd":"0.5"}`); w.Code != 200 {
		t.Fatal("create member", w.Code, w.Body.String())
	}
	if w := write("PUT", "/organizations/"+team+"/acme-co/widgets/x", `{}`); w.Code != 404 {
		t.Fatal("unknown kind", w.Code)
	}
	// Not trusted yet: refused before any provider call.
	before := calls.Load()
	if w := customerCall(s, testToken, request, org); w.Code != 403 || !strings.Contains(w.Body.String(), "customer_identity_not_trusted") || calls.Load() != before {
		t.Fatal("untrusted key asserted identity", w.Code, w.Body.String())
	}
	if w := write("PUT", "/trusted-keys/"+s.base.Keys[0].ID, `{"require_identity":false}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"team_id":"`+team+`"`) {
		t.Fatal("trust", w.Code, w.Body.String())
	}
	ok := customerCall(s, testToken, request, org)
	if ok.Code != 200 || ok.Header().Get("X-Gateway-Quota-Reservation") == "" {
		t.Fatal("trusted request", ok.Code, ok.Body.String())
	}
	conn := reviewQuotaConnection(t, url)
	var used int64
	if err := conn.QueryRow(context.Background(), `SELECT coalesce(sum(used),0) FROM gateway_quota_counters WHERE subject='customer_member' AND subject_id=$1 AND dimension='day'`, team+"/acme-co/alice").Scan(&used); err != nil || used != 3_000_000 {
		t.Fatal("member counter not settled to the measured 3 tokens", used, err)
	}
	var customerOrg, member string
	if err := conn.QueryRow(context.Background(), `SELECT coalesce(customer_org,''),coalesce(customer_member,'') FROM gateway_usage_events ORDER BY id DESC LIMIT 1`).Scan(&customerOrg, &member); err != nil || customerOrg != "acme-co" || member != "alice" {
		t.Fatal("usage event customer", customerOrg, member, err)
	}
	for name, h := range map[string]map[string]string{
		"customer_unknown":       {config.CustomerOrgHeader: "nobody"},
		"customer_org_required":  {config.CustomerMemberHeader: "alice"},
		"customer_team_mismatch": {config.CustomerOrgHeader: "acme-co", config.CustomerMemberHeader: "alice", config.CustomerTeamHeader: "ghost"},
	} {
		before = calls.Load()
		if w := customerCall(s, testToken, request, h); w.Code < 400 || calls.Load() != before || name != "customer_team_mismatch" && !strings.Contains(w.Body.String(), name) {
			t.Fatal(name, w.Code, w.Body.String())
		}
	}
	if w := adminGet(s, "/api/v1/admin/customer-portal/usage?team="+team+"&by=member", cookie); w.Code != 200 || !strings.Contains(w.Body.String(), `"member":"alice"`) {
		t.Fatal("usage", w.Code, w.Body.String())
	}
	if w := adminGet(s, "/api/v1/admin/customer-portal/organizations/"+team+"/acme-co", cookie); w.Code != 200 || !strings.Contains(w.Body.String(), `"committed_usd":"0.000003"`) {
		t.Fatal("detail", w.Code, w.Body.String())
	}
	if w := adminGet(s, "/api/v1/admin/customer-portal/usage?by=member", cookie); w.Code != 400 {
		t.Fatal("team is required", w.Code)
	}
	if w := write("PUT", "/trusted-keys/"+s.base.Keys[0].ID, `{"require_identity":true}`); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := call(s, "POST", "/v1/chat/completions", testToken, request); w.Code != 422 || !strings.Contains(w.Body.String(), "customer_identity_required") {
		t.Fatal("require_identity", w.Code, w.Body.String())
	}
	if w := write("DELETE", "/trusted-keys/"+s.base.Keys[0].ID, ``); w.Code != 204 {
		t.Fatal("untrust", w.Code, w.Body.String())
	}
	if w := customerCall(s, testToken, request, org); w.Code != 403 {
		t.Fatal("revoked trust must refuse", w.Code)
	}
	if w := adminGet(s, "/api/v1/admin/customer-portal", ""); w.Code != 401 {
		t.Fatal("anonymous", w.Code)
	}
	if w := write("PUT", "/organizations/"+team+"/other", `{}`); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := adminProviderRequest(s, "PUT", "/api/v1/admin/customer-portal/organizations/"+team+"/third", cookie, "wrong", `{}`); w.Code != 403 {
		t.Fatal("CSRF must be required", w.Code)
	}
	// Flag off: the API is hidden and headers are refused, never ignored.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["customer_portal"] = false })
	if w := adminGet(s, "/api/v1/admin/customer-portal", cookie); w.Code != 404 {
		t.Fatal("flag off must hide the API", w.Code)
	}
	before = calls.Load()
	if w := customerCall(s, testToken, request, org); w.Code != 422 || !strings.Contains(w.Body.String(), "customer_portal_disabled") || calls.Load() != before {
		t.Fatal("flag off with headers", w.Code, w.Body.String())
	}
}

// A batch names its customer like a client request: a key that
// must always name one is refused without it, headers with the flag off
// are refused, and an ordinary batch passes with no customer.
func TestCustomerPortalBatchCustomerAdmission(t *testing.T) {
	s := &Server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.config.Store(&config.Config{Features: map[string]bool{"customer_portal": true}, CustomerPortal: config.CustomerPortalConfig{TrustedKeys: []config.CustomerTrustedKey{{KeyID: "strict", RequireIdentity: true}}}})
	w := httptest.NewRecorder()
	if _, ok := s.admitBatchCustomer(w, httptest.NewRequest("POST", "/v1/batches", nil), &config.Key{ID: "strict", Team: "platform"}); ok || w.Code != 422 || !strings.Contains(w.Body.String(), "customer_identity_required") {
		t.Fatal("require identity", w.Code, w.Body.String())
	}
	if id, ok := s.admitBatchCustomer(httptest.NewRecorder(), httptest.NewRequest("POST", "/v1/batches", nil), &config.Key{ID: "plain", Team: "platform"}); !ok || id.Org != "" {
		t.Fatal("an ordinary batch must pass without a customer")
	}
	s.config.Store(&config.Config{Features: map[string]bool{}})
	r := httptest.NewRequest("POST", "/v1/batches", nil)
	r.Header.Set(config.CustomerOrgHeader, "acme-co")
	w = httptest.NewRecorder()
	if _, ok := s.admitBatchCustomer(w, r, &config.Key{ID: "plain", Team: "platform"}); ok || w.Code != 422 || !strings.Contains(w.Body.String(), "customer_portal_disabled") {
		t.Fatal("flag off", w.Code, w.Body.String())
	}
}

func TestCustomerPortalPermissions(t *testing.T) {
	for route, permission := range controlRoutePermissions {
		if strings.Contains(route, "/api/admin/customer-portal/credentials") {
			if permission != "customer_credentials:manage" {
				t.Fatal(route, permission)
			}
			continue
		}
		if strings.HasPrefix(route, "POST /api/admin/customer-portal/override-requests/") {
			// Decisions are a separate right a credential never has.
			if permission != "customer_overrides:approve" || customerCredentialRoute(route) {
				t.Fatal(route, permission)
			}
			continue
		}
		if strings.HasPrefix(route, "GET /api/admin/customer-portal") && permission != "customers:read" || strings.Contains(route, "/api/admin/customer-portal") && !strings.HasPrefix(route, "GET ") && permission != "customers:manage" {
			t.Fatal(route, permission)
		}
	}
	if !consolePermissions("admin")["customers:manage"] || !consolePermissions("viewer")["customers:read"] {
		t.Fatal("administrator manages, viewer reads")
	}
	// Team administrators manage their administered teams'
	// customers, scoped in the handlers and again in the store.
	if !consolePermissions("team_admin")["customers:manage"] || !consolePermissions("team_admin")["customer_credentials:manage"] {
		t.Fatal("team administrators manage their own customers")
	}
	for _, role := range []string{"viewer", "operator", "user", "team_viewer"} {
		if consolePermissions(role)["customers:manage"] || consolePermissions(role)["customer_credentials:manage"] {
			t.Fatal(role, "must not manage customers")
		}
	}
	for _, role := range []string{"operator", "user", "team_viewer", customerCredentialRole} {
		if consolePermissions(role)["customers:read"] {
			t.Fatal(role, "must not read customers")
		}
	}
	// A scoped credential reaches customer record routes only.
	for route := range controlRoutePermissions {
		if customerCredentialRoute(route) && (!strings.Contains(route, "/api/admin/customer-portal") || strings.Contains(route, "/credentials") || strings.Contains(route, "/trusted-keys/")) {
			t.Fatal("credential reaches", route)
		}
	}
}
