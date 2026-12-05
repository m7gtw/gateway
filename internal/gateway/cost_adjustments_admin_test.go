package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func costAdjustmentsRequest(s *Server, method, cookie, csrf, body string) *httptest.ResponseRecorder {
	return adminProviderRequest(s, method, "/api/admin/cost-adjustments", cookie, csrf, body)
}

// Discounts and margins have a read/write API: the YAML is the base, a PUT
// writes a versioned override applied to every replica on refresh, DELETE
// reverts, a stale version or an invalid block is refused, and the
// valuation reads the override.
func TestCostAdjustmentsOverrideRoundTripPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, databaseURL := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	csrf := strings.Split(cookie, ".")[1]
	t.Setenv("TEST_CA_DATABASE_URL", databaseURL)
	s.base.Storage.DatabaseURLEnv = "TEST_CA_DATABASE_URL"
	base := s.base
	base.Features["cost_adjustments"] = true
	base.Features["usage_valuation"] = true
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	read := func() map[string]any {
		t.Helper()
		got := costAdjustmentsRequest(s, "GET", cookie, "", "")
		if got.Code != 200 {
			t.Fatalf("get=%d %s", got.Code, got.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(got.Body.Bytes(), &out)
		return out
	}
	first := read()
	if first["source"] != "default" {
		t.Fatalf("initial source: %v", first)
	}
	// Empty maps are answered, not left out: the console read them as missing.
	if raw := costAdjustmentsRequest(s, "GET", cookie, "", "").Body.String(); !strings.Contains(raw, `"cost_adjustments":{"discounts":{},"margins":{}}`) || !strings.Contains(raw, `"base":{"discounts":{},"margins":{}}`) {
		t.Fatalf("empty adjustments: %s", raw)
	}
	version := int64(first["version"].(float64))
	provider := base.Providers[0].ID
	body := `{"version":` + jsonInt(version) + `,"cost_adjustments":{"discounts":{"global":0.1},"margins":{"` + provider + `":{"percent":0.2,"fixed_usd":0.01}}}}`
	if got := costAdjustmentsRequest(s, "PUT", cookie, csrf, body); got.Code != http.StatusNoContent {
		t.Fatalf("put=%d %s", got.Code, got.Body.String())
	}
	after := read()
	if after["source"] != "console" {
		t.Fatalf("source after put: %v", after)
	}
	discount, percent, fixed := s.config.Load().CostAdjustmentsFor(provider)
	if discount != "0.1" || percent != "0.2" || fixed != "0.01" {
		t.Fatalf("valuation does not read the override: %s %s %s", discount, percent, fixed)
	}
	// A stale version, an unknown provider and an out-of-range discount
	// are refused; CSRF is required.
	if got := costAdjustmentsRequest(s, "PUT", cookie, csrf, body); got.Code != http.StatusConflict {
		t.Fatalf("stale version=%d", got.Code)
	}
	version = int64(after["version"].(float64))
	for _, bad := range []string{`{"discounts":{"nobody":0.1}}`, `{"discounts":{"global":1}}`, `{"margins":{"global":{"percent":11}}}`} {
		if got := costAdjustmentsRequest(s, "PUT", cookie, csrf, `{"version":`+jsonInt(version)+`,"cost_adjustments":`+bad+`}`); got.Code != 422 {
			t.Fatalf("%s accepted: %d %s", bad, got.Code, got.Body.String())
		}
	}
	if got := costAdjustmentsRequest(s, "PUT", cookie, "", body); got.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF=%d", got.Code)
	}
	// The override names a provider the YAML no longer has (a replica
	// rolled out without it): refresh and boot do not fail, only that entry
	// is left out, GET says so, and DELETE still reverts.
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, `UPDATE gateway_cost_adjustments_override SET body='{"discounts":{"removed-provider":0.3,"global":0.02}}'::jsonb; UPDATE gateway_control_state SET version=version+1`); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatalf("a stale override must not fail the refresh: %v", err)
	}
	stale := read()
	if stale["source"] != "console" || !strings.Contains(fmt.Sprint(stale["override_ignored"]), "removed-provider") {
		t.Fatalf("stale override: %v", stale)
	}
	if d, _, _ := s.config.Load().CostAdjustmentsFor(provider); d != "0.02" {
		t.Fatalf("the valid global entry must keep applying: %q", d)
	}
	version = int64(stale["version"].(float64))
	if got := costAdjustmentsRequest(s, "DELETE", cookie, csrf, `{"version":`+jsonInt(version)+`}`); got.Code != http.StatusNoContent {
		t.Fatalf("delete=%d %s", got.Code, got.Body.String())
	}
	if read()["source"] != "default" {
		t.Fatal("revert did not restore the YAML")
	}
	if d, _, _ := s.config.Load().CostAdjustmentsFor(provider); d != "" {
		t.Fatalf("reverted discount still applied: %s", d)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["cost_adjustments"] = false })
	if got := costAdjustmentsRequest(s, "GET", cookie, "", ""); got.Code != 404 {
		t.Fatalf("disabled flag=%d", got.Code)
	}
}

