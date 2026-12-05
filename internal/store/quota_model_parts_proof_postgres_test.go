package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// A request that reached another model through a provider tool (the
// advisor, the image tool) is charged for that model wherever its
// stored measurement settles it, not only on the request path. Before, the
// measurement proof kept no parts, so an operator's reconciliation (and the
// recovery of an interrupted single charge) settled the reservation at the
// main model's cost alone and gave the parts' hold back.
func TestModelPartsSurviveTheMeasurementProofPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	connection := strings.Repeat("a", 64)
	q := hierarchyQuota(config.QuotaPolicy{ID: "team_budget", Subject: "team", SubjectID: "acme", BudgetUSD: "100", BudgetPeriod: "lifetime"})
	q.Rates = append(q.Rates, config.QuotaRate{ProviderID: "provider", Model: "advisor-model", Connection: connection, InputUSDPerMillion: "4", OutputUSDPerMillion: "20", Revision: "parts"})
	if err := config.ValidateQuotaConfig(q); err != nil {
		t.Fatal(err)
	}
	reserve := func() string {
		t.Helper()
		a := hierarchyAdmission("k_one", "acme")
		a.HierarchicalQuotasEnabled = false
		a.Parts = []QuotaPart{{Kind: "advisor", ProviderID: "provider", UpstreamModel: "advisor-model", Connection: connection, InputTokens: 100_000, OutputTokens: 10_000}}
		r, err := s.ReserveQuota(ctx, q, a)
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	// Main model: 200,000 input at $1/M = $0.20. Advisor: 50,000 input at
	// $4/M plus 1,000 output at $20/M = $0.22. The request costs $0.42.
	tokens := config.QuotaTokens{Input: 200_000, Output: 100, Parts: &config.QuotaModelParts{List: []config.QuotaModelPart{{Kind: "advisor", Model: "advisor-model", Tokens: config.QuotaTokens{Input: 50_000, Output: 1_000}}}}}
	const want = int64(420_000_000_000)
	settled := func(id string) (string, int64) {
		t.Helper()
		var state string
		var units *int64
		if err := s.pool.QueryRow(ctx, `SELECT state,actual_units FROM gateway_quota_reservations WHERE id=$1`, id).Scan(&state, &units); err != nil {
			t.Fatal(err)
		}
		if units == nil {
			return state, -1
		}
		return state, *units
	}

	// On the request path: measured and settled with its parts.
	direct := reserve()
	if err := s.RecordQuotaTokenMeasurement(ctx, direct, tokens, "", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.SettleQuotaTokens(ctx, direct, &tokens, true, false); err != nil {
		t.Fatal(err)
	}
	if state, units := settled(direct); state != "settled" || units != want {
		t.Fatalf("request path: %s %d, want settled %d", state, units, want)
	}
	before := hierarchyCounter(t, s, "team", "acme", "lifetime")

	// Measured, left unknown, then reconciled by an operator from the
	// stored measurement: the same amount, parts included.
	held := reserve()
	if err := s.RecordQuotaTokenMeasurement(ctx, held, tokens, "", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.SettleQuotaTokens(ctx, held, &tokens, false, false); err != nil {
		t.Fatal(err)
	}
	var fingerprint string
	if err := s.pool.QueryRow(ctx, `SELECT fingerprint FROM gateway_quota_measurements WHERE id=$1`, held).Scan(&fingerprint); err != nil {
		t.Fatal(err)
	}
	var version int64
	if err := s.pool.QueryRow(ctx, `SELECT version FROM gateway_quota_finance_state WHERE id=1`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReconcileQuotaReservation(ctx, QuotaReconcileInput{ID: "parts-proof-reconcile", ReservationID: held, MeasurementFingerprint: fingerprint, Version: version}, "money-test"); err != nil {
		t.Fatal(err)
	}
	if state, units := settled(held); state != "settled" || units != want {
		t.Fatalf("reconciled: %s %d, want settled %d", state, units, want)
	}
	if got := hierarchyCounter(t, s, "team", "acme", "lifetime") - before; got != want {
		t.Fatalf("the budget moved by %d for the reconciled request, want %d", got, want)
	}
	assertQuotaLedgerConserved(t, s, "both settlements")

	// A proof too large for its table (64 parts with every category) is
	// refused as a measurement, so the reservation is held unknown at its
	// reserved amount, never settled without the parts that did not fit.
	many := config.QuotaTokens{Input: 200_000, Output: 100, Parts: &config.QuotaModelParts{}}
	for range 64 {
		many.Parts.List = append(many.Parts.List, config.QuotaModelPart{Kind: "advisor", Model: "advisor-model-2026-01-01", Tokens: config.QuotaTokens{Input: 99_999, Output: 9_999, CacheRead: 9_999, CacheWrite: 9_999, CacheWrite1h: 9_999}})
	}
	large := reserve()
	if err := s.RecordQuotaTokenMeasurement(ctx, large, many, "", nil); !errors.Is(err, ErrQuotaProfile) {
		t.Fatal("an oversized proof:", err)
	}
	if err := s.SettleQuotaTokens(ctx, large, &many, false, false); err != nil {
		t.Fatal(err)
	}
	if state, units := settled(large); state != "unknown" || units != -1 {
		t.Fatalf("oversized proof: %s %d, want unknown and held", state, units)
	}
	assertQuotaLedgerConserved(t, s, "an oversized proof held unknown")
}
