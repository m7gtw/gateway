package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/m7gtw/gateway/scripts/internal/parameters"
)

var featureGate = gate{name: "feature flags", surfaces: []string{"docs", "console"}, collect: collectFlags, advice: "document each flag in a published guide page and keep its console control, or add it to the exceptions in scripts/check-docs-coverage/features.go with the statement of why"}
var featureFloors = map[string]int{"docs": 300, "console": 300}
var bootExceptions = []exception{{"console", []string{
	"admin_viewer", "budget_limits", "console_users", "content_key_rotation", "enterprise_license", "enterprise_trial", "external_authorization", "feature_management", "federated_jit", "gitops_source_of_truth", "granular_rbac", "jwt_inference", "mcp_execution", "membership_roles", "oidc_backchannel_logout", "oidc_epoch_guard", "oidc_group_policy", "oidc_login", "organizations", "otlp_logs", "otlp_metrics", "otlp_traces", "provider_key_rotation", "secret_files", "secret_manager", "session_key_rotation", "source_ip_controls", "stream_admission", "team_admin_console", "team_policy_enforcement", "team_policy_management", "team_scoped_console", "tpd_limits", "tpm_limits", "ui",
}, "read once at startup (config.RuntimeMutableFeature excludes it): the resources it gates are built at boot, so the console's Settings & sources list shows its state and source with a Rollout notice and no toggle; the operator changes it in the YAML and rolls the gateway out (docs/configuration-parity.md: boot flags require a rollout)"}}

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

func flagsFrom(tree fs.FS, minimum int) (map[string]string, map[string]bool, error) {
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
	if catalog == nil || predicate == nil {
		return nil, nil, errors.New("FeatureCatalog or RuntimeMutableFeature missing or incompatible in " + name)
	}
	flags := map[string]string{}
	boot := map[string]bool{}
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
	guards := 0
	if err := classification(predicate, boot, &guards); err != nil {
		return nil, nil, err
	}
	if guards != 1 {
		return nil, nil, errors.New("RuntimeMutableFeature must guard the catalog with KnownFeature(name)")
	}
	if len(flags) < minimum {
		return nil, nil, fmt.Errorf("feature flags: only %d flags read from %s; the FeatureCatalog format changed", len(flags), name)
	}
	return flags, boot, nil
}

const projection = "internal/gateway/admin.go"
const consoleList = "web/src/pages.tsx"

var projectRow = regexp.MustCompile(`(?s)for _, f := range config\.FeatureCatalog \{.*?"id": f\.ID,.*?"runtime_mutable": config\.RuntimeMutableFeature\(f\.ID\)`)
var consoleRows = regexp.MustCompile(`(?s)features\.map\(\(feature\) =>.*?feature\.runtime_mutable &&.*?changeFeature\(feature\.id, !feature\.enabled\)`)

func consoleContract(tree fs.FS) (string, error) {
	var problems []string
	raw, err := fs.ReadFile(tree, projection)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	found := false
	if err == nil {
		set := token.NewFileSet()
		f, err := parser.ParseFile(set, projection, raw, parser.SkipObjectResolution)
		if err != nil {
			return "", err
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "featureCatalogView" || fn.Body == nil || fn.Recv == nil || len(fn.Recv.List) != 1 {
				continue
			}
			ptr, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			name, ok := ptr.X.(*ast.Ident)
			if !ok || name.Name != "Server" {
				continue
			}
			var normalized bytes.Buffer
			if err := format.Node(&normalized, set, fn.Body); err != nil {
				return "", err
			}
			found = projectRow.Match(normalized.Bytes())
		}
	}
	if !found {
		problems = append(problems, projection+": featureCatalogView no longer lists every FeatureCatalog flag with runtime_mutable")
	}
	raw, err = fs.ReadFile(tree, consoleList)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if !utf8.Valid(raw) {
		return "", fmt.Errorf("invalid UTF-8 in %s", consoleList)
	}
	if !bytes.Contains(raw, []byte("config?.feature_catalog || []")) || !consoleRows.Match(raw) || !bytes.Contains(raw, []byte("`/features/${encodeURIComponent(id)}`")) {
		problems = append(problems, consoleList+": the Settings & sources list no longer renders feature_catalog rows with a runtime_mutable toggle")
	}
	return strings.Join(problems, "; "), nil
}

func collectFlags(tree fs.FS) (*report, error) {
	flags, boot, err := flagsFrom(tree, 100)
	if err != nil {
		return nil, err
	}
	guide, err := parameters.LoadGuide(tree)
	if err != nil {
		return nil, err
	}
	broken, err := consoleContract(tree)
	if err != nil {
		return nil, err
	}
	r := &report{gaps: map[key]detail{}, counts: map[string]int{"docs": len(flags), "console": len(flags)}}
	for id, group := range flags {
		if !guide.Names(id) && !guide.Names("features."+id) {
			r.gaps[key{"docs", id}] = detail{group: group}
		}
		if broken != "" {
			r.gaps[key{"console", id}] = detail{group, broken}
		} else if boot[id] {
			r.gaps[key{"console", id}] = detail{group, "read once at startup (RuntimeMutableFeature): shown without a toggle"}
		}
	}
	return r, nil
}
