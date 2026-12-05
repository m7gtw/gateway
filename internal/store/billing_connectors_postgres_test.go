package store

import (
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"strings"
	"testing"
	"time"
)

func connectorRow(key string, day int, model string, units int64) config.ConnectorCostRow {
	start := time.Date(2026, 11, day, 0, 0, 0, 0, time.UTC)
	return config.ConnectorCostRow{Key: strings.Repeat(key, 64)[:64], BucketStart: start, BucketEnd: start.Add(24 * time.Hour), Model: model, AmountUnits: units}
}

func connectorFixture() config.BillingConnector {
	return config.BillingConnector{ID: "anthropic-org", Source: config.BillingSourceAnthropicCostReport, AdminKeyEnv: "X", ProviderID: "anthropic", AccountID: "org-main"}
}

func financeVersion(t *testing.T, s *Store) int64 {
	t.Helper()
	var v int64
	if err := s.pool.QueryRow(t.Context(), `SELECT version FROM gateway_quota_finance_state WHERE id=1`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func connectorNet(t *testing.T, s *Store) string {
	t.Helper()
	var net string
	if err := s.pool.QueryRow(t.Context(), `SELECT coalesce(sum(l.amount_units),0)::text FROM gateway_quota_billing_lines l JOIN gateway_quota_billing_imports i ON i.id=l.import_id WHERE i.source='anthropic_cost_connector'`).Scan(&net); err != nil {
		t.Fatal(err)
	}
	return net
}

// A repeated sync imports nothing, a revised amount imports only the
// difference, a withdrawn row returns to zero, the ledger never double
// counts, and a manual paste of the same report cannot overlap.
func TestBillingConnectorSyncCorrectionsPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	c := connectorFixture()
	from, to := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
	sync := func(rows []config.ConnectorCostRow, final time.Time) (ConnectorRun, error) {
		return s.SyncBillingConnector(ctx, ConnectorSync{Connector: c, Connection: strings.Repeat("a", 64), PeriodStart: from, PeriodEnd: to, FinalThrough: final, Pages: 1, SourceSHA256: strings.Repeat("b", 64), Rows: rows}, financeVersion(t, s), "req")
	}
	first := []config.ConnectorCostRow{connectorRow("1", 1, "claude", 1_000_000_000_000), connectorRow("2", 2, "claude", 500_000_000_000), connectorRow("3", 2, "claude", 0)}
	run, err := sync(first, from.Add(24*time.Hour))
	if err != nil || run.State != "imported" || run.NewLines != 3 || run.ImportID == nil {
		t.Fatal(run, err)
	}
	var coverage string
	if err = s.pool.QueryRow(ctx, `SELECT coverage FROM gateway_quota_billing_imports WHERE id=$1`, *run.ImportID).Scan(&coverage); err != nil || coverage != "partial" {
		t.Fatal("a period ending after final_through is provisional", coverage, err)
	}
	if got := connectorNet(t, s); got != "1500000000000" {
		t.Fatal(got)
	}
	if again, err := sync(first, to); err != nil || again.State != "no_change" || again.ImportID != nil {
		t.Fatal("an unchanged report must import nothing", again, err)
	}
	revised := []config.ConnectorCostRow{connectorRow("1", 1, "claude", 1_200_000_000_000), connectorRow("3", 2, "claude", 300_000_000_000)}
	run, err = sync(revised, to)
	if err != nil || run.State != "imported" || run.CorrectedLines != 2 || run.WithdrawnLines != 1 {
		t.Fatal(run, err)
	}
	if got := connectorNet(t, s); got != "1500000000000" {
		t.Fatal("net must equal the latest report exactly (1.2 + 0.3)", got)
	}
	var adjustments int
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_billing_lines WHERE import_id=$1 AND kind='adjustment'`, *run.ImportID).Scan(&adjustments); err != nil || adjustments != 3 {
		t.Fatal("corrections are adjustments, never rewrites", adjustments, err)
	}
	if err = s.pool.QueryRow(ctx, `SELECT coverage FROM gateway_quota_billing_imports WHERE id=$1`, *run.ImportID).Scan(&coverage); err != nil || coverage != "complete_export" {
		t.Fatal(coverage, err)
	}
	if _, err = s.SyncBillingConnector(ctx, ConnectorSync{Connector: c, Connection: strings.Repeat("a", 64), PeriodStart: from, PeriodEnd: to, FinalThrough: to, Pages: 1, SourceSHA256: strings.Repeat("c", 64), Rows: revised}, financeVersion(t, s)-1, "stale"); !errors.Is(err, ErrConflict) {
		t.Fatal("a stale finance version must conflict", err)
	}
	// The manual paste of the same report for an overlapping period is refused.
	manual := config.QuotaBillingImport{ID: "manual_paste", Source: "anthropic_costs", SourceURL: "https://platform.claude.com/docs/en/api/beta/organization/cost_report/retrieve", SourceSHA256: strings.Repeat("d", 64), AccountID: "org-main", PeriodStart: from, PeriodEnd: to, Currency: "USD", Coverage: "partial", Lines: []config.QuotaBillingLine{{ID: "x1", ProviderID: "anthropic", Connection: strings.Repeat("a", 64), UpstreamModel: "claude", Kind: "charge", AmountUSD: "1"}}}
	if _, err = s.ImportQuotaBilling(ctx, manual, financeVersion(t, s), "manual"); !errors.Is(err, ErrConflict) {
		t.Fatal("a manual paste overlapping the connector would double count", err)
	}
	moved := c
	moved.ProviderID = "claude-prod"
	if _, err = s.SyncBillingConnector(ctx, ConnectorSync{Connector: moved, Connection: strings.Repeat("a", 64), PeriodStart: from, PeriodEnd: to, FinalThrough: to, Pages: 1, SourceSHA256: strings.Repeat("e", 64), Rows: revised}, financeVersion(t, s), "moved"); !errors.Is(err, ErrConflict) {
		t.Fatal("re-pointing a connector to another provider must be refused", err)
	}
	credit := []config.ConnectorCostRow{connectorRow("4", 3, "claude", -100_000_000_000)}
	if run, err = s.SyncBillingConnector(ctx, ConnectorSync{Connector: c, Connection: strings.Repeat("a", 64), PeriodStart: to, PeriodEnd: to.Add(24 * time.Hour), FinalThrough: to, Pages: 1, SourceSHA256: strings.Repeat("f", 64), Rows: credit}, financeVersion(t, s), "credit"); err != nil {
		t.Fatal(err)
	}
	var kind string
	if err = s.pool.QueryRow(ctx, `SELECT kind FROM gateway_quota_billing_lines WHERE import_id=$1`, *run.ImportID).Scan(&kind); err != nil || kind != "credit" {
		t.Fatal("a new negative row is a credit", kind, err)
	}
	runs, err := s.ConnectorRuns(ctx, c.ID, 10)
	if err != nil || len(runs) != 4 {
		t.Fatal(runs, err)
	}
	// The reconciliation sees two covered, final days with provider charges
	// and no gateway traffic: provider_only, never a fabricated match.
	rec, err := s.FinanceReconciliation(ctx, "anthropic", from, to.Add(48*time.Hour))
	if err != nil || len(rec.Days) != 4 || rec.Days[0].State != ReconProviderOnly || rec.Days[1].State != ReconProviderOnly || rec.Days[2].State != ReconProvisional || rec.Days[3].State != ReconNotImported {
		t.Fatalf("%+v %v", rec, err)
	}
	if *rec.Days[0].ProviderChargedUSD != "1.2" || rec.Days[0].DifferenceUSD != nil {
		t.Fatal(rec.Days[0])
	}
}
