package testdatabase_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The test-support packages (scripts/test-support-packages.txt) are
// test code that had to be importable: the dead code check skips them
// because no binary links them. That holds only while test files alone
// import them, so a file that is not a test and imports one fails here, as
// does a listed package that is gone or that no test uses any more.
func TestOnlyTestsImportTestSupportPackages(t *testing.T) {
	root := filepath.Join("..", "..")
	list, err := os.ReadFile(filepath.Join(root, "scripts", "test-support-packages.txt"))
	if err != nil {
		t.Fatal(err)
	}
	const module = "github.com/m7gtw/gateway/"
	used := map[string]bool{}
	for _, line := range strings.Split(string(list), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if line != filepath.ToSlash(filepath.Clean(line)) || strings.HasPrefix(line, "cmd/") {
			t.Fatalf("%q is not a package directory relative to the repository root", line)
		}
		sources, _ := filepath.Glob(filepath.Join(root, filepath.FromSlash(line), "*.go"))
		library := false
		for _, name := range sources {
			library = library || !strings.HasSuffix(name, "_test.go")
		}
		if !library {
			t.Fatalf("%s is listed as a test-support package but holds no Go file that is not a test", line)
		}
		used[line] = false
	}
	if _, ok := used["internal/testdatabase"]; !ok {
		t.Fatal("internal/testdatabase is not listed; the list's format changed")
	}
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			switch rel {
			case "node_modules", ".git", "web", "docs-site", "site", "docs", "test-results":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			imported, _ := strconv.Unquote(spec.Path.Value)
			pkg, ok := strings.CutPrefix(imported, module)
			if _, listed := used[pkg]; !ok || !listed {
				continue
			}
			switch {
			case strings.HasSuffix(rel, "_test.go"):
				used[pkg] = true
			case filepath.ToSlash(filepath.Dir(rel)) == pkg:
				// The package's own files.
			default:
				// One test-support package may build on another.
				if _, support := used[filepath.ToSlash(filepath.Dir(rel))]; !support {
					t.Errorf("%s imports %s: only test files may import a test-support package", rel, pkg)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for pkg, found := range used {
		if !found {
			t.Errorf("no test imports %s: remove it from scripts/test-support-packages.txt, or the walk or the import path changed", pkg)
		}
	}
}
