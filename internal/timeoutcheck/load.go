package timeoutcheck

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
)

// loader type-checks the packages of the scanned trees from source with
// go/types. Their imports (the standard library, dependencies, the module's
// other packages) come from the compiler's export data, which `go list
// -export` builds or finds in the build cache, so only the scanned trees are
// checked from source. Every name then resolves to the object it denotes,
// a constant carries its value, and a call names the function it calls.
type loader struct {
	root, module string
	tree         fs.FS // the source tree, read by slash path
	fset         *token.FileSet
	pkgs         []*pkg // the scanned packages, dependencies first
	byDir        map[string]*pkg
	// Every value each variable is given (its initializer and each later
	// assignment): package-level ones by "importpath.Name" (the key an
	// importing package's object shares), local ones by object.
	defs      map[string][]def
	localDefs map[types.Object][]def
	// Variables some statement changes other than by a plain assignment
	// (op=, ++, &x, a range with =), the same way. A duration parameter
	// changed in the body is not a wrapper's.
	mutated      map[string]bool
	localMutated map[types.Object]bool
	// The uses being evaluated, so a variable assigned from itself
	// (d = d * 2 in a loop) ends the walk instead of looping.
	visiting map[*ast.Ident]bool
	// Functions whose time.Duration parameter becomes a bound unchanged,
	// by types.Func.FullName: the parameter's index.
	wrappers map[string]int
	// Functions some call of which is the duration of a bound, by
	// FullName: a fixed duration they return is a fixed bound.
	boundSources map[string]bool
}

type pkg struct {
	path, dir string // import path; slash directory from the root
	files     []*file
	info      *types.Info
	types     *types.Package
}

type file struct {
	name string // slash path from the root
	ast  *ast.File
	pkg  *pkg
	// timeout-policy annotations by the line their comment ends on.
	annotations map[int]string
	// The function declarations and literals, in source order: the
	// innermost one holding a position is the last that contains it.
	funcs []ast.Node
}

// def is one value a variable is given.
type def struct {
	f  *file
	e  ast.Expr // the value; nil when the source does not show it (a tuple, a declaration without a value, ++)
	at ast.Node // the statement (or, at package level, the spec) that gives it
	// owner is the block or case clause at is a direct statement of, nil
	// otherwise (an if or for header): only then does at run every time
	// control passes there, and replace what an earlier def gave.
	owner ast.Node
	fn    ast.Node   // the innermost function declaration or literal holding at
	loops []ast.Node // the for and range statements of fn holding at
}

func modulePath(root string) (string, error) {
	raw, err := fs.ReadFile(os.DirFS(root), "go.mod")
	if err != nil {
		return "", fmt.Errorf("the source tree has no readable go.mod: %w", err)
	}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	for scanner.Scan() {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(scanner.Text()), "module "); ok {
			return strings.Trim(strings.TrimSpace(rest), `"`), nil
		}
	}
	return "", errors.New("go.mod declares no module")
}

type listed struct {
	ImportPath, Name, Dir, Export string
	GoFiles, CgoFiles             []string
	DepOnly, Standard             bool
	Error                         *struct{ Err string }
}

// goList runs go list in the tree and decodes its stream of packages.
func goList(root string, args ...string) ([]listed, error) {
	cmd := exec.Command("go", append([]string{"list", "-e", "-json=ImportPath,Name,Dir,Export,GoFiles,CgoFiles,DepOnly,Standard,Error"}, args...)...) // #nosec G204 -- fixed go list arguments and package patterns of the tree
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	var pkgs []listed
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p listed
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			return pkgs, nil
		} else if err != nil {
			return nil, err
		}
		pkgs = append(pkgs, p)
	}
}

