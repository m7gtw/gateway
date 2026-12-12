package main

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var envName = regexp.MustCompile(`^GATEWAY_[A-Z0-9_]+$`)
var handFlag = regexp.MustCompile(`^--([a-z][a-z0-9-]*)=?$`)

func literal(e ast.Expr) (string, bool) {
	v, ok := e.(*ast.BasicLit)
	if !ok || v.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(v.Value)
	return s, err == nil
}
func (c *checker) goFile(file string) error {
	data, err := c.text(file)
	if err != nil {
		return err
	}
	f, err := parser.ParseFile(token.NewFileSet(), file, data, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.Field:
			if node.Tag == nil {
				break
			}
			tag, ok := literal(node.Tag)
			if !ok {
				break
			}
			for _, format := range []string{"json", "yaml"} {
				name, _, _ := strings.Cut(reflect.StructTag(tag).Get(format), ",")
				if name != "" && name != "-" {
					c.add("go-tag", name, file)
				}
			}
		case *ast.KeyValueExpr:
			if key, ok := literal(node.Key); ok {
				c.add("go-key", key, file)
			}
		case *ast.BasicLit:
			s, ok := literal(node)
			if !ok {
				break
			}
			if envName.MatchString(s) {
				c.add("env", s, file)
			}
			if strings.HasPrefix(file, "cmd/gateway/") {
				if m := handFlag.FindStringSubmatch(s); m != nil {
					c.add("flag", m[1], file)
				}
			}
		case *ast.CallExpr:
			sel, ok := node.Fun.(*ast.SelectorExpr)
			if !ok {
				break
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok || !slices.Contains([]string{"flag", "flags", "fs", "f", "set", "flagSet"}, id.Name) {
				break
			}
			arg := 0
			switch sel.Sel.Name {
			case "String", "Bool", "Int", "Int64", "Uint", "Uint64", "Duration", "Float64", "Func", "BoolFunc":
			case "StringVar", "BoolVar", "IntVar", "Int64Var", "UintVar", "Uint64Var", "DurationVar", "Float64Var", "TextVar", "Var":
				arg = 1
			default:
				return true
			}
			if len(node.Args) > arg {
				if name, ok := literal(node.Args[arg]); ok {
					c.add("flag", name, file)
				}
			}
		}
		return true
	})
	return nil
}
func (c *checker) goSources() error {
	support := map[string]bool{}
	const config = "scripts/test-support-packages.txt"
	if _, err := c.root.Stat(config); err == nil {
		b, err := c.text(config)
		if err != nil {
			return err
		}
		for line := range strings.SplitSeq(string(b), "\n") {
			s := strings.TrimSpace(line)
			if s != "" && !strings.HasPrefix(s, "#") {
				support[s] = true
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, top := range []string{"internal", "cmd"} {
		err := c.walk(top, func(name string, d fs.DirEntry) error {
			if d.IsDir() {
				if name == "internal/clickhousestore" || name == "internal/cachebackend" {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || support[path.Dir(name)] {
				return nil
			}
			return c.goFile(name)
		})
		if err != nil {
			return err
		}
	}
	return nil
}
