package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"go.yaml.in/yaml/v3"
	"io"
	"regexp"
)

func keySecurityObject(raw []byte, allowed map[string]func(json.RawMessage) error) error {
	if len(raw) > 16384 {
		return errors.New("key security object exceeds bounds")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	t, e := d.Token()
	if e != nil || t != json.Delim('{') {
		return errors.New("key security requires object")
	}
	seen := map[string]bool{}
	for d.More() {
		t, e = d.Token()
		k, ok := t.(string)
		if e != nil || !ok || seen[k] || allowed[k] == nil {
			return errors.New("invalid key security member")
		}
		seen[k] = true
		var v json.RawMessage
		if d.Decode(&v) != nil || bytes.Equal(v, []byte("null")) {
			return errors.New("invalid key security value")
		}
		if e = allowed[k](v); e != nil {
			return e
		}
	}
	if _, e = d.Token(); e != nil {
		return e
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("invalid key security trailing value")
	}
	return nil
}
func (p *KeyPolicy) UnmarshalJSON(raw []byte) error {
	var q KeyPolicy
	e := keySecurityObject(raw, map[string]func(json.RawMessage) error{
		"max_expiring_lifetime": func(v json.RawMessage) error { return json.Unmarshal(v, &q.MaxExpiringLifetime) }, "require_owner": func(v json.RawMessage) error { return json.Unmarshal(v, &q.RequireOwner) }, "required_tags": func(v json.RawMessage) error { return json.Unmarshal(v, &q.RequiredTags) }})
	if e != nil {
		return e
	}
	if e = q.Validate(); e != nil {
		return e
	}
	*p = q
	return nil
}
func (p *KeyLifecycle) UnmarshalJSON(raw []byte) error {
	var q KeyLifecycle
	e := keySecurityObject(raw, map[string]func(json.RawMessage) error{
		"interval": func(v json.RawMessage) error { return json.Unmarshal(v, &q.Interval) }, "state_timeout": func(v json.RawMessage) error { return json.Unmarshal(v, &q.StateTimeout) }, "batch_size": func(v json.RawMessage) error { var n int; e := json.Unmarshal(v, &n); q.BatchSize = &n; return e }, "warning_before": func(v json.RawMessage) error { return json.Unmarshal(v, &q.WarningBefore) }})
	if e != nil {
		return e
	}
	if e = q.Validate(); e != nil {
		return e
	}
	*p = q
	return nil
}
func validateKeySecurityYAML(doc *yaml.Node) error {
	var walk func(*yaml.Node, string) error
	walk = func(n *yaml.Node, path string) error {
		if n.Kind == yaml.DocumentNode {
			for _, v := range n.Content {
				if e := walk(v, path); e != nil {
					return e
				}
			}
			return nil
		}
		if n.Kind != yaml.MappingNode {
			return nil
		}
		seen := map[string]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			next := path + "." + k.Value
			if path == ".security" && (k.Value == "key_policy" || k.Value == "key_lifecycle") {
				if seen[k.Value] || v.Kind != yaml.MappingNode {
					return errors.New("key security YAML requires unique objects")
				}
				seen[k.Value] = true
				var b any
				if e := v.Decode(&b); e != nil {
					return e
				}
				raw, e := json.Marshal(b)
				if e != nil {
					return e
				}
				if k.Value == "key_policy" {
					var p KeyPolicy
					if e = json.Unmarshal(raw, &p); e != nil {
						return e
					}
				} else {
					var p KeyLifecycle
					if e = json.Unmarshal(raw, &p); e != nil {
						return e
					}
				}
				members := map[string]bool{}
				for j := 0; j < len(v.Content); j += 2 {
					name, val := v.Content[j], v.Content[j+1]
					if members[name.Value] || val.Tag == "!!null" {
						return errors.New("invalid key security YAML member")
					}
					members[name.Value] = true
					if name.Value == "batch_size" {
						if val.Tag != "!!int" || !regexp.MustCompile(`^(0|[1-9][0-9]*)$`).MatchString(val.Value) {
							return errors.New("key lifecycle batch requires decimal integer")
						}
					}
				}
				continue
			}
			if e := walk(v, next); e != nil {
				return e
			}
		}
		return nil
	}
	return walk(doc, "")
}

func keySecurityYAMLObject(n *yaml.Node, kinds map[string]string) ([]byte, error) {
	if n.Kind != yaml.MappingNode {
		return nil, errors.New("key security requires object")
	}
	seen := map[string]bool{}
	for i := 0; i < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		kind, ok := kinds[k.Value]
		if k.Tag != "!!str" || !ok || seen[k.Value] {
			return nil, errors.New("invalid key security YAML member")
		}
		seen[k.Value] = true
		switch kind {
		case "strings":
			if v.Kind != yaml.SequenceNode {
				return nil, errors.New("key security requires string list")
			}
			for _, item := range v.Content {
				if item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
					return nil, errors.New("key security requires string list")
				}
			}
		case "int":
			if v.Kind != yaml.ScalarNode || v.Tag != "!!int" || !managedCacheDecimal.MatchString(v.Value) {
				return nil, errors.New("key lifecycle batch requires decimal integer")
			}
		default:
			if v.Kind != yaml.ScalarNode || v.Tag != kind {
				return nil, errors.New("invalid key security YAML scalar")
			}
		}
	}
	var value any
	if n.Decode(&value) != nil {
		return nil, errors.New("invalid key security object")
	}
	return json.Marshal(value)
}
func (p *KeyPolicy) UnmarshalYAML(n *yaml.Node) error {
	raw, e := keySecurityYAMLObject(n, map[string]string{"max_expiring_lifetime": "!!str", "require_owner": "!!bool", "required_tags": "strings"})
	if e != nil {
		return e
	}
	return p.UnmarshalJSON(raw)
}
func (p *KeyLifecycle) UnmarshalYAML(n *yaml.Node) error {
	raw, e := keySecurityYAMLObject(n, map[string]string{"interval": "!!str", "state_timeout": "!!str", "batch_size": "int", "warning_before": "strings"})
	if e != nil {
		return e
	}
	return p.UnmarshalJSON(raw)
}
