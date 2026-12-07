package config

import (
	"fmt"
	"reflect"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// yamlIntegerNode captures the original node after yaml.v3 resolves merge
// precedence. No scalar conversion occurs before the integer check.
type yamlIntegerNode struct{ node *yaml.Node }

func (v *yamlIntegerNode) UnmarshalYAML(n *yaml.Node) error { v.node = n; return nil }

type yamlVisit struct {
	node *yaml.Node
	typ  reflect.Type
}

func validateYAMLIntegers(doc *yaml.Node) error {
	return walkYAMLIntegers(doc, reflect.TypeFor[Config](), "configuration", map[yamlVisit]bool{})
}

func walkYAMLIntegers(n *yaml.Node, typ reflect.Type, path string, visited map[yamlVisit]bool) error {
	if n == nil {
		return nil
	}
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	pair := yamlVisit{n, typ}
	if visited[pair] {
		return nil
	}
	visited[pair] = true
	if n.Kind == yaml.DocumentNode {
		if len(n.Content) == 1 {
			return walkYAMLIntegers(n.Content[0], typ, path, visited)
		}
		return nil
	}
	if n.Kind == yaml.AliasNode {
		return walkYAMLIntegers(n.Alias, typ, path, visited)
	}
	if reflect.PointerTo(typ).Implements(reflect.TypeFor[yaml.Unmarshaler]()) {
		return nil
	}
	switch typ.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if n.Kind != yaml.ScalarNode || (n.Tag != "!!int" && n.Tag != "!!null") {
			return fmt.Errorf("%s must be an integer", path)
		}
		if err := n.Decode(reflect.New(typ).Interface()); err != nil {
			return fmt.Errorf("%s must be a valid integer", path)
		}
	case reflect.Struct, reflect.Map:
		if n.Kind != yaml.MappingNode {
			return nil
		}
		var fields map[string]yamlIntegerNode
		if err := n.Decode(&fields); err != nil {
			return fmt.Errorf("%s contains an invalid YAML mapping", path)
		}
		keys := make([]string, 0, len(fields))
		for key := range fields {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			var child reflect.Type
			childPath := path
			if typ.Kind() == reflect.Map {
				child = typ.Elem()
				childPath += ".[entry]"
			} else {
				for i := 0; i < typ.NumField(); i++ {
					f := typ.Field(i)
					tag := strings.Split(f.Tag.Get("yaml"), ",")[0]
					if tag == "" {
						tag = strings.ToLower(f.Name)
					}
					if f.IsExported() && tag == key {
						child = f.Type
						childPath += "." + tag
						break
					}
				}
			}
			if child != nil {
				if err := walkYAMLIntegers(fields[key].node, child, childPath, visited); err != nil {
					return err
				}
			}
		}
	case reflect.Slice, reflect.Array:
		if n.Kind != yaml.SequenceNode {
			return nil
		}
		for i, child := range n.Content {
			if err := walkYAMLIntegers(child, typ.Elem(), fmt.Sprintf("%s[%d]", path, i), visited); err != nil {
				return err
			}
		}
	}
	return nil
}
