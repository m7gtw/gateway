package usagerepo

import (
	"strings"
	"testing"
)

func TestComposeAttemptsSumsOnlyKnownLines(t *testing.T) {
	amount := func(s string) *string { return &s }
	final := UsageValuation{State: "known", Reason: "text_token_estimate", AmountUSD: amount("1.5"), InputAmountUSD: amount("1"), OutputAmountUSD: amount("0.5")}
	status := 503
	errLine := EarlierLine("a", "m", LineProviderError, &status, nil)
	lost := EarlierLine("a", "m", LineTransportFailure, nil, nil)
	odd := EarlierLine("a", "m", "something_else", nil, nil)
	if odd.Outcome != LineUnmeasured || odd.State != "unknown" || odd.Reason != "answer_not_measured" {
		t.Fatalf("an unrecognized outcome was not unknown: %+v", odd)
	}
	last := ChargeLine{Provider: "b", Model: "m", Outcome: LineAnswered}

	if v := ComposeAttempts(final, nil, last); v.Lines != nil || v.AmountUSD == nil || *v.AmountUSD != "1.5" {
		t.Fatalf("one send changed: %+v", v)
	}
	v := ComposeAttempts(final, []ChargeLine{errLine, errLine}, last)
	if v.State != "known" || v.AmountUSD == nil || *v.AmountUSD != "1.500000000000000000000000" || len(v.Lines) != 3 || v.Lines[2].Attempt != 3 || !v.Lines[2].Final || v.Lines[0].Final {
		t.Fatalf("known: %+v", v)
	}
	v = ComposeAttempts(final, []ChargeLine{errLine, lost}, last)
	if v.State != "partial" || v.Reason != "attempt_unknown" || v.AmountUSD != nil || v.InputAmountUSD != nil || len(v.Lines) != 3 || v.Lines[2].AmountUSD == nil || *v.Lines[2].AmountUSD != "1.5" {
		t.Fatalf("partial: %+v", v)
	}
	rate := &RateSnapshot{Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "4", OutputPerMillion: "8"}
	estimated := EstimateEarlierLine("a", "m", LineTransportFailure, nil, rate, UsageEvent{}, EstimateEvidence{})
	v = ComposeAttempts(final, []ChargeLine{errLine, estimated}, last)
	if v.State != ValuationEstimated || v.AmountUSD == nil || *v.AmountUSD != "1.500004000000000000000000" ||
		len(v.Lines) != 3 || v.Lines[1].State != ValuationEstimated || !strings.Contains(strings.Join(v.Lines[1].Basis, " "), "attempt_outcome_unknown") {
		t.Fatalf("priced earlier send with an indeterminate outcome: %+v", v)
	}
	unknown := UsageValuation{State: "unknown", Reason: "rate_unavailable"}
	v = ComposeAttempts(unknown, []ChargeLine{errLine}, last)
	if v.State != "unknown" || v.Reason != "rate_unavailable" || len(v.Lines) != 2 || v.Lines[1].State != "unknown" || v.Lines[1].AmountUSD != nil {
		t.Fatalf("unknown final: %+v", v)
	}
	partial := UsageValuation{State: "partial", Reason: "partial_counters", InputAmountUSD: amount("1")}
	if v = ComposeAttempts(partial, []ChargeLine{errLine}, last); v.State != "partial" || len(v.Lines) != 2 || v.Lines[1].State != "unknown" || v.Lines[1].AmountUSD != nil {
		t.Fatalf("a partial final line is not unknown: %+v", v)
	}
	for code, refused := range map[int]bool{400: true, 404: true, 429: true, 503: true, 529: true, 408: false, 500: false, 502: false, 504: false} {
		if l := EarlierLine("a", "m", LineProviderError, &code, nil); (l.State == "known") != refused {
			t.Fatalf("status %d: %+v", code, l)
		}
	}
	bad := errLine
	bad.AmountUSD = amount("NaN")
	if v = ComposeAttempts(final, []ChargeLine{bad}, last); v.State != "unknown" || v.AmountUSD != nil {
		t.Fatalf("invalid amount summed: %+v", v)
	}
}