// load type-checks the production packages under roots. A root that does
// not exist (a tree without ee/) is skipped. Tests, testdata and files a
// build constraint excludes (a manual probe under //go:build ignore) are not
// part of a package, as for the compiler.
func load(root string, roots []string) (*loader, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	module, err := modulePath(root)
	if err != nil {
		return nil, err
	}
	l := &loader{root: root, module: module, tree: os.DirFS(root), fset: token.NewFileSet(), byDir: map[string]*pkg{},
		defs: map[string][]def{}, localDefs: map[types.Object][]def{}, mutated: map[string]bool{}, localMutated: map[types.Object]bool{}, visiting: map[*ast.Ident]bool{},
		wrappers: map[string]int{}, boundSources: map[string]bool{}}
	var patterns []string
	for _, r := range roots {
		if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(r))); err == nil && info.IsDir() {
			patterns = append(patterns, "./"+r+"/...")
		}
	}
	if len(patterns) == 0 {
		return l, nil
	}
	listedPkgs, err := goList(root, append([]string{"-export", "-deps"}, patterns...)...)
	if err != nil {
		return nil, err
	}
	exports := map[string]string{}
	var targets []listed
	for _, p := range listedPkgs {
		if p.Export != "" {
			exports[p.ImportPath] = p.Export
		}
		if !p.DepOnly && !p.Standard && underRoots(module, p.ImportPath, roots) {
			targets = append(targets, p)
		}
	}
	gc := importer.ForCompiler(l.fset, "gc", func(importPath string) (io.ReadCloser, error) {
		export, ok := exports[importPath]
		if !ok {
			return nil, fmt.Errorf("no export data for %s (it does not compile?)", importPath)
		}
		return os.Open(export) // #nosec G304 -- a build cache file go list named
	})
	for _, t := range targets {
		if t.Error != nil && len(t.GoFiles) == 0 {
			return nil, fmt.Errorf("%s: %s", t.ImportPath, t.Error.Err)
		}
		if err := l.check(t, gc); err != nil {
			return nil, err
		}
	}
	for _, p := range l.pkgs {
		l.indexVariables(p)
	}
	l.findWrappers()
	l.findBoundSources()
	return l, nil
}

func underRoots(module, importPath string, roots []string) bool {
	for _, r := range roots {
		prefix := module + "/" + r
		if importPath == prefix || strings.HasPrefix(importPath, prefix+"/") {
			return true
		}
	}
	return false
}

