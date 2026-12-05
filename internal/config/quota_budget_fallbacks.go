package config

import (
	"fmt"
	"strings"
)

// Budget fallbacks (budget_fallbacks). A budget policy may name up to
// MaxQuotaBudgetFallbacks thresholds, each with a cheaper model alias: once
// the subject's spend in the policy's window (settled plus in-flight
// reservations) reaches a threshold, a generation request of a listed alias
// is served by that tier's model. The model is chosen before the quota
// reservation, so the reservation prices the model that runs, and it is
// admitted like a model the client named. The policy's own ceiling still
// refuses at 100%.

// BudgetFallbacksFlag gates every tier, YAML and stored alike.
const BudgetFallbacksFlag = "budget_fallbacks"

// MaxQuotaBudgetFallbacks bounds the tiers of one policy, like the alert
// thresholds.
const MaxQuotaBudgetFallbacks = 5

// MaxQuotaBudgetFallbackFrom bounds the aliases one tier lists.
const MaxQuotaBudgetFallbackFrom = 32

// QuotaBudgetFallback is one tier of a budget policy.
type QuotaBudgetFallback struct {
	// AtPercent is the share of the policy's budget, 1 to 99, from which
	// the tier applies.
	AtPercent int `yaml:"at_percent" json:"at_percent"`
	// Model is the alias that serves the request from this tier on.
	Model string `yaml:"model" json:"model"`
	// From lists the requested aliases the tier switches; empty switches
	// every alias of the four generation routes except Model itself.
	From []string `yaml:"from,omitempty" json:"from,omitempty"`
}

// Applies reports whether the tier switches a request for one of names
// (the requested alias, the alias that serves it, its canonical model).
func (f QuotaBudgetFallback) Applies(names ...string) bool {
	for _, name := range names {
		if name == f.Model {
			return false
		}
	}
	if len(f.From) == 0 {
		return true
	}
	for _, from := range f.From {
		for _, name := range names {
			if name != "" && AllowsModel(from, name) {
				return true
			}
		}
	}
	return false
}

func validModelReference(name string) bool {
	return name != "" && len(name) <= 128 && strings.TrimSpace(name) == name && !strings.ContainsAny(name, "\x00\r\n")
}

// ValidateQuotaBudgetFallbacks checks a policy's tiers. It runs whether the
// flag is on or not, so a stored tier is always well formed.
func ValidateQuotaBudgetFallbacks(p QuotaPolicy) error {
	if len(p.BudgetFallbacks) == 0 {
		return nil
	}
	if p.BudgetUSD == "" {
		return fmt.Errorf("quota policy %q: budget_fallbacks require budget_usd", p.ID)
	}
	if p.Subject == "model" || p.Subject == "provider" {
		// The switch changes the model and its provider, so the request
		// would leave the counter the threshold was read from.
		return fmt.Errorf("quota policy %q: budget_fallbacks are not available on a %s subject", p.ID, p.Subject)
	}
	if len(p.BudgetFallbacks) > MaxQuotaBudgetFallbacks {
		return fmt.Errorf("quota policy %q: at most %d budget_fallbacks", p.ID, MaxQuotaBudgetFallbacks)
	}
	prev := 0
	for i, f := range p.BudgetFallbacks {
		if f.AtPercent <= prev || f.AtPercent > 99 {
			return fmt.Errorf("quota policy %q: budget_fallbacks[%d].at_percent must be ascending unique percentages 1-99 (100 is the budget itself)", p.ID, i)
		}
		prev = f.AtPercent
		if !validModelReference(f.Model) {
			return fmt.Errorf("quota policy %q: budget_fallbacks[%d].model must name a model alias", p.ID, i)
		}
		if len(f.From) > MaxQuotaBudgetFallbackFrom {
			return fmt.Errorf("quota policy %q: budget_fallbacks[%d].from lists at most %d aliases", p.ID, i, MaxQuotaBudgetFallbackFrom)
		}
		seen := map[string]bool{}
		for _, from := range f.From {
			if !validModelReference(from) || seen[from] || from == f.Model {
				return fmt.Errorf("quota policy %q: budget_fallbacks[%d].from must list distinct aliases other than the tier's model", p.ID, i)
			}
			seen[from] = true
		}
	}
	return nil
}

// ValidateBudgetFallbackModels checks that every tier names a configured,
// enabled alias that is not auto-routed (the router would choose again).
func (c *Config) ValidateBudgetFallbackModels(policies []QuotaPolicy) error {
	for _, p := range policies {
		for i, f := range p.BudgetFallbacks {
			m, _ := c.ResolveModel(f.Model)
			if m == nil || m.Disabled || m.AutoRoute != nil {
				return fmt.Errorf("quota policy %q: budget_fallbacks[%d].model %q must be a configured, enabled alias that is not auto-routed", p.ID, i, f.Model)
			}
		}
	}
	return nil
}

func cloneQuotaBudgetFallbacks(in []QuotaBudgetFallback) []QuotaBudgetFallback {
	if in == nil {
		return nil
	}
	out := make([]QuotaBudgetFallback, len(in))
	for i, f := range in {
		out[i] = f
		out[i].From = append([]string(nil), f.From...)
	}
	return out
}
