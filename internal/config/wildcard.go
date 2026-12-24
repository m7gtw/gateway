package config

import (
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Wildcard aliases ("provider/*" routes): an alias "groq/*" whose
// targets use model "*" serves any "groq/<model>" without declaring each
// model. Exact aliases always win over a wildcard.

var wildcardSuffix = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,199}$`)

// ValidWildcardSuffix reports whether a model ID may complete a wildcard alias.
func ValidWildcardSuffix(suffix string) bool {
	return wildcardSuffix.MatchString(suffix) && !strings.Contains(suffix, "..")
}

// IsWildcardAlias reports whether id is a "prefix/*" alias.
func IsWildcardAlias(id string) bool {
	return strings.HasSuffix(id, "/*") && len(id) > 2
}

// ResolvedFromWildcard reports whether alias resolution filled in the
// target's declared "*" model.
func (t *Target) ResolvedFromWildcard() bool {
	return t.resolvedFromWildcard
}

// ResolveModel returns the model for an alias: the exact alias, or a copy of
// the longest matching wildcard alias with "*" targets replaced by the
// requested suffix. The suffix is validated: no "..", no control characters.
// With wildcard_aliases off a wildcard alias stays declared, and valid,
// but no request resolves through it (nor its literal "prefix/*" ID).
// An alias_of entry resolves to its canonical model itself, whose ID
// differs from the requested name, or to nothing with model_aliases off; a
// follows entry likewise to the model it resolved to.
func (c *Config) ResolveModel(alias string) (*Model, bool) {
	for i := range c.Models {
		if c.Models[i].ID == alias && c.Models[i].IsAlias() {
			canonical := c.resolveAlias(&c.Models[i])
			return canonical, canonical != nil
		}
	}
	if !c.FeatureOn("wildcard_aliases") {
		if IsWildcardAlias(alias) {
			return nil, false
		}
		for i := range c.Models {
			if c.Models[i].ID == alias {
				return &c.Models[i], true
			}
		}
		return nil, false
	}
	m, ok := c.resolveDeclaredModel(alias)
	if ok && !c.wildcardServingApproved(m, time.Now()) {
		// Catalog_review: a model reached through a wildcard alias is
		// served only once approved for a connection under model review.
		return nil, false
	}
	return m, ok
}

// resolveDeclaredModel resolves through wildcard aliases whatever the flag:
// validation checks references against what is declared. An alias_of entry
// resolves to nothing here: configuration references (fallbacks, OCR and
// embedding models) name canonical models.
func (c *Config) resolveDeclaredModel(alias string) (*Model, bool) {
	for i := range c.Models {
		if c.Models[i].ID == alias {
			if c.Models[i].IsAlias() {
				return nil, false
			}
			return &c.Models[i], true
		}
	}
	var best *Model
	suffix := ""
	for i := range c.Models {
		m := &c.Models[i]
		if !IsWildcardAlias(m.ID) {
			continue
		}
		prefix := strings.TrimSuffix(m.ID, "*")
		rest, ok := strings.CutPrefix(alias, prefix)
		if !ok || !ValidWildcardSuffix(rest) {
			continue
		}
		if best == nil || len(m.ID) > len(best.ID) {
			best, suffix = m, rest
		}
	}
	if best == nil {
		return nil, false
	}
	concrete := *best
	concrete.Hub = CloneModelHub(best.Hub)
	concrete.Passthrough = ClonePassthroughPolicy(best.Passthrough)
	concrete.SystemPrompt = CloneSystemPromptPolicy(best.SystemPrompt)
	concrete.Codex = CloneCodexModel(best.Codex)
	concrete.Speech = CloneSpeechPolicy(best.Speech)
	concrete.FileDefaults = CloneFileDefaults(best.FileDefaults)
	concrete.ID = alias
	concrete.Targets = CloneTargets(best.Targets)
	for i := range concrete.Targets {
		if concrete.Targets[i].Model == "*" {
			concrete.Targets[i].Model = suffix
			concrete.Targets[i].resolvedFromWildcard = true
		}
	}
	return &concrete, true
}

// DeclaringModelID is the ID of the models[] entry that serves name: the
// entry itself, the canonical model of an alias_of entry, or the
// longest "prefix/*" alias that resolves it. Per-model state keyed by the
// served name (the chat answer cache) is purged through it, so purging a
// concrete name or its declared wildcard reaches the same entries. The
// flags that gate serving are not consulted: a purge must reach what was
// stored while they were on.
func (c *Config) DeclaringModelID(name string) (string, bool) {
	for i := range c.Models {
		if c.Models[i].ID == name {
			if c.Models[i].IsAlias() {
				canonical := c.CanonicalOf(c.Models[i])
				return canonical, canonical != ""
			}
			return name, true
		}
	}
	return c.longestWildcard(name)
}

// longestWildcard is the "prefix/*" ID resolveDeclaredModel picks for name.
func (c *Config) longestWildcard(name string) (string, bool) {
	best := ""
	for i := range c.Models {
		id := c.Models[i].ID
		if !IsWildcardAlias(id) || c.Models[i].IsAlias() {
			continue
		}
		rest, ok := strings.CutPrefix(name, strings.TrimSuffix(id, "*"))
		if ok && ValidWildcardSuffix(rest) && len(id) > len(best) {
			best = id
		}
	}
	return best, best != ""
}

// AllowsModel matches a key allowlist entry against an alias: exact, "*",
// or a "prefix/*" entry covering the alias.
func AllowsModel(entry, alias string) bool {
	if entry == alias || entry == "*" {
		return true
	}
	if IsWildcardAlias(entry) {
		rest, ok := strings.CutPrefix(alias, strings.TrimSuffix(entry, "*"))
		return ok && rest != "" && !strings.Contains(rest, "..")
	}
	return false
}
