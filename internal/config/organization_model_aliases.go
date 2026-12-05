package config

import (
	"errors"
	"fmt"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// OrganizationModelAlias is a client name owned by one organization
// (organization_model_aliases) for an existing canonical gateway
// model. Only keys of that organization's teams resolve it, before the
// gateway-wide aliases; it is served exactly as an alias_of entry and grants
// nothing: a key may call it only when it may call its target.
type OrganizationModelAlias struct {
	ID       string `yaml:"id" json:"id"`
	AliasOf  string `yaml:"alias_of" json:"alias_of"`
	Disabled bool   `yaml:"disabled,omitempty" json:"disabled,omitempty"`
}

// Organization alias names never contain "/" or "*", so no "prefix/*" key or
// ceiling entry can grant one by its name.
var organizationAliasID = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._:@-]{0,127}$`)

// OrganizationModelAliasesActive reports whether organization aliases serve.
func (c *Config) OrganizationModelAliasesActive() bool {
	return c.FeatureOn("organization_model_aliases") && c.FeatureOn("organizations") && c.FeatureOn("model_aliases")
}

// ValidateOrganizationModelAlias checks one organization alias against this
// configuration and the organization's model ceiling (restricted with its
// allowed models): a valid name that is not a canonical model's, and a
// target that is an exact, enabled canonical model the ceiling allows. A
// name equal to a gateway-wide alias is valid: it shadows that alias for
// the organization's keys only.
func (c *Config) ValidateOrganizationModelAlias(a OrganizationModelAlias, restricted bool, ceiling []string) error {
	if !organizationAliasID.MatchString(a.ID) {
		return fmt.Errorf("organization model alias %q must be 1-128 letters, digits, dot, dash, underscore, colon or @, without / or *", a.ID)
	}
	var target *Model
	for i := range c.Models {
		m := &c.Models[i]
		if m.ID == a.ID && !m.IsAlias() {
			return fmt.Errorf("organization model alias %q is the name of a gateway model", a.ID)
		}
		if m.ID == a.AliasOf {
			target = m
		}
	}
	switch {
	case a.AliasOf == "" || target == nil:
		return fmt.Errorf("organization model alias %q points to unknown model %q", a.ID, a.AliasOf)
	case target.IsAlias():
		return fmt.Errorf("organization model alias %q points to alias %q; name its canonical model", a.ID, a.AliasOf)
	case IsWildcardAlias(target.ID) || target.AutoRoute != nil:
		return fmt.Errorf("organization model alias %q must point to an exact model, not %q", a.ID, a.AliasOf)
	case target.Disabled && !a.Disabled:
		return fmt.Errorf("organization model alias %q points to disabled model %q", a.ID, a.AliasOf)
	}
	if target.Supports("generate_content") && !geminiModelID.MatchString(a.ID) {
		return fmt.Errorf("organization model alias %q: generate_content needs letters, digits, dot, dash or underscore", a.ID)
	}
	if restricted && !c.organizationCeilingAllows(ceiling, a.AliasOf) {
		return fmt.Errorf("organization model alias %q points to %q, which the organization's model ceiling does not allow", a.ID, a.AliasOf)
	}
	return nil
}

func (c *Config) organizationCeilingAllows(ceiling []string, model string) bool {
	for _, entry := range c.ExpandModels(ceiling) {
		if !IsGroupRef(entry) && AllowsModel(entry, model) {
			return true
		}
	}
	return false
}

func (c *Config) validateOrganizationModelAliases(o Organization) error {
	if len(o.ModelAliases) > 200 {
		return errors.New("model_aliases supports at most 200 entries")
	}
	seen := map[string]bool{}
	for _, a := range o.ModelAliases {
		if seen[a.ID] {
			return fmt.Errorf("model alias %q is repeated", a.ID)
		}
		seen[a.ID] = true
		if err := c.ValidateOrganizationModelAlias(a, o.AllowedModels != nil, o.AllowedModels); err != nil {
			return err
		}
	}
	return nil
}

// WithOrganizationModelAliases is the configuration a request of a key of
// an organization sees: a copy whose models also hold the organization's
// enabled aliases as alias_of entries, each replacing a gateway-wide alias
// of the same name. An alias that no longer validates (its target was
// removed, disabled or became an alias) is left out, so it serves nothing.
// The receiver is returned unchanged when nothing applies.
func (c *Config) WithOrganizationModelAliases(aliases []OrganizationModelAlias) *Config {
	if !c.OrganizationModelAliasesActive() || len(aliases) == 0 {
		return c
	}
	byID := make(map[string]int, len(c.Models))
	for i := range c.Models {
		byID[c.Models[i].ID] = i
	}
	models := append(make([]Model, 0, len(c.Models)+len(aliases)), c.Models...)
	changed := false
	for _, a := range aliases {
		if a.Disabled || c.ValidateOrganizationModelAlias(a, false, nil) != nil {
			continue
		}
		entry := Model{ID: a.ID, AliasOf: a.AliasOf, Source: "organization"}
		if i, ok := byID[a.ID]; ok {
			models[i] = entry
		} else {
			byID[a.ID] = len(models)
			models = append(models, entry)
		}
		changed = true
	}
	if !changed {
		return c
	}
	derived := *c
	derived.Models = models
	derived.snapshotOf = c.Snapshot()
	return &derived
}

// Snapshot is the published configuration this one stands for: itself, or
// for a request configuration with organization aliases the snapshot it was
// derived from. Every "is this still the live snapshot" check and every
// per-snapshot memo compares Snapshot, so a request of an organization with
// aliases keeps credential pools, caches, health and latency routing.
func (c *Config) Snapshot() *Config {
	if c != nil && c.snapshotOf != nil {
		return c.snapshotOf
	}
	return c
}

// IsOrganizationAliasName reports whether name is an organization alias in
// this (request) configuration.
func (c *Config) IsOrganizationAliasName(name string) bool {
	for i := range c.Models {
		if c.Models[i].ID == name {
			return c.Models[i].IsOrganizationAlias()
		}
	}
	return false
}

// IsOrganizationAlias reports whether a model entry came from an
// organization alias in a derived configuration.
func (m Model) IsOrganizationAlias() bool { return m.Source == "organization" && m.AliasOf != "" }
