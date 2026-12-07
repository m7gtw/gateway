package testdatabase_test

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// driverSinks are the database drivers' methods that send a statement, as in
// internal/store/sqlbuild_test.go, which checks that every statement of the
// two stores is built from constants.
var driverSinks = map[string]int{"Query": 1, "QueryRow": 1, "Exec": 1, "PrepareBatch": 1, "Queue": 0}

func driverCallName(call *ast.CallExpr) string {
	if f, ok := call.Fun.(*ast.SelectorExpr); ok {
		return f.Sel.Name
	}
	return ""
}

// Statements are sent only by the two stores: a driver call anywhere else
// would be SQL this check never reads.
func TestOnlyTheStoresSendSQL(t *testing.T) {
	root := "../.."
	allowed := map[string]bool{"internal/store": true, "internal/clickhousestore": true,
		// Test fixtures: they create and drop the test databases.
		"internal/testdatabase": true, "internal/gatewaytest": true, "internal/testservices": true}
	files := 0
	var problems []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if name := d.Name(); name == "node_modules" || name == "testdata" || name == ".git" || name == "dist" || name == "test-results" || allowed[rel] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files++
		if !bytes.Contains(src, []byte(`"github.com/jackc/pgx/v5`)) && !bytes.Contains(src, []byte(`"github.com/ClickHouse/clickhouse-go/v2`)) {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := driverCallName(call)
			_, sink := driverSinks[name]
			if _, method := call.Fun.(*ast.SelectorExpr); method && (sink && len(call.Args) >= 2 || name == "CopyFrom" || name == "SendBatch") {
				problems = append(problems, fmt.Sprintf("%s:%d: %s is a database driver call outside the stores", rel, fset.Position(call.Pos()).Line, name))
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 300 {
		t.Fatalf("read %d Go files outside the stores, expected at least 300: the walk no longer finds them", files)
	}
	if len(problems) > 0 {
		t.Fatalf("a file that imports a database driver sends a statement outside internal/store and internal/clickhousestore, where the constants-only rule (internal/store/sqlbuild_test.go) does not read it:\n%s", strings.Join(problems, "\n"))
	}
}
