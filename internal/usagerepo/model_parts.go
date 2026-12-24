package usagerepo

import (
	"math/big"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// The other models a request reaches through a provider tool that names a
// model. The answer reports each one's usage apart (the Anthropic
// advisor's usage.iterations, the OpenAI image tool's tool_usage), and
// the request's snapshot carries each tool model's rate (PartRates). The
// request is valued as the sum of its own model's cost and every part's,
// each at its own rate. A part without a rate, or that its rate cannot
// price, leaves the whole request unknown, never zero; the parts are kept
// either way, so the request log shows what each model used.

// partSnapshotSuffix is a dated snapshot suffix (-20251001, -2025-10-01).
var partSnapshotSuffix = lazyregexp.New(`^-(\d{4}-\d{2}-\d{2}|\d{8})$`)

// partRate is the snapshot that prices a part: the rate of its kind whose
// model is the reported one, or the one it is a dated snapshot of.
func partRate(rate *RateSnapshot, kind, model string) *RateSnapshot {
	if rate == nil {
		return nil
	}
	for i := range rate.PartRates {
		p := &rate.PartRates[i]
		if p.Kind != kind {
			continue
		}
		if rest, ok := strings.CutPrefix(model, p.Rate.ModelID); ok && (rest == "" || partSnapshotSuffix.MatchString(rest)) {
			r := p.Rate
			// A fixed fee is charged once per request, on its own model.
			r.MarginFixedUSD = ""
			return &r
		}
	}
	return nil
}

func composeModelParts(e UsageEvent, rate *RateSnapshot, v UsageValuation, fallback ...EstimateEvidence) UsageValuation {
	if e.Tokens == nil || len(e.Tokens.ModelParts()) == 0 {
		return v
	}
	known := v.AmountUSD != nil
	total, base, input, output := new(big.Rat), new(big.Rat), new(big.Rat), new(big.Rat)
	add := func(sum *big.Rat, amount *string) bool {
		if amount == nil {
			return false
		}
		r, ok := new(big.Rat).SetString(*amount)
		if ok {
			sum.Add(sum, r)
		}
		return ok
	}
	if known {
		known = add(total, v.AmountUSD)
		if v.InputAmountUSD != nil {
			known = known && add(input, v.InputAmountUSD)
		}
		if v.OutputAmountUSD != nil {
			known = known && add(output, v.OutputAmountUSD)
		}
		if v.BaseAmountUSD != nil {
			known = known && add(base, v.BaseAmountUSD)
		} else {
			known = known && add(base, v.AmountUSD)
		}
	}
	reason := ""
	for _, part := range e.Tokens.ModelParts() {
		t := part.Tokens
		pv := ModelPartValuation{Kind: part.Kind, Model: part.Model, InputTokens: t.Input, OutputTokens: t.Output, CacheRead: t.CacheRead, CacheWrite: t.CacheWrite, CacheWrite1h: t.CacheWrite1h, ImageInput: t.Media.InputImage, ImageOutput: t.Media.OutputImage, State: "unknown"}
		r := partRate(rate, part.Kind, part.Model)
		var valued UsageValuation
		in, out := t.Input, t.Output
		pe := UsageEvent{Status: 200, InputTokens: &in, OutputTokens: &out, Tokens: &t}
		if r != nil && r.Unit == ImageTokenUnit {
			pe.ImageTokens = &ImageTokens{TextInput: t.Input - t.Media.InputImage, ImageInput: t.Media.InputImage, TextOutput: t.Output - t.Media.OutputImage, ImageOutput: t.Media.OutputImage, OutputSplit: true}
		}
		valued = evaluateUsage(pe, r, "")
		if valued.AmountUSD == nil && len(fallback) > 0 {
			evidence := fallback[0]
			evidence.ModelID, evidence.SameModel, evidence.Family, evidence.MediaUnit = part.Model, nil, nil, ""
			if estimate := estimateUsage(pe, r, valued.Reason, evidence); estimate.AmountUSD != nil {
				valued = estimate
			}
		}
		if valued.AmountUSD == nil && r == nil {
			valued.Reason = "tool_model_rate_unavailable"
		}
		if valued.State == ValuationEstimated {
			if v.State != ValuationEstimated {
				v.State, v.Reason = ValuationEstimated, "tool_model_cost_estimate"
			}
			v.Basis = append(v.Basis, valued.Basis...)
		}
		pv.State, pv.Reason, pv.AmountUSD = valued.State, valued.Reason, valued.AmountUSD
		if valued.AmountUSD == nil {
			pv.AmountUSD = nil
			if reason == "" {
				reason = valued.Reason
			}
			known = false
		} else if known {
			partBase := valued.BaseAmountUSD
			if partBase == nil {
				partBase = valued.AmountUSD
			}
			known = add(total, valued.AmountUSD) && add(base, partBase)
			if valued.InputAmountUSD != nil {
				known = known && add(input, valued.InputAmountUSD)
			}
			if valued.OutputAmountUSD != nil {
				known = known && add(output, valued.OutputAmountUSD)
			}
		}
		v.ModelParts = append(v.ModelParts, pv)
	}
	if !known {
		if v.State == "known" || v.State == ValuationEstimated || v.State == "partial" {
			v.State, v.Reason = "unknown", "tool_model_usage_unresolved"
			if reason != "" {
				v.Reason = "tool_model_" + strings.TrimPrefix(reason, "tool_model_")
			}
		}
		v.AmountUSD, v.BaseAmountUSD = nil, nil
		return v
	}
	amount, in, out := total.FloatString(24), input.FloatString(24), output.FloatString(24)
	v.AmountUSD, v.InputAmountUSD, v.OutputAmountUSD = &amount, &in, &out
	v.BaseAmountUSD = nil
	if base.Cmp(total) != 0 {
		b := base.FloatString(24)
		v.BaseAmountUSD = &b
	}
	return v
}
