package gateway

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"net/http"
	"strings"
)

type quotaPolicyInput struct {
	Version           *int64             `json:"version"`
	BaseFingerprint   string             `json:"base_fingerprint"`
	Policy            config.QuotaPolicy `json:"policy"`
	temporaryProvided bool
}

func decodeQuotaPolicyInput(w http.ResponseWriter, raw []byte) (quotaPolicyInput, bool) {
	var out quotaPolicyInput
	if !decodeAdminJSONBytes(w, raw, &out) {
		return out, false
	}
	var root map[string]json.RawMessage
	_ = json.Unmarshal(raw, &root)
	var fields map[string]json.RawMessage
	for k, v := range root {
		if strings.EqualFold(k, "policy") {
			_ = json.Unmarshal(v, &fields)
		}
	}
	extended := (out.Policy.BudgetPeriod != "" && out.Policy.BudgetPeriod != "day" && out.Policy.BudgetPeriod != "month") || strings.EqualFold(out.Policy.Subject, "global") || strings.EqualFold(out.Policy.Subject, "provider")
	for k := range fields {
		if strings.EqualFold(k, "child") {
			extended = true
		}
		if strings.EqualFold(k, "budget_fallbacks") {
			// Tiers name models: exact names only.
			extended = true
		}
		if strings.EqualFold(k, "temporary_budget_increase") {
			extended = true
			out.temporaryProvided = true
		}
	}
	if extended {
		root, e := exactProviderFields(raw, []string{"version", "base_fingerprint", "policy"})
		if e != nil || root["policy"] == nil {
			problem(w, 400, "invalid_quota_policy", "Extended quota fields require exact names and typed values")
			return out, false
		}
		fields, e = exactProviderFields(root["policy"], []string{"id", "subject", "subject_id", "tpm", "tpd", "budget_usd", "budget_period", "soft_budget", "alert_thresholds", "budget_fallbacks", "disabled", "temporary_budget_increase", "child", "clients"})
		if e != nil {
			problem(w, 400, "invalid_quota_policy", "Extended quota fields require exact names and typed values")
			return out, false
		}
		for _, v := range root {
			if strings.TrimSpace(string(v)) == "null" {
				problem(w, 400, "invalid_quota_policy", "Extended quota fields cannot be null")
				return out, false
			}
		}
	}
	for k, v := range fields {
		if strings.TrimSpace(string(v)) == "null" && k != "temporary_budget_increase" {
			problem(w, 400, "invalid_quota_policy", "Quota policy fields cannot be null")
			return out, false
		}
	}
	if value, provided := fields["temporary_budget_increase"]; provided && strings.TrimSpace(string(value)) != "null" {
		inner, e := exactProviderFields(value, []string{"amount_usd", "expires_at"})
		if e != nil || inner["amount_usd"] == nil || inner["expires_at"] == nil || strings.TrimSpace(string(inner["amount_usd"])) == "null" || strings.TrimSpace(string(inner["expires_at"])) == "null" {
			problem(w, 400, "invalid_quota_policy", "Temporary increase requires exact non-null amount and absolute expiry")
			return out, false
		}
	}
	if value, provided := fields["child"]; provided {
		inner, e := exactProviderFields(value, []string{"selector", "tpm", "tpd", "budget_usd", "budget_period"})
		if e != nil {
			problem(w, 400, "invalid_quota_policy", "Child template requires exact names and typed values")
			return out, false
		}
		for _, v := range inner {
			if strings.TrimSpace(string(v)) == "null" {
				problem(w, 400, "invalid_quota_policy", "Child template fields cannot be null")
				return out, false
			}
		}
	}
	if value, provided := fields["budget_fallbacks"]; provided {
		var tiers []json.RawMessage
		if json.Unmarshal(value, &tiers) != nil {
			problem(w, 400, "invalid_quota_policy", "budget_fallbacks must be a list of {at_percent, model, from}")
			return out, false
		}
		for _, tier := range tiers {
			inner, e := exactProviderFields(tier, []string{"at_percent", "model", "from"})
			if e != nil || inner["at_percent"] == nil || inner["model"] == nil {
				problem(w, 400, "invalid_quota_policy", "Each budget fallback requires exact at_percent and model, and an optional from list")
				return out, false
			}
			for _, v := range inner {
				if strings.TrimSpace(string(v)) == "null" {
					problem(w, 400, "invalid_quota_policy", "Budget fallback fields cannot be null")
					return out, false
				}
			}
		}
	}
	if _, found := fields["source"]; found {
		problem(w, 400, "invalid_quota_policy", "Policy source is computed by the server")
		return out, false
	}
	return out, true
}
