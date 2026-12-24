package config

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"

	"go.yaml.in/yaml/v3"
)

// SystemPromptPolicy binds inference to a still-current, team-owned publication.
// It deliberately carries no prompt content or client-supplied variables.
type SystemPromptPolicy struct {
	PromptID  string `yaml:"prompt_id" json:"prompt_id"`
	OwnerTeam string `yaml:"owner_team" json:"owner_team"`
	Revision  int    `yaml:"revision" json:"revision"`
	Position  string `yaml:"position,omitempty" json:"position,omitempty"`

	// PlaygroundMCPServers are console test preferences, not grants.
	PlaygroundMCPServers []string `yaml:"playground_mcp_servers,omitempty" json:"playground_mcp_servers,omitempty"`
}

func CloneSystemPromptPolicy(p *SystemPromptPolicy) *SystemPromptPolicy {
	if p == nil {
		return nil
	}
	v := *p
	v.PlaygroundMCPServers = slices.Clone(p.PlaygroundMCPServers)
	return &v
}
func (p SystemPromptPolicy) EffectivePosition() string {
	if p.Position == "" {
		return "replace"
	}
	return p.Position
}
func ModelHasSystemPrompt(m *Model) bool { return m != nil && m.SystemPrompt != nil }
func NormalizeSystemPromptPolicy(p *SystemPromptPolicy) (*SystemPromptPolicy, error) {
	if p == nil {
		return nil, nil
	}
	v := CloneSystemPromptPolicy(p)
	if !ValidPromptID(v.PromptID) || v.OwnerTeam == "" || len(v.OwnerTeam) > 128 || !validPromptText(v.OwnerTeam, false) || v.Revision < 1 || v.Revision > MaxPromptRevisions || (v.Position != "" && v.Position != "replace" && v.Position != "prepend") {
		return nil, errors.New("invalid system prompt reference")
	}
	if len(v.PlaygroundMCPServers) > 8 {
		return nil, errors.New("at most eight Playground MCP servers are allowed")
	}
	slices.Sort(v.PlaygroundMCPServers)
	for i, id := range v.PlaygroundMCPServers {
		if !ValidMCPToolName(id) || id == "." || id == ".." || (i > 0 && id == v.PlaygroundMCPServers[i-1]) {
			return nil, errors.New("invalid or duplicate Playground MCP server")
		}
	}
	v.Position = v.EffectivePosition()
	return v, nil
}
func EqualSystemPromptPolicy(a, b *SystemPromptPolicy) bool {
	x, e := NormalizeSystemPromptPolicy(a)
	y, f := NormalizeSystemPromptPolicy(b)
	if e != nil || f != nil {
		return false
	}
	if x == nil || y == nil {
		return x == nil && y == nil
	}
	return x.PromptID == y.PromptID && x.OwnerTeam == y.OwnerTeam && x.Revision == y.Revision &&
		x.Position == y.Position && slices.Equal(x.PlaygroundMCPServers, y.PlaygroundMCPServers)
}
func (p *SystemPromptPolicy) UnmarshalJSON(raw []byte) error {
	v, err := decodePromptJSON(raw)
	if err != nil {
		return errors.New("invalid system prompt reference")
	}
	fields, ok := v.(map[string]any)
	if !ok {
		return errors.New("invalid system prompt reference")
	}
	for k, v := range fields {
		switch k {
		case "prompt_id", "owner_team", "position":
			if text, ok := v.(string); !ok || text == "" {
				return errors.New("invalid system prompt reference")
			}
		case "playground_mcp_servers":
			if _, ok := v.([]any); !ok {
				return errors.New("invalid system prompt reference")
			}
		case "revision":
			if _, ok := v.(json.Number); !ok {
				return errors.New("invalid system prompt reference")
			}
		default:
			return errors.New("invalid system prompt reference")
		}
	}
	type plain SystemPromptPolicy
	var out plain
	if json.Unmarshal(raw, &out) != nil {
		return errors.New("invalid system prompt reference")
	}
	if _, err := NormalizeSystemPromptPolicy((*SystemPromptPolicy)(&out)); err != nil {
		return err
	}
	*p = SystemPromptPolicy(out)
	return nil
}
func validateSystemPromptYAML(doc *yaml.Node) error {
	bad := func() error { return errors.New("invalid system prompt YAML") }
	var root map[string]promptYAMLField
	if doc.Decode(&root) != nil {
		return bad()
	}
	models := root["models"].node
	if models == nil || models.Kind != yaml.SequenceNode {
		return nil
	}
	for _, model := range models.Content {
		var m map[string]promptYAMLField
		if model.Decode(&m) != nil {
			return bad()
		}
		raw, present := m["system_prompt"]
		if !present {
			continue
		}
		n := raw.node
		if n == nil || n.Kind != yaml.MappingNode {
			return bad()
		}
		var fields map[string]promptYAMLField
		if n.Decode(&fields) != nil {
			return bad()
		}
		for k, f := range fields {
			v := f.node
			if v == nil {
				return bad()
			}
			switch k {
			case "prompt_id", "owner_team", "position":
				if v.Kind != yaml.ScalarNode || v.Tag != "!!str" || v.Value == "" {
					return bad()
				}
			case "playground_mcp_servers":
				if v.Kind != yaml.SequenceNode {
					return bad()
				}
				for _, item := range v.Content {
					if item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
						return bad()
					}
				}
			case "revision":
				if v.Kind != yaml.ScalarNode || v.Tag != "!!int" || v.Value == "" {
					return bad()
				}
				for _, r := range v.Value {
					if r < '0' || r > '9' {
						return bad()
					}
				}
				if value, err := strconv.Atoi(v.Value); err != nil || strconv.Itoa(value) != v.Value {
					return bad()
				}
			default:
				return bad()
			}
		}
		var p SystemPromptPolicy
		if n.Decode(&p) != nil {
			return bad()
		}
		if _, err := NormalizeSystemPromptPolicy(&p); err != nil {
			return bad()
		}
	}
	return nil
}
func ValidateModelSystemPrompt(m Model) error {
	if m.SystemPrompt == nil {
		return nil
	}
	if _, err := NormalizeSystemPromptPolicy(m.SystemPrompt); err != nil {
		return err
	}
	if m.IsAlias() || m.AutoRoute != nil || len(m.Capabilities) != 1 || m.Capabilities[0] != "chat" {
		return errors.New("system prompt requires an exclusive chat capability without auto_route")
	}
	return nil
}

