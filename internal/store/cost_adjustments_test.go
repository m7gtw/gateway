package store

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// The discount applies first, then the margin; the worked
// example ($1.00, 5% off, 10% margin) is $1.045, plus any fixed fee.
func TestCostAdjustmentsOnValuation(t *testing.T) {
	in, out := int64(1_000_000), int64(500_000)
	e := UsageEvent{At: time.Now(), Status: 200, InputTokens: &in, OutputTokens: &out}
	rate := &RateSnapshot{Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "0.6", OutputPerMillion: "0.8"}
	plain := EvaluateUsage(e, rate, "")
	if plain.State != "known" || *plain.AmountUSD != "1.000000000000000000000000" || plain.BaseAmountUSD != nil {
		t.Fatalf("plain %+v", plain)
	}
	adjusted := *rate
	adjusted.DiscountPercent, adjusted.MarginPercent = "0.05", "0.1"
	v := EvaluateUsage(e, &adjusted, "")
	if *v.AmountUSD != "1.045000000000000000000000" || *v.BaseAmountUSD != "1.000000000000000000000000" || *v.InputAmountUSD != *plain.InputAmountUSD {
		t.Fatalf("adjusted %+v", v)
	}
	adjusted.MarginFixedUSD = "0.001"
	if v := EvaluateUsage(e, &adjusted, ""); *v.AmountUSD != "1.046000000000000000000000" {
		t.Fatalf("fixed fee %s", *v.AmountUSD)
	}
	onlyFee := *rate
	onlyFee.MarginFixedUSD = "0.25"
	if v := EvaluateUsage(e, &onlyFee, ""); *v.AmountUSD != "1.250000000000000000000000" {
		t.Fatalf("fee only %s", *v.AmountUSD)
	}
	// Value the measured input and estimated output before applying the adjustments.
	partial := e
	partial.OutputTokens = nil
	partial.EstimatedOutput = 250_000
	if v := EvaluateUsage(partial, &adjusted, ""); v.State != "estimated" || v.Reason != "token_count_estimate" ||
		v.BaseAmountUSD == nil || *v.BaseAmountUSD != "0.800000000000000000000000" ||
		v.AmountUSD == nil || *v.AmountUSD != "0.837000000000000000000000" {
		t.Fatalf("estimated with adjustments %+v", v)
	}
}

func TestCostAdjustmentsExistingSchemaHistoryPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	before := pendingMigrationHistory(t, ctx, s)
	if _, ok := before[93]; !ok {
		t.Fatal("canonical cost schema93 missing")
	}
	var version int64
	if err := s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	value := config.CostAdjustments{Discounts: map[string]float64{"global": 0.125}}
	next, err := s.SetCostAdjustments(WithAuditActor(ctx, "synthetic-author"), &value, version, "cost-write-request")
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := s.ControlSnapshot(ctx)
	if err != nil || snapshot.CostAdjustments == nil || snapshot.CostAdjustments.Discounts["global"] != 0.125 || snapshot.Version != next {
		t.Fatal("existingtable CRUD/snapshot failed")
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, pendingMigrationHistory(t, ctx, s)) {
		t.Fatal("existing migrations changed or new migration invented")
	}
	var actor, request string
	if err := s.pool.QueryRow(ctx, `SELECT actor,request_id FROM gateway_control_audit WHERE action='cost_adjustments.set' AND version=$1`, next).Scan(&actor, &request); err != nil || actor != "synthetic-author" || request != "cost-write-request" {
		t.Fatal("cost mutation lost audit correlation")
	}
	if _, err := s.SetCostAdjustments(ctx, &value, version, "stale"); !errors.Is(err, ErrConflict) {
		t.Fatal("stale update accepted")
	}
	if _, err := s.SetCostAdjustments(ctx, nil, next, "revert"); err != nil {
		t.Fatal(err)
	}
}
