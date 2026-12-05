package ee_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Everything under ee/ is under the m7gtw Enterprise License: the
// licence file is there, and no Community Go file depends on it; only the
// binary (cmd/gateway) and tests link the modules in.
func TestEnterpriseBoundary(t *testing.T) {
	if b, err := os.ReadFile("LICENSE"); err != nil || !strings.Contains(string(b), "m7gtw Enterprise License") {
		t.Fatal("ee/LICENSE is missing or is not the Enterprise licence")
	}
	// Only the binary links the modules in. Tests may
	// import them: they run the full binary's code.
	allowed := map[string]bool{"cmd/gateway": true}
	root := ".."
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() {
			switch rel {
			case "ee", "node_modules", ".git", "web", "docs-site", "site", "docs":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		// A test that links the Enterprise modules (ee_wiring_test.go)
		// runs the full binary's routes; it is not Community code.
		wiring := strings.HasSuffix(rel, "_test.go")
		if strings.Contains(string(b), `"github.com/m7gtw/gateway/ee/`) && !wiring && !allowed[filepath.ToSlash(filepath.Dir(rel))] {
			t.Errorf("%s imports ee/: Community code must not depend on the Enterprise packages", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// enterpriseFlagLiterals is how many times an Enterprise flag's name is
// written as a string outside ee/ and internal/config (2026-12-04):
// the core's one-line gates and shared constants. It may only go down. A
// new Enterprise feature puts its logic in ee/ (docs/enterprise-modules.md);
// if a change really needs another gate in the core, raise it in the same
// change and say why in its review.
const enterpriseFlagLiterals = 258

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
