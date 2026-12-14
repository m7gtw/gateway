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
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// A compaction under a budget, on PostgreSQL: reserved at the approved
// rate's output maximum (the request carries no output limit), settled at
// the answer's usage, recorded in the request log as a Responses call;
// a rate without an output maximum refuses it before any call, and a
// spent budget refuses it with the budget's own 429.
func TestResponsesCompactBudgetPostgres(t *testing.T) {
	var calls atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/responses/compact" {
			t.Errorf("upstream path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(compactAnswer))
	}))
	t.Cleanup(up.Close)
	db, url := isolatedPostgresStore(t)
	conn := reviewQuotaConnection(t, url)
	t.Setenv("TEST_PROVIDER_KEY", "upstream-secret")
	t.Setenv("TEST_COMPACT_DB", url)
	openai := config.Provider{ID: "oai", Protocol: "openai", BaseURL: up.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"}
	c := &config.Config{Version: 1, Features: map[string]bool{}, Providers: []config.Provider{openai},
		Keys: []config.Key{
			{ID: "acme-key", Principal: "acme-app", Kind: "service_account", Team: "acme-team", SHA256: sha256Hex("gw_acme_token_with_enough_entropy_for_auth"), AllowedModels: []string{"resp", "resp-norate"}, Scopes: []string{"route:*"}},
			{ID: "globex-key", Principal: "globex-app", Kind: "service_account", Team: "globex-team", SHA256: sha256Hex("gw_globex_token_with_enough_entropy_for_auth"), AllowedModels: []string{"resp"}, Scopes: []string{"route:*"}},
		},
		Organizations: []config.Organization{{ID: "acme", Name: "Acme", Teams: []string{"acme-team"}}, {ID: "globex", Name: "Globex", Teams: []string{"globex-team"}}},
		Models: []config.Model{
			{ID: "resp", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "oai", Model: "gpt-x", API: config.TargetAPIResponses}}},
			{ID: "resp-norate", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "oai", Model: "gpt-unbounded", API: config.TargetAPIResponses}}},
		},
	}
	for _, flag := range []string{"budget_limits", "tpm_limits", "openai_responses", "organizations", "team_management", "ui", "durable_usage", "usage_analytics", "usage_valuation", "manual_price_catalog"} {
		c.Features[flag] = true
	}
	rate := func(model string, maxOutput int64) config.QuotaRate {
		return config.QuotaRate{ProviderID: "oai", Model: model, Connection: config.QuotaConnection(openai), InputUSDPerMillion: "1", OutputUSDPerMillion: "2", MaxOutputTokens: maxOutput, Revision: "compact_v1"}
	}
	c.Quotas = config.QuotaConfig{
		Policies: []config.QuotaPolicy{
			{ID: "acme", Subject: config.TenantSubject, SubjectID: "acme", TPM: 10_000_000, BudgetUSD: "5", BudgetPeriod: "month"},
			{ID: "globex", Subject: config.TenantSubject, SubjectID: "globex", BudgetUSD: "0.000001", BudgetPeriod: "month"},
		},
		Rates: []config.QuotaRate{rate("gpt-x", 1000), rate("gpt-unbounded", 0)},
	}
	c.PriceBook = []config.ManualPrice{{ProviderID: "oai", ModelID: "gpt-x", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
	c.Storage.DatabaseURLEnv = "TEST_COMPACT_DB"
	c.Storage.Database.AdmissionTimeout = gatewaytest.AdmissionTimeout
	c.Storage.Database.AdminTimeout, c.Storage.Database.BackgroundTimeout = gatewaytest.AdmissionTimeout, gatewaytest.AdmissionTimeout
	t.Setenv("TEST_ADMIN_HASH", sha256Hex("admin-token"))
	t.Setenv("TEST_SESSION_KEY", strings.Repeat("k", 32))
	c.Admin = config.Admin{TokenSHA256Env: "TEST_ADMIN_HASH", SessionKeyEnv: "TEST_SESSION_KEY", AllowInsecureHTTP: true}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	s := New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.SetStore(db, 0)
	ctx := context.Background()
	if err := db.EnsureDeclaredTeams(ctx, c.Keys); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureDeclaredOrganizations(ctx, c.Organizations); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	send := func(requestID, body string, token ...string) *httptest.ResponseRecorder {
		bearer := "gw_acme_token_with_enough_entropy_for_auth"
		if len(token) > 0 {
			bearer = token[0]
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/responses/compact", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Request-Id", requestID)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}
	got := send("compact-budget-1", `{"model":"resp","input":[{"role":"user","content":"plan a picnic"},{"role":"assistant","content":"Bread, cheese, a blanket."}]}`)
	id := got.Header().Get("X-Gateway-Quota-Reservation")
	if got.Code != 200 || id == "" || got.Body.String() != compactAnswer {
		t.Fatalf("compact: %d %s", got.Code, got.Body.String())
	}
	var reservedTokens int64
	if err := conn.QueryRow(ctx, `SELECT reserved_tokens FROM gateway_quota_reservations WHERE id=$1`, id).Scan(&reservedTokens); err != nil {
		t.Fatal(err)
	}
	if reservedTokens < 1000 {
		t.Errorf("reserved %d tokens, want the rate's 1000 output tokens and the input", reservedTokens)
	}
	// 139 input tokens at 1 USD and 438 output tokens at 2 USD per million.
	const units = int64(139*1+438*2) * 1_000_000
	if state, settled := quotaState(t, conn, id); state != "settled" || settled == nil || *settled != units {
		t.Errorf("settled %s %v, want %d", state, settled, units)
	}
	var used int64
	_ = conn.QueryRow(ctx, `SELECT coalesce(sum(used),0) FROM gateway_quota_counters WHERE subject='tenant' AND subject_id='acme' AND dimension='month'`).Scan(&used)
	if used != units {
		t.Errorf("budget used %d, want %d", used, units)
	}
	waitFor(t, "the compaction's request log row", func() bool {
		usage, err := db.Request(ctx, "compact-budget-1")
		return err == nil && usage.InputTokens != nil && *usage.InputTokens == 139 && usage.OutputTokens != nil && *usage.OutputTokens == 438 && usage.Operation == "responses" && usage.Model == "resp"
	})
	// The request log values it: the answer's settings echo (the image
	// setting) is not a priced category.
	waitFor(t, "the compaction's known valuation", func() bool {
		var state string
		err := conn.QueryRow(ctx, `SELECT v.state FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id='compact-budget-1'`).Scan(&state)
		return err == nil && state == "known"
	})
	// Without an output maximum on the approved rate the compaction
	// cannot be bounded: refused, no call, no reservation left.
	before := calls.Load()
	got = send("compact-budget-2", `{"model":"resp-norate","input":"plan a picnic"}`)
	if got.Code != 422 || !strings.Contains(got.Body.String(), "output_limit_required") || calls.Load() != before {
		t.Errorf("no output maximum: %d %s", got.Code, got.Body.String())
	}
	// Another organization's budget, smaller than the compaction's
	// reservation alone, refuses it before any call, as the 429 of a full
	// window (an organization's budget is not the caller's own ceiling);
	// the first organization's budget is untouched.
	got = send("compact-budget-3", `{"model":"resp","input":"plan a picnic"}`, "gw_globex_token_with_enough_entropy_for_auth")
	if got.Code != 429 || !strings.Contains(got.Body.String(), `"quota_exceeded"`) || got.Header().Get("Retry-After") == "" || calls.Load() != before {
		t.Errorf("spent budget: %d %s", got.Code, got.Body.String())
	}
	var open int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_reservations WHERE state IN ('reserved','submitting','unknown')`).Scan(&open); err != nil || open != 0 {
		t.Errorf("%d reservation(s) left open (%v)", open, err)
	}
}
