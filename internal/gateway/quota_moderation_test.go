package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
	"go.yaml.in/yaml/v3"
)

// A moderation answer reports no usage, so there is nothing to settle a
// reservation from: under a budget or a token ceiling that covers the key,
// /v1/moderations is refused before the provider is called, like every
// operation without a quota profile ("a call that the gateway cannot measure
// safely is rejected before sending"). A policy that does not cover the key,
// or the flags off, leave it alone.
func TestModerationUnderACoveringQuotaPolicyIsRefusedBeforeTheProviderWithPostgres(t *testing.T) {
	const verdict = `{"id":"modr-synthetic","model":"omni-moderation-latest","results":[{"flagged":false,"categories":{"violence":false},"category_scores":{"violence":0.01}}]}`
	for name, tc := range map[string]struct {
		flags   []string
		policy  config.QuotaPolicy
		refused bool
	}{
		"token ceiling on the key":   {[]string{"tpm_limits"}, config.QuotaPolicy{ID: "mod_tpm", Subject: "key", SubjectID: "test", TPM: 100000}, true},
		"budget on the key":          {[]string{"budget_limits"}, config.QuotaPolicy{ID: "mod_budget", Subject: "key", SubjectID: "test", BudgetUSD: "1", BudgetPeriod: "day"}, true},
		"both on the team":           {[]string{"tpm_limits", "budget_limits"}, config.QuotaPolicy{ID: "mod_team", Subject: "team", SubjectID: "platform", TPM: 100000, BudgetUSD: "1", BudgetPeriod: "day"}, true},
		"policy for another key":     {[]string{"tpm_limits", "budget_limits"}, config.QuotaPolicy{ID: "mod_other", Subject: "key", SubjectID: "someone_else", TPM: 100000, BudgetUSD: "1", BudgetPeriod: "day"}, false},
		"covering policy, flags off": {nil, config.QuotaPolicy{ID: "mod_off", Subject: "key", SubjectID: "test", TPM: 100000, BudgetUSD: "1", BudgetPeriod: "day"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			// A store of its own: the quota base is fingerprinted per
			// database, so cases sharing one depended on their order.
			db, url := isolatedPostgresStore(t)
			var calls atomic.Int32
			s := fixture(t, "https://provider.example/v1")
			s.base.Keys[0].Team = "platform"
			s.base.Models[0].Capabilities = []string{"moderations"}
			s.base.Features["durable_usage"] = true
			s.base.Features["usage_analytics"] = true
			for _, flag := range tc.flags {
				s.base.Features[flag] = true
			}
			s.base.Storage.DatabaseURLEnv = "TEST_QUOTA_MODERATION_DB"
			t.Setenv("TEST_QUOTA_MODERATION_DB", url)
			s.base.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{tc.policy}}
			if err := config.ValidateQuotaConfig(s.base.Quotas); err != nil {
				t.Fatal(err)
			}
			s.SetStore(db, 0)
			if err := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); err != nil {
				t.Fatal(err)
			}
			if err := s.RefreshControl(context.Background()); err != nil {
				t.Fatal(err)
			}
			s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(verdict)), ContentLength: int64(len(verdict)), Request: r}, nil
			})
			r := httptest.NewRequest("POST", "/v1/moderations", strings.NewReader(`{"model":"public","input":"synthetic"}`))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Authorization", "Bearer "+testToken)
			got := httptest.NewRecorder()
			s.Handler().ServeHTTP(got, r)
			if !tc.refused {
				if got.Code != 200 || calls.Load() != 1 || got.Body.String() != verdict || got.Header().Get("X-Gateway-Quota-Reservation") != "" {
					t.Fatalf("uncovered moderation changed: %d calls=%d %s", got.Code, calls.Load(), got.Body.String())
				}
				return
			}
			var problem struct {
				Error struct{ Code, Message string }
			}
			if err := json.Unmarshal(got.Body.Bytes(), &problem); err != nil || got.Code != 422 || problem.Error.Code != "quota_profile_unsupported" || !strings.Contains(problem.Error.Message, "(reason: unsupported_operation_or_routing)") {
				t.Fatalf("covered moderation: %d %s", got.Code, got.Body.String())
			}
			if calls.Load() != 0 || got.Header().Get("X-Gateway-Quota-Reservation") != "" {
				t.Fatalf("refused moderation reached the provider (%d) or reserved", calls.Load())
			}
		})
	}
}

