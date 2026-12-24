package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// On PostgreSQL: GET /api/admin/requests/{id} carries the request's
// valuation and charge lines (no rates) for a session with analytics:read
// and usage_valuation, only inside the session's scope.
func TestRequestLookupCarriesItsValuationPostgres(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(503)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, chargeLineAnswer)
	}))
	defer upstream.Close()
	s, db, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	editLiveConfig(s, func(c *config.Config) {
		for _, flag := range []string{"usage_valuation", "manual_price_catalog", "inference_retries", "durable_usage", "attempt_charge_lines"} {
			c.Features[flag] = true
		}
		c.PriceBook = []config.ManualPrice{{ProviderID: "a", ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
		c.Models[0].Retry = &config.RetryPolicy{MaxAttempts: 2, InitialBackoff: "10ms", MaxBackoff: "20ms"}
	})
	if err := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); err != nil {
		t.Fatal(err)
	}
	chargeLineCall(t, s)
	now := time.Now()
	report, err := db.UsageValuations(context.Background(), store.Filter{From: now.Add(-time.Hour), To: now.Add(time.Hour)}, 0, 10)
	if err != nil || len(report.Items) != 1 {
		t.Fatal(err, len(report.Items))
	}
	id := report.Items[0].RequestID
	type lookup struct {
		RequestID string `json:"request_id"`
		Valuation *struct {
			State       string            `json:"state"`
			AmountUSD   *string           `json:"amount_usd"`
			ChargeLines []json.RawMessage `json:"charge_lines"`
		} `json:"valuation"`
	}
	read := func(cookie string) (int, lookup, string) {
		t.Helper()
		got := adminGet(s, "/api/admin/requests/"+id, cookie)
		var out lookup
		_ = json.Unmarshal(got.Body.Bytes(), &out)
		return got.Code, out, got.Body.String()
	}
	code, out, raw := read(admin)
	if code != 200 || out.RequestID != id || out.Valuation == nil || out.Valuation.State != "known" || out.Valuation.AmountUSD == nil || !strings.HasPrefix(*out.Valuation.AmountUSD, "1.0000") || len(out.Valuation.ChargeLines) != 2 {
		t.Fatal("admin lookup", code, raw)
	}
	if strings.Contains(raw, `"rate"`) {
		t.Fatal("rate disclosed", raw)
	}
	// Charge lines need their flag; the valuation does not.
	editLiveConfig(s, func(c *config.Config) { c.Features["attempt_charge_lines"] = false })
	if _, out, raw = read(admin); out.Valuation == nil || len(out.Valuation.ChargeLines) != 0 {
		t.Fatal("lines with the flag off", raw)
	}
	// Another team's viewer does not find the request at all.
	var team store.Team
	_ = json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Other team"}`).Body.Bytes(), &team)
	_, viewer := namedConsoleUser(t, s, admin, csrf, "team_viewer", team.ID)
	if code, _, raw = read(viewer); code != 404 {
		t.Fatal("other team's request", code, raw)
	}
	// Valuation off: the lookup reads as before, with no valuation member.
	editLiveConfig(s, func(c *config.Config) { c.Features["usage_valuation"] = false })
	if code, out, raw = read(admin); code != 200 || out.Valuation != nil || strings.Contains(raw, `"valuation"`) {
		t.Fatal("valuation with the flag off", raw)
	}
	// The store scopes the valuation by team in SQL as well.
	if _, err := db.RequestValuation(context.Background(), id, []string{team.ID}); err == nil {
		t.Fatal("scoped valuation read another team's request")
	}
}

