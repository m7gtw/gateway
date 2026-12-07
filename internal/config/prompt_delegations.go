package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"

	"go.yaml.in/yaml/v3"
)

const MaxPromptDelegationTeams = 500

type PromptDelegation struct {
	Team    string   `yaml:"team" json:"team"`
	Actions []string `yaml:"actions" json:"actions"`
}
type PromptDelegations []PromptDelegation

func PromptDelegationActions() []string {
	return []string{"prompts:write", "prompts:publish", "prompts:delete"}
}
func (p PromptDelegations) Validate() error {
	if len(p) > MaxPromptDelegationTeams {
		return errors.New("prompt delegations exceed team bound")
	}
	seen := map[string]bool{}
	for _, v := range p {
		if !teamID.MatchString(v.Team) || seen[v.Team] || v.Actions == nil || len(v.Actions) > 3 {
			return errors.New("invalid prompt delegation")
		}
		seen[v.Team] = true
		actions := map[string]bool{}
		for _, a := range v.Actions {
			if actions[a] || (a != "prompts:write" && a != "prompts:publish" && a != "prompts:delete") {
				return errors.New("invalid prompt delegation action")
			}
			actions[a] = true
		}
	}
	return nil
}
func (p PromptDelegations) Clone() PromptDelegations {
	out := make(PromptDelegations, len(p))
	for i, v := range p {
		out[i] = v
		if v.Actions != nil {
			out[i].Actions = append([]string{}, v.Actions...)
		}
	}
	return out
}
func (p PromptDelegations) Fingerprint() string {
	v := p.Clone()
	sort.Slice(v, func(i, j int) bool { return v[i].Team < v[j].Team })
	for i := range v {
		sort.Strings(v[i].Actions)
	}
	raw, _ := json.Marshal(v)
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}
func (p *PromptDelegation) UnmarshalJSON(raw []byte) error {
	var out PromptDelegation
	e := customRoleObject(raw, map[string]func(json.RawMessage) error{"team": func(v json.RawMessage) error { return json.Unmarshal(v, &out.Team) }, "actions": func(v json.RawMessage) error { return json.Unmarshal(v, &out.Actions) }}, "team", "actions")
	if e != nil {
		return e
	}
	if e = (PromptDelegations{out}).Validate(); e != nil {
		return e
	}
	*p = out
	return nil
}
func (p *PromptDelegations) UnmarshalJSON(raw []byte) error {
	if len(raw) > 256<<10 || len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '[' {
		return errors.New("prompt delegations require bounded array")
	}
	type plain []PromptDelegation
	var out plain
	if e := json.Unmarshal(raw, &out); e != nil {
		return e
	}
	v := PromptDelegations(out)
	if e := v.Validate(); e != nil {
		return e
	}
	*p = v.Clone()
	return nil
}
func (p *PromptDelegations) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.SequenceNode {
		return errors.New("prompt delegations require array")
	}
	for _, row := range n.Content {
		if row.Kind != yaml.MappingNode {
			return errors.New("prompt delegation requires object")
		}
		seen := map[string]bool{}
		for i := 0; i < len(row.Content); i += 2 {
			key, v := row.Content[i], row.Content[i+1]
			if key.Tag != "!!str" || seen[key.Value] {
				return errors.New("invalid prompt delegation field")
			}
			seen[key.Value] = true
			switch key.Value {
			case "team":
				if v.Kind != yaml.ScalarNode || v.Tag != "!!str" {
					return errors.New("prompt delegation team requires string")
				}
			case "actions":
				if v.Kind != yaml.SequenceNode {
					return errors.New("prompt delegation actions require array")
				}
				for _, a := range v.Content {
					if a.Kind != yaml.ScalarNode || a.Tag != "!!str" {
						return errors.New("prompt delegation actions require strings")
					}
				}
			default:
				return errors.New("unknown prompt delegation field")
			}
		}
	}
	var raw any
	if e := n.Decode(&raw); e != nil {
		return e
	}
	b, e := json.Marshal(raw)
	if e != nil {
		return e
	}
	return p.UnmarshalJSON(b)
}
func validatePromptDelegationPresence(doc *yaml.Node) error {
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	n := doc.Content[0]
	for i := 0; i < len(n.Content); i += 2 {
		if n.Content[i].Value == "prompt_delegations" && n.Content[i+1].Kind != yaml.SequenceNode {
			return errors.New("prompt delegations require array")
		}
	}
	return nil
}
func (c *Config) ValidatePromptDelegations() error {
	if e := c.PromptDelegations.Validate(); e != nil {
		return e
	}
	required := []string{"prompt_management", "prompt_scoped_read", "console_users", "granular_rbac"}
	if c.Features["prompt_scoped_write"] {
		for _, name := range required {
			if !c.Features[name] {
				return errors.New("prompt_scoped_write requires prompt management, scoped reads and named granular identities")
			}
		}
	}
	if c.Features["prompt_scoped_publish"] && !c.Features["prompt_scoped_write"] {
		return errors.New("prompt_scoped_publish requires prompt_scoped_write")
	}
	if c.Features["prompt_delegation_management"] && (!c.Features["prompt_management"] || !c.Features["console_users"] || !c.Features["granular_rbac"]) {
		return errors.New("prompt_delegation_management requires prompt management and named granular identities")
	}
	return nil
}
