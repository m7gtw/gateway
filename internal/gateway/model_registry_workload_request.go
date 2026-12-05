package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
)

type registryWorkloadRequest struct {
	Models        []string
	AllModels     bool
	Estimate      costEstimateRequest
	Limit, Offset int
}
type registryAppliedWorkload struct {
	Unit           string `json:"unit"`
	InputTokens    string `json:"input_tokens,omitempty"`
	OutputTokens   string `json:"output_tokens,omitempty"`
	Quantity       string `json:"quantity,omitempty"`
	RequestsPerDay string `json:"requests_per_day"`
}

func decodeRegistryWorkload(w http.ResponseWriter, r *http.Request) (registryWorkloadRequest, bool) {
	out := registryWorkloadRequest{Limit: 50, Estimate: costEstimateRequest{Source: "cost_map"}}
	invalid := func() (registryWorkloadRequest, bool) {
		problem(w, 400, "invalid_request", "Invalid public workload selection, profile or quantities")
		return registryWorkloadRequest{}, false
	}
	raw, ok := readAdminJSONObject(w, r, 16<<10)
	if !ok {
		return out, false
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for key, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return invalid()
		}
		switch key {
		case "models":
			if json.Unmarshal(value, &out.Models) != nil || len(out.Models) < 1 || len(out.Models) > 6 {
				return invalid()
			}
			seen := map[string]bool{}
			for _, id := range out.Models {
				if !registryIDPattern.MatchString(id) || seen[id] {
					return invalid()
				}
				seen[id] = true
			}
		case "all_models":
			if json.Unmarshal(value, &out.AllModels) != nil {
				return invalid()
			}
		case "limit":
			if json.Unmarshal(value, &out.Limit) != nil || out.Limit < 1 || out.Limit > 200 {
				return invalid()
			}
		case "offset":
			if json.Unmarshal(value, &out.Offset) != nil || out.Offset < 0 || out.Offset > 10000 {
				return invalid()
			}
		case "input_tokens", "output_tokens", "quantity", "unit", "requests_per_day", "expected_basis_id":
			var text string
			if json.Unmarshal(value, &text) != nil {
				return invalid()
			}
			switch key {
			case "input_tokens":
				out.Estimate.InputTokens = &text
			case "output_tokens":
				out.Estimate.OutputTokens = &text
			case "quantity":
				out.Estimate.Quantity = &text
			case "unit":
				out.Estimate.Unit = &text
			case "requests_per_day":
				out.Estimate.RequestsPerDay = &text
			case "expected_basis_id":
				out.Estimate.ExpectedBasisID = &text
			}
		default:
			return invalid()
		}
	}
	if out.AllModels && len(out.Models) > 0 || !out.AllModels && len(out.Models) == 0 {
		return invalid()
	}
	if out.Estimate.RequestsPerDay != nil && !estimateInteger.MatchString(*out.Estimate.RequestsPerDay) {
		return invalid()
	}
	if out.Estimate.ExpectedBasisID != nil && !estimateBasis.MatchString(*out.Estimate.ExpectedBasisID) {
		return invalid()
	}
	if out.Estimate.Quantity != nil || out.Estimate.Unit != nil {
		if out.Estimate.Quantity == nil || out.Estimate.Unit == nil || out.Estimate.InputTokens != nil || out.Estimate.OutputTokens != nil || !estimateQuantity.MatchString(*out.Estimate.Quantity) || !slices.Contains([]string{"per_image", "per_character", "per_audio_second", "per_video_second"}, *out.Estimate.Unit) {
			return invalid()
		}
	} else {
		if out.Estimate.InputTokens == nil && out.Estimate.OutputTokens == nil {
			return invalid()
		}
		for _, value := range []*string{out.Estimate.InputTokens, out.Estimate.OutputTokens} {
			if value != nil && !estimateInteger.MatchString(*value) {
				return invalid()
			}
		}
	}
	return out, true
}
func appliedRegistryWorkload(input costEstimateRequest) registryAppliedWorkload {
	quote := advisoryCostQuote{Status: "unknown"}
	calculateAdvisoryQuote(&quote, input)
	unit := "per_million_text_tokens"
	if input.Unit != nil {
		unit = *input.Unit
	}
	return registryAppliedWorkload{Unit: unit, InputTokens: quote.InputTokens, OutputTokens: quote.OutputTokens, Quantity: quote.Quantity, RequestsPerDay: quote.RequestsPerDay}
}
