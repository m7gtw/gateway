package config

import (
	"errors"
	"fmt"
	"slices"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Guardrail policies: a policy groups guardrails
// and is attached to teams, keys or models; it may inherit another policy
// and remove what it does not want. A guardrail with default_on false runs
// only where a policy adds it; one without a policy keeps the old meaning
// (every request of the aliases in its models list).
type GuardrailPolicy struct {
	ID          string   `yaml:"id" json:"id"`
	Name        string   `yaml:"name" json:"name"`
	Description string   `yaml:"description" json:"description,omitempty"`
	Inherit     string   `yaml:"inherit" json:"inherit,omitempty"`
	Guardrails  []string `yaml:"guardrails" json:"guardrails"`
	Remove      []string `yaml:"remove" json:"remove,omitempty"`
	Teams       []string `yaml:"teams" json:"teams,omitempty"`
	Keys        []string `yaml:"keys" json:"keys,omitempty"`
	Models      []string `yaml:"models" json:"models,omitempty"`
	Source      string   `yaml:"-" json:"source,omitempty"`
}

var policyID = lazyregexp.New(`^[a-z][a-z0-9_-]{0,63}$`)

// On reports whether a guardrail runs without a policy adding it.
func (g Guardrail) On() bool { return g.DefaultOn == nil || *g.DefaultOn }

func (c *Config) ValidateGuardrailPolicies() error {
	if len(c.GuardrailPolicies) > 100 {
		return errors.New("guardrail_policies: at most 100")
	}
	guards := map[string]bool{}
	for _, g := range c.Guardrails {
		guards[g.ID] = true
	}
	byID := map[string]GuardrailPolicy{}
	for _, p := range c.GuardrailPolicies {
		if !policyID.MatchString(p.ID) || byID[p.ID].ID != "" {
			return fmt.Errorf("guardrail_policies: invalid or duplicate id %q", p.ID)
		}
		if len(p.Name) == 0 || len(p.Name) > 80 || len(p.Description) > 500 {
			return fmt.Errorf("guardrail policy %s: name is 1 to 80 characters, description up to 500", p.ID)
		}
		for _, list := range [][]string{p.Guardrails, p.Remove} {
			if len(list) > 50 {
				return fmt.Errorf("guardrail policy %s: at most 50 guardrails", p.ID)
			}
			for _, id := range list {
				if !guards[id] {
					return fmt.Errorf("guardrail policy %s: unknown guardrail %q", p.ID, id)
				}
			}
		}
		for _, list := range [][]string{p.Teams, p.Keys, p.Models} {
			if len(list) > 100 || slices.Contains(list, "") {
				return fmt.Errorf("guardrail policy %s: attachments are up to 100 non-empty values", p.ID)
			}
		}
		byID[p.ID] = p
	}
	for _, p := range c.GuardrailPolicies {
		seen := map[string]bool{p.ID: true}
		for parent := p.Inherit; parent != ""; parent = byID[parent].Inherit {
			if byID[parent].ID == "" {
				return fmt.Errorf("guardrail policy %s inherits unknown policy %q", p.ID, parent)
			}
			if seen[parent] || len(seen) > 5 {
				return fmt.Errorf("guardrail policy %s: inheritance is a cycle or deeper than 5", p.ID)
			}
			seen[parent] = true
		}
	}
	return nil
}

// PolicyStep explains one guardrail's fate for a request.
type PolicyStep struct {
	Guardrail string `json:"guardrail"`
	Active    bool   `json:"active"`
	Reason    string `json:"reason"`
	Policy    string `json:"policy,omitempty"`
}

func attached(list []string, value string) bool {
	return value != "" && slices.Contains(list, value) || slices.Contains(list, "*")
}

// resolvedPolicy flattens inheritance: the parent's guardrails first, then
// the child's; a removal anywhere in the chain wins over an addition.
func (c *Config) resolvedPolicy(p GuardrailPolicy) (adds, removes map[string]string) {
	adds, removes = map[string]string{}, map[string]string{}
	chain := []GuardrailPolicy{p}
	for parent := p.Inherit; parent != "" && len(chain) < 6; {
		found := false
		for _, q := range c.GuardrailPolicies {
			if q.ID == parent {
				chain, parent, found = append([]GuardrailPolicy{q}, chain...), q.Inherit, true
				break
			}
		}
		if !found {
			break
		}
	}
	for _, q := range chain {
		for _, id := range q.Guardrails {
			adds[id] = q.ID
		}
		for _, id := range q.Remove {
			removes[id] = q.ID
		}
	}
	return adds, removes
}

// ActiveGuardrails decides, for one request, which guardrails run: the
// default-on ones for the alias, plus what attached policies add, minus
// what they remove. The steps say why, for the simulator.
func (c *Config) ActiveGuardrails(team, keyID, alias string) (map[string]bool, []PolicyStep, []string) {
	adds, removes := map[string]string{}, map[string]string{}
	matched := []string{}
	if c.Features["guardrail_policies"] {
		for _, p := range c.GuardrailPolicies {
			if attached(p.Teams, team) || attached(p.Keys, keyID) || attached(p.Models, alias) {
				matched = append(matched, p.ID)
				a, r := c.resolvedPolicy(p)
				for id, by := range a {
					adds[id] = by
				}
				for id, by := range r {
					removes[id] = by
				}
			}
		}
	}
	active := map[string]bool{}
	steps := make([]PolicyStep, 0, len(c.Guardrails))
	for _, g := range c.Guardrails {
		st := PolicyStep{Guardrail: g.ID}
		switch {
		case g.Disabled:
			st.Reason = "disabled"
		case !g.AppliesTo(alias):
			st.Reason = "not for this model"
		case removes[g.ID] != "":
			st.Reason, st.Policy = "removed by policy", removes[g.ID]
		case adds[g.ID] != "":
			st.Active, st.Reason, st.Policy = true, "added by policy", adds[g.ID]
		case g.On():
			st.Active, st.Reason = true, "on by default"
		default:
			st.Reason = "off by default; no attached policy adds it"
		}
		active[g.ID] = st.Active
		steps = append(steps, st)
	}
	return active, steps, matched
}
