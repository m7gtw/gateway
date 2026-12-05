package config

import (
	"fmt"
	"slices"
	"strings"
)

// AskAISettings chooses the models m7 ai (the console's Ask AI panel)
// may use. Both fields are optional: an empty Model keeps the first eligible
// alias as the default, and empty Models allows every eligible alias.
// Eligible means a declared, exact model or alias that is enabled, serves
// chat and is not auto-routed. The settings are gateway-wide: models are
// shared infrastructure (AGENTS.md), and m7 ai resolves its model from the
// gateway catalog, never from organization aliases.
type AskAISettings struct {
	Model  string   `yaml:"model,omitempty" json:"model"`
	Models []string `yaml:"models,omitempty" json:"models"`
}

// askAIMaxModels bounds the allowed list; the panel shows it as one select.
const askAIMaxModels = 200

// Clone deep-copies the settings.
func (a AskAISettings) Clone() AskAISettings {
	return AskAISettings{Model: a.Model, Models: slices.Clone(a.Models)}
}

// Zero reports whether nothing is set (today's behaviour).
func (a AskAISettings) Zero() bool { return a.Model == "" && len(a.Models) == 0 }

// AskAIIneligible says why id cannot be m7 ai's model, or "" when it can.
func (c *Config) AskAIIneligible(id string) string {
	if IsWildcardAlias(id) {
		return "is a wildcard alias; name an exact model"
	}
	for i := range c.Models {
		declared := c.Models[i]
		if declared.ID != id {
			continue
		}
		served, ok := c.ServedModel(declared)
		switch {
		case !ok:
			return "is an alias whose target does not exist"
		case declared.Disabled || served.Disabled:
			return "is disabled"
		case served.AutoRoute != nil:
			return "is auto-routed"
		case !served.Supports("chat"):
			return "does not serve chat"
		}
		return ""
	}
	return "is not a declared model"
}

// ValidateAskAI checks the settings against this configuration's models.
func (c *Config) ValidateAskAI() error {
	a := c.AskAI
	if len(a.Models) > askAIMaxModels {
		return fmt.Errorf("ask_ai.models supports at most %d entries", askAIMaxModels)
	}
	seen := map[string]bool{}
	for _, id := range a.Models {
		if id == "" || id != strings.TrimSpace(id) {
			return fmt.Errorf("ask_ai.models entries must be non-empty model names without surrounding spaces")
		}
		if seen[id] {
			return fmt.Errorf("ask_ai.models lists %q twice", id)
		}
		seen[id] = true
		if why := c.AskAIIneligible(id); why != "" {
			return fmt.Errorf("ask_ai.models: %q %s; m7 ai needs an enabled chat model or alias that is not auto-routed", id, why)
		}
	}
	if a.Model != strings.TrimSpace(a.Model) {
		return fmt.Errorf("ask_ai.model must not have surrounding spaces")
	}
	if a.Model == "" {
		return nil
	}
	if why := c.AskAIIneligible(a.Model); why != "" {
		return fmt.Errorf("ask_ai.model: %q %s; m7 ai needs an enabled chat model or alias that is not auto-routed", a.Model, why)
	}
	if len(a.Models) > 0 && !seen[a.Model] {
		return fmt.Errorf("ask_ai.model %q is not in ask_ai.models; add it there or leave ask_ai.model empty", a.Model)
	}
	return nil
}

// AskAIModels is the effective allowed list: ask_ai.models in its order when
// set, otherwise every eligible declared model in declaration order.
func (c *Config) AskAIModels() []string {
	out := []string{}
	if len(c.AskAI.Models) > 0 {
		for _, id := range c.AskAI.Models {
			if c.AskAIIneligible(id) == "" {
				out = append(out, id)
			}
		}
		return out
	}
	for i := range c.Models {
		if id := c.Models[i].ID; c.AskAIIneligible(id) == "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// AskAIDefaultModel is the effective default: ask_ai.model when set and
// allowed, otherwise the first allowed model; "" when there is none.
func (c *Config) AskAIDefaultModel() string {
	allowed := c.AskAIModels()
	if c.AskAI.Model != "" && slices.Contains(allowed, c.AskAI.Model) {
		return c.AskAI.Model
	}
	if len(allowed) > 0 {
		return allowed[0]
	}
	return ""
}

// AskAIAllows reports whether m7 ai may call id under the allowed list. An
// empty list leaves the decision to the eligibility check alone.
func (c *Config) AskAIAllows(id string) bool {
	return len(c.AskAI.Models) == 0 || slices.Contains(c.AskAI.Models, id)
}