// ValidateSystemPrompts also prevents a semantic fallback from escaping policy.
func (c *Config) ValidateSystemPrompts() error {
	for _, m := range c.Models {
		if err := ValidateModelSystemPrompt(m); err != nil {
			return err
		}
		if m.SystemPrompt == nil {
			continue
		}
		seen := map[string]bool{}
		var walk func(*Model) error
		walk = func(current *Model) error {
			if seen[current.ID] {
				return nil
			}
			seen[current.ID] = true
			for _, id := range []string{current.ContextWindowFallback, current.ContentPolicyFallback} {
				if id == "" {
					continue
				}
				dest, _ := c.resolveDeclaredModel(id)
				if dest == nil || !EqualSystemPromptPolicy(m.SystemPrompt, dest.SystemPrompt) {
					return errors.New("system prompt fallback must preserve the complete reference")
				}
				if err := walk(dest); err != nil {
					return err
				}
			}
			return nil
		}
		if err := walk(&m); err != nil {
			return err
		}
	}
	return nil
}

type systemPromptBound struct {
	Minimum int `json:"minimum"`
	Maximum int `json:"maximum"`
}
type systemPromptPosition struct {
	Default string   `json:"default"`
	Values  []string `json:"values"`
}
type systemPromptID struct {
	Pattern string `json:"pattern"`
}
type systemPromptOwner struct {
	MaxBytes int `json:"max_bytes"`
}
type SystemPromptDefinition struct {
	Key                 string               `json:"key"`
	Group               string               `json:"group"`
	Kind                string               `json:"kind"`
	Default             *string              `json:"default"`
	Capabilities        []string             `json:"capabilities"`
	PromptSource        string               `json:"prompt_source"`
	Publication         string               `json:"publication"`
	Owner               string               `json:"owner"`
	SchemaProfile       string               `json:"schema_profile"`
	Roles               []string             `json:"roles"`
	Variables           bool                 `json:"variables"`
	PromptID            systemPromptID       `json:"prompt_id"`
	OwnerTeam           systemPromptOwner    `json:"owner_team"`
	Revision            systemPromptBound    `json:"revision"`
	Position            systemPromptPosition `json:"position"`
	AutoRoute           bool                 `json:"auto_route"`
	Sources             []string             `json:"sources"`
	RestartRequired     bool                 `json:"restart_required"`
	YAMLRequiresRestart bool                 `json:"yaml_requires_restart"`
}

func (SystemPromptDefinition) parameterDescriptor()         {}
func (d SystemPromptDefinition) bootSpec() (string, string) { return d.Key, "" }
func SystemPromptMetadata() SystemPromptDefinition {
	return SystemPromptDefinition{Key: "models[].system_prompt", Group: "models", Kind: "enforced_system_prompt", Capabilities: []string{"chat"}, PromptSource: "registry", Publication: "current_published_revision", Owner: "authenticated_team", SchemaProfile: PromptSchemaProfile, Roles: []string{"system"}, PromptID: systemPromptID{"^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$"}, OwnerTeam: systemPromptOwner{128}, Revision: systemPromptBound{1, MaxPromptRevisions}, Position: systemPromptPosition{"replace", []string{"replace", "prepend"}}, Sources: []string{"yaml", "console"}, YAMLRequiresRestart: true}
}
func ParameterDefinitionsV20() ParameterCatalogV2 {
	out := ParameterDefinitionsV19()
	out.Version = 20
	out.Parameters = append(out.Parameters, SystemPromptMetadata())
	return out
}
