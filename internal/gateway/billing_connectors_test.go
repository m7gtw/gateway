package gateway

import (
	"context"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Over HTTP: a connector pages through the provider report at its
// fixed origin with the administrative credential from the environment,
// imports once, imports nothing on an unchanged report, imports only the
// difference on a revision, and the reconciliation reports the days; a
// rejected credential, a missing one and a broken report never import.
func TestBillingConnectorSyncAndReconciliationWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	var calls atomic.Int32
	var amount atomic.Value
	amount.Store("100")
	var status atomic.Int32
	status.Store(200)
	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -5)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/organizations/cost_report" || r.Header.Get("x-api-key") != "synthetic-admin-key" || r.Header.Get("anthropic-version") != "2023-06-01" {
			t.Errorf("unexpected request %s %q", r.URL.Path, r.Header.Get("x-api-key"))
		}
		if code := int(status.Load()); code != 200 {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"error":{"message":"secret-bearing upstream text"}}`))
			return
		}
		bucket := func(d time.Time, results string) string {
			return `{"starting_at":"` + d.Format(time.RFC3339) + `","ending_at":"` + d.Add(24*time.Hour).Format(time.RFC3339) + `","results":[` + results + `]}`
		}
		row := `{"currency":"USD","amount":"` + amount.Load().(string) + `","workspace_id":null,"description":"Claude Usage - Input Tokens","cost_type":"tokens","model":"claude-x","token_type":"uncached_input_tokens","service_tier":"standard"}`
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("page") == "" {
			_, _ = w.Write([]byte(`{"data":[` + bucket(day, row) + `],"has_more":true,"next_page":"cursor-2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[` + bucket(day.Add(24*time.Hour), "") + `],"has_more":false,"next_page":null}`))
	}))
	defer upstream.Close()
	s, cookie := adminFixture(t)
	csrf := strings.Split(cookie, ".")[1]
	s.base.Providers[0].ID = "anthropic"
	s.base.Models[0].Targets[0].Provider = "anthropic"
	s.billingOriginOverride = map[string]string{config.BillingSourceAnthropicCostReport: upstream.URL}
	for _, flag := range []string{"quota_management", "durable_usage", "usage_analytics", "budget_limits", "quota_finance", "billing_connectors"} {
		s.base.Features[flag] = true
	}
	s.base.Storage.DatabaseURLEnv = "TEST_CONNECTOR_DB"
	t.Setenv("TEST_CONNECTOR_DB", url)
	s.base.BillingConnectors = []config.BillingConnector{{ID: "anthropic-org", Source: config.BillingSourceAnthropicCostReport, AdminKeyEnv: "TEST_CONNECTOR_ADMIN_KEY", ProviderID: s.base.Providers[0].ID, AccountID: "org-main", FinalizationHours: 24}}
	if err := s.base.Validate(); err != nil {
		t.Fatal(err)
	}
	s.SetStore(db, 0)
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	version := func() int64 {
		var v struct {
			Version int64 `json:"version"`
		}
		r := adminGet(s, "/api/v1/admin/quota-finance/report?limit=1", cookie)
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &v) != nil {
			t.Fatal(r.Code, r.Body.String())
		}
		return v.Version
	}
	from, to := day.Format("2006-01-02"), day.AddDate(0, 0, 2).Format("2006-01-02")
	sync := func(v int64) *httptest.ResponseRecorder {
		return adminProviderRequest(s, "POST", "/api/v1/admin/quota-finance/connectors/anthropic-org/sync", cookie, csrf, `{"version":`+connectorJSONInt(v)+`,"from":"`+from+`","to":"`+to+`"}`)
	}
	if w := sync(version()); w.Code != 503 || !strings.Contains(w.Body.String(), "connector_credential_missing") || calls.Load() != 0 {
		t.Fatal("missing credential", w.Code, w.Body.String())
	}
	t.Setenv("TEST_CONNECTOR_ADMIN_KEY", "synthetic-admin-key")
	status.Store(401)
	if w := sync(version()); w.Code != 502 || !strings.Contains(w.Body.String(), "connector_credential_rejected") || strings.Contains(w.Body.String(), "secret-bearing") || strings.Contains(w.Body.String(), "synthetic-admin-key") {
		t.Fatal("rejected credential", w.Code, w.Body.String())
	}
	status.Store(200)
	w := sync(version())
	var run struct {
		State     string `json:"state"`
		Pages     int    `json:"pages"`
		NewLines  int    `json:"new_lines"`
		Corrected int    `json:"corrected_lines"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &run) != nil || run.State != "imported" || run.Pages != 2 || run.NewLines != 1 {
		t.Fatal("first sync", w.Code, w.Body.String())
	}
	if w = sync(version()); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"no_change"`) {
		t.Fatal("unchanged report", w.Code, w.Body.String())
	}
	amount.Store("150")
	if w = sync(version()); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &run) != nil || run.State != "imported" || run.Corrected != 1 {
		t.Fatal("revision", w.Code, w.Body.String())
	}
	if w = sync(version() - 1); w.Code != 409 {
		t.Fatal("stale version", w.Code)
	}
	if w = adminProviderRequest(s, "POST", "/api/v1/admin/quota-finance/connectors/anthropic-org/sync", cookie, csrf, `{"version":0,"from":"`+from+`","to":"`+day.AddDate(0, 3, 0).Format("2006-01-02")+`"}`); w.Code != 400 {
		t.Fatal("period beyond max_days", w.Code)
	}
	if w = adminProviderRequest(s, "POST", "/api/v1/admin/quota-finance/connectors/missing/sync", cookie, csrf, `{"version":0,"from":"`+from+`","to":"`+to+`"}`); w.Code != 404 {
		t.Fatal("unknown connector", w.Code)
	}
	report := adminGet(s, "/api/v1/admin/quota-finance/report?limit=10", cookie)
	if report.Code != 200 || !strings.Contains(report.Body.String(), `"net_usd":"1.5"`) {
		t.Fatal("net must equal the latest report exactly (150 cents)", report.Body.String())
	}
	list := adminGet(s, "/api/v1/admin/quota-finance/connectors", cookie)
	if list.Code != 200 || !strings.Contains(list.Body.String(), `"credential_configured":true`) || strings.Contains(list.Body.String(), "synthetic-admin-key") || strings.Count(list.Body.String(), `"state":`) != 3 {
		t.Fatal("connector list", list.Code, list.Body.String())
	}
	rec := adminGet(s, "/api/v1/admin/quota-finance/reconciliation?provider_id="+s.base.Providers[0].ID+"&from="+from+"&to="+to, cookie)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"provider_only":1`) || !strings.Contains(rec.Body.String(), `"no_activity":1`) || !strings.Contains(rec.Body.String(), `"provider_charged_usd":"1.5"`) {
		t.Fatal("reconciliation", rec.Code, rec.Body.String())
	}
	if w = adminProviderRequest(s, "POST", "/api/v1/admin/quota-finance/connectors/anthropic-org/sync", cookie, "wrong", `{"version":0,"from":"`+from+`","to":"`+to+`"}`); w.Code != 403 {
		t.Fatal("CSRF", w.Code)
	}
	if w = adminGet(s, "/api/v1/admin/quota-finance/connectors", ""); w.Code != 401 {
		t.Fatal("anonymous", w.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["billing_connectors"] = false })
	if w = adminGet(s, "/api/v1/admin/quota-finance/connectors", cookie); w.Code != 404 {
		t.Fatal("flag off", w.Code)
	}
}

func connectorJSONInt(v int64) string { b, _ := json.Marshal(v); return string(b) }

func TestBillingConnectorPermissionsAndFixedOrigins(t *testing.T) {
	for route, want := range map[string]string{
		"GET /api/admin/quota-finance/connectors":            "quotas:read",
		"POST /api/admin/quota-finance/connectors/{id}/sync": "quotas:manage",
		"GET /api/admin/quota-finance/reconciliation":        "quotas:read",
	} {
		if controlRoutePermissions[route] != want {
			t.Fatal(route)
		}
	}
	if billingConnectorOrigins[config.BillingSourceAnthropicCostReport] != "https://api.anthropic.com" || billingConnectorOrigins[config.BillingSourceOpenAICosts] != "https://api.openai.com" {
		t.Fatal("official origins changed")
	}
	if billingConnectorClient.CheckRedirect == nil {
		t.Fatal("redirects must not be followed")
	}
}
