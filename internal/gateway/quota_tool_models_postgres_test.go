package gateway

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// End to end on PostgreSQL: an advisor request and an image tool
// request under budgets and token ceilings are admitted, reserved for every
// model they reach and settled with each part at its own rate; a tool
// model without an approved rate is refused before any call; each
// organization's budget sees only its own requests.
func TestToolModelBudgetsPostgres(t *testing.T) {
	var calls atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/messages") {
			if strings.Contains(string(raw), `"stream":true`) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(advisorStream()))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(advisorAnswer))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(imageResponse))
	}))
	t.Cleanup(up.Close)
	db, url := isolatedPostgresStore(t)
	conn := reviewQuotaConnection(t, url)
	t.Setenv("TEST_PROVIDER_KEY", "upstream-secret")
	t.Setenv("TEST_TOOL_MODEL_DB", url)
	anthropic := config.Provider{ID: "anth", Protocol: "anthropic", BaseURL: up.URL + "/v1", APIVersion: "2023-06-01", APIKeyEnv: "TEST_PROVIDER_KEY"}
	openai := config.Provider{ID: "oai", Protocol: "openai", BaseURL: up.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"}
	c := &config.Config{Version: 1, Features: map[string]bool{}, Providers: []config.Provider{anthropic, openai},
		Keys: []config.Key{
			{ID: "acme-key", Principal: "acme-app", Kind: "service_account", Team: "acme-team", SHA256: sha256Hex("gw_acme_token_with_enough_entropy_for_auth"), AllowedModels: []string{"exec", "adv", "adv-norate", "resp", "img"}, Scopes: []string{"route:*"}},
			{ID: "globex-key", Principal: "globex-app", Kind: "service_account", Team: "globex-team", SHA256: sha256Hex("gw_globex_token_with_enough_entropy_for_auth"), AllowedModels: []string{"exec", "adv"}, Scopes: []string{"route:*"}},
		},
		Organizations: []config.Organization{{ID: "acme", Name: "Acme", Teams: []string{"acme-team"}}, {ID: "globex", Name: "Globex", Teams: []string{"globex-team"}}},
		Models: []config.Model{
			{ID: "exec", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "anth", Model: "claude-exec"}}},
			{ID: "adv", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "anth", Model: "claude-adv"}}},
			{ID: "adv-norate", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "anth", Model: "claude-norate"}}},
			{ID: "resp", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "oai", Model: "gpt-x", API: config.TargetAPIResponses}}},
			{ID: "img", Capabilities: []string{"images"}, Targets: []config.Target{{Provider: "oai", Model: "gpt-image-x"}}},
		},
		PriceBook: []config.ManualPrice{
			{ProviderID: "anth", ModelID: "claude-exec", InputPerMillion: "1", OutputPerMillion: "5", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"},
			{ProviderID: "anth", ModelID: "claude-adv", InputPerMillion: "4", OutputPerMillion: "20", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"},
		},
	}
	for _, flag := range []string{"budget_limits", "tpm_limits", "quota_native_protocols", "quota_streaming", "stream_usage", "usage_valuation", "manual_price_catalog", "organizations", "team_management", "ui", "durable_usage", "usage_analytics"} {
		c.Features[flag] = true
	}
	for capability, flag := range config.InferenceCapabilityFlags {
		if capability == "messages" || capability == "responses" || capability == "images" {
			c.Features[flag] = true
		}
	}
	rate := func(provider, model string, r config.QuotaRate) config.QuotaRate {
		p := anthropic
		if provider == "oai" {
			p = openai
		}
		r.ProviderID, r.Model, r.Connection, r.Revision = provider, model, config.QuotaConnection(p), "tool_models_v1"
		return r
	}
	c.Quotas = config.QuotaConfig{
		Policies: []config.QuotaPolicy{
			{ID: "acme", Subject: config.TenantSubject, SubjectID: "acme", TPM: 10_000_000, BudgetUSD: "5", BudgetPeriod: "month"},
			{ID: "globex", Subject: config.TenantSubject, SubjectID: "globex", TPM: 10_000_000, BudgetUSD: "5", BudgetPeriod: "month"},
		},
		Rates: []config.QuotaRate{
			rate("anth", "claude-exec", config.QuotaRate{InputUSDPerMillion: "1", OutputUSDPerMillion: "5"}),
			rate("anth", "claude-adv", config.QuotaRate{InputUSDPerMillion: "4", OutputUSDPerMillion: "20", CacheReadUSDPerMillion: "0.4", CacheWriteUSDPerMillion: "5", MaxOutputTokens: 8000}),
			rate("oai", "gpt-x", config.QuotaRate{InputUSDPerMillion: "1", OutputUSDPerMillion: "2", ImageInputTokens: 1000, MaxImages: 10}),
			rate("oai", "gpt-image-x", config.QuotaRate{InputUSDPerMillion: "2", OutputUSDPerMillion: "8", ImageInputUSDPerMillion: "10", ImageOutputUSDPerMillion: "40", ImageInputTokens: 1000, MaxImages: 10, ImageOutputTokens: 5000}),
		},
	}
	c.Storage.DatabaseURLEnv = "TEST_TOOL_MODEL_DB"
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
	send := func(token, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("anthropic-beta", "advisor-tool-2026-03-01")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}
	used := func(org string) int64 {
		var n int64
		_ = conn.QueryRow(ctx, `SELECT coalesce(sum(used),0) FROM gateway_quota_counters WHERE subject='tenant' AND subject_id=$1 AND dimension='month'`, org).Scan(&n)
		return n
	}
	advisor := `{"model":"exec","max_tokens":64,%s"messages":[{"role":"user","content":"Say hi"}],"tools":[{"type":"advisor_20260301","name":"advisor","model":"adv","max_uses":1,"max_tokens":2048}]}`
	// Executor 2116*1 + 33*5; advisor 2602*4 + 100*0.4 + 50*5 + 429*20 (micro-USD).
	const advisorUnits = int64(2281+19278) * 1_000_000
	var acme int64
	for _, stream := range []bool{false, true} {
		body := strings.Replace(advisor, "%s", "", 1)
		if stream {
			body = strings.Replace(advisor, "%s", `"stream":true,`, 1)
		}
		got := send("gw_acme_token_with_enough_entropy_for_auth", "/v1/messages", body)
		id := got.Header().Get("X-Gateway-Quota-Reservation")
		if got.Code != 200 || id == "" {
			t.Fatalf("advisor stream=%v: %d %s", stream, got.Code, got.Body.String())
		}
		var reservedTokens, reservedUnits int64
		var partRates []byte
		if err := conn.QueryRow(ctx, `SELECT reserved_tokens,reserved_units,part_rates FROM gateway_quota_reservations WHERE id=$1`, id).Scan(&reservedTokens, &reservedUnits, &partRates); err != nil {
			t.Fatal(err)
		}
		// The reservation holds both models: far above the executor alone.
		if reservedUnits <= advisorUnits || !strings.Contains(string(partRates), `"claude-adv"`) || !strings.Contains(string(partRates), `"executor"`) {
			t.Errorf("advisor stream=%v reserved %d tokens, %d units, rates %s", stream, reservedTokens, reservedUnits, partRates)
		}
		state, units := quotaState(t, conn, id)
		if state != "settled" || units == nil || *units != advisorUnits {
			t.Errorf("advisor stream=%v settled %s %v, want %d", stream, state, units, advisorUnits)
		}
		acme += advisorUnits
	}
	if got := used("acme"); got != acme {
		t.Errorf("acme budget used %d, want %d", got, acme)
	}
	// The request log keeps each model's part. The price book prices no
	// cache category, so the advisor's cache tokens leave it (and the
	// request's cost) unknown, never zero; the budget above priced them
	// with the approved cache prices.
	deadline := time.Now().Add(5 * time.Second)
	var parts []byte
	for time.Now().Before(deadline) {
		_ = conn.QueryRow(ctx, `SELECT model_parts FROM gateway_usage_events WHERE key_id='acme-key' AND model_parts IS NOT NULL ORDER BY id LIMIT 1`).Scan(&parts)
		if parts != nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	var logged []map[string]any
	if json.Unmarshal(parts, &logged) != nil || len(logged) != 1 || logged[0]["model"] != "claude-adv" || logged[0]["state"] != "unknown" || logged[0]["reason"] != "cache_price_unavailable" || logged[0]["amount_usd"] != nil || logged[0]["input_tokens"] != 2752.0 {
		t.Errorf("request log parts: %s", parts)
	}
	// Another organization's budget is untouched, and its own request
	// settles against it alone.
	if got := used("globex"); got != 0 {
		t.Errorf("globex budget used %d before its request", got)
	}
	if got := send("gw_globex_token_with_enough_entropy_for_auth", "/v1/messages", strings.Replace(advisor, "%s", "", 1)); got.Code != 200 {
		t.Fatalf("globex advisor: %d %s", got.Code, got.Body.String())
	}
	if used("globex") != advisorUnits || used("acme") != acme {
		t.Errorf("after globex: acme %d, globex %d", used("acme"), used("globex"))
	}
	// A tool model without an approved rate cannot be bounded: refused, no call.
	before := calls.Load()
	got := send("gw_acme_token_with_enough_entropy_for_auth", "/v1/messages", strings.Replace(strings.Replace(advisor, "%s", "", 1), `"model":"adv"`, `"model":"adv-norate"`, 1))
	if got.Code != 422 || !strings.Contains(got.Body.String(), "tool_model_rate_required") || calls.Load() != before {
		t.Errorf("no rate: %d %s", got.Code, got.Body.String())
	}
	// Unbounded advisor calls: refused, no call.
	got = send("gw_acme_token_with_enough_entropy_for_auth", "/v1/messages", strings.Replace(strings.Replace(advisor, "%s", "", 1), `"max_uses":1,`, ``, 1))
	if got.Code != 422 || !strings.Contains(got.Body.String(), "tool_model_calls_required") || calls.Load() != before {
		t.Errorf("unbounded: %d %s", got.Code, got.Body.String())
	}
	// The image tool: the response's own model and the image model, each at
	// its rate: 300*1 + 80*2, then 40*2 + 272*40 (micro-USD).
	const imageUnits = int64(460+10960) * 1_000_000
	got = send("gw_acme_token_with_enough_entropy_for_auth", "/v1/responses", `{"model":"resp","input":"draw a cat","max_output_tokens":64,"max_tool_calls":1,"tools":[{"type":"image_generation","model":"img","size":"1024x1024","quality":"low","output_format":"jpeg"}],"tool_choice":{"type":"image_generation"}}`)
	id := got.Header().Get("X-Gateway-Quota-Reservation")
	if got.Code != 200 || id == "" {
		t.Fatalf("image: %d %s", got.Code, got.Body.String())
	}
	if state, units := quotaState(t, conn, id); state != "settled" || units == nil || *units != imageUnits {
		t.Errorf("image settled %s %v, want %d", state, units, imageUnits)
	}
}
