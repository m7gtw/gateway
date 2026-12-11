package config

import (
	"encoding/json"
	"errors"
	"go.yaml.in/yaml/v3"
	"net/url"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

const (
	PassthroughPathMaxBytes       = 2048
	PassthroughSuffixMaxSegments  = 32
	PassthroughQueryMaxItems      = 32
	PassthroughQueryNameMaxBytes  = 64
	PassthroughQueryMaxBytes      = 8192
	PassthroughQueryValueMaxBytes = 1024
	PassthroughJSONMaxBytes       = 65536
)

var passthroughAlias = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
var passthroughQueryName = lazyregexp.New(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)
var errPassthrough = errors.New("invalid passthrough policy")

type PassthroughPolicy struct {
	Method             string   `yaml:"method" json:"method"`
	UpstreamPath       string   `yaml:"upstream_path" json:"upstream_path"`
	IncludeSubpath     bool     `yaml:"include_subpath,omitempty" json:"include_subpath,omitempty"`
	UsageProfile       string   `yaml:"usage_profile,omitempty" json:"usage_profile"`
	AllowedQueryParams []string `yaml:"allowed_query_params,omitempty" json:"allowed_query_params"`
	// ClientKeepalive lets the gateway write SSE keepalive comments to the
	// client of this alias while its provider is silent. Passthrough promises
	// the provider's bytes unchanged, so the comment (which carries no data)
	// is an opt-in of the alias; the interval is network.client_keepalive_interval.
	ClientKeepalive bool `yaml:"client_keepalive,omitempty" json:"client_keepalive,omitempty"`
}

func ClonePassthroughPolicy(p *PassthroughPolicy) *PassthroughPolicy {
	if p == nil {
		return nil
	}
	v := *p
	v.AllowedQueryParams = append([]string{}, p.AllowedQueryParams...)
	return &v
}
func ModelHasPassthrough(m *Model) bool { return m != nil && m.Passthrough != nil }
func (p PassthroughPolicy) EffectiveUsageProfile() string {
	if p.UsageProfile == "" {
		return "none"
	}
	return p.UsageProfile
}
func ValidPassthroughAlias(id string) bool { return passthroughAlias.MatchString(id) }

// ValidPassthroughPath is deliberately canonical: no escapes, authority,
// cleaning, query, fragments or reinterpretation by an HTTP intermediary.
func ValidPassthroughPath(path string) bool {
	if len(path) == 0 || len(path) > PassthroughPathMaxBytes || path[0] != '/' || strings.Contains(path, "//") {
		return false
	}
	for _, r := range path {
		if r < 0x21 || r > 0x7e || strings.ContainsRune(`%\\?#`, r) {
			return false
		}
	}
	for _, part := range strings.Split(path, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}
func ValidPassthroughQueryName(name string) bool {
	if !passthroughQueryName.MatchString(name) {
		return false
	}
	n := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(name, "-", ""), "_", ""))
	for _, bad := range []string{"authorization", "authentication", "apikey", "accesskey", "secret", "token", "credential", "password", "cookie", "forwarded", "realip", "proxy", "connection", "upgrade", "transferencoding", "trailer", "host", "signature", "sig", "key", "auth", "contentlength", "acceptencoding"} {
		if strings.Contains(n, bad) {
			return false
		}
	}
	return true
}
func NormalizePassthroughPolicy(p *PassthroughPolicy) (*PassthroughPolicy, error) {
	if p == nil {
		return nil, nil
	}
	v := ClonePassthroughPolicy(p)
	switch v.Method {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE":
	default:
		return nil, errPassthrough
	}
	if !ValidPassthroughPath(v.UpstreamPath) {
		return nil, errPassthrough
	}
	v.UsageProfile = v.EffectiveUsageProfile()
	switch v.UsageProfile {
	case "none", "openai_chat", "openai_responses", "anthropic_messages", "gemini_generate_content":
	default:
		return nil, errPassthrough
	}
	if len(v.AllowedQueryParams) > PassthroughQueryMaxItems {
		return nil, errPassthrough
	}
	seen := map[string]bool{}
	for _, name := range v.AllowedQueryParams {
		if !ValidPassthroughQueryName(name) || seen[name] {
			return nil, errPassthrough
		}
		seen[name] = true
	}
	return v, nil
}
func (p *PassthroughPolicy) UnmarshalJSON(raw []byte) error {
	decoded, err := decodePromptJSON(raw)
	if err != nil {
		return errPassthrough
	}
	fields, ok := decoded.(map[string]any)
	if !ok {
		return errPassthrough
	}
	for k, v := range fields {
		switch k {
		case "method", "upstream_path", "usage_profile":
			if s, ok := v.(string); !ok || s == "" {
				return errPassthrough
			}
		case "include_subpath", "client_keepalive":
			if _, ok := v.(bool); !ok {
				return errPassthrough
			}
		case "allowed_query_params":
			a, ok := v.([]any)
			if !ok {
				return errPassthrough
			}
			for _, s := range a {
				if _, ok := s.(string); !ok {
					return errPassthrough
				}
			}
		default:
			return errPassthrough
		}
	}
	type plain PassthroughPolicy
	var out plain
	if json.Unmarshal(raw, &out) != nil {
		return errPassthrough
	}
	v, err := NormalizePassthroughPolicy((*PassthroughPolicy)(&out))
	if err != nil {
		return err
	}
	*p = *v
	return nil
}
func (p *PassthroughPolicy) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return errPassthrough
	}
	obj := map[string]any{}
	for i := 0; i < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Kind != yaml.ScalarNode || k.Tag != "!!str" {
			return errPassthrough
		}
		if _, ok := obj[k.Value]; ok {
			return errPassthrough
		}
		switch k.Value {
		case "method", "upstream_path", "usage_profile":
			if v.Kind != yaml.ScalarNode || v.Tag != "!!str" {
				return errPassthrough
			}
			obj[k.Value] = v.Value
		case "include_subpath", "client_keepalive":
			if v.Kind != yaml.ScalarNode || v.Tag != "!!bool" || (v.Value != "true" && v.Value != "false") {
				return errPassthrough
			}
			obj[k.Value] = v.Value == "true"
		case "allowed_query_params":
			if v.Kind != yaml.SequenceNode {
				return errPassthrough
			}
			a := []string{}
			for _, s := range v.Content {
				if s.Kind != yaml.ScalarNode || s.Tag != "!!str" {
					return errPassthrough
				}
				a = append(a, s.Value)
			}
			obj[k.Value] = a
		default:
			return errPassthrough
		}
	}
	raw, _ := json.Marshal(obj)
	return p.UnmarshalJSON(raw)
}
func ValidateModelPassthrough(m Model) error {
	if m.Passthrough == nil {
		if m.Supports("passthrough") {
			return errPassthrough
		}
		return nil
	}
	if _, err := NormalizePassthroughPolicy(m.Passthrough); err != nil {
		return err
	}
	if !ValidPassthroughAlias(m.ID) || m.IsAlias() || len(m.Capabilities) != 1 || !m.Supports("passthrough") || len(m.Targets) != 1 || m.AutoRoute != nil || m.SystemPrompt != nil || m.Cache != nil || m.SemanticCache != nil || m.Retry != nil || m.ContextWindowFallback != "" || m.ContentPolicyFallback != "" || m.RoutingStrategy != "" || m.LatencyRouting != nil || m.UnsupportedParameters != "" || m.StreamUsage != "" || m.StreamSettleOnDisconnect != "" {
		return errPassthrough
	}
	t := m.Targets[0]
	if t.API != "" || len(t.Paths) != 0 || len(t.RequestDefaults) != 0 || len(t.RequestOverrides) != 0 || len(t.DropParameters) != 0 || len(t.DropPresets) != 0 || t.ThinkingMode != "" || t.MaxOutputTokens != 0 || t.MaxInputTokens != 0 || t.MaxInputTokensMarginPercent != nil || t.PromptCache != nil {
		return errPassthrough
	}
	return nil
}
func (c *Config) ValidatePassthrough() error {
	for i := range c.Models {
		m := &c.Models[i]
		if err := ValidateModelPassthrough(*m); err != nil {
			return err
		}
		if m.AliasOf != "" {
			var base *Model
			for j := range c.Models {
				if c.Models[j].ID == m.AliasOf {
					base = &c.Models[j]
					break
				}
			}
			if base != nil && base.Passthrough != nil && !ValidPassthroughAlias(m.ID) {
				return errPassthrough
			}
		}
		if m.Passthrough == nil {
			continue
		}
		m.Passthrough, _ = NormalizePassthroughPolicy(m.Passthrough)
		for _, p := range c.Providers {
			if p.ID != m.Targets[0].Provider {
				continue
			}
			u, err := url.Parse(p.BaseURL)
			if err != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || (u.Path != "" && !ValidPassthroughPath(strings.TrimRight(u.Path, "/")+"/")) {
				return errPassthrough
			}
			switch m.Passthrough.UsageProfile {
			case "openai_chat", "openai_responses":
				if p.Protocol != "openai" {
					return errPassthrough
				}
			case "anthropic_messages":
				if p.Protocol != "anthropic" {
					return errPassthrough
				}
			case "gemini_generate_content":
				if p.Protocol != "gemini" {
					return errPassthrough
				}
			}
		}
	}
	return nil
}