func TestValuationBackfillSkipsMismatchAndPartialPostgres(t *testing.T) {
	s, db, _ := ownershipFixture(t, "http://localhost:1/v1")
	editLiveConfig(s, func(c *config.Config) { c.Features["usage_valuation"] = true })
	input, output := int64(1_000_000), int64(100_000)
	rate := &store.RateSnapshot{ProviderID: "a", ModelID: "upstream-model",
		Unit: "per_million_text_tokens", Currency: "USD", InputPerMillion: "1", OutputPerMillion: "2"}
	cases := []struct {
		reason, state, wantState string
	}{
		{"response_model_mismatch", "unknown", "unknown"},
		{"partial_counters", "partial", "partial"},
		{"cache_price_unavailable", "unknown", "unknown"},
		{"media_token_unpriced", "unknown", "unknown"},
		{"rate_unavailable", "unknown", "estimated"},
	}
	for i, tc := range cases {
		event := store.UsageEvent{At: time.Now().UTC(), RequestID: tc.reason, Team: "platform",
			Operation: "chat", Model: "public", Provider: "a", Status: 200, InputTokens: &input, OutputTokens: &output}
		if err := db.RecordValuedUsage(t.Context(), fmt.Sprintf("%032x", i+1), event,
			store.UsageValuation{State: tc.state, Reason: tc.reason, Rate: rate}); err != nil {
			t.Fatal(err)
		}
	}
	s.backfillValuationPrices(t.Context())
	for _, tc := range cases {
		row, err := db.RequestValuation(t.Context(), tc.reason, nil)
		if err != nil || row.State != tc.wantState || tc.wantState != "estimated" && (row.AmountUSD != nil || row.Revaluation != nil) {
			t.Errorf("%s: want %s, got %+v (%v)", tc.reason, tc.wantState, row, err)
		}
	}
}

