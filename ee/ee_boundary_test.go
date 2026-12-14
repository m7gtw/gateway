package ee_test

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// enterpriseImportPoints are the only files outside ee/ that may import an
// Enterprise package, each with its reason. Community code, production or
// test, never does. An entry whose file no longer imports ee/ fails too, so
// the list stays exact and can only shrink by deleting the entry.
var enterpriseImportPoints = map[string]string{
	"cmd/gateway/main.go":                "the gateway binary links every Enterprise module in",
	"internal/gateway/ee_wiring_test.go": "the gateway's tests run with the modules linked in, as the binary does",
	"api/ee_wiring_test.go":              "the contract tests route every documented operation, Enterprise ones included",
	// White-box tests of internal/gateway that call an Enterprise package's
	// exported helpers; they link nothing into the Community build.
	"internal/gateway/prompt_compression_test.go": "compares the core's message walk with promptcompression.CompactText",
	"internal/gateway/topics_answers_test.go":     "decodes Topics answers into the topics.Facet the module serves",
	"internal/gateway/topics_probe_test.go":       "the opt-in Topics load probe drives topics.Fit on generated traces",
}

// Everything under ee/ is under the m7gtw Enterprise License: the
// licence file is there, and no Community Go file depends on it; only the
// binary (cmd/gateway) and the listed tests link the modules in.
func TestEnterpriseBoundary(t *testing.T) {
	if b, err := os.ReadFile("LICENSE"); err != nil || !strings.Contains(string(b), "m7gtw Enterprise License") {
		t.Fatal("ee/LICENSE is missing or is not the Enterprise licence")
	}
	imports, scanned, err := enterpriseImports("..")
	if err != nil {
		t.Fatal(err)
	}
	// A walk that starts in the wrong place, or a parser that stopped
	// seeing imports, would find nothing and pass: the binary's own
	// imports must be seen.
	if scanned < 1000 || len(imports["cmd/gateway/main.go"]) == 0 {
		t.Fatalf("the fence scanned %d Go files and saw no ee/ import in cmd/gateway/main.go: the walk is broken", scanned)
	}
	for _, v := range enterpriseFenceViolations(imports, enterpriseImportPoints) {
		t.Error(v)
	}
}

// enterpriseImports parses the imports of every Go file under root, outside
// root/ee, and returns the Enterprise import paths of each file that has
// one (keyed by slash-separated path relative to root), and how many files
// it parsed. Directories the go command never builds (testdata, vendor,
// node_modules, hidden ones) are skipped; every other directory is read,
// whatever language or module it belongs to. A file that does not parse is
// an error, never a silent pass.
func enterpriseImports(root string) (map[string][]string, int, error) {
	found, scanned := map[string][]string{}, 0
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			name := d.Name()
			if rel == "ee" || (rel != "." && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_"))) {
				return filepath.SkipDir
			}
			switch name {
			case "testdata", "vendor", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		scanned++
		for _, spec := range f.Imports {
			// Import paths are string literals, raw or interpreted.
			p, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return fmt.Errorf("%s: import %s: %w", rel, spec.Path.Value, err)
			}
			if p == "github.com/m7gtw/gateway/ee" || strings.HasPrefix(p, "github.com/m7gtw/gateway/ee/") {
				found[rel] = append(found[rel], p)
			}
		}
		return nil
	})
	return found, scanned, err
}

// enterpriseFenceViolations lists, sorted, each file that imports ee/
// without being an import point, and each import point that no longer does.
func enterpriseFenceViolations(imports map[string][]string, points map[string]string) []string {
	var out []string
	for file, paths := range imports {
		if _, ok := points[file]; !ok {
			out = append(out, fmt.Sprintf("%s imports %s: Community code must not depend on the Enterprise packages (only the import points in ee/ee_boundary_test.go may)", file, strings.Join(paths, ", ")))
		}
	}
	for file := range points {
		if len(imports[file]) == 0 {
			out = append(out, fmt.Sprintf("%s is listed as an ee/ import point but imports nothing from ee/: delete its entry", file))
		}
	}
	slices.Sort(out)
	return out
}

