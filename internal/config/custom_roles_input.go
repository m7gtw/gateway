package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"go.yaml.in/yaml/v3"
	"io"
)

func customRoleObject(raw []byte, fields map[string]func(json.RawMessage) error, required ...string) error {
	if len(raw) > 256<<10 {
		return errors.New("custom role object exceeds bounds")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	t, e := d.Token()
	if e != nil || t != json.Delim('{') {
		return errors.New("custom roles require an object")
	}
	seen := map[string]bool{}
	for d.More() {
		t, e = d.Token()
		k, ok := t.(string)
		if e != nil || !ok || seen[k] || fields[k] == nil {
			return errors.New("invalid custom role field")
		}
		seen[k] = true
		var v json.RawMessage
		if d.Decode(&v) != nil || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return errors.New("invalid custom role value")
		}
		if e = fields[k](v); e != nil {
			return errors.New("invalid custom role value")
		}
	}
	if _, e = d.Token(); e != nil {
		return e
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("invalid custom role object")
	}
	for _, k := range required {
		if !seen[k] {
			return errors.New("incomplete custom role object")
		}
	}
	return nil
}
func (r *CustomRole) UnmarshalJSON(raw []byte) error {
	var v CustomRole
	e := customRoleObject(raw, map[string]func(json.RawMessage) error{"id": func(b json.RawMessage) error { return json.Unmarshal(b, &v.ID) }, "name": func(b json.RawMessage) error { return json.Unmarshal(b, &v.Name) }, "base_role": func(b json.RawMessage) error { return json.Unmarshal(b, &v.BaseRole) }, "permissions": func(b json.RawMessage) error { return json.Unmarshal(b, &v.Permissions) }, "disabled": func(b json.RawMessage) error { return json.Unmarshal(b, &v.Disabled) }}, "id", "name", "base_role", "permissions")
	if e != nil {
		return e
	}
	if e = v.Validate(); e != nil {
		return e
	}
	*r = v
	return nil
}
func (b *CustomRoleBinding) UnmarshalJSON(raw []byte) error {
	var v CustomRoleBinding
	e := customRoleObject(raw, map[string]func(json.RawMessage) error{"user_id": func(b json.RawMessage) error { return json.Unmarshal(b, &v.UserID) }, "role_id": func(b json.RawMessage) error { return json.Unmarshal(b, &v.RoleID) }}, "user_id", "role_id")
	if e != nil {
		return e
	}
	if !ValidConsoleUserID(v.UserID) || !ValidCustomRoleID(v.RoleID) {
		return errors.New("invalid custom role binding")
	}
	*b = v
	return nil
}
func (c *CustomRolesConfig) UnmarshalJSON(raw []byte) error {
	v := CustomRolesConfig{Roles: []CustomRole{}, Bindings: []CustomRoleBinding{}}
	e := customRoleObject(raw, map[string]func(json.RawMessage) error{"roles": func(b json.RawMessage) error { return json.Unmarshal(b, &v.Roles) }, "bindings": func(b json.RawMessage) error { return json.Unmarshal(b, &v.Bindings) }})
	if e != nil {
		return e
	}
	if e = v.Validate(); e != nil {
		return e
	}
	*c = v
	return nil
}
func customRoleYAMLJSON(n *yaml.Node) ([]byte, error) {
	if n.Kind != yaml.MappingNode {
		return nil, errors.New("custom roles require object")
	}
	seen := map[string]bool{}
	for i := 0; i < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Tag != "!!str" || seen[k.Value] || v.Tag == "!!null" {
			return nil, errors.New("invalid custom roles YAML")
		}
		seen[k.Value] = true
	}
	for i := 0; i < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		switch k.Value {
		case "roles", "bindings", "permissions":
			if v.Kind != yaml.SequenceNode {
				return nil, errors.New("custom roles require lists")
			}
			for _, item := range v.Content {
				if k.Value == "permissions" {
					if item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
						return nil, errors.New("custom role permissions require strings")
					}
				} else {
					if _, e := customRoleYAMLJSON(item); e != nil {
						return nil, e
					}
				}
			}
		case "disabled":
			if v.Kind != yaml.ScalarNode || v.Tag != "!!bool" {
				return nil, errors.New("custom role disabled requires boolean")
			}
		default:
			if v.Kind != yaml.ScalarNode || v.Tag != "!!str" {
				return nil, errors.New("custom role fields require strings")
			}
		}
	}
	var v any
	if n.Decode(&v) != nil {
		return nil, errors.New("invalid custom roles YAML")
	}
	return json.Marshal(v)
}
func (r *CustomRole) UnmarshalYAML(n *yaml.Node) error {
	b, e := customRoleYAMLJSON(n)
	if e != nil {
		return e
	}
	return r.UnmarshalJSON(b)
}
func (c *CustomRolesConfig) UnmarshalYAML(n *yaml.Node) error {
	b, e := customRoleYAMLJSON(n)
	if e != nil {
		return e
	}
	return c.UnmarshalJSON(b)
}

func validateCustomRolePresence(doc *yaml.Node) error {
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	n := doc.Content[0]
	for i := 0; i < len(n.Content); i += 2 {
		if n.Content[i].Value == "custom_roles" && n.Content[i+1].Kind != yaml.MappingNode {
			return errors.New("custom roles require an object")
		}
	}
	return nil
}