// The moderation guardrail calls /v1/moderations as the caller, and
// moderation has no quota profile, so a covering policy used to refuse the
// check every time; with on_error: block no guarded request could pass.
// By design the check is the gateway's own call,
// exempt from budget and token admission. The guarded request is served and
// still reserved and settled like any other; the check itself takes no
// reservation, wherever the policy sits (the key, the team or the moderation
// alias), and stays in the usage ledger under the caller's key and team.
func TestModerationGuardrailUnderACoveringQuotaPolicyPassesWithoutReservingWithPostgres(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		flags       []string
		policy      config.QuotaPolicy
		chatCovered bool
		output      bool
	}{
		"token ceiling on the caller's key":    {[]string{"tpm_limits"}, config.QuotaPolicy{ID: "guard_tpm", Subject: "key", SubjectID: "test", TPM: 100000}, true, false},
		"input and output checks on the key":   {[]string{"tpm_limits"}, config.QuotaPolicy{ID: "guard_both", Subject: "key", SubjectID: "test", TPM: 100000}, true, true},
		"budget and token ceiling on a team":   {[]string{"tpm_limits", "budget_limits"}, config.QuotaPolicy{ID: "guard_team", Subject: "team", SubjectID: "platform", TPM: 100000, BudgetUSD: "1", BudgetPeriod: "day"}, true, false},
		"token ceiling on the guardrail alias": {[]string{"tpm_limits"}, config.QuotaPolicy{ID: "guard_alias", Subject: "model", SubjectID: "mod", TPM: 100000}, false, false},
		"policy for another key":               {[]string{"tpm_limits"}, config.QuotaPolicy{ID: "guard_other", Subject: "key", SubjectID: "someone_else", TPM: 100000}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			// A store of its own: the quota base is fingerprinted per database.
			db, url := isolatedPostgresStore(t)
			conn, err := pgx.Connect(ctx, url)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(ctx)
			var calls, moderations atomic.Int32
			s := fixture(t, "https://provider.example/v1")
			// An approved rate needs a canonical provider ID.
			s.base.Providers[0].ID = "upstream"
			s.base.Models[0].Targets[0].Provider = "upstream"
			s.base.Keys[0].Team = "platform"
			for _, flag := range append([]string{"guardrails", "durable_usage", "usage_analytics"}, tc.flags...) {
				s.base.Features[flag] = true
			}
			s.base.Models = append(s.base.Models, config.Model{ID: "mod", Capabilities: []string{"moderations"}, Targets: []config.Target{{Provider: "upstream", Model: "omni-moderation-latest"}}})
			s.base.Guardrails = []config.Guardrail{{ID: "moderation", Name: "Moderation", Mode: "block", Provider: &config.GuardrailProvider{Type: "moderation", Model: "mod"}}}
			checks := []string{".guardrail"}
			if tc.output {
				s.base.Guardrails[0].Stages = []string{"input", "output"}
				s.base.Guardrails[0].Refusal = "Withheld."
				checks = append(checks, ".guardrail-output")
			}
			s.base.Storage.DatabaseURLEnv = "TEST_QUOTA_MODERATION_GUARD_DB"
			t.Setenv("TEST_QUOTA_MODERATION_GUARD_DB", url)
			s.base.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{tc.policy}}
			if tc.policy.BudgetUSD != "" {
				// The guarded chat needs an approved rate; the moderation
				// alias has none, which is what used to refuse its check.
				s.base.Quotas.Rates = []config.QuotaRate{{ProviderID: "upstream", Model: "upstream-model", Connection: config.QuotaConnection(s.base.Providers[0]), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "guard-v1"}}
			}
			if err := config.ValidateQuotaConfig(s.base.Quotas); err != nil {
				t.Fatal(err)
			}
			s.SetStore(db, 0)
			if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
				t.Fatal(err)
			}
			if err := s.RefreshControl(ctx); err != nil {
				t.Fatal(err)
			}
			s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				body := `{"id":"chatcmpl-synthetic","model":"upstream-model","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`
				if strings.HasSuffix(r.URL.Path, "/moderations") {
					moderations.Add(1)
					body = `{"id":"modr-synthetic","model":"omni-moderation-latest","results":[{"flagged":false,"categories":{"violence":false},"category_scores":{"violence":0.01}}]}`
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Request: r}, nil
			})
			requestID := "guard-" + tc.policy.ID
			r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"plan a picnic"}]}`))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Authorization", "Bearer "+testToken)
			r.Header.Set("X-Request-Id", requestID)
			got := httptest.NewRecorder()
			s.Handler().ServeHTTP(got, r)
			if got.Code != 200 || calls.Load() != int32(1+len(checks)) || moderations.Load() != int32(len(checks)) || got.Body.String() == "" || strings.Contains(got.Body.String(), "Withheld.") {
				t.Fatalf("guarded chat: %d calls=%d moderations=%d %s", got.Code, calls.Load(), moderations.Load(), got.Body.String())
			}
			if reserved := got.Header().Get("X-Gateway-Quota-Reservation") != ""; reserved != tc.chatCovered {
				t.Fatalf("guarded chat reservation header present=%v, want %v", reserved, tc.chatCovered)
			}
			for _, suffix := range checks {
				var checkReservations int
				if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_reservations WHERE request_id=$1`, requestID+suffix).Scan(&checkReservations); err != nil || checkReservations != 0 {
					t.Fatalf("check %s reserved %d %v", suffix, checkReservations, err)
				}
				// The check stays visible: its usage event names the caller.
				var operation, key, team string
				if err := conn.QueryRow(ctx, `SELECT operation, key_id, team FROM gateway_usage_events WHERE request_id=$1`, requestID+suffix).Scan(&operation, &key, &team); err != nil || operation != "moderations" || key != "test" || team != "platform" {
					t.Fatalf("check %s usage event: %q %q %q %v", suffix, operation, key, team, err)
				}
			}
			var chatReservations, settled int
			if err := conn.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE state='settled') FROM gateway_quota_reservations WHERE request_id=$1`, requestID).Scan(&chatReservations, &settled); err != nil {
				t.Fatal(err)
			}
			want := 0
			if tc.chatCovered {
				want = 1
			}
			if chatReservations != want || settled != want {
				t.Fatalf("guarded chat reservations=%d settled=%d, want %d", chatReservations, settled, want)
			}
		})
	}
}

// The exemption belongs to the guardrail's in-process call alone. A client
// that sends /v1/moderations with anything that could look like the marker
// (headers, body fields, a derived request ID, a loopback address) is still
// refused under a covering policy, and so is an in-process call made for
// another feature (an evaluation, a batch line) that is not the guardrail.
func TestModerationGuardrailQuotaExemptionCannotBeClaimedWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	var calls atomic.Int32
	s := fixture(t, "https://provider.example/v1")
	s.base.Keys[0].Team = "platform"
	s.base.Models[0].Capabilities = []string{"moderations"}
	for _, flag := range []string{"tpm_limits", "budget_limits", "durable_usage", "usage_analytics"} {
		s.base.Features[flag] = true
	}
	s.base.Storage.DatabaseURLEnv = "TEST_QUOTA_MODERATION_FORGE_DB"
	t.Setenv("TEST_QUOTA_MODERATION_FORGE_DB", url)
	s.base.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "forge", Subject: "key", SubjectID: "test", TPM: 100000, BudgetUSD: "1", BudgetPeriod: "day"}}}
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		const verdict = `{"id":"modr-synthetic","model":"omni-moderation-latest","results":[{"flagged":false,"categories":{"violence":false},"category_scores":{"violence":0.01}}]}`
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(verdict)), ContentLength: int64(len(verdict)), Request: r}, nil
	})
	refused := func(t *testing.T, got *httptest.ResponseRecorder) {
		t.Helper()
		if got.Code != 422 || !strings.Contains(got.Body.String(), "quota_profile_unsupported") || calls.Load() != 0 {
			t.Fatalf("claimed exemption: %d calls=%d %s", got.Code, calls.Load(), got.Body.String())
		}
	}
	for name, header := range map[string][2]string{
		"derived guardrail request ID": {"X-Request-Id", "client.guardrail"},
		"guardrail header":             {"X-Gateway-Guardrail-Call", "true"},
		"internal header":              {"X-Gateway-Internal", "true"},
		"loopback forwarding":          {"X-Forwarded-For", "127.0.0.1"},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/v1/moderations", strings.NewReader(`{"model":"public","input":"synthetic","GuardrailCall":true,"guardrail_call":true,"internal":true}`))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Authorization", "Bearer "+testToken)
			r.Header.Set(header[0], header[1])
			r.RemoteAddr = "127.0.0.1:0"
			got := httptest.NewRecorder()
			s.Handler().ServeHTTP(got, r)
			refused(t, got)
		})
	}
	t.Run("in-process call that is not the guardrail", func(t *testing.T) {
		caller := s.base.Keys[0]
		got := s.internalCall(context.Background(), http.MethodPost, "/v1/moderations", []byte(`{"model":"public","input":"synthetic"}`), &caller, "eval.e0")
		refused(t, got)
	})
	t.Run("the marker is never read from configuration or JSON", func(t *testing.T) {
		var fromJSON, fromYAML config.Key
		if err := json.Unmarshal([]byte(`{"id":"k","GuardrailCall":true,"guardrail_call":true}`), &fromJSON); err != nil || fromJSON.GuardrailCall {
			t.Fatalf("JSON set the marker: %+v %v", fromJSON, err)
		}
		if err := yaml.Unmarshal([]byte("id: k\nGuardrailCall: true\nguardrail_call: true\n"), &fromYAML); err != nil || fromYAML.GuardrailCall {
			t.Fatalf("YAML set the marker: %+v %v", fromYAML, err)
		}
		if encoded, _ := json.Marshal(config.Key{ID: "k", GuardrailCall: true}); strings.Contains(strings.ToLower(string(encoded)), "guardrail") {
			t.Fatalf("the marker was serialized: %s", encoded)
		}
	})
}
