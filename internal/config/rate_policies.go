package config

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

const MaxRateRequestsPerWindow = 1_000_000
const DefaultRateWindow = "1m"

func (p RatePolicy) IsModelRatePolicy() bool { return p.Subject == "model" || p.Subject == "key_model" }
func (p RatePolicy) EffectiveRateWindow() string {
	if p.Window == "" {
		return DefaultRateWindow
	}
	return p.Window
}
func (p RatePolicy) RateWindowDuration() time.Duration {
	switch p.EffectiveRateWindow() {
	case "1m":
		return time.Minute
	case "1h":
		return time.Hour
	case "1d":
		return 24 * time.Hour
	}
	return 0
}
func (p RatePolicy) ModelRateAlias() string {
	if p.Subject == "model" {
		return p.SubjectID
	}
	if p.Subject == "key_model" {
		return p.ModelID
	}
	return ""
}

// Policies name canonical, declared exact aliases. Alias-of requests are
// admitted under the canonical model, and wildcard catalog identities are not
// silently promoted to an aggregate or a dynamically allocated counter.
func (c *Config) ValidModelRateReference(alias string) bool {
	for _, m := range c.Models {
		if m.ID == alias && !m.IsAlias() && !IsWildcardAlias(m.ID) {
			return true
		}
	}
	return false
}

func (c *Config) ValidateRatePolicies() error {
	seen := map[string]bool{}
	for _, p := range c.RatePolicies {
		if !teamID.MatchString(p.ID) || seen[p.ID] || p.SubjectID == "" || len(p.SubjectID) > 200 || strings.ContainsAny(p.SubjectID, " \t\r\n\x00") {
			return fmt.Errorf("invalid or duplicate rate policy %q", p.ID)
		}
		seen[p.ID] = true
		if p.Mode != "" && p.Mode != RateModeEnforce && p.Mode != RateModeObserve {
			return fmt.Errorf("rate policy %q: mode must be enforce or observe", p.ID)
		}
		if p.Observed() {
			if !c.Features["rate_limit_observe_mode"] {
				return fmt.Errorf("rate policy %q: mode observe requires the rate_limit_observe_mode feature", p.ID)
			}
			if p.MaxConcurrent != 0 {
				return fmt.Errorf("rate policy %q: mode observe counts requests per window; it does not apply to max_concurrent", p.ID)
			}
		}
		if p.IsModelRatePolicy() {
			if p.RPM != 0 || p.MaxConcurrent != 0 || p.RequestsPerWindow < 1 || p.RequestsPerWindow > MaxRateRequestsPerWindow || p.RateWindowDuration() == 0 || !c.ValidModelRateReference(p.ModelRateAlias()) || p.Subject == "model" && p.ModelID != "" || p.Subject == "key_model" && len(p.SubjectID) > 128 {
				return fmt.Errorf("invalid model request rate policy %q", p.ID)
			}
			continue
		}
		if (p.Subject != "key" && p.Subject != "team" && p.Subject != "end_user" && p.Subject != TenantSubject) || len(p.SubjectID) > 128 || p.RequestsPerWindow != 0 || p.Window != "" || p.ModelID != "" || p.RPM < 0 || p.RPM > 1_000_000 || p.MaxConcurrent < 0 || p.MaxConcurrent > MaxRateConcurrency {
			return fmt.Errorf("invalid rate policy %q", p.ID)
		}
		if p.RPM == 0 && p.MaxConcurrent == 0 {
			return fmt.Errorf("rate policy %q needs rpm or max_concurrent", p.ID)
		}
		if p.MaxConcurrent > 0 && (p.Subject == "end_user" || p.Subject == TenantSubject) {
			return fmt.Errorf("rate policy %q: max_concurrent applies to key and team subjects only", p.ID)
		}
	}
	return nil
}

// Preserve historical scalar decoding for old policies; newly introduced
// fields and model profiles never accept null/coerced/ambiguous YAML values.
func validateModelRateYAML(doc *yaml.Node) error {
	bad := func() error { return errors.New("invalid model request rate policy YAML") }
	var root map[string]promptYAMLField
	if doc.Decode(&root) != nil {
		return bad()
	}
	field, exists := root["rate_policies"]
	if !exists || field.node == nil || field.node.Kind != yaml.SequenceNode {
		return nil
	}
	for _, row := range field.node.Content {
		var fields map[string]promptYAMLField
		if row.Decode(&fields) != nil {
			return bad()
		}
		subject := fields["subject"].node
		model := subject != nil && (subject.Value == "model" || subject.Value == "key_model")
		for name, value := range fields {
			isNew := name == "model_id" || name == "requests_per_window" || name == "window"
			if !model && !isNew {
				continue
			}
			if !model && isNew {
				return bad()
			}
			n := value.node
			if n == nil || n.Kind != yaml.ScalarNode || n.Tag == "!!null" {
				return bad()
			}
			switch name {
			case "requests_per_window", "rpm", "max_concurrent":
				if n.Tag != "!!int" || n.Value == "" {
					return bad()
				}
				for _, r := range n.Value {
					if r < '0' || r > '9' {
						return bad()
					}
				}
				if len(n.Value) > 1 && n.Value[0] == '0' {
					return bad()
				}
			case "disabled":
				if n.Tag != "!!bool" || (n.Value != "true" && n.Value != "false") {
					return bad()
				}
			default:
				if n.Tag != "!!str" {
					return bad()
				}
			}
		}
	}
	return nil
}

// Operator controls are independent ceilings, not tenant/model permissions.
func (c *Config) ModelRatePolicyEnabled(p RatePolicy) bool {
	if !c.Features["rate_limits"] || p.Disabled || !p.IsModelRatePolicy() {
		return false
	}
	flag := "model_rate_limits"
	if p.Subject == "key_model" {
		flag = "key_model_rate_limits"
	}
	return c.Features[flag] && (p.EffectiveRateWindow() == "1m" || c.Features["long_window_rate_limits"])
}

// RateLimitWouldLimitEvent is the alert event of an observe-mode rate
// policy past its limit (features.rate_limit_observe_mode).
const RateLimitWouldLimitEvent = "rate_limit_would_limit"

// TeamOfEndUserPolicy is the team of a per-end-user counter's subject
// (team, NUL, end user): the end user is left out.
func (c *Config) TeamOfEndUserPolicy(subject string) string {
	team, _, _ := strings.Cut(subject, "\x00")
	return team
}