// TestEnterpriseFenceCatchesPlantedImports plants every shape of import the
// fence must refuse, and the ones it must leave alone, in a scratch tree.
func TestEnterpriseFenceCatchesPlantedImports(t *testing.T) {
	root := t.TempDir()
	plant := func(rel, src string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Refused: every top-level directory counts, tests included; an alias,
	// a raw string, a grouped import and the root ee package are imports.
	plant("web/assets.go", "package web\n\nimport x \"github.com/m7gtw/gateway/ee/topics\"\n\nvar _ = x.Normalize\n")
	plant("docs/tool/main.go", "package main\n\nimport _ `github.com/m7gtw/gateway/ee/scim`\n")
	plant("internal/config/flags_test.go", "package config\n\nimport (\n\t\"testing\"\n\n\t_ \"github.com/m7gtw/gateway/ee/sso\"\n)\n\nfunc TestX(*testing.T) {}\n")
	plant("internal/neterr/doc.go", "package neterr\n\nimport _ \"github.com/m7gtw/gateway/ee\"\n")
	plant("internal/store/ee/nested.go", "package ee\n\nimport _ \"github.com/m7gtw/gateway/ee/evals\"\n")
	// Allowed: a listed point, ee/ itself, what the go command never builds,
	// and names that only look like ee/.
	plant("cmd/gateway/main.go", "package main\n\nimport _ \"github.com/m7gtw/gateway/ee/scim\"\n")
	plant("ee/scim/scim.go", "package scim\n\nimport _ \"github.com/m7gtw/gateway/ee/sso\"\n")
	plant("internal/x/testdata/fixture.go", "package fixture\n\nimport _ \"github.com/m7gtw/gateway/ee/sso\"\n")
	plant("web/node_modules/pkg/a.go", "package a\n\nimport _ \"github.com/m7gtw/gateway/ee/sso\"\n")
	plant("internal/gateway/hooks.go", "package gateway\n\nimport (\n\t_ \"github.com/m7gtw/gateway/internal/eehooks\"\n\t_ \"github.com/m7gtw/gateway/eetools\"\n)\n")
	points := map[string]string{
		"cmd/gateway/main.go":   "binary",
		"api/ee_wiring_test.go": "stale: the file is gone",
	}
	imports, scanned, err := enterpriseImports(root)
	if err != nil {
		t.Fatal(err)
	}
	if scanned != 7 {
		t.Errorf("scanned %d files, want 7 (ee/, testdata and node_modules skipped)", scanned)
	}
	got := enterpriseFenceViolations(imports, points)
	want := []string{
		"api/ee_wiring_test.go is listed",
		"docs/tool/main.go imports github.com/m7gtw/gateway/ee/scim:",
		"internal/config/flags_test.go imports github.com/m7gtw/gateway/ee/sso:",
		"internal/neterr/doc.go imports github.com/m7gtw/gateway/ee:",
		"internal/store/ee/nested.go imports github.com/m7gtw/gateway/ee/evals:",
		"web/assets.go imports github.com/m7gtw/gateway/ee/topics:",
	}
	if len(got) != len(want) {
		t.Fatalf("violations:\n%s\nwant %d", strings.Join(got, "\n"), len(want))
	}
	for i := range want {
		if !strings.HasPrefix(got[i], want[i]) {
			t.Errorf("violation %d = %q, want prefix %q", i, got[i], want[i])
		}
	}
	// With the planted imports gone and the stale entry removed, the same
	// tree passes: the fence refuses the imports, not the tree.
	for _, rel := range []string{"web/assets.go", "docs/tool/main.go", "internal/config/flags_test.go", "internal/neterr/doc.go", "internal/store/ee/nested.go"} {
		if err := os.Remove(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			t.Fatal(err)
		}
	}
	delete(points, "api/ee_wiring_test.go")
	if imports, _, err = enterpriseImports(root); err != nil {
		t.Fatal(err)
	}
	if got := enterpriseFenceViolations(imports, points); len(got) != 0 {
		t.Fatalf("clean tree refused: %v", got)
	}
	// A Go file that does not parse stops the fence instead of passing.
	plant("internal/broken/broken.go", "package broken\n\nimport \"github.com/m7gtw/gateway/ee/sso\n")
	if _, _, err := enterpriseImports(root); err == nil || !strings.Contains(err.Error(), "internal/broken/broken.go") {
		t.Fatalf("unparsable file: err = %v", err)
	}
}

// enterpriseFlagLiterals is how many times an Enterprise flag's name is
// written as a string outside ee/ and internal/config (2026-12-04):
// the core's one-line gates and shared constants. It may only go down. A
// new Enterprise feature puts its logic in ee/ (docs/enterprise-modules.md);
// if a change really needs another gate in the core, raise it in the same
// change and say why in its review.
// 2026-12-13, 258 to 260: artifacts has one gate in the core, where its
// tools join the gateway's own MCP server (artifactToolsOn), and the store
// names its runtime policy row once.
const enterpriseFlagLiterals = 260

func TestEnterpriseLogicStaysInEE(t *testing.T) {
	editions, err := os.ReadFile(filepath.Join("..", "internal", "config", "feature_editions.go"))
	if err != nil {
		t.Fatal(err)
	}
	var flags []string
	for _, line := range strings.Split(string(editions), "\n") {
		// Only the map's entries: "flag": "enterprise",
		name, edition, ok := strings.Cut(strings.TrimSpace(line), ":")
		name = strings.TrimSpace(name)
		if ok && len(name) > 2 && strings.HasPrefix(name, `"`) && strings.HasSuffix(name, `"`) && strings.TrimSpace(edition) == `"enterprise",` {
			flags = append(flags, name)
		}
	}
	if len(flags) < 50 {
		t.Fatalf("read %d Enterprise flags from feature_editions.go; the format changed", len(flags))
	}
	count, where := 0, map[string]int{}
	root := ".."
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			switch rel {
			case "ee", "internal/config", "node_modules", ".git", "web", "docs-site", "site", "docs":
				return filepath.SkipDir
			case "internal/gatewaytest":
				// Test fixtures, like the _test.go files skipped below: they
				// turn flags on to build a gateway, and only test files may
				// import them (TestOnlyTestsImportGatewaytest).
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, f := range flags {
			if n := strings.Count(string(b), f); n > 0 {
				count += n
				where[rel] += n
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case count > enterpriseFlagLiterals:
		t.Errorf("Enterprise flag names appear %d times outside ee/ and internal/config, more than %d: put the feature's logic in ee/ (docs/enterprise-modules.md); by file: %v", count, enterpriseFlagLiterals, where)
	case count < enterpriseFlagLiterals:
		t.Errorf("Enterprise flag names appear %d times outside ee/, fewer than %d: lower enterpriseFlagLiterals to %d", count, enterpriseFlagLiterals, count)
	}
}
