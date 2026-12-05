package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The budget charge sits beside the estimate, and the
// consistency check names the cause of each difference: the same rate
// agrees; a different price book price is "rate"; a margin is "margin"; a
// request without a price has only its budget side known.
func TestBudgetChargeBesideTheEstimatePostgres(t *testing.T) {
	u := &dialectUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"model-1","choices":[{"index":0,"message":{"role":"assistant","content":"Hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`)
	}))
	t.Cleanup(u.srv.Close)
	db, url := isolatedPostgresStore(t)
	s := quotaServer(t, u, "chat", "openai", db, url, quotaMatrixBase(t, u, false))
	for _, flag := range []string{"usage_valuation", "single_charge_settlement", "budget_charge_reports", "manual_price_catalog"} {
		s.base.Features[flag] = true
	}
	price := func(input string) []config.ManualPrice {
		return []config.ManualPrice{{ProviderID: "up-openai", ModelID: "model-1", InputPerMillion: input, OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
	}
	send := func() {
		t.Helper()
		validatorReload(t, s)
		if got := sendIngress(s, "POST", "/v1/chat/completions", singleChargeBody); got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
	}
	// The approved rate is $1 input and $2 output per million.
	s.base.PriceBook = price("1")
	send()
	s.base.PriceBook = price("3")
	send()
	s.base.PriceBook = price("1")
	s.base.Features["cost_adjustments"] = true
	s.base.CostAdjustments.Margins = map[string]config.CostMargin{"up-openai": {Percent: 0.1}}
	send()
	s.base.Features["cost_adjustments"] = false
	s.base.CostAdjustments.Margins = nil
	s.base.PriceBook = nil
	send()

	ctx := context.Background()
	now := time.Now()
	f := store.Filter{From: now.Add(-time.Hour), To: now.Add(time.Hour), BudgetCharges: true}
	report, err := db.ChargeConsistency(ctx, f, s.base.ChargeAccounting.ConsistencyToleranceUnits())
	if err != nil {
		t.Fatal(err)
	}
	got := report.Totals
	if got.Events != 4 || got.Linked != 4 || got.Consistent != 1 || got.Rate != 1 || got.Margin != 1 || got.OnlyBudgetKnown != 1 || got.OnlyEstimateKnown != 0 || got.Unlinked != 0 {
		t.Fatalf("totals %+v", got)
	}
	// Both sides known on three requests: budget 3 x $0.00002; estimate
	// $0.00002 + $0.00004 + $0.000022.
	if got.BudgetChargedUSD != "0.00006" || got.EstimatedUSD != "0.000082" {
		t.Fatalf("sums %s budget, %s estimate", got.BudgetChargedUSD, got.EstimatedUSD)
	}
	if len(report.Windows) != 1 || report.Windows[0].Events != 4 || len(report.EstimateUnknownReasons) != 1 || report.EstimateUnknownReasons[0].Reason != "rate_unavailable" {
		t.Fatalf("windows %+v, reasons %+v", report.Windows, report.EstimateUnknownReasons)
	}

	valuations, err := db.UsageValuations(ctx, f, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if valuations.BudgetCharge == nil || valuations.BudgetCharge.ChargedUSD != "0.00008" || valuations.BudgetCharge.Charged != 4 || valuations.BudgetCharge.Held != 0 {
		t.Fatalf("valuation budget side %+v", valuations.BudgetCharge)
	}
	for _, item := range valuations.Items {
		if item.BudgetCharge == nil || item.BudgetCharge.State != "settled" || item.BudgetCharge.AmountUSD == nil || *item.BudgetCharge.AmountUSD != "0.00002" {
			t.Fatalf("item budget charge %+v", item.BudgetCharge)
		}
	}
	// Without the flag the reports read as before.
	f.BudgetCharges = false
	if valuations, err = db.UsageValuations(ctx, f, 0, 10); err != nil || valuations.BudgetCharge != nil || valuations.Items[0].BudgetCharge != nil {
		t.Fatalf("flag off: %+v %v", valuations.BudgetCharge, err)
	}
	// The group and customer reports carry the budget side too.
	attribution, err := db.AttributionGroupReport(ctx, store.AttributionReportFilter{From: f.From, To: f.To, BudgetCharges: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range attribution.Groups {
		if g.BudgetCharge == nil {
			t.Fatalf("group without budget side %+v", g)
		}
	}
	if _, err = db.CustomerUsage(ctx, store.CustomerUsageFilter{From: f.From, To: f.To, Team: "charge-team", By: "day", BudgetCharges: true}); err != nil {
		t.Fatal(err)
	}
	// A team filter scopes the comparison before any reservation is read.
	other := f
	other.BudgetCharges, other.Team = true, "someone-else"
	if scoped, err := db.ChargeConsistency(ctx, other, 0); err != nil || scoped.Totals.Events != 0 {
		t.Fatalf("another team saw %+v %v", scoped.Totals, err)
	}
}

// Residual scenarios on PostgreSQL: (a) the reservation is held
// while the estimate is known, and the check says only the estimate is
// known; (b) a provider-charge reconciliation moves the
// counters to the invoice, and the check names reconciliation as the
// cause of the difference.
func TestBudgetChargeHeldAndReconciledPostgres(t *testing.T) {
	u := &dialectUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"model-1","choices":[{"index":0,"message":{"role":"assistant","content":"Hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`)
	}))
	t.Cleanup(u.srv.Close)
	db, url := isolatedPostgresStore(t)
	s := quotaServer(t, u, "chat", "openai", db, url, quotaMatrixBase(t, u, false))
	for _, flag := range []string{"usage_valuation", "single_charge_settlement", "budget_charge_reports", "manual_price_catalog"} {
		s.base.Features[flag] = true
	}
	s.base.PriceBook = []config.ManualPrice{{ProviderID: "up-openai", ModelID: "model-1", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
	validatorReload(t, s)
	conn := reviewQuotaConnection(t, url)
	ctx := context.Background()
	// The database refuses every quota measurement: the single charge
	// fails, the fallback records the event and its known estimate, and
	// the separate settlement cannot prove the usage, so the reservation
	// stays held at its reserved amount.
	inject(t, conn, "gateway_quota_measurements", "BEFORE INSERT", "true")
	if got := sendIngress(s, "POST", "/v1/chat/completions", singleChargeBody); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	uninject(t, conn, "gateway_quota_measurements")
	now := time.Now()
	f := store.Filter{From: now.Add(-time.Hour), To: now.Add(time.Hour), BudgetCharges: true}
	tolerance := s.base.ChargeAccounting.ConsistencyToleranceUnits()
	check := func(stage string, want func(store.ChargeConsistencyWindow) bool) store.ChargeConsistencyWindow {
		t.Helper()
		report, err := db.ChargeConsistency(ctx, f, tolerance)
		if err != nil {
			t.Fatal(err)
		}
		if !want(report.Totals) {
			t.Fatalf("%s: %+v", stage, report.Totals)
		}
		return report.Totals
	}
	check("held while reserved", func(w store.ChargeConsistencyWindow) bool {
		return w.Events == 1 && w.Linked == 1 && w.OnlyEstimateKnown == 1 && w.Consistent+w.Rate+w.Margin+w.Reconciliation+w.OnlyBudgetKnown+w.NeitherKnown == 0
	})
	// The worker holds it as unknown: still only the estimate is known.
	expire(t, conn)
	age(t, conn)
	if n := resume(t, db); n != 1 {
		t.Fatalf("worker resumed %d", n)
	}
	check("held as unknown", func(w store.ChargeConsistencyWindow) bool { return w.OnlyEstimateKnown == 1 })
	valuations, err := db.UsageValuations(ctx, f, 0, 10)
	if err != nil || len(valuations.Items) != 1 || valuations.Items[0].BudgetCharge == nil || valuations.Items[0].BudgetCharge.State != "held" || valuations.Items[0].BudgetCharge.HeldUSD == nil || valuations.BudgetCharge.Held != 1 {
		t.Fatalf("held item %+v %v", valuations, err)
	}

	// (b) The provider's invoice for that request is imported and the
	// charge reconciled: the budget now carries the invoice amount.
	var reservation string
	if err = conn.QueryRow(ctx, `SELECT quota_reservation_id FROM gateway_durable_usage`).Scan(&reservation); err != nil {
		t.Fatal(err)
	}
	if err = db.RecordQuotaProviderReceipt(ctx, reservation, "req-native-charge"); err != nil {
		t.Fatal(err)
	}
	provider := s.base.Providers[0]
	statement := config.QuotaBillingImport{ID: "statement_charge", Source: "provider_export", SourceURL: "https://billing.example.test/export", SourceSHA256: strings.Repeat("c", 64), AccountID: "account-one", PeriodStart: now.UTC().Add(-24 * time.Hour), PeriodEnd: now.UTC().Add(24 * time.Hour), Currency: "USD", Coverage: "partial",
		Lines: []config.QuotaBillingLine{{ID: "line-charge", ProviderID: provider.ID, Connection: config.QuotaConnection(provider), UpstreamModel: "model-1", InferenceID: reservation, ProviderRequestID: "req-native-charge", Kind: "charge", AmountUSD: "0.000030"}}}
	imported, err := db.ImportQuotaBilling(ctx, statement, 0, "import-charge")
	if err != nil || imported.Matched != 1 {
		t.Fatalf("import %+v %v", imported, err)
	}
	if _, err = db.ReconcileQuotaCharge(ctx, store.QuotaChargeReconcileInput{ID: "charge_charge", ImportID: statement.ID, LineID: "line-charge", SourceSHA256: statement.SourceSHA256, Version: imported.Version, Confirmation: "ATTEST_PROVIDER_CHARGE_USD_ONLY"}, "reconcile-charge"); err != nil {
		t.Fatal(err)
	}
	if got := reviewQuotaUsed(t, conn, "key", "month"); got != 30_000_000 {
		t.Fatalf("budget counter %d, want the invoice", got)
	}
	totals := check("reconciled", func(w store.ChargeConsistencyWindow) bool {
		return w.Reconciliation == 1 && w.OnlyEstimateKnown == 0 && w.Consistent == 0 && w.Rate == 0 && w.Margin == 0
	})
	if totals.BudgetChargedUSD != "0.00003" || totals.EstimatedUSD != "0.00002" {
		t.Fatalf("sums %s budget, %s estimate", totals.BudgetChargedUSD, totals.EstimatedUSD)
	}
	if valuations, err = db.UsageValuations(ctx, f, 0, 10); err != nil || valuations.Items[0].BudgetCharge.State != "reconciled" || *valuations.Items[0].BudgetCharge.AmountUSD != "0.00003" {
		t.Fatalf("reconciled item %+v %v", valuations.Items[0].BudgetCharge, err)
	}
}
