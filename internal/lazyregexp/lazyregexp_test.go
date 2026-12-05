package lazyregexp

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestDeferredCompilesOnFirstUseOnly(t *testing.T) {
	r := deferred(`^[a-z]{1,8}$`)
	if r.String() != `^[a-z]{1,8}$` || r.rx != nil {
		t.Fatal("String compiled the pattern or lost its source")
	}
	if !r.MatchString("abc") || r.MatchString("ABC") || r.rx == nil {
		t.Fatal("first match did not compile the pattern")
	}
	if r.Regexp() != r.rx {
		t.Fatal("Regexp returned another compilation")
	}
}

func TestNewCompilesEagerlyUnderTest(t *testing.T) {
	if !inTest {
		t.Fatal("test binary not detected")
	}
	if New(`^x$`).rx == nil {
		t.Fatal("New did not compile under go test, so a malformed pattern would only fail at first use")
	}
	defer func() {
		if recover() == nil {
			t.Fatal("malformed pattern accepted")
		}
	}()
	New(`(`)
}

func TestConcurrentFirstUseSharesOneCompilation(t *testing.T) {
	r := deferred(`^(a+)(b*)$`)
	var wg sync.WaitGroup
	seen := make([]*regexp.Regexp, 64)
	for i := range seen {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := r.FindStringSubmatch("aab"); len(got) != 3 || got[1] != "aa" {
				t.Error("wrong submatches", got)
			}
			seen[i] = r.Regexp()
		}()
	}
	wg.Wait()
	for _, s := range seen {
		if s != seen[0] {
			t.Fatal("first use compiled more than once")
		}
	}
}

// Every forwarding method answers what the compiled expression answers.
func TestMethodsMatchRegexp(t *testing.T) {
	const pattern = `(?P<word>[a-z]+)-(\d+)`
	lazy, eager := deferred(pattern), regexp.MustCompile(pattern)
	s := "ab-12 cd-3 x-y"
	b := []byte(s)
	upper := func(v string) string { return strings.ToUpper(v) }
	cases := []struct {
		name      string
		got, want any
	}{
		{"FindAll", lazy.FindAll(b, -1), eager.FindAll(b, -1)},
		{"FindAllStringSubmatch", lazy.FindAllStringSubmatch(s, -1), eager.FindAllStringSubmatch(s, -1)},
		{"FindAllSubmatch", lazy.FindAllSubmatch(b, -1), eager.FindAllSubmatch(b, -1)},
		{"FindStringSubmatch", lazy.FindStringSubmatch(s), eager.FindStringSubmatch(s)},
		{"Match", lazy.Match(b), eager.Match(b)},
		{"MatchString", lazy.MatchString("zz"), eager.MatchString("zz")},
		{"ReplaceAll", lazy.ReplaceAll(b, []byte("<$word>")), eager.ReplaceAll(b, []byte("<$word>"))},
		{"ReplaceAllString", lazy.ReplaceAllString(s, "${2}"), eager.ReplaceAllString(s, "${2}")},
		{"ReplaceAllStringFunc", lazy.ReplaceAllStringFunc(s, upper), eager.ReplaceAllStringFunc(s, upper)},
		{"String", lazy.String(), eager.String()},
	}
	for _, c := range cases {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Errorf("%s: got %v want %v", c.name, c.got, c.want)
		}
	}
}

// The memory effect the code relies on: a declared, unused pattern holds no
// compiled program. Counted repetitions such as {1,255} compile to ~100 KB.
func TestDeclaredPatternsHoldNoProgramUntilUsed(t *testing.T) {
	const n = 40
	heap := func() uint64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	before := heap()
	held := make([]*Regexp, n)
	for i := range held {
		held[i] = deferred(`^[A-Za-z0-9_-]{1,255}$`)
	}
	declared := heap()
	for _, r := range held {
		r.MatchString("x")
	}
	compiled := heap()
	runtime.KeepAlive(held)
	if declared-before > 64<<10 {
		t.Fatalf("%d declared patterns hold %d bytes", n, declared-before)
	}
	if compiled-declared < n*50<<10 {
		t.Fatalf("compiling %d patterns added only %d bytes; the fixture no longer shows the effect", n, compiled-declared)
	}
	t.Logf("%d patterns: declared %d B, compiled %d B", n, declared-before, compiled-declared)
}

// No package-level regexp.MustCompile may come back in the module's own
// code: each one is compiled at init whether its feature is on or not.
func TestNoPackageLevelEagerRegexps(t *testing.T) {
	root := filepath.Join("..", "..")
	var found []string
	for _, dir := range []string{"internal", "cmd", "web"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "node_modules" || d.Name() == "dist" || d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			name := ""
			for _, spec := range f.Imports {
				if spec.Path.Value == `"regexp"` {
					name = "regexp"
					if spec.Name != nil {
						name = spec.Name.Name
					}
				}
			}
			if name == "" || name == "_" {
				return nil
			}
			// Package-level var initializers and init functions run at
			// startup; function literals inside them run later.
			check := func(root ast.Node, skipFuncLits bool) {
				ast.Inspect(root, func(n ast.Node) bool {
					if _, ok := n.(*ast.FuncLit); ok && skipFuncLits {
						return false
					}
					if s, ok := n.(*ast.SelectorExpr); ok {
						if x, ok := s.X.(*ast.Ident); ok && x.Name == name && strings.Contains(s.Sel.Name, "Compile") {
							found = append(found, fset.Position(s.Pos()).String())
						}
					}
					return true
				})
			}
			for _, decl := range f.Decls {
				switch d := decl.(type) {
				case *ast.GenDecl:
					if d.Tok == token.VAR {
						check(d, true)
					}
				case *ast.FuncDecl:
					if d.Recv == nil && d.Name.Name == "init" {
						check(d.Body, false)
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(found) > 0 {
		t.Fatalf("package-level regexp.MustCompile (use lazyregexp.New):\n%s", strings.Join(found, "\n"))
	}
}