func TestCostAdjustmentsCanonicalInputsAndReplicaVersionPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	db, dsn := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	defer s.CloseIdleConnections()
	csrf := strings.Split(cookie, ".")[1]
	s.base.Features["cost_adjustments"], s.base.Features["usage_valuation"] = true, true
	s.base.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "approved_policy", Subject: "key", SubjectID: "test", TPM: 1000, BudgetUSD: "1", BudgetPeriod: "day"}}, Rates: []config.QuotaRate{{ProviderID: "approved_provider", Model: s.base.Models[0].Targets[0].Model, Connection: config.QuotaConnection(s.base.Providers[0]), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "approved_v1"}}}
	s.base.Storage.DatabaseURLEnv = "TEST_CA_CANONICAL_DB"
	t.Setenv("TEST_CA_CANONICAL_DB", dsn)
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	approvedBefore := s.config.Load().Quotas
	s2 := New(s.base, nil)
	defer s2.CloseIdleConnections()
	s2.SetStore(db, 0)
	for _, raw := range []string{`{"Version":0,"cost_adjustments":{}}`, `{"version":0,"cost_adjustments":{},"version":0}`, `{"version":0,"Cost_adjustments":{}}`, `{"version":0,"cost_adjustments":{"Discounts":{}}}`, `{"version":0,"cost_adjustments":{"discounts":{"global":null}}}`} {
		if got := costAdjustmentsRequest(s, "PUT", cookie, csrf, raw); got.Code != 400 {
			t.Fatalf("noncanonical input=%d", got.Code)
		}
	}
	version := s.version.Load()
	payload := fmt.Sprintf(`{"version":%d,"cost_adjustments":{"discounts":{"global":0.05}}}`, version)
	start := make(chan struct{})
	results := make(chan int, 2)
	for range 2 {
		go func() { <-start; results <- costAdjustmentsRequest(s, "PUT", cookie, csrf, payload).Code }()
	}
	close(start)
	a, b := <-results, <-results
	if !(a == 204 && b == 409 || a == 409 && b == 204) {
		t.Fatalf("optimistic concurrency %d/%d", a, b)
	}
	if err := s2.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	if d, _, _ := s2.config.Load().CostAdjustmentsFor(s.base.Providers[0].ID); d != "0.05" {
		t.Fatal("second replica did not apply advisory policy")
	}
	oldRate := &store.RateSnapshot{Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "1", DiscountPercent: "0.1"}
	in, out := int64(1000000), int64(0)
	event := store.UsageEvent{Status: 200, InputTokens: &in, OutputTokens: &out}
	before := store.EvaluateUsage(event, oldRate, "")
	if err := s2.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	after := store.EvaluateUsage(event, oldRate, "")
	if before.AmountUSD == nil || after.AmountUSD == nil || *before.AmountUSD != *after.AmountUSD || oldRate.DiscountPercent != "0.1" {
		t.Fatal("historical immutable rate changed")
	}
	// Neither the policy nor this control update alters an approved quota rate.
	if !reflect.DeepEqual(approvedBefore, s.config.Load().Quotas) {
		t.Fatal("advisory adjustments altered approved quota configuration")
	}
}
