package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// fallbackAccessUpstream refuses the small model on a long prompt and
// answers every other model, counting the calls the fallback model gets.
func fallbackAccessUpstream(t *testing.T, padding int) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var big atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		w.Header().Set("Content-Type", "application/json")
		if in.Model == "small" {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":{"code":"context_length_exceeded","message":"This model's maximum context length is 8192 tokens` + strings.Repeat(".", padding) + `"}}`))
			return
		}
		big.Add(1)
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","model":"` + in.Model + `","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"answered by ` + in.Model + `"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	t.Cleanup(upstream.Close)
	return upstream, &big
}

func fallbackAccessModels(provider string) []config.Model {
	return []config.Model{
		{ID: "public", Targets: []config.Target{{Provider: provider, Model: "small"}}, ContextWindowFallback: "big"},
		{ID: "big", Targets: []config.Target{{Provider: provider, Model: "big"}}},
	}
}

// assertFallbackRefused checks the client got the original provider refusal,
// the reason the destination refused, and that the destination was not called.
func assertFallbackRefused(t *testing.T, label string, got *httptest.ResponseRecorder, code string, big *atomic.Int64, before int64) {
	t.Helper()
	if got.Code != 400 || !strings.Contains(got.Body.String(), "context_length_exceeded") || got.Header().Get("X-Gateway-Fallback") != "" || got.Header().Get("X-Gateway-Fallback-Refused") != "context_window:"+code || big.Load() != before {
		t.Fatalf("%s: status=%d fallback=%q refused=%q destination calls=%d->%d body=%s", label, got.Code, got.Header().Get("X-Gateway-Fallback"), got.Header().Get("X-Gateway-Fallback-Refused"), before, big.Load(), got.Body.String())
	}
}

func assertFallbackServed(t *testing.T, label string, got *httptest.ResponseRecorder) {
	t.Helper()
	if got.Code != 200 || got.Header().Get("X-Gateway-Fallback") != "context_window:big" || got.Header().Get("X-Gateway-Fallback-Refused") != "" || !strings.Contains(got.Body.String(), "answered by big") {
		t.Fatalf("%s: status=%d fallback=%q refused=%q body=%s", label, got.Code, got.Header().Get("X-Gateway-Fallback"), got.Header().Get("X-Gateway-Fallback-Refused"), got.Body.String())
	}
}

// A key without the fallback alias keeps the original refusal, whole, even
// when it is larger than the 64 KiB the classifier reads.
func TestSemanticFallbackRefusedForAKeyWithoutTheDestination(t *testing.T) {
	upstream, big := fallbackAccessUpstream(t, 100<<10)
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features["semantic_fallbacks"] = true
	c.Models = fallbackAccessModels("a")
	addTestTextPrices(c, "a", "small", "big")
	c.Keys[0].AllowedModels = []string{"public"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"long"}]}`)
	assertFallbackRefused(t, "allowed_models", got, "model_forbidden", big, 0)
	if got.Body.Len() < 100<<10 {
		t.Fatal("original refusal truncated", got.Body.Len())
	}
	// The refusal header never names the destination alias.
	if strings.Contains(got.Header().Get("X-Gateway-Fallback-Refused"), "big") {
		t.Fatal("destination alias disclosed")
	}
	c.Keys[0].AllowedModels = []string{"public", "big"}
	assertFallbackServed(t, "allowed", call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"long"}]}`))
	// With attempts on, the count includes the refused first send.
	c.Server.ResponseHeaders.Attempts = true
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"long"}]}`); got.Header().Get(attemptsHeader) != "2" {
		t.Fatal("fallback attempts", got.Header().Get(attemptsHeader))
	}
	c.Server.ResponseHeaders.Attempts = false
	// No provider answers the destination (unreachable): no second answer,
	// so the original refusal stands.
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	c.Providers = append(c.Providers, config.Provider{ID: "dead", Protocol: "openai", BaseURL: deadURL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"})
	c.Models[1].Targets = []config.Target{{Provider: "dead", Model: "big"}}
	addTestTextPrices(c, "dead", "big")
	assertFallbackRefused(t, "unreachable destination", call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"long"}]}`), "upstream_error", big, big.Load())
}

