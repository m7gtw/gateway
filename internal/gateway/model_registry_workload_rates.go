package gateway

import (
	"math/big"
	"slices"
)

type registryWorkloadRate struct {
	Applicable, HasRate, Conflict bool
	Input, Output, UnitPrice      string
}

func registryNativeBaseRate(offer registryOffer, parameter string, units ...string) (string, bool) {
	for _, p := range offer.Prices {
		if p.Currency != "USD" || p.Parameter != parameter || p.Condition != "" || !slices.Contains(units, p.Unit) {
			continue
		}
		if _, known := registryComparableAmount(p.Amount); known {
			return p.Amount, true
		}
	}
	return "", false
}
func registryPerMillion(rate string) string {
	value, _ := new(big.Rat).SetString(rate)
	return exactQuoteDecimal(new(big.Rat).Mul(value, big.NewRat(1000000, 1)))
}
func registryWorkloadRates(offer registryOffer, unit string) registryWorkloadRate {
	out := registryWorkloadRate{}
	if unit == "per_million_text_tokens" {
		input, knownInput := registryNativeBaseRate(offer, "input_cost_per_token", "per_token")
		output, knownOutput := registryNativeBaseRate(offer, "output_cost_per_token", "per_token")
		out.HasRate = knownInput || knownOutput
		out.Applicable = slices.Contains([]string{"chat", "responses", "completion", "embedding"}, offer.Mode) || out.HasRate && slices.Contains([]string{"evaluation", "rerank", "decisions"}, offer.Mode)
		if knownInput {
			out.Input = registryPerMillion(input)
		}
		if knownOutput {
			out.Output = registryPerMillion(output)
		} else if knownInput && offer.Mode == "embedding" {
			out.Output = "0"
		}
		return out
	}
	for _, profile := range mediaRates {
		if offer.Mode != profile.mode || unit != profile.unit {
			continue
		}
		out.Applicable = true
		for _, parameter := range profile.fields {
			var units []string
			switch parameter {
			case "output_cost_per_image":
				units = []string{"per_image"}
			case "input_cost_per_character":
				units = []string{"per_character"}
			case "input_cost_per_second":
				units = []string{"per_second"}
			case "output_cost_per_second":
				units = []string{"per_second"}
			case "output_cost_per_video_per_second":
				units = []string{"per_video_second"}
			}
			if rate, known := registryNativeBaseRate(offer, parameter, units...); known {
				if out.HasRate && out.UnitPrice != rate {
					left, _ := new(big.Rat).SetString(out.UnitPrice)
					right, _ := new(big.Rat).SetString(rate)
					out.Conflict = left.Cmp(right) != 0
				}
				if !out.HasRate {
					out.UnitPrice = rate
				}
				out.HasRate = true
			}
		}
		return out
	}
	return out
}
func registryWorkloadCompatibility(offer registryOffer, rate registryWorkloadRate, workload registryAppliedWorkload) (string, []string) {
	if !rate.Applicable {
		return "not_applicable", []string{"declared_mode_or_rate_unit_not_applicable"}
	}
	if workload.Unit != "per_million_text_tokens" {
		quantity, _ := new(big.Rat).SetString(workload.Quantity)
		if quantity.Sign() > 0 {
			return "unknown", []string{"scalar_media_limits_not_in_base_profile"}
		}
		return "compatible", []string{}
	}
	if slices.Contains([]string{"embedding", "rerank"}, offer.Mode) && workload.OutputTokens != "0" {
		return "incompatible", []string{"declared_input_only_profile_has_requested_output"}
	}
	unknown := []string{}
	exceeded := []string{}
	for _, part := range []struct{ count, parameter string }{{workload.InputTokens, "max_input_tokens"}, {workload.OutputTokens, "max_output_tokens"}} {
		count, _ := new(big.Int).SetString(part.count, 10)
		if count.Sign() == 0 {
			continue
		}
		limit, known := offer.Limits[part.parameter]
		if !known {
			unknown = append(unknown, "unpublished_"+part.parameter)
			continue
		}
		if count.Cmp(big.NewInt(limit)) > 0 {
			exceeded = append(exceeded, "exceeds_published_"+part.parameter)
		}
	}
	if len(exceeded) > 0 {
		return "incompatible", exceeded
	}
	if len(unknown) > 0 {
		return "unknown", unknown
	}
	return "compatible", []string{}
}
