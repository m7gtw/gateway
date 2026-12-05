package config

import (
	"fmt"
	"reflect"
)

// Model aliases: a models[] entry with alias_of is another client name
// for one canonical model. It owns no targets or policies, so the two names
// can never drift apart: a request through the alias is served exactly as a
// request for the canonical model (targets, capabilities, retries, caches,
// fallbacks, guardrails, quotas and prices), and only usage keeps the name
// the client asked for. Access is one-directional: granting the canonical
// model grants its aliases; granting an alias grants only that alias.

// validateModelAliases runs after every model ID is known, whatever the
// model_aliases flag says, so a latent declaration cannot hide a broken one.
func (c *Config) validateModelAliases() error {
	byID := make(map[string]*Model, len(c.Models))
	aliases := false
	for i := range c.Models {
		aliases = aliases || c.Models[i].IsAlias()
	}
	if !aliases {
		return nil
	}
	for i := range c.Models {
		if byID[c.Models[i].ID] != nil {
			// Reported here, so a duplicate is not mistaken for a chain.
			return fmt.Errorf("invalid or duplicate model %q", c.Models[i].ID)
		}
		byID[c.Models[i].ID] = &c.Models[i]
	}
	for _, m := range c.Models {
		if !m.IsAlias() {
			continue
		}
		// usage events keep the name the client sent in a 1-200 character column.
		if len(m.ID) > 200 {
			return fmt.Errorf("model alias %q… is longer than 200 characters", string([]rune(m.ID)[:min(32, len([]rune(m.ID)))]))
		}
		bare := Model{ID: m.ID, AliasOf: m.AliasOf, Follows: m.Follows, Disabled: m.Disabled, Source: m.Source, followed: m.followed, followDone: m.followDone}
		// validateRoutingModes may have set an empty target list already.
		probe := m
		if len(probe.Targets) == 0 {
			probe.Targets = nil
		}
		if len(probe.Capabilities) == 0 {
			probe.Capabilities = nil
		}
		if !reflect.DeepEqual(probe, bare) {
			if m.Follows != nil {
				return fmt.Errorf("moving alias %q declares only id, follows and disabled; targets, capabilities and policies come from the model it resolves to", m.ID)
			}
			return fmt.Errorf("model alias %q declares only id, alias_of and disabled; targets, capabilities and policies come from %q", m.ID, m.AliasOf)
		}
		if IsWildcardAlias(m.ID) || IsGroupRef(m.ID) || m.ID == "*" {
			return fmt.Errorf("model alias %q cannot be a wildcard or group reference", m.ID)
		}
		if m.AliasOf == "" {
			// A follows entry: validateModelFollows checks the rest.
			continue
		}
		canonical := byID[m.AliasOf]
		switch {
		case m.AliasOf == m.ID:
			return fmt.Errorf("model alias %q cannot point to itself", m.ID)
		case canonical == nil:
			return fmt.Errorf("model alias %q points to unknown model %q", m.ID, m.AliasOf)
		case canonical.AliasOf != "":
			// One level only: no chains, and so no cycles.
			return fmt.Errorf("model alias %q points to %q, which is itself an alias of %q; point to %q", m.ID, m.AliasOf, canonical.AliasOf, canonical.AliasOf)
		case canonical.Follows != nil:
			return fmt.Errorf("model alias %q points to moving alias %q; an alias names a canonical model", m.ID, m.AliasOf)
		case IsWildcardAlias(canonical.ID):
			return fmt.Errorf("model alias %q cannot point to wildcard model %q", m.ID, m.AliasOf)
		}
		// GenerateContent carries the model name in the URL path.
		if canonical.Supports("generate_content") && !geminiModelID.MatchString(m.ID) {
			return fmt.Errorf("model alias %q: generate_content needs an alias of letters, digits, dot, dash or underscore", m.ID)
		}
	}
	if err := c.validateModelFollows(); err != nil {
		return err
	}
	c.resolveModelFollows()
	return c.refuseAliasPolicySelectors(byID)
}

// IsAlias reports whether the entry is another name for a canonical model:
// an alias_of entry or a moving follows entry.
func (m Model) IsAlias() bool { return m.AliasOf != "" || m.Follows != nil }

// CanonicalOf is the canonical model an alias entry serves in this
// configuration: its alias_of, or what its follows resolved to when the
// configuration was validated (empty when nothing qualifies). A copy made
// without validation (a JSON clone) resolves again here, to the same
// answer. Empty for a canonical model. The serving flags are not consulted.
func (c *Config) CanonicalOf(m Model) string {
	switch {
	case m.AliasOf != "":
		return m.AliasOf
	case m.Follows == nil:
		return ""
	case m.followDone:
		return m.followed
	}
	return c.followResolution(m).Model
}

