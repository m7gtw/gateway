package store

import (
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/usagerepo"
)

// A report's dollar total adds only known amounts, and its
// coverage counts (known, partial, unknown, covered by a plan, not valued)
// add up to its requests. The customer usage report and the attribution
// group report had no bucket for a request covered by the person's own
// plan: it was a request in none of the buckets.
func TestMoneyReportsCountEveryValuationStatePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	at := time.Now().UTC().Add(-time.Hour)
	in, out := int64(1000), int64(500)
	amount := func(v string) *string { return &v }
	valuations := []struct {
		id string
		v  *UsageValuation
	}{
		{"known", &UsageValuation{State: "known", Reason: "text_token_estimate", AmountUSD: amount("0.0105"), InputAmountUSD: amount("0.003"), OutputAmountUSD: amount("0.0075")}},
		{"known2", &UsageValuation{State: "known", Reason: "text_token_estimate", AmountUSD: amount("0.25"), InputAmountUSD: amount("0.05"), OutputAmountUSD: amount("0.2")}},
		{"partial", &UsageValuation{State: "partial", Reason: "partial_counters", InputAmountUSD: amount("7")}},
		{"unknown", &UsageValuation{State: "unknown", Reason: "rate_unavailable"}},
		{"covered", &UsageValuation{State: usagerepo.ValuationCovered, Reason: usagerepo.ReasonCoveredBySubscription, ListPriceUSD: amount("9")}},
		{"unvalued", nil},
	}
	for i, c := range valuations {
		e := UsageEvent{At: at, RequestID: "r-" + c.id, TraceID: strings.Repeat("a", 32), Principal: "p", KeyID: "k", Team: "acme", Operation: "chat", Model: "m", Status: 200, InputTokens: &in, OutputTokens: &out,
			CustomerOrg: "org-1", AttributionGroup: "support-bot", AttributionRule: "support-keys", AttributionVersion: 1, AttributionSource: "rule"}
		if c.v == nil {
			if err := s.Record(ctx, e); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := s.RecordValuedUsage(ctx, strings.Repeat("0", 31)+string(rune('a'+i)), e, *c.v); err != nil {
			t.Fatal(c.id, err)
		}
	}
	customers, err := s.CustomerUsage(ctx, CustomerUsageFilter{From: at.Add(-time.Minute), To: at.Add(time.Minute), Team: "acme", By: "org"})
	if err != nil || len(customers.Rows) != 1 {
		t.Fatal(customers, err)
	}
	r := customers.Rows[0]
	if r.Requests != 6 || r.EstimatedUSD != "0.2605" || r.ValuedKnown != 2 || r.ValuedPartial != 1 || r.ValuedUnknown != 1 || r.ValuedCovered != 1 || r.NotValued != 1 || r.ValuedKnown+r.ValuedPartial+r.ValuedUnknown+r.ValuedCovered+r.NotValued != r.Requests {
		t.Fatalf("customer report %+v", r)
	}
	groups, err := s.AttributionGroupReport(ctx, AttributionReportFilter{From: at.Add(-time.Minute), To: at.Add(time.Minute), Team: "acme"})
	if err != nil || len(groups.Groups) != 1 {
		t.Fatal(groups, err)
	}
	g := groups.Groups[0]
	if g.Requests != 6 || g.EstimatedUSD != "0.2605" || g.ValuedCovered != 1 || g.ValuedKnown+g.ValuedPartial+g.ValuedUnknown+g.ValuedCovered+g.NotValued != g.Requests {
		t.Fatalf("attribution report %+v", g)
	}
}
