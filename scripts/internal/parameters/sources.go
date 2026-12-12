// Package parameters reads the gateway's declared configuration and the operator guide.
package parameters

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"io/fs"
	"maps"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Key records where a terminal YAML field is declared.
type Key struct {
	Path, Owner, File string
	Line              int
	Owners            []string
}

func ConfigKeys(tree fs.FS) ([]Key, error) { return configKeys(tree, true) }

func configKeys(tree fs.FS, terminalsOnly bool) ([]Key, error) {
	files, err := fs.Glob(tree, "internal/config/*.go")
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	types := map[string]ast.Expr{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := fs.ReadFile(tree, name)
		if err != nil {
			return nil, err
		}
		f, err := parser.ParseFile(fset, name, raw, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, d := range f.Decls {
			decl, ok := d.(*ast.GenDecl)
			if !ok || decl.Tok != token.TYPE {
				continue
			}
			for _, s := range decl.Specs {
				spec := s.(*ast.TypeSpec)
				if types[spec.Name.Name] != nil {
					return nil, fmt.Errorf("duplicate config type %s", spec.Name)
				}
				types[spec.Name.Name] = spec.Type
			}
		}
	}
	if types["Config"] == nil {
		return nil, errors.New("config.Config is missing")
	}
	var keys []Key
	parents := map[string]bool{}
	visiting := map[string]bool{}
	var walk func(ast.Expr, string, string, []string) error
	walk = func(expr ast.Expr, prefix, owner string, chain []string) error {
		switch node := expr.(type) {
		case *ast.ParenExpr:
			return walk(node.X, prefix, owner, chain)
		case *ast.StarExpr:
			return walk(node.X, prefix, owner, chain)
		case *ast.ArrayType:
			return walk(node.Elt, prefix+"[]", owner, chain)
		case *ast.MapType:
			return walk(node.Value, prefix+"{}", owner, chain)
		case *ast.Ident:
			if def := types[node.Name]; def != nil {
				if visiting[node.Name] {
					return fmt.Errorf("recursive config type %s", node.Name)
				}
				visiting[node.Name] = true
				defer delete(visiting, node.Name)
				return walk(def, prefix, node.Name, append([]string{node.Name}, chain...))
			}
		case *ast.StructType:
			for _, f := range node.Fields.List {
				if f.Tag == nil || len(f.Names) > 0 && !f.Names[0].IsExported() {
					continue
				}
				tag, err := strconv.Unquote(f.Tag.Value)
				if err != nil {
					return err
				}
				parts := strings.Split(reflect.StructTag(tag).Get("yaml"), ",")
				next := prefix
				childChain := chain
				switch parts[0] {
				case "-":
					continue
				case "":
					if !slices.Contains(parts[1:], "inline") {
						continue
					}
				default:
					if prefix != "" {
						next += "."
						parents[strings.TrimRight(prefix, "[]{}")] = true
					}
					next += parts[0]
					position := fset.PositionFor(f.Pos(), false)
					owners := chain
					if len(owners) == 0 {
						owners = []string{owner}
					}
					keys = append(keys, Key{next, owner, position.Filename, position.Line, owners})
					childChain = nil
				}
				if err := walk(f.Type, next, owner, childChain); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(ast.NewIdent("Config"), "", "Config", nil); err != nil {
		return nil, err
	}
	if terminalsOnly {
		keys = slices.DeleteFunc(keys, func(k Key) bool { return parents[k.Path] })
	}
	return keys, nil
}

var envLiteral = regexp.MustCompile(`^GATEWAY_[A-Z0-9_]*[A-Z0-9]$`)
var shipped = []string{"config/gateway.yaml", "deploy/helm/gateway/files/gateway.yaml", "deploy/offline/gateway.yaml"}

func Env(tree fs.FS) (map[string][]string, error) {
	found := map[string][]string{}
	add := func(name, file string) {
		if envLiteral.MatchString(name) && !strings.HasPrefix(name, "GATEWAY_TEST_") && !slices.Contains(found[name], file) {
			found[name] = append(found[name], file)
		}
	}
	for _, dir := range []string{"internal", "cmd"} {
		err := fs.WalkDir(tree, dir, func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || path.Ext(name) != ".go" || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			data, err := fs.ReadFile(tree, name)
			if err != nil {
				return err
			}
			// Skip tokenizing files without a possible gateway variable.
			if !strings.Contains(string(data), "GATEWAY_") {
				return nil
			}
			set := token.NewFileSet()
			var s scanner.Scanner
			var parseErr error
			s.Init(set.AddFile(name, -1, len(data)), data, func(pos token.Position, msg string) { parseErr = fmt.Errorf("%s: %s", pos, msg) }, 0)
			for {
				_, tok, lit := s.Scan()
				if tok == token.EOF {
					break
				}
				if tok == token.STRING {
					value, err := strconv.Unquote(lit)
					if err != nil {
						return err
					}
					add(value, name)
				}
			}
			return parseErr
		})
		if err != nil {
			return nil, err
		}
	}
	for _, name := range shipped {
		data, err := fs.ReadFile(tree, name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var root yaml.Node
		if err := yaml.Unmarshal(data, &root); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		var visit func(*yaml.Node)
		visit = func(n *yaml.Node) {
			if n.Kind == yaml.MappingNode {
				for i := 0; i < len(n.Content); i += 2 {
					key, val := n.Content[i], n.Content[i+1]
					if strings.HasSuffix(key.Value, "_env") && val.Kind == yaml.ScalarNode {
						add(val.Value, name)
					}
					visit(val)
				}
				return
			}
			for _, child := range n.Content {
				visit(child)
			}
		}
		visit(&root)
	}
	for _, v := range found {
		slices.Sort(v)
	}
	return found, nil
}

type object = map[string]any

func obj(v any) object                { m, _ := v.(map[string]any); return m }
func list(v any) []any                { items, _ := v.([]any); return items }
func field(o object, k string) string { s, _ := o[k].(string); return s }

func Helm(tree fs.FS) ([]string, error) {
	data, err := fs.ReadFile(tree, "deploy/helm/gateway/values.schema.json")
	if err != nil {
		return nil, err
	}
	var schema object
	if err = json.Unmarshal(data, &schema); err != nil {
		return nil, err
	}
	var children func(object) object
	children = func(node object) object {
		out := object{}
		maps.Copy(out, obj(node["properties"]))
		for _, k := range []string{"items", "additionalProperties"} {
			if sub := obj(node[k]); sub != nil {
				maps.Copy(out, children(sub))
			}
		}
		return out
	}
	var result []string
	var walk func(object, string)
	walk = func(props object, prefix string) {
		for k, v := range props {
			p := prefix + k
			sub := children(obj(v))
			if len(sub) == 0 {
				result = append(result, p)
			} else {
				walk(sub, p+".")
			}
		}
	}
	walk(children(schema), "")
	slices.Sort(result)
	return result, nil
}

const Admin = "/api/v1/admin/"

type Operation struct {
	Method, Path string
	Described    bool
	Queries      map[string]bool
}

func resolve(root object, node object) (object, error) {
	seen := map[string]bool{}
	for {
		ref := field(node, "$ref")
		if ref == "" {
			return node, nil
		}
		if seen[ref] || !strings.HasPrefix(ref, "#/") {
			return nil, fmt.Errorf("cannot resolve OpenAPI parameter reference %q", ref)
		}
		seen[ref] = true
		var v any = root
		for _, k := range strings.Split(ref[2:], "/") {
			k = strings.NewReplacer("~1", "/", "~0", "~").Replace(k)
			switch parent := v.(type) {
			case []any:
				i, err := strconv.Atoi(k)
				if err != nil || i < 0 || i >= len(parent) {
					return nil, fmt.Errorf("invalid reference %q", ref)
				}
				v = parent[i]
			default:
				v = obj(v)[k]
			}
		}
		node = obj(v)
		if node == nil {
			return nil, fmt.Errorf("missing OpenAPI parameter reference %q", ref)
		}
	}
}

func Operations(tree fs.FS) ([]Operation, error) {
	raw, err := fs.ReadFile(tree, "api/openapi.yaml")
	if err != nil {
		return nil, err
	}
	var root object
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	var ops []Operation
	paths := obj(root["paths"])
	for _, p := range slices.Sorted(maps.Keys(paths)) {
		if !strings.HasPrefix(p, Admin) {
			continue
		}
		item := obj(paths[p])
		for _, method := range []string{"get", "put", "post", "patch", "delete"} {
			op := obj(item[method])
			if op == nil {
				continue
			}
			record := Operation{strings.ToUpper(method), p, field(op, "description") != "" || field(op, "summary") != "", map[string]bool{}}
			for _, params := range [][]any{list(item["parameters"]), list(op["parameters"])} {
				for _, v := range params {
					param, err := resolve(root, obj(v))
					if err != nil {
						return nil, err
					}
					if name := field(param, "name"); field(param, "in") == "query" && name != "" {
						record.Queries[name] = field(param, "description") != "" || field(obj(param["schema"]), "description") != ""
					}
				}
			}
			ops = append(ops, record)
		}
	}
	return ops, nil
}