// refuseAliasPolicySelectors keeps policies on canonical names. A guardrail
// or a quota scoped to an alias would never match, because every request
// through the alias is evaluated as its canonical model; refusing it at load
// is better than a policy that silently applies to nothing.
func (c *Config) refuseAliasPolicySelectors(byID map[string]*Model) error {
	alias := func(id string) string {
		if m := byID[id]; m != nil && m.IsAlias() {
			if m.Follows != nil {
				// A moving alias names no fixed model: say what it follows.
				return "a declared " + m.Follows.Family + " model of provider " + m.Follows.Provider
			}
			return m.AliasOf
		}
		return ""
	}
	// References the gateway follows on a client's behalf name canonical
	// models too; say so instead of the generic "must be a chat alias".
	for _, m := range c.Models {
		refs := []string{m.ContextWindowFallback, m.ContentPolicyFallback}
		if m.AutoRoute != nil {
			refs = append(refs, m.AutoRoute.Default, m.AutoRoute.EmbeddingModel)
			for _, r := range m.AutoRoute.Routes {
				refs = append(refs, r.Target)
			}
			for _, tier := range ComplexityTiers {
				refs = append(refs, m.AutoRoute.Tiers[tier])
			}
			if m.AutoRoute.Classifier != nil {
				refs = append(refs, m.AutoRoute.Classifier.Model)
			}
		}
		if m.SemanticCache != nil {
			refs = append(refs, m.SemanticCache.EmbeddingModel)
		}
		for _, id := range refs {
			if canonical := alias(id); canonical != "" {
				return fmt.Errorf("model %q refers to model alias %q; name its canonical model %q", m.ID, id, canonical)
			}
		}
	}
	for _, g := range c.Guardrails {
		for _, id := range g.Models {
			if canonical := alias(id); canonical != "" {
				return fmt.Errorf("guardrail %s names model alias %q; name its canonical model %q, which the alias inherits", g.ID, id, canonical)
			}
		}
		if g.Provider != nil {
			if canonical := alias(g.Provider.Model); canonical != "" {
				return fmt.Errorf("guardrail %s provider model %q is an alias; name its canonical model %q", g.ID, g.Provider.Model, canonical)
			}
		}
	}
	for _, p := range c.GuardrailPolicies {
		for _, id := range p.Models {
			if canonical := alias(id); canonical != "" {
				return fmt.Errorf("guardrail policy %s names model alias %q; name its canonical model %q, which the alias inherits", p.ID, id, canonical)
			}
		}
	}
	for _, p := range c.Quotas.Policies {
		if p.Subject == "model" {
			if canonical := alias(p.SubjectID); canonical != "" {
				return fmt.Errorf("quota policy %s names model alias %q; name its canonical model %q, which counts the alias's requests", p.ID, p.SubjectID, canonical)
			}
		}
	}
	return nil
}

// aliasesActive reports whether any alias can grant or serve anything.
func (c *Config) aliasesActive() bool {
	if !c.FeatureOn("model_aliases") {
		return false
	}
	for i := range c.Models {
		if c.Models[i].AliasOf != "" {
			return true
		}
	}
	return false
}

// resolveAlias serves an alias_of entry: the canonical model itself, so
// everything downstream is keyed by the canonical name. Nil when the flag is
// off, the alias is disabled or the canonical model is missing.
// A follows entry serves the model it resolved to at validation,
// with model_follows on as well.
func (c *Config) resolveAlias(m *Model) *Model {
	if !c.FeatureOn("model_aliases") || m.Disabled || m.Follows != nil && !c.followsActive() {
		return nil
	}
	canonical := c.CanonicalOf(*m)
	if canonical == "" {
		return nil
	}
	for i := range c.Models {
		if c.Models[i].ID == canonical && !c.Models[i].IsAlias() {
			return &c.Models[i]
		}
	}
	return nil
}

// ServedModel is what a declared entry serves, for listings that show each
// name with its own shape (/v1/models, model info, the playground): the entry
// itself, or for an alias a copy of its canonical model under the alias's ID,
// disabled when either is. ok is false for an alias that serves nothing.
func (c *Config) ServedModel(m Model) (Model, bool) {
	if !m.IsAlias() {
		return m, true
	}
	canonical := c.resolveAlias(&m)
	if canonical == nil {
		return Model{}, false
	}
	// AliasOf stays empty on the copy: it serves, so Supports must answer
	// with the canonical capabilities. Callers read the canonical name from
	// the declared entry.
	served := *canonical
	served.Hub = nil
	served.Passthrough = ClonePassthroughPolicy(canonical.Passthrough)
	served.SystemPrompt = CloneSystemPromptPolicy(canonical.SystemPrompt)
	served.ID = m.ID
	served.Targets = CloneTargets(canonical.Targets)
	served.Capabilities = append([]string(nil), canonical.Capabilities...)
	return served, true
}

// expandAliases adds, to a model allowlist, every active alias whose
// canonical model the list already grants (exactly, by "*" or by a wildcard
// entry). It never adds a canonical model for a listed alias.
func (c *Config) expandAliases(list []string) []string {
	if !c.aliasesActive() {
		return list
	}
	seen := make(map[string]bool, len(list))
	for _, v := range list {
		seen[v] = true
	}
	out := append(make([]string, 0, len(list)+1), list...)
	for _, m := range c.Models {
		if m.AliasOf == "" || m.Disabled || seen[m.ID] {
			continue
		}
		for _, entry := range list {
			if !IsGroupRef(entry) && AllowsModel(entry, m.AliasOf) {
				out = append(out, m.ID)
				seen[m.ID] = true
				break
			}
		}
	}
	return out
}

// ExpandsModels reports whether ExpandModels can change a list: it names a
// group, or an active alias may be granted through its canonical model.
func (c *Config) ExpandsModels(list []string) bool {
	return HasGroupRef(list) || c.aliasesActive()
}