// check parses and type-checks one package. A hard type error fails the
// scan: names the checker cannot resolve would make findings silently
// disappear. Soft errors (an unused variable or import) do not affect the
// resolution the check relies on.
func (l *loader) check(t listed, imp types.Importer) error {
	dir, err := filepath.Rel(l.root, t.Dir)
	if err != nil {
		return err
	}
	p := &pkg{path: t.ImportPath, dir: filepath.ToSlash(dir)}
	var files []*ast.File
	if len(t.CgoFiles) > 0 {
		return fmt.Errorf("%s uses cgo, which the check cannot type-check from source", t.ImportPath)
	}
	for _, name := range t.GoFiles {
		slash := path.Join(p.dir, name)
		src, err := fs.ReadFile(l.tree, slash)
		if err != nil {
			return err
		}
		parsed, err := parser.ParseFile(l.fset, slash, src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		files = append(files, parsed)
		p.files = append(p.files, l.newFile(slash, parsed, p))
	}
	p.info = &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	var hard []string
	conf := types.Config{Importer: imp, Error: func(err error) {
		if te, ok := err.(types.Error); ok && te.Soft {
			return
		}
		if len(hard) < 5 {
			hard = append(hard, err.Error())
		}
	}}
	p.types, _ = conf.Check(t.ImportPath, l.fset, files, p.info)
	if len(hard) > 0 {
		return fmt.Errorf("%s does not type-check: %s", t.ImportPath, strings.Join(hard, "; "))
	}
	l.pkgs = append(l.pkgs, p)
	l.byDir[p.dir] = p
	return nil
}

func (l *loader) newFile(name string, parsed *ast.File, p *pkg) *file {
	f := &file{name: name, ast: parsed, pkg: p, annotations: map[int]string{}}
	for _, group := range parsed.Comments {
		for _, comment := range group.List {
			text := strings.TrimSpace(strings.TrimPrefix(comment.Text, "//"))
			if strings.HasPrefix(text, AnnotationPrefix) {
				f.annotations[l.fset.Position(comment.End()).Line] = text
			}
		}
	}
	return f
}

// packageLevel reports whether obj is declared at the top of its package
// (the same answer for the source object and an importer's copy of it).
func packageLevel(obj types.Object) bool {
	return obj != nil && obj.Pkg() != nil && obj.Pkg().Scope().Lookup(obj.Name()) == obj
}

func objectKey(obj types.Object) string {
	return obj.Pkg().Path() + "." + obj.Name()
}

func (l *loader) addDef(obj types.Object, d def) {
	if v, ok := obj.(*types.Var); !ok || v.IsField() {
		return
	}
	if packageLevel(obj) {
		key := objectKey(obj)
		l.defs[key] = append(l.defs[key], d)
	} else {
		l.localDefs[obj] = append(l.localDefs[obj], d)
	}
}

func (l *loader) setMutated(obj types.Object) {
	if _, ok := obj.(*types.Var); !ok {
		return
	}
	if packageLevel(obj) {
		l.mutated[objectKey(obj)] = true
	} else {
		l.localMutated[obj] = true
	}
}

func (l *loader) isMutated(obj types.Object) bool {
	if packageLevel(obj) {
		return l.mutated[objectKey(obj)]
	}
	return l.localMutated[obj]
}

// reaching are the values of the variable obj that can reach use (in f).
// For a package-level variable that is every value any statement gives
// it. For a local one, a value is left out when it cannot reach the use:
// a later assignment that runs on every path from it to the use replaces
// it (a direct statement of a block holding both, between them, in the
// same function), or it comes after the use in the same function with no
// loop holding both. goto is not followed. The check flags a use when any
// value that reaches it is fixed.
func (l *loader) reaching(f *file, use *ast.Ident, obj types.Object) []def {
	if v, ok := obj.(*types.Var); !ok || v.IsField() {
		return nil
	}
	if packageLevel(obj) {
		return l.defs[objectKey(obj)]
	}
	all := l.localDefs[obj]
	if use == nil || len(all) == 0 || all[0].f != f {
		return all
	}
	pos := use.Pos()
	var out []def
	for i, d := range all {
		if d.at.Pos() > pos && !reachesBack(f, d, pos) {
			continue
		}
		killed := false
		for j, later := range all {
			if j == i || later.owner == nil || later.fn != d.fn {
				continue
			}
			if later.owner.Pos() <= d.at.Pos() && d.at.End() <= later.at.Pos() && later.at.End() <= pos && pos < later.owner.End() {
				killed = true
				break
			}
		}
		if !killed {
			out = append(out, d)
		}
	}
	return out
}

// reachesBack: a value given after the use reaches it only through a loop
// holding both, or when the use is in a function literal that may run
// later.
func reachesBack(f *file, d def, pos token.Pos) bool {
	for _, loop := range d.loops {
		if loop.Pos() <= pos && pos < loop.End() {
			return true
		}
	}
	return innermost(f.funcs, pos) != d.fn
}

func innermost(funcs []ast.Node, pos token.Pos) ast.Node {
	var in ast.Node
	for _, fn := range funcs {
		if fn.Pos() > pos {
			break
		}
		if pos < fn.End() {
			in = fn
		}
	}
	return in
}

// indexVariables records every value each variable is given (=, :=, op=,
// ++, var) with where it is given, and every change other than a plain
// assignment (op=, ++, &x, a range with =).
func (l *loader) indexVariables(p *pkg) {
	for _, f := range p.files {
		var stack []ast.Node
		parent := func(depth int) ast.Node {
			if i := len(stack) - 1 - depth; i >= 0 {
				return stack[i]
			}
			return nil
		}
		// where places the statement s, a direct child of owner.
		where := func(s, owner ast.Node) def {
			d := def{f: f, at: s}
			switch owner.(type) {
			case *ast.BlockStmt, *ast.CaseClause, *ast.CommClause:
				d.owner = owner
			}
		outer:
			for i := len(stack) - 1; i >= 0; i-- {
				switch n := stack[i].(type) {
				case *ast.ForStmt, *ast.RangeStmt:
					if n != s {
						d.loops = append(d.loops, n)
					}
				case *ast.FuncLit, *ast.FuncDecl:
					d.fn = n
					break outer
				}
			}
			return d
		}
		ast.Inspect(f.ast, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			stack = append(stack, n)
			switch v := n.(type) {
			case *ast.FuncDecl, *ast.FuncLit:
				f.funcs = append(f.funcs, v)
			case *ast.ValueSpec:
				// var x = v: a local one's statement is the DeclStmt
				// holding the GenDecl.
				d := def{f: f, at: v}
				if decl, ok := parent(2).(*ast.DeclStmt); ok {
					d = where(decl, parent(3))
				}
				for i, id := range v.Names {
					if obj := p.info.Defs[id]; obj != nil {
						e := d
						if len(v.Values) == len(v.Names) {
							e.e = v.Values[i]
						}
						l.addDef(obj, e)
					}
				}
			case *ast.AssignStmt:
				d := where(v, parent(1))
				for i, lhs := range v.Lhs {
					var id *ast.Ident
					switch target := ast.Unparen(lhs).(type) {
					case *ast.Ident:
						id = target
					case *ast.SelectorExpr: // pkg.Var = x
						if info := p.info.Selections[target]; info == nil {
							id = target.Sel
						}
					}
					if id == nil {
						continue
					}
					obj := p.info.Defs[id]
					if obj == nil {
						obj = p.info.Uses[id]
					}
					if obj == nil {
						continue
					}
					e := d
					switch {
					case v.Tok != token.ASSIGN && v.Tok != token.DEFINE:
						// x op= y gives x op y.
						l.setMutated(obj)
						if op, ok := assignOps[v.Tok]; ok && len(v.Rhs) == 1 {
							e.e = &ast.BinaryExpr{X: lhs, OpPos: v.TokPos, Op: op, Y: v.Rhs[0]}
						}
					case len(v.Lhs) == len(v.Rhs):
						e.e = v.Rhs[i]
					}
					l.addDef(obj, e)
				}
			case *ast.IncDecStmt:
				if id, ok := ast.Unparen(v.X).(*ast.Ident); ok {
					if obj := p.info.Uses[id]; obj != nil {
						l.setMutated(obj)
						l.addDef(obj, where(v, parent(1)))
					}
				}
			case *ast.UnaryExpr:
				if v.Op == token.AND {
					l.markChanged(p, v.X)
				}
			case *ast.RangeStmt:
				if v.Tok == token.ASSIGN {
					l.markChanged(p, v.Key)
					l.markChanged(p, v.Value)
				}
			}
			return true
		})
	}
}

