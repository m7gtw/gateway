package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

var quotaResponseModelID = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._:/+-]{0,255}$`)

func ValidQuotaResponseModelID(value string) bool { return quotaResponseModelID.MatchString(value) }
func ValidateQuotaResponseModels(rate QuotaRate) error {
	if len(rate.ResponseModels) == 0 {
		return nil
	}
	if rate.Unit != "" || len(rate.ResponseModels) > 8 {
		return fmt.Errorf("response_models requires 1–8 explicit text-response model IDs")
	}
	seen := map[string]bool{}
	for _, model := range rate.ResponseModels {
		if !ValidQuotaResponseModelID(model) || seen[model] {
			return fmt.Errorf("response_models must contain unique literal model IDs without whitespace or wildcards")
		}
		seen[model] = true
	}
	return nil
}

// validateTargetResponseModels checks models[].targets[].response_models:
// 1-8 unique literal IDs, none equal to the target's own model.
func validateTargetResponseModels(m Model, t Target) error {
	if t.ResponseModels == nil {
		return nil
	}
	if len(t.ResponseModels) == 0 || len(t.ResponseModels) > 8 {
		return fmt.Errorf("model %q target %q: response_models takes 1-8 model IDs", m.ID, t.Provider)
	}
	seen := map[string]bool{}
	for _, id := range t.ResponseModels {
		if !ValidQuotaResponseModelID(id) || seen[id] || id == t.Model {
			return fmt.Errorf("model %q target %q: response_models must hold unique literal model IDs, other than the target's model, without whitespace or wildcards", m.ID, t.Provider)
		}
		seen[id] = true
	}
	return nil
}

// QuotaResponseModelRate is the rate whose response_models prove which
// model may answer a reservation. A budget reservation uses its approved
// rate. A token-only one has no rate: the response models its target
// declares stand in, with no price, for the model check alone.
func QuotaResponseModelRate(rate *QuotaRate, upstream string, declared []string) *QuotaRate {
	if rate != nil || len(declared) == 0 {
		return rate
	}
	return &QuotaRate{Model: upstream, ResponseModels: declared}
}

// QuotaResponseModelAllowed never derives an alias relationship. The immutable
// approval for the requested provider/model is the only additional allowlist.
func QuotaResponseModelAllowed(requested, response string, rate *QuotaRate) bool {
	if response == "" {
		return false
	}
	if response == requested {
		return true
	}
	if rate == nil || rate.Model != requested || rate.Unit != "" || ValidateQuotaResponseModels(*rate) != nil {
		return false
	}
	for _, approved := range rate.ResponseModels {
		if response == approved {
			return true
		}
	}
	return false
}
func CloneQuotaRates(rates []QuotaRate) []QuotaRate {
	result := append([]QuotaRate{}, rates...)
	for i := range result {
		if result[i].ResponseModels != nil {
			result[i].ResponseModels = append([]string{}, result[i].ResponseModels...)
		}
		if result[i].LongContext != nil {
			tier := *result[i].LongContext
			result[i].LongContext = &tier
		}
		if result[i].ServiceTiers != nil {
			result[i].ServiceTiers = maps.Clone(result[i].ServiceTiers)
		}
	}
	return result
}

// Preserve strict administrative decoding even though this optional field must
// distinguish an omitted approval from an explicitly invalid null/empty list.
func (rate *QuotaRate) UnmarshalJSON(raw []byte) error {
	type plain QuotaRate
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if value, exists := fields["response_models"]; exists && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		return fmt.Errorf("response_models cannot be null")
	}
	var result plain
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&result); err != nil {
		return err
	}
	*rate = QuotaRate(result)
	return nil
}
