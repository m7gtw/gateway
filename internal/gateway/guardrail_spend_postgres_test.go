package gateway

import (
	"context"
	"math/big"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// TestGuardrailSpendApartPostgres: on a synthetic run, the spend of
// model-backed guardrail checks (helper calls of kind guardrail) and of
// judges (origin evaluation) reads as their own lines in the Cost report,
// apart from the application's spend and from other helpers, and the lines
// add up to the selection's known total. Another team's guardrail spend
// never enters the selection.
func TestGuardrailSpendApartPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	ctx := context.Background()
	at := time.Now().UTC().Add(-time.Hour)
	// At 1.25 USD/M input and 2.5 USD/M output (valuationRate):
	// 100 in + 20 out = 0.000175; 400 in + 0 out = 0.0005; 800 in + 40 out = 0.0011.
	record := func(team, origin, helperKind, parent string, in, out int64, priced bool) {
		t.Helper()
		e := valuationEvent(team)
		e.At, e.RequestID = at, corekit.RandomHex(8)
		e.InputTokens, e.OutputTokens = &in, &out
		e.Origin, e.HelperKind, e.ParentRequestID = origin, helperKind, parent
		rate := valuationRate()
		if !priced {
			rate = nil // a moderation check with no price model: unknown, never zero
		}
		if err := db.RecordValuedUsage(ctx, corekit.RandomHex(16), e, store.EvaluateUsage(e, rate, "")); err != nil {
			t.Fatal(err)
		}
	}
	record("acme", "app", "", "", 100, 20, true)                    // the client request
	record("acme", "app", "", "", 100, 20, true)                    // another client request
	record("acme", "helper", "guardrail", "req-1", 400, 0, true)    // a guardrail check valued through a priced model (no current path: moderation has no price model)
	record("acme", "helper", "guardrail", "req-2", 400, 0, true)    // and another
	record("acme", "helper", "guardrail", "req-2", 50, 0, false)    // an LLM moderation check, unpriced
	record("acme", "helper", "summary", "req-1", 100, 20, true)     // a different helper
	record("acme", "evaluation", "", "", 800, 40, true)             // a judge
	record("globex", "helper", "guardrail", "req-9", 800, 40, true) // another team's guardrail spend

	f := store.Filter{From: at.Add(-time.Minute), To: at.Add(time.Minute), Team: "acme", OriginBreakdown: true}
	v, err := db.UsageValuations(ctx, f, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	line := func(lines []store.ValuationBreakdown, name string) store.ValuationBreakdown {
		t.Helper()
		for _, l := range lines {
			if l.Name == name {
				return l
			}
		}
		t.Fatalf("no %s line in %+v", name, lines)
		return store.ValuationBreakdown{}
	}
	amount := func(l store.ValuationBreakdown) string {
		if l.KnownAmountUSD == nil {
			return "<nil>"
		}
		r, ok := new(big.Rat).SetString(*l.KnownAmountUSD)
		if !ok {
			return "bad:" + *l.KnownAmountUSD
		}
		return r.FloatString(6)
	}
	guardrail := line(v.ByHelperKind, "guardrail")
	if amount(guardrail) != "0.001000" || guardrail.Coverage.Events != 3 || guardrail.Coverage.Known != 2 || guardrail.Coverage.Unknown != 1 {
		t.Fatalf("guardrail spend line %s %+v", amount(guardrail), guardrail.Coverage)
	}
	if summary := line(v.ByHelperKind, "summary"); amount(summary) != "0.000175" || summary.Coverage.Events != 1 {
		t.Fatalf("summary line %s %+v", amount(summary), summary.Coverage)
	}
	if app := line(v.ByOrigin, "app"); amount(app) != "0.000350" || app.Coverage.Events != 2 {
		t.Fatalf("application line includes other spend: %s %+v", amount(app), app.Coverage)
	}
	if judge := line(v.ByOrigin, "evaluation"); amount(judge) != "0.001100" || judge.Coverage.Events != 1 {
		t.Fatalf("judge line %s %+v", amount(judge), judge.Coverage)
	}
	if helper := line(v.ByOrigin, "helper"); helper.Coverage.Events != 4 {
		t.Fatalf("helper line %+v", helper.Coverage)
	}
	if v.Coverage.Events != 7 || amount(store.ValuationBreakdown{KnownAmountUSD: v.KnownAmountUSD}) != "0.002625" {
		t.Fatalf("selection total %v %+v", amount(store.ValuationBreakdown{KnownAmountUSD: v.KnownAmountUSD}), v.Coverage)
	}
	// The helper filter reads the guardrail spend alone.
	f.Origin, f.HelperKind = "helper", "guardrail"
	only, err := db.UsageValuations(ctx, f, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if only.Coverage.Events != 3 || amount(store.ValuationBreakdown{KnownAmountUSD: only.KnownAmountUSD}) != amount(guardrail) {
		t.Fatalf("guardrail-only selection %v %+v", only.KnownAmountUSD, only.Coverage)
	}
}
