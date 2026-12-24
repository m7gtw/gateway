package gateway

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// TestDurableRecoveryKeepsTheRequestPostgres: a request whose process
// died before its usage was written stays in the request log once recovery
// marks its receipt indeterminate with an estimated amount and a failed
// status. A second pass adds nothing; a late real observation
// replaces the placeholder.
func TestDurableRecoveryKeepsTheRequestPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	e := valuationEvent("platform")
	e.Organization, e.ProjectID, e.KeyCreatedBy = "receipt-org", "receipt-project", "receipt-creator"
	id := corekit.RandomHex(16)
	attempt := valuationAttempt{model: "synthetic", inputPayload: []byte(`{"input":"hello"}`),
		rate: &store.RateSnapshot{Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "2"}}
	estimate := attempt.recoveryEstimate()
	if estimate == nil {
		t.Fatal("the priced request must have recovery evidence")
	}
	if err := db.BeginDurableUsage(ctx, id, e, estimate); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `UPDATE gateway_durable_usage SET lease_until=clock_timestamp()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	row := func() (n int, status int, input *int64, valuation, basis, amount, rateID string) {
		t.Helper()
		if err := conn.QueryRow(ctx, `
SELECT count(*),coalesce(max(e.status),0),max(e.input_tokens),coalesce(max(v.state),''),
       coalesce(max(array_to_string(v.basis,' ')),''),coalesce(max(v.amount_usd)::text,''),coalesce(max(v.rate_snapshot_id),'')
FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id
WHERE e.internal_event_id=$1 AND e.request_id=$2 AND e.trace_id=$3 AND e.team=$4
  AND e.organization_id=$5 AND e.project_id=$6 AND e.key_id=$7 AND e.key_created_by=$8`,
			id, e.RequestID, e.TraceID, e.Team, e.Organization, e.ProjectID, e.KeyID, e.KeyCreatedBy,
		).Scan(&n, &status, &input, &valuation, &basis, &amount, &rateID); err != nil {
			t.Fatal(err)
		}
		return
	}
	for pass := 0; pass < 2; pass++ {
		if _, err := db.ReconcileDurableUsage(ctx, 10); err != nil {
			t.Fatal(err)
		}
		if n, status, input, valuation, basis, amount, rateID := row(); n != 1 || status != 502 || input != nil || valuation != "estimated" || !strings.Contains(basis, "token_count_estimate") || amount != "0.000001000000000000000000" || len(rateID) != 64 {
			t.Fatalf("pass %d: rows %d status %d input %v valuation %q basis %q amount %q rate %q", pass, n, status, input, valuation, basis, amount, rateID)
		}
	}
	final := store.EvaluateUsage(e, attempt.rate, "")
	if err := db.FinalizeDurableUsage(ctx, id, e, &final, false); err != nil {
		t.Fatal(err)
	}
	if n, status, input, state, basis, amount, rateID := row(); n != 1 || status != e.Status ||
		input == nil || *input != *e.InputTokens || state != "known" || basis != "" ||
		amount != "0.000140000000000000000000" || len(rateID) != 64 {
		t.Fatalf("late observation: rows %d status %d input %v state %q basis %q amount %q rate %q", n, status, input, state, basis, amount, rateID)
	}

	// Receipts created before admission estimates can also lose the serving
	// target. Compare published prices without treating missing usage as zero.
	s := fixture(t, "http://127.0.0.1:1", "http://127.0.0.1:2")
	s.SetStore(db, 0)
	cfg := s.config.Load()
	cfg.Features["usage_valuation"] = true
	for i := range cfg.PriceBook {
		if cfg.PriceBook[i].ProviderID == "b" {
			cfg.PriceBook[i].InputPerMillion = "4"
			cfg.PriceBook[i].EffectiveFrom = "2002-01-01T00:00:00Z"
		}
	}
	id = corekit.RandomHex(16)
	if err := db.BeginDurableUsage(ctx, id, e, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `UPDATE gateway_durable_usage SET accepted_at='2001-01-01',lease_until='2001-01-01' WHERE internal_event_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if n, err := db.ReconcileDurableUsage(ctx, 10); err != nil || n != 1 {
		t.Fatalf("legacy recovery=%d %v", n, err)
	}
	for pass := 0; pass < 2; pass++ {
		s.backfillValuationPrices(ctx)
		if n, status, input, state, basis, amount, rateID := row(); n != 1 || status != 502 ||
			input != nil || state != "estimated" || amount != "0.000004000000000000000000" || len(rateID) != 64 ||
			!strings.Contains(basis, "durable_outcome_indeterminate") || !strings.Contains(basis, "One input token assumed") ||
			!strings.Contains(basis, "Current published price") {
			t.Fatalf("legacy recovery pass %d: rows %d status %d input %v state %q basis %q amount %q rate %q",
				pass, n, status, input, state, basis, amount, rateID)
		}
	}
	var audits int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit WHERE action='valuation.backfill'`).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("legacy recovery audit entries=%d %v", audits, err)
	}
	if err := db.FinalizeDurableUsage(ctx, id, e, &final, false); err != nil {
		t.Fatal(err)
	}
	if n, status, input, state, basis, amount, _ := row(); n != 1 || status != e.Status || input == nil ||
		*input != *e.InputTokens || state != "known" || basis != "" || amount != "0.000140000000000000000000" {
		t.Fatalf("late legacy observation: rows %d status %d input %v state %q basis %q amount %q", n, status, input, state, basis, amount)
	}
}
