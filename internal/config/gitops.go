package config

import (
	"fmt"
	"sort"
)

// GitOpsConfig (gitops_source_of_truth) says which side wins for the
// objects the declarative configuration manages. With "db" (the default) a
// console override replaces the YAML object, as before. With "file" every
// object declared in the YAML is read-only in the console and the API and
// its console override is ignored on every reload: the file wins. Objects
// that exist only in the database keep working; pruning them is the
// separate Prune opt-in, applied explicitly after a dry run. Boot only.
type GitOpsConfig struct {
	SourceOfTruth string `yaml:"source_of_truth,omitempty" json:"source_of_truth,omitempty"`
	// Prune lets the explicit apply action delete database-only rows of
	// the covered kinds. It never runs by itself.
	Prune bool `yaml:"prune,omitempty" json:"prune,omitempty"`
}

// GitOpsKinds are the object kinds the file can own, in display order.
var GitOpsKinds = []string{"models", "providers", "mcp_servers", "rate_policies", "access_groups", "guardrails", "guardrail_policies", "agents", "alert_channels", "features", "price_book"}

// SourceOfTruthFile says the YAML is authoritative for what it declares.
func (c *Config) SourceOfTruthFile() bool {
	return c.FeatureOn("gitops_source_of_truth") && c.GitOps.SourceOfTruth == "file"
}

// ValidateGitOps checks the setting, even with the flag off.
func (c *Config) ValidateGitOps() error {
	switch c.GitOps.SourceOfTruth {
	case "", "db", "file":
	default:
		return fmt.Errorf("gitops.source_of_truth must be db or file")
	}
	if c.GitOps.SourceOfTruth == "file" && !c.Features["gitops_source_of_truth"] {
		return fmt.Errorf("gitops.source_of_truth: file requires the gitops_source_of_truth flag")
	}
	if c.GitOps.Prune && c.GitOps.SourceOfTruth != "file" {
		return fmt.Errorf("gitops.prune requires gitops.source_of_truth: file")
	}
	return nil
}

// DeclaredIDs lists, per covered kind, the IDs the YAML declares. The
// price book is one object, owned when the YAML declares any rate.
func (c *Config) DeclaredIDs() map[string][]string {
	out := map[string][]string{}
	add := func(kind, id string) {
		if id != "" {
			out[kind] = append(out[kind], id)
		}
	}
	for _, m := range c.Models {
		add("models", m.ID)
	}
	for _, p := range c.Providers {
		add("providers", p.ID)
	}
	for _, m := range c.MCP {
		add("mcp_servers", m.ID)
	}
	for _, p := range c.RatePolicies {
		add("rate_policies", p.ID)
	}
	for _, g := range c.AccessGroups {
		add("access_groups", g.ID)
	}
	for _, g := range c.Guardrails {
		add("guardrails", g.ID)
	}
	for _, p := range c.GuardrailPolicies {
		add("guardrail_policies", p.ID)
	}
	for _, a := range c.Agents {
		add("agents", a.ID)
	}
	for _, ch := range c.Alerting.Channels {
		add("alert_channels", ch.ID)
	}
	// Only the flags the YAML itself names: edition defaults are not
	// declarations.
	for id := range c.DeclaredFeatures {
		add("features", id)
	}
	if len(c.PriceBook) > 0 {
		add("price_book", "price_book")
	}
	for kind := range out {
		sort.Strings(out[kind])
	}
	return out
}

// Declares reports whether the YAML declares kind/id.
func (c *Config) Declares(kind, id string) bool {
	for _, declared := range c.DeclaredIDs()[kind] {
		if declared == id {
			return true
		}
	}
	return false
}
