package gateway

import (
	"context"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Budget settlement and the cost reports are two decisions over two
// rates. The budget settles a request at the operator-approved quota rate
// captured by its reservation; the reports sum the event's valuation, priced
// from the price book with cost adjustments. These cases pin the places where
// the two disagree today for the same request, so a change that makes them
// read one finalized charge has to update this test on purpose.
func TestBudgetAndReportDisagreeForTheSameRequest(t *testing.T) {
	approved := config.QuotaRate{ProviderID: "p", Model: "cheap-m", InputUSDPerMillion: "1", OutputUSDPerMillion: "2"}
	tokens := config.QuotaTokens{Input: 1_000_000}
	budgetUnits, err := config.QuotaTokenCost(approved, tokens)
	if err != nil || config.QuotaUSD(budgetUnits) != "1" {
		t.Fatalf("budget charge %d (%s), err %v", budgetUnits, config.QuotaUSD(budgetUnits), err)
	}
	quota := &quotaRequest{reservation: &store.QuotaReservation{ID: "r", Rate: &approved}, responseValid: true}
	quota.setTokens(tokens)
	in, out := tokens.Input, tokens.Output

	t.Run("retry on the same target", func(t *testing.T) {
		s, c := savingsFixture()
		c.Features["usage_valuation"] = true
		receipt := &durableReceipt{requestContext: context.Background()}
		u := &usageState{model: "cheap", durable: receipt, quota: quota}
		ctx := context.WithValue(context.WithValue(context.Background(), usageContextKey{}, u), configContextKey{}, c)
		// The first send got a 503 and was retried; the second answered.
		for range 2 {
			receipt.attemptStarted()
			s.captureValuation(ctx, "p", "cheap-m", "chat", []byte(`{"messages":[{"role":"user","content":"hi"}]}`))
		}
		receipt.markEnded(true)
		if noAttempt, known := quotaOutcome(u, 200); noAttempt || !known {
			t.Fatalf("budget: noAttempt=%v known=%v, want a known settlement", noAttempt, known)
		}
		rate, reason, _ := u.valuationInputs()
		v := store.EvaluateUsage(store.UsageEvent{Status: 200, InputTokens: &in, OutputTokens: &out, Tokens: &tokens}, rate, reason)
		if v.State != "unknown" || v.Reason != "multiple_upstream_attempts" || v.AmountUSD != nil {
			t.Fatalf("report: %+v, want unknown multiple_upstream_attempts", v)
		}
		// The budget is charged $1; every report that sums known
		// valuations counts $0 for this request.
	})

	t.Run("retry on the same target with charge lines", func(t *testing.T) {
		// With attempt_charge_lines the first send, a provider
		// error, is its own line at zero and the answer is the second; the
		// report agrees with the budget's $1.
		s, c := savingsFixture()
		c.Features["usage_valuation"], c.Features["attempt_charge_lines"] = true, true
		receipt := &durableReceipt{requestContext: context.Background()}
		u := &usageState{model: "cheap", durable: receipt, quota: quota}
		ctx := context.WithValue(context.WithValue(context.Background(), usageContextKey{}, u), configContextKey{}, c)
		for _, status := range []int{503, 200} {
			receipt.attemptStarted()
			s.captureValuation(ctx, "p", "cheap-m", "chat", []byte(`{"messages":[{"role":"user","content":"hi"}]}`))
			u.noteAttemptOutcome(status, nil, false)
		}
		receipt.markEnded(true)
		rate, reason, _ := u.valuationInputs()
		e := store.UsageEvent{Status: 200, InputTokens: &in, OutputTokens: &out, Tokens: &tokens}
		v := u.composeLines(e, store.EvaluateUsage(e, rate, reason))
		if v.State != "known" || v.AmountUSD == nil || *v.AmountUSD != "1.000000000000000000000000" || len(v.Lines) != 2 {
			t.Fatalf("report: %+v", v)
		}
	})

	t.Run("cost adjustments", func(t *testing.T) {
		s, c := savingsFixture()
		c.Features["usage_valuation"], c.Features["cost_adjustments"] = true, true
		c.CostAdjustments.Margins = map[string]config.CostMargin{"p": {Percent: 0.1}}
		receipt := &durableReceipt{requestContext: context.Background()}
		u := &usageState{model: "cheap", durable: receipt, quota: quota}
		ctx := context.WithValue(context.WithValue(context.Background(), usageContextKey{}, u), configContextKey{}, c)
		receipt.attemptStarted()
		s.captureValuation(ctx, "p", "cheap-m", "chat", []byte(`{"messages":[{"role":"user","content":"hi"}]}`))
		receipt.markEnded(true)
		if _, known := quotaOutcome(u, 200); !known {
			t.Fatal("budget: single attempt not settled as known")
		}
		rate, reason, _ := u.valuationInputs()
		v := store.EvaluateUsage(store.UsageEvent{Status: 200, InputTokens: &in, OutputTokens: &out, Tokens: &tokens}, rate, reason)
		if v.State != "known" || v.AmountUSD == nil || *v.AmountUSD != "1.100000000000000000000000" {
			t.Fatalf("report: %+v", v)
		}
		// Same request, same tokens: the budget burns $1 at the approved
		// rate, the reports show $1.10 with the margin.
	})
}
