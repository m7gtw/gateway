package parameters

import (
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// SchemaFields indexes API fields by immediate parent and schema name. A field
// named only under another configuration block cannot prove parity.
type SchemaFields struct {
	names   map[string]bool
	pairs   map[[2]string]bool
	schemas map[string]map[string]bool
	owners  map[string]map[string]bool
}

func (s SchemaFields) Has(owners []string, parent, leaf string) bool {
	if parent == "" && s.names[leaf] || parent != "" && s.pairs[[2]string{parent, leaf}] {
		return true
	}
	for _, owner := range owners {
		if _, ok := s.owners[owner]; !ok {
			base := strings.TrimSuffix(owner, "Config")
			if base == "" {
				base = owner
			}
			seen := map[string]bool{}
			for name, properties := range s.schemas {
				suffix, has := strings.CutPrefix(name, base)
				first, _ := utf8.DecodeRuneInString(suffix)
				if name == owner || has && (suffix == "" || unicode.IsUpper(first)) || owner == "NamedOIDCProvider" && (name == "NamedOIDCPolicy" || name == "NamedOIDCTrust") {
					maps.Copy(seen, properties)
				}
			}
			s.owners[owner] = seen
		}
		if s.owners[owner][leaf] {
			return true
		}
	}
	return false
}

func properties(root, node object, depth int) (object, error) {
	out := object{}
	if depth > 12 {
		return out, nil
	}
	node, err := resolve(root, node)
	if err != nil {
		return nil, err
	}
	maps.Copy(out, obj(node["properties"]))
	for _, keyword := range []string{"allOf", "oneOf", "anyOf", "items", "additionalProperties"} {
		subs := list(node[keyword])
		if keyword == "items" || keyword == "additionalProperties" {
			if child := obj(node[keyword]); child != nil {
				subs = []any{child}
			}
		}
		for _, sub := range subs {
			children, err := properties(root, obj(sub), depth+1)
			if err != nil {
				return nil, err
			}
			maps.Copy(out, children)
		}
	}
	return out, nil
}

func OpenAPISchemaFields(tree fs.FS) (*SchemaFields, error) {
	raw, err := fs.ReadFile(tree, "api/openapi.yaml")
	if err != nil {
		return nil, err
	}
	var root object
	if err = yaml.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	index := &SchemaFields{map[string]bool{}, map[[2]string]bool{}, map[string]map[string]bool{}, map[string]map[string]bool{}}
	schemas := obj(obj(root["components"])["schemas"])
	if len(schemas) == 0 {
		return nil, fmt.Errorf("OpenAPI components.schemas is empty")
	}
	type visitedKey struct{ ref, parent string }
	visited := map[visitedKey]int{}
	var collect func(object, string, map[string]bool, int, int) error
	collect = func(schema object, parent string, owner map[string]bool, depth, limit int) error {
		if depth > limit {
			return nil
		}
		if ref := field(schema, "$ref"); ref != "" && owner == nil {
			k := visitedKey{ref, parent}
			if old, ok := visited[k]; ok && old <= depth {
				return nil
			}
			visited[k] = depth
		}
		props, err := properties(root, schema, 0)
		if err != nil {
			return err
		}
		for name, sub := range props {
			if owner != nil {
				owner[name] = true
			} else {
				index.names[name] = true
				if parent != "" {
					index.pairs[[2]string{parent, name}] = true
				}
			}
			if err = collect(obj(sub), name, owner, depth+1, limit); err != nil {
				return err
			}
		}
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(schemas)) {
		schema := obj(schemas[name])
		index.schemas[name] = map[string]bool{}
		if err = collect(schema, "", index.schemas[name], 0, 3); err != nil {
			return nil, err
		}
		if err = collect(schema, "", nil, 0, 8); err != nil {
			return nil, err
		}
	}
	var bodies func(any, int) error
	bodies = func(value any, depth int) error {
		if depth > 12 {
			return nil
		}
		switch node := value.(type) {
		case object:
			if schema := obj(node["schema"]); schema != nil {
				if err := collect(schema, "", nil, 0, 8); err != nil {
					return err
				}
			}
			for _, v := range node {
				if err := bodies(v, depth+1); err != nil {
					return err
				}
			}
		case []any:
			for _, v := range node {
				if err := bodies(v, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return index, bodies(root["paths"], 0)
}
