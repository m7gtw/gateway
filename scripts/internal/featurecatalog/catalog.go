// Package featurecatalog reads feature definitions from the gateway source.
package featurecatalog

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
)

func quotedString(expr ast.Expr) (string, bool) {
	v, ok := expr.(*ast.BasicLit)
	if !ok || v.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(v.Value)
	return s, err == nil
}

func flagConstants(tree fs.FS) (map[string]string, error) {
	files, err := fs.Glob(tree, "internal/config/*.go")
	if err != nil {
		return nil, err
	}
	values := map[string]string{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := fs.ReadFile(tree, name)
		if err != nil {
			return nil, err
		}
		if !bytes.Contains(raw, []byte("const")) {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, raw, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, decl := range f.Decls {
			d, ok := decl.(*ast.GenDecl)
			if !ok || d.Tok != token.CONST {
				continue
			}
			for _, spec := range d.Specs {
				v := spec.(*ast.ValueSpec)
				for i, id := range v.Names {
					value := ""
					if len(v.Names) == len(v.Values) {
						value, _ = quotedString(v.Values[i])
					}
					if old, exists := values[id.Name]; exists && old != value {
						value = ""
					}
					// Empty values include unsupported definitions and conflicts
					// across build tags. The catalog rejects either when used.
					values[id.Name] = value
				}
			}
		}
	}
	return values, nil
}

var validID = regexp.MustCompile(`^[a-z0-9_]+$`)

// Read the catalog declaration and its mutability rule without executing the product.
// An unknown rule shape fails closed so an altered feature cannot disappear.
func classification(expr ast.Expr, boot map[string]bool, guards *int) error {
	switch n := expr.(type) {
	case *ast.ParenExpr:
		return classification(n.X, boot, guards)
	case *ast.BinaryExpr:
		if n.Op == token.LAND {
			if err := classification(n.X, boot, guards); err != nil {
				return err
			}
			return classification(n.Y, boot, guards)
		}
		if lhs, ok := n.X.(*ast.Ident); ok && lhs.Name == "name" && n.Op == token.NEQ {
			if id, ok := quotedString(n.Y); ok && validID.MatchString(id) {
				boot[id] = true
				return nil
			}
		}
	case *ast.CallExpr:
		id, ok := n.Fun.(*ast.Ident)
		if ok && id.Name == "KnownFeature" && len(n.Args) == 1 {
			arg, ok := n.Args[0].(*ast.Ident)
			if ok && arg.Name == "name" {
				*guards++
				return nil
			}
		}
	}
	return errors.New("unknown RuntimeMutableFeature predicate")
}

func catalog(tree fs.FS, minimum int) (map[string]string, ast.Expr, error) {
	const name = "internal/config/config.go"
	raw, err := fs.ReadFile(tree, name)
	if err != nil {
		return nil, nil, err
	}
	f, err := parser.ParseFile(token.NewFileSet(), name, raw, parser.SkipObjectResolution)
	if err != nil {
		return nil, nil, err
	}
	var catalog *ast.CompositeLit
	var predicate ast.Expr
	for _, d := range f.Decls {
		switch decl := d.(type) {
		case *ast.GenDecl:
			if decl.Tok != token.VAR {
				continue
			}
			for _, spec := range decl.Specs {
				v := spec.(*ast.ValueSpec)
				if len(v.Names) != 1 || v.Names[0].Name != "FeatureCatalog" || len(v.Values) != 1 {
					continue
				}
				catalog, _ = v.Values[0].(*ast.CompositeLit)
			}
		case *ast.FuncDecl:
			if decl.Name.Name == "RuntimeMutableFeature" && decl.Recv == nil && decl.Body != nil && len(decl.Body.List) == 1 {
				if stmt, ok := decl.Body.List[0].(*ast.ReturnStmt); ok && len(stmt.Results) == 1 {
					predicate = stmt.Results[0]
				}
			}
		}
	}
	if catalog == nil {
		return nil, nil, errors.New("FeatureCatalog missing or incompatible in " + name)
	}
	flags := map[string]string{}
	constants, err := flagConstants(tree)
	if err != nil {
		return nil, nil, err
	}
	for _, item := range catalog.Elts {
		row, ok := item.(*ast.CompositeLit)
		if !ok || len(row.Elts) != 3 {
			return nil, nil, errors.New("invalid FeatureCatalog row")
		}
		id, ok := quotedString(row.Elts[0])
		if ref, named := row.Elts[0].(*ast.Ident); named {
			id, ok = constants[ref.Name]
		}
		group, gok := quotedString(row.Elts[1])
		_, dok := quotedString(row.Elts[2])
		if !ok || !gok || !dok || group == "" || !validID.MatchString(id) || flags[id] != "" {
			return nil, nil, fmt.Errorf("invalid or duplicate FeatureCatalog entry %q", id)
		}
		flags[id] = group
	}
	if len(flags) < minimum {
		return nil, nil, fmt.Errorf("feature flags: only %d flags read from %s; the FeatureCatalog format changed", len(flags), name)
	}
	return flags, predicate, nil
}

// Groups returns the declared feature IDs and groups independently of their runtime mutability.
func Groups(tree fs.FS, minimum int) (map[string]string, error) {
	flags, _, err := catalog(tree, minimum)
	return flags, err
}

// Read also validates the runtime mutability predicate and identifies startup-only features.
func Read(tree fs.FS, minimum int) (map[string]string, map[string]bool, error) {
	flags, predicate, err := catalog(tree, minimum)
	if err != nil {
		return nil, nil, err
	}
	if predicate == nil {
		return nil, nil, errors.New("RuntimeMutableFeature missing or incompatible in internal/config/config.go")
	}
	boot := map[string]bool{}
	guards := 0
	if err := classification(predicate, boot, &guards); err != nil {
		return nil, nil, err
	}
	if guards != 1 {
		return nil, nil, errors.New("RuntimeMutableFeature must guard the catalog with KnownFeature(name)")
	}
	return flags, boot, nil
}