var assignOps = map[token.Token]token.Token{
	token.ADD_ASSIGN: token.ADD, token.SUB_ASSIGN: token.SUB, token.MUL_ASSIGN: token.MUL, token.QUO_ASSIGN: token.QUO, token.REM_ASSIGN: token.REM,
	token.SHL_ASSIGN: token.SHL, token.SHR_ASSIGN: token.SHR, token.AND_ASSIGN: token.AND, token.OR_ASSIGN: token.OR, token.XOR_ASSIGN: token.XOR, token.AND_NOT_ASSIGN: token.AND_NOT,
}

// markChanged records x in &x or a range with =: a value the source does
// not show. It replaces nothing (&x may never be written through), so it
// is not a def.
func (l *loader) markChanged(p *pkg, e ast.Expr) {
	switch v := ast.Unparen(e).(type) {
	case *ast.Ident:
		if obj := p.info.Uses[v]; obj != nil {
			l.setMutated(obj)
		}
	case *ast.SelectorExpr:
		if obj := p.info.Uses[v.Sel]; obj != nil && packageLevel(obj) {
			l.setMutated(obj)
		}
	}
}

// funcName names a declaration the way a reader finds it: Type.method for
// a method, the function's name otherwise.
func funcName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	return receiverType(fn.Recv.List[0].Type) + "." + fn.Name.Name
}

func receiverType(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.StarExpr:
		return receiverType(v.X)
	case *ast.IndexExpr:
		return receiverType(v.X)
	case *ast.IndexListExpr:
		return receiverType(v.X)
	case *ast.Ident:
		return v.Name
	}
	return "?"
}
