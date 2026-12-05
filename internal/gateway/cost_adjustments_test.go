package gateway

import (
	"context"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The adjustments in force when the request goes out are captured
// in the rate snapshot, so a later change never rewrites past events.
func TestCaptureValuationRecordsCostAdjustments(t *testing.T) {
	s, c := savingsFixture()
	c.Features["usage_valuation"], c.Features["cost_adjustments"] = true, true
	c.CostAdjustments.Discounts = map[string]float64{"global": 0.05}
	c.CostAdjustments.Margins = map[string]config.CostMargin{"p": {Percent: 0.1, FixedUSD: 0.001}}
	u := &usageState{model: "cheap"}
	ctx := context.WithValue(context.WithValue(context.Background(), usageContextKey{}, u), configContextKey{}, c)
	s.captureValuation(ctx, "p", "cheap-m", "chat", []byte(`{"messages":[{"role":"user","content":"hi"}]}`))
	if u.valuation == nil || u.valuation.rate == nil {
		t.Fatalf("no rate captured: %+v", u.valuation)
	}
	r := u.valuation.rate
	if r.DiscountPercent != "0.05" || r.MarginPercent != "0.1" || r.MarginFixedUSD != "0.001" {
		t.Fatalf("adjustments %+v", r)
	}
	in, out := int64(1_000_000), int64(0)
	v := store.EvaluateUsage(store.UsageEvent{Status: 200, InputTokens: &in, OutputTokens: &out}, r, "")
	// $1 at 5% off, then 10% margin and a $0.001 fee.
	if *v.AmountUSD != "1.046000000000000000000000" || *v.BaseAmountUSD != "1.000000000000000000000000" {
		t.Fatalf("amount %s base %v", *v.AmountUSD, v.BaseAmountUSD)
	}
	c.Features["cost_adjustments"] = false
	u2 := &usageState{model: "cheap"}
	ctx = context.WithValue(context.WithValue(context.Background(), usageContextKey{}, u2), configContextKey{}, c)
	s.captureValuation(ctx, "p", "cheap-m", "chat", []byte(`{"messages":[{"role":"user","content":"hi"}]}`))
	if r := u2.valuation.rate; r.DiscountPercent != "" || r.MarginPercent != "" || r.MarginFixedUSD != "" {
		t.Fatalf("flag off still adjusts %+v", r)
	}
}