// Every admission layer applies to the destination alias as for a direct
// request of the same key: team policy, organization ceiling, plan
// entitlements, a model budget and an end-user rate limit.
func TestSemanticFallbackEnforcesDestinationAdmissionPostgres(t *testing.T) {
	upstream, big := fallbackAccessUpstream(t, 0)
	s, db, admin := ownershipFixture(t, upstream.URL+"/v1")
	csrf := strings.Split(admin, ".")[1]
	ctx := context.Background()
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	s.base.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	c.Features["semantic_fallbacks"] = true
	// Quota rates need a provider ID of at least two characters.
	c.Providers[0].ID = "up"
	c.Models = fallbackAccessModels("up")
	addTestTextPrices(c, "up", "small", "big")
	c.Keys[0].Team = "platform"
	c.Keys[0].AllowedModels = []string{"public", "big"}
	c.Keys[0].Scopes = []string{"route:chat"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureDeclaredTeams(ctx, c.Keys); err != nil {
		t.Fatal(err)
	}
	chat := func(endUser string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"long"}]}`))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		if endUser != "" {
			req.Header.Set(endUserHeader, endUser)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		return w
	}
	assertFallbackServed(t, "baseline", chat(""))

	// Team policy: the team does not include the destination.
	c.Features["team_policy_enforcement"] = true
	c.TeamPolicies = []config.TeamPolicy{{Team: "platform", AllowedModels: []string{"public"}, Scopes: []string{"route:chat"}}}
	assertFallbackRefused(t, "team policy", chat(""), "model_forbidden", big, big.Load())
	c.TeamPolicies[0].AllowedModels = []string{"public", "big"}
	assertFallbackServed(t, "team policy allows", chat(""))
	c.Features["team_policy_enforcement"] = false
	c.TeamPolicies = nil

	// Organization ceiling: the organization does not include it.
	for _, flag := range []string{"organizations", "organization_management"} {
		c.Features[flag], s.base.Features[flag] = true, true
	}
	created := adminProviderRequest(s, "POST", "/api/admin/organizations", admin, csrf, `{"name":"Fallback org","allowed_models":["public"]}`)
	var org store.Organization
	if json.Unmarshal(created.Body.Bytes(), &org); created.Code != 201 {
		t.Fatal(created.Code, created.Body.String())
	}
	teams, err := db.ListTeams(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var team store.Team
	for _, existing := range teams {
		if existing.ID == "platform" {
			team = existing
		}
	}
	if moved := adminProviderRequest(s, "PUT", "/api/admin/teams/platform/organization", admin, csrf, `{"organization_id":"`+org.ID+`","version":`+corekit.Itoa(int(team.Version))+`}`); moved.Code != 200 {
		t.Fatal(moved.Code, moved.Body.String())
	}
	assertFallbackRefused(t, "organization ceiling", chat(""), "model_forbidden", big, big.Load())
	c.Features["organizations"] = false
	assertFallbackServed(t, "organization ceiling off", chat(""))

	// Plan entitlements: the destination needs a right the team plan lacks.
	c.Models[1].Targets = append(c.Models[1].Targets, config.Target{Provider: "up", Model: "big"})
	c.Models[1].RoutingStrategy = "least_busy"
	for _, flag := range []string{"routing_strategies", "plan_entitlements", "feature_plan_entitlements"} {
		c.Features[flag] = true
	}
	c.PlanEntitlements = config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "fallbacks", Name: "Fallbacks", Rights: []string{"chat_completions", "semantic_fallbacks"}}}, TeamBindings: []config.TeamPlanBinding{{TeamID: "platform", PlanID: "fallbacks"}}}
	assertFallbackRefused(t, "plan entitlement", chat(""), "entitlement_forbidden", big, big.Load())
	c.PlanEntitlements.Plans[0].Rights = append(c.PlanEntitlements.Plans[0].Rights, "routing_strategies")
	assertFallbackServed(t, "plan entitlement granted", chat(""))
	for _, flag := range []string{"routing_strategies", "plan_entitlements", "feature_plan_entitlements"} {
		c.Features[flag] = false
	}

	// Budget/TPM: a token ceiling on the destination model alone.
	connection := config.QuotaConnection(c.Providers[0])
	c.Quotas = config.QuotaConfig{
		Policies: []config.QuotaPolicy{{ID: "big_tpm", Subject: "model", SubjectID: "big", TPM: 5}},
		Rates: []config.QuotaRate{
			{ProviderID: "up", Model: "small", Connection: connection, InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "fallback_small"},
			{ProviderID: "up", Model: "big", Connection: connection, InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "fallback_big"},
		},
	}
	if err := config.ValidateQuotaConfig(c.Quotas); err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"tpm_limits", "durable_usage"} {
		c.Features[flag] = true
	}
	refused := chat("")
	code := strings.TrimPrefix(refused.Header().Get("X-Gateway-Fallback-Refused"), "context_window:")
	if code == "" || code == "refused" || code == "model_forbidden" {
		t.Fatal("destination token ceiling not reported", refused.Header().Get("X-Gateway-Fallback-Refused"))
	}
	assertFallbackRefused(t, "destination TPM", refused, code, big, big.Load())
	// A changed policy is a new quota base, so the control turns the flag off.
	for _, flag := range []string{"tpm_limits", "durable_usage"} {
		c.Features[flag] = false
	}
	assertFallbackServed(t, "destination TPM off", chat(""))

	// End-user rate limit: the client's X-Gateway-End-User reaches the
	// destination admission, which counts the second request.
	c.RatePolicies = []config.RatePolicy{{ID: "per_user", Subject: "end_user", SubjectID: "platform", RPM: 1}}
	for _, flag := range []string{"rate_limits", "end_user_tracking", "end_user_rate_limits"} {
		c.Features[flag] = true
	}
	limited := chat("alice")
	code = strings.TrimPrefix(limited.Header().Get("X-Gateway-Fallback-Refused"), "context_window:")
	if code == "" || code == "refused" || code == "model_forbidden" {
		t.Fatal("end-user rate limit not applied to the destination", limited.Code, limited.Header().Get("X-Gateway-Fallback-Refused"))
	}
	assertFallbackRefused(t, "end-user rate limit", limited, code, big, big.Load())
	c.RatePolicies[0].RPM = 2
	assertFallbackServed(t, "end-user within limit", chat("bob"))
}
