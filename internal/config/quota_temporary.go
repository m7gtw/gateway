package config

import (
	"errors"
	"time"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

type QuotaTemporaryBudgetIncrease struct {
	AmountUSD string `yaml:"amount_usd" json:"amount_usd"`
	ExpiresAt string `yaml:"expires_at" json:"expires_at"`
}

// CloneQuotaPolicies also normalizes valid absolute expiry values to UTC.
// Invalid input remains unchanged for the semantic validator to refuse.
func CloneQuotaPolicies(policies []QuotaPolicy) []QuotaPolicy {
	out := append([]QuotaPolicy{}, policies...)
	for i := range out {
		out[i].AlertThresholds = append([]int(nil), out[i].AlertThresholds...)
		out[i].BudgetFallbacks = cloneQuotaBudgetFallbacks(out[i].BudgetFallbacks)
		if out[i].Subjects != nil {
			out[i].Subjects = append([]QuotaSubjectRef(nil), out[i].Subjects...)
		}
		if out[i].Clients != nil {
			out[i].Clients = append([]string(nil), out[i].Clients...)
		}
		if out[i].Child != nil {
			child := *out[i].Child
			out[i].Child = &child
		}
		if out[i].TemporaryBudgetIncrease != nil {
			copy := *out[i].TemporaryBudgetIncrease
			if at, err := QuotaTemporaryExpiry(copy.ExpiresAt); err == nil {
				copy.ExpiresAt = at.Format(time.RFC3339Nano)
			}
			out[i].TemporaryBudgetIncrease = &copy
		}
	}
	return out
}

var quotaTemporaryTimestamp = lazyregexp.New(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

func QuotaTemporaryExpiry(value string) (time.Time, error) {
	if len(value) < 20 || len(value) > 35 || !quotaTemporaryTimestamp.MatchString(value) {
		return time.Time{}, errors.New("temporary budget expiry must be an absolute RFC3339 datetime")
	}
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || at.UTC().Year() < 1 || at.UTC().Year() > 9999 {
		return time.Time{}, errors.New("temporary budget expiry must be an absolute RFC3339 datetime")
	}
	return at.UTC(), nil
}
func ValidateQuotaTemporaryIncrease(p QuotaPolicy) error {
	if p.TemporaryBudgetIncrease == nil {
		return nil
	}
	base, err := QuotaDecimalUnits(p.BudgetUSD)
	if err != nil || base <= 0 {
		return errors.New("temporary budget increase requires a positive USD budget")
	}
	extra, err := QuotaDecimalUnits(p.TemporaryBudgetIncrease.AmountUSD)
	if err != nil || extra <= 0 || base > 1_000_000_000_000_000_000-extra {
		return errors.New("base plus temporary increase must be positive exact USD no greater than 1000000")
	}
	if _, err = QuotaTemporaryExpiry(p.TemporaryBudgetIncrease.ExpiresAt); err != nil {
		return err
	}
	return nil
}

// QuotaEffectiveBudget calculates the configured ceiling at an authoritative
// database observation. The optional flag never weakens the unchanged base.
func QuotaEffectiveBudget(p QuotaPolicy, now time.Time, enabled bool) (int64, bool, error) {
	base, err := QuotaDecimalUnits(p.BudgetUSD)
	if err != nil {
		return 0, false, err
	}
	if p.TemporaryBudgetIncrease == nil {
		return base, false, nil
	}
	if err = ValidateQuotaTemporaryIncrease(p); err != nil {
		return 0, false, err
	}
	expiry, _ := QuotaTemporaryExpiry(p.TemporaryBudgetIncrease.ExpiresAt)
	if !enabled || !now.Before(expiry) {
		return base, false, nil
	}
	extra, _ := QuotaDecimalUnits(p.TemporaryBudgetIncrease.AmountUSD)
	return base + extra, true, nil
}

type TemporaryBudgetIncreaseDefinition struct {
	Key                    string   `json:"key"`
	Group                  string   `json:"group"`
	Kind                   string   `json:"kind"`
	Default                *string  `json:"default"`
	Sources                []string `json:"sources"`
	RestartRequired        bool     `json:"restart_required"`
	YAMLRequiresRestart    bool     `json:"yaml_requires_restart"`
	AmountFractionalDigits int      `json:"amount_fractional_digits"`
	MaximumEffectiveUSD    string   `json:"maximum_effective_usd"`
	ExpiryFormat           string   `json:"expiry_format"`
	Timezone               string   `json:"timezone"`
}

func (TemporaryBudgetIncreaseDefinition) parameterDescriptor()         {}
func (d TemporaryBudgetIncreaseDefinition) bootSpec() (string, string) { return d.Key, "" }
func QuotaTemporaryMetadata() TemporaryBudgetIncreaseDefinition {
	return TemporaryBudgetIncreaseDefinition{Key: "quotas.policies[].temporary_budget_increase", Group: "quota", Kind: "temporary_budget_increase", Sources: []string{"yaml", "console"}, YAMLRequiresRestart: true, AmountFractionalDigits: 6, MaximumEffectiveUSD: "1000000", ExpiryFormat: "RFC3339", Timezone: "UTC"}
}
func ParameterDefinitionsV17() ParameterCatalogV2 {
	out := ParameterDefinitionsV16()
	out.Version = 17
	out.Parameters = append(out.Parameters, QuotaTemporaryMetadata())
	return out
}