func TestAdminUsageRevaluePostgres(t *testing.T) {
	s, db, admin := ownershipFixture(t, "http://localhost:1/v1")
	csrf := strings.Split(admin, ".")[1]
	editLiveConfig(s, func(c *config.Config) {
		c.Features["usage_valuation"] = true
		c.Features["usage_revaluation"] = true
		c.Features["manual_price_catalog"] = true
		c.PriceBook = nil
	})
	before := time.Now().UTC().Add(-time.Minute)
	// Historical unpriced rows predate the refusal of new unpriced requests.
	const requestID = "historical-unpriced"
	proof := &store.RevaluationProof{Model: "upstream-model", Connection: config.QuotaConnection(s.config.Load().Providers[0]),
		Tokens: config.QuotaTokens{Input: 1_000_000}}
	event := store.UsageEvent{At: time.Now().UTC(), RequestID: requestID, Team: "platform",
		Operation: "chat", Model: "public", Provider: "a", Status: 200}
	if err := db.RecordValuedUsage(t.Context(), fmt.Sprintf("%032x", 1), event,
		store.UsageValuation{State: "unknown", Reason: "rate_unavailable", RevaluationProof: proof}); err != nil {
		t.Fatal(err)
	}
	after := time.Now().UTC().Add(time.Minute)
	input := revalueInput{From: before.Format(time.RFC3339Nano), To: after.Format(time.RFC3339Nano), Model: "public"}
	report, err := db.UsageValuations(t.Context(), store.Filter{From: before, To: after}, 0, 10)
	if err != nil || len(report.Items) != 1 || report.Items[0].Reason != "rate_unavailable" {
		t.Fatalf("original record %+v %v", report.Items, err)
	}
	const backfilledID = "historical-backfilled"
	backfilled := event
	backfilled.RequestID = backfilledID
	inputTokens, outputTokens := int64(1_000_000), int64(0)
	backfilled.InputTokens, backfilled.OutputTokens = &inputTokens, &outputTokens
	if err := db.RecordValuedUsage(t.Context(), fmt.Sprintf("%032x", 2), backfilled, store.UsageValuation{
		State: "unknown", Reason: "rate_unavailable", RevaluationProof: proof,
		Rate: &store.RateSnapshot{ProviderID: "a", ModelID: proof.Model, Connection: proof.Connection,
			Unit: "per_million_text_tokens", Currency: "USD", InputPerMillion: "2", OutputPerMillion: "2"},
	}); err != nil {
		t.Fatal(err)
	}
	s.backfillValuationPrices(t.Context())
	estimate, err := db.RequestValuation(t.Context(), backfilledID, nil)
	if err != nil || estimate.State != "estimated" || estimate.AmountUSD == nil ||
		*estimate.AmountUSD != "2.000000000000000000000000" || estimate.Revaluation == nil {
		t.Fatalf("backfilled estimate %+v %v", estimate, err)
	}
	const endpoint = "/api/v1/admin/valuation/revalue"
	post := func(path, cookie, token string, in revalueInput, status int, code string) store.RevalueResult {
		t.Helper()
		body, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		w := adminProviderRequest(s, "POST", path, cookie, token, string(body))
		if w.Code != status || code != "" && !strings.Contains(w.Body.String(), `"code":"`+code+`"`) {
			t.Fatalf("%s got %d %s, want %d %s", path, w.Code, w.Body.String(), status, code)
		}
		var result store.RevalueResult
		if w.Code == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["usage_revaluation"] = false })
	post(endpoint+"/preview", admin, csrf, input, 404, "feature_disabled")
	post(endpoint, admin, csrf, input, 404, "feature_disabled")
	price := func(amount string) {
		editLiveConfig(s, func(c *config.Config) {
			c.Features["usage_revaluation"] = true
			c.PriceBook = []config.ManualPrice{{ProviderID: "a", ModelID: "upstream-model",
				InputPerMillion: amount, OutputPerMillion: "2", EffectiveFrom: "2000-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
		})
	}
	price("1")
	post(endpoint+"/preview", admin, "", input, 403, "forbidden")
	bad := input
	bad.From = "bad date"
	post(endpoint+"/preview", admin, csrf, bad, 422, "invalid_scope")
	post(endpoint, admin, csrf, input, 422, "invalid_scope")
	preview := post(endpoint+"/preview", admin, csrf, input, 200, "")
	if preview.Count != 2 || preview.TotalUSD == nil || *preview.TotalUSD != "2.000000000000000000000000" ||
		preview.Added != 0 || preview.Changed != 0 {
		t.Fatalf("preview %+v", preview)
	}
	changedScope := input
	changedScope.Model, changedScope.Fingerprint = "another-alias", preview.Fingerprint
	post(endpoint, admin, csrf, changedScope, 409, "stale_preview")
	price("3")
	input.Fingerprint = preview.Fingerprint
	post(endpoint, admin, csrf, input, 409, "stale_preview")
	if row, err := db.RequestValuation(t.Context(), requestID, nil); err != nil || row.State != "unknown" || row.AmountUSD != nil {
		t.Fatalf("preview or stale apply wrote %+v %v", row, err)
	}
	input.Fingerprint = ""
	preview = post(endpoint+"/preview", admin, csrf, input, 200, "")
	input.Fingerprint = preview.Fingerprint
	if applied := post(endpoint, admin, csrf, input, 200, ""); applied.Changed != 2 || applied.Added != 0 {
		t.Fatalf("apply %+v", applied)
	}
	row, err := db.RequestValuation(t.Context(), requestID, nil)
	if err != nil || row.State != "known" || row.AmountUSD == nil || *row.AmountUSD != "3.000000000000000000000000" ||
		row.Rate == nil || row.Rate.Source != "manual" || row.Revaluation == nil || row.Revaluation.OriginalReason != "rate_unavailable" {
		t.Fatalf("repriced row %+v %v", row, err)
	}
	post(endpoint, admin, csrf, input, 409, "stale_preview")
	upgraded, err := db.RequestValuation(t.Context(), backfilledID, nil)
	if err != nil || upgraded.State != "known" || upgraded.AmountUSD == nil ||
		*upgraded.AmountUSD != "3.000000000000000000000000" || upgraded.Revaluation == nil ||
		upgraded.Revaluation.OriginalState != "estimated" || upgraded.Revaluation.OriginalAmountUSD == nil ||
		*upgraded.Revaluation.OriginalAmountUSD != *estimate.AmountUSD {
		t.Fatalf("upgraded estimate %+v %v", upgraded, err)
	}
	input.Fingerprint = ""
	if again := post(endpoint+"/preview", admin, csrf, input, 200, ""); again.Count != 0 || again.TotalUSD != nil {
		t.Fatalf("known valuations remained eligible: %+v", again)
	}

	team, err := db.CreateTeam(t.Context(), "Revaluation Test Team", "create-second-team")
	if err != nil {
		t.Fatal(err)
	}
	otherTeam, err := db.CreateTeam(t.Context(), "Revaluation Outside Team", "create-other-team")
	if err != nil {
		t.Fatal(err)
	}
	_, viewer := namedConsoleUser(t, s, admin, csrf, "team_viewer", team.ID)
	input.Fingerprint = ""
	post(endpoint+"/preview", viewer, cookieCSRF(viewer), input, 403, "role_forbidden")
	_, teamAdmin := namedConsoleUser(t, s, admin, csrf, "team_admin", team.ID)
	teamCSRF := cookieCSRF(teamAdmin)
	proof = &store.RevaluationProof{Model: "upstream-model", Connection: config.QuotaConnection(s.config.Load().Providers[0]),
		Tokens: config.QuotaTokens{Input: 100, Output: 100}}
	for i, id := range []string{team.ID, otherTeam.ID} {
		e := store.UsageEvent{At: time.Now().UTC(), RequestID: fmt.Sprintf("scoped-%d", i), Team: id, Organization: config.DefaultOrganizationID,
			Operation: "chat", Model: "public", Provider: "a", Status: 200}
		if err := db.RecordValuedUsage(t.Context(), fmt.Sprintf("%032x", i+100), e,
			store.UsageValuation{State: "unknown", Reason: "rate_unavailable", RevaluationProof: proof}); err != nil {
			t.Fatal(err)
		}
	}
	input.Team = otherTeam.ID
	post(endpoint+"/preview", teamAdmin, teamCSRF, input, 403, "team_forbidden")
	input.Team = team.ID
	preview = post(endpoint+"/preview", teamAdmin, teamCSRF, input, 200, "")
	if preview.Count != 1 {
		t.Fatalf("team preview %+v", preview)
	}
	input.Fingerprint = preview.Fingerprint
	post(endpoint, teamAdmin, teamCSRF, input, 200, "")
	if row, err := db.RequestValuation(t.Context(), "scoped-1", nil); err != nil || row.State != "unknown" {
		t.Fatalf("team apply wrote outside scope: %+v %v", row, err)
	}
}

func TestResolveUsageRevaluationPrefersExactHistoricalManualRate(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	provider := config.Provider{ID: "local", Protocol: "openai", BaseURL: "https://example.com/v1"}
	snapshot := "model-2026-11-30"
	entry := func(model, amount string) config.ManualPrice {
		return config.ManualPrice{ProviderID: provider.ID, ModelID: model,
			InputPerMillion: amount, OutputPerMillion: "2", EffectiveFrom: "2026-11-01T00:00:00Z", SourceURL: "https://example.com/prices"}
	}
	c := &config.Config{Providers: []config.Provider{provider}, Features: map[string]bool{"manual_price_catalog": true},
		PriceBook: []config.ManualPrice{entry(snapshot, "10")}}
	candidate := store.RevalueCandidate{Event: store.UsageEvent{At: at, Operation: "chat", Provider: provider.ID, Model: "public", Status: 200},
		State: "unknown", Reason: "response_model_mismatch",
		Proof: &store.RevaluationProof{Model: snapshot, Connection: config.QuotaConnection(provider), Tokens: config.QuotaTokens{Input: 1_000_000}}}
	history := store.RevaluePriceRevision{Version: 5, Prices: []config.ManualPrice{entry("model", "1"), entry(snapshot, "4")}}
	v, source, revision := resolveRevaluation(c, candidate, history, nil, at.Add(time.Hour))
	if v.AmountUSD == nil || *v.AmountUSD != "4.000000000000000000000000" || source != "manual_history" || revision != 5 {
		t.Fatalf("historical price %+v %s %d", v, source, revision)
	}
	history.Prices = history.Prices[:1]
	v, source, revision = resolveRevaluation(c, candidate, history, nil, at.Add(time.Hour))
	if v.AmountUSD == nil || *v.AmountUSD != "10.000000000000000000000000" || source != "manual_current" || revision != 0 {
		t.Fatalf("current price %+v %s %d", v, source, revision)
	}
	c.PriceBook = history.Prices
	if v, _, _ := resolveRevaluation(c, candidate, history, nil, at.Add(time.Hour)); v.AmountUSD != nil {
		t.Fatalf("priced a snapshot at its alias rate %+v", v)
	}
}
