package usagerepo

import "math/big"

// ChargeLine is one provider send of a request
// (attempt_charge_lines): its target, what came back, and its own
// valuation. A line is immutable once recorded with its usage event.
type ChargeLine struct {
	Attempt  int    `json:"attempt"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	// Outcome is answered, provider_error (the provider answered an error
	// status), transport_failure (no answer: a timeout, a dropped
	// connection) or unmeasured_answer (an answer the gateway refused or
	// could not measure, such as a buffered body to a stream request).
	Outcome      string        `json:"outcome"`
	Status       *int          `json:"status,omitempty"`
	Final        bool          `json:"final"`
	State        string        `json:"state"`
	Reason       string        `json:"reason"`
	Basis        []string      `json:"basis,omitempty"`
	AmountUSD    *string       `json:"amount_usd"`
	InputTokens  *int64        `json:"input_tokens,omitempty"`
	OutputTokens *int64        `json:"output_tokens,omitempty"`
	Rate         *RateSnapshot `json:"rate,omitempty"`
}

// Line outcomes.
const (
	LineAnswered         = "answered"
	LineProviderError    = "provider_error"
	LineTransportFailure = "transport_failure"
	LineUnmeasured       = "unmeasured_answer"
)

// EarlierLine values a send that a later send replaced. A refusal before
// any work (a client error status other than 408, 503 unavailable or 529
// overloaded) is known at zero; any other error status (500, 502, 504,
// 408...) may come after the model generated, and like a send that got no
// answer or an answer that was not measured it is unknown, with its own
// reason, never estimated.
func EarlierLine(provider, model, outcome string, status *int, rate *RateSnapshot) ChargeLine {
	l := ChargeLine{Provider: provider, Model: model, Outcome: outcome, Status: status, Rate: rate, State: "unknown"}
	switch outcome {
	case LineProviderError:
		if status == nil || !RefusedBeforeWork(*status) {
			l.Reason = "provider_error_unproven"
			break
		}
		zero := "0"
		l.State, l.Reason, l.AmountUSD = "known", "provider_error_not_billed", &zero
	case LineTransportFailure:
		l.Reason = "attempt_outcome_unknown"
	default:
		l.Outcome, l.Reason = LineUnmeasured, "answer_not_measured"
	}
	return l
}

// RefusedBeforeWork says an error status proves the provider refused the
// send before doing work it bills.
func RefusedBeforeWork(status int) bool {
	return status >= 400 && status < 500 && status != 408 || status == 503 || status == 529
}

// EstimateEarlierLine values an attempt that may have done work.
func EstimateEarlierLine(provider, model, outcome string, status *int, rate *RateSnapshot, event UsageEvent, evidence EstimateEvidence) ChargeLine {
	line := EarlierLine(provider, model, outcome, status, rate)
	if line.AmountUSD == nil {
		estimated := EvaluateUsageWithEvidence(event, rate, line.Reason, evidence)
		line.State, line.Reason, line.AmountUSD, line.Rate, line.Basis = estimated.State, estimated.Reason, estimated.AmountUSD, estimated.Rate, estimated.Basis
	}
	return line
}

// ComposeAttempts is the request valuation over its sends: the final send
// valued as before, and every earlier send as its own line. The request is
// known, at the sum of its lines, when every line is known; partial when
// only an earlier send is unknown (the lines keep what is known); and the
// final send's own state otherwise. Lines are numbered in send order.
func ComposeAttempts(final UsageValuation, earlier []ChargeLine, last ChargeLine) UsageValuation {
	if len(earlier) == 0 {
		return final
	}
	last.Final, last.State, last.Reason, last.AmountUSD, last.Basis = true, final.State, final.Reason, final.AmountUSD, final.Basis
	if last.AmountUSD == nil {
		// A line is known with its amount or unknown: a partial answer
		// (some counters missing) has no amount to add.
		last.State, last.AmountUSD = "unknown", nil
	}
	if last.Rate == nil || last.State == ValuationEstimated {
		last.Rate = final.Rate
	}
	v := final
	v.Lines = make([]ChargeLine, 0, len(earlier)+1)
	v.Lines = append(v.Lines, earlier...)
	v.Lines = append(v.Lines, last)
	for i := range v.Lines {
		v.Lines[i].Attempt = i + 1
	}
	if final.AmountUSD == nil {
		return v
	}
	total, ok := new(big.Rat).SetString(*final.AmountUSD)
	if !ok {
		v.State, v.Reason, v.AmountUSD = "unknown", "invalid_amount", nil
		return v
	}
	for _, l := range earlier {
		if l.AmountUSD == nil {
			v.State, v.Reason, v.AmountUSD, v.InputAmountUSD, v.OutputAmountUSD, v.BaseAmountUSD = "partial", "attempt_unknown", nil, nil, nil, nil
			return v
		}
		amount, ok := new(big.Rat).SetString(*l.AmountUSD)
		if !ok {
			v.State, v.Reason, v.AmountUSD = "unknown", "invalid_amount", nil
			return v
		}
		total.Add(total, amount)
		if l.State == ValuationEstimated {
			if v.State != ValuationEstimated {
				v.State, v.Reason = ValuationEstimated, "attempt_cost_estimate"
			}
			v.Basis = append(append([]string(nil), v.Basis...), l.Basis...)
		}
	}
	sum := total.FloatString(24)
	v.AmountUSD = &sum
	return v
}
